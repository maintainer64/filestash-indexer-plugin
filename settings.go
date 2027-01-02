package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
)

type indexOptions struct {
	Folders  []string `json:"folders"`
	CacheGiB int      `json:"cache_gib"`
}

type adminSettings struct {
	indexOptions
	Watch       bool `json:"watch"`
	WatchActive bool `json:"watch_active"`
	Pending     bool `json:"resync_pending"`
	Rebuild     bool `json:"rebuild_pending"`
	Running     bool `json:"running"`
}

type settingsState struct {
	mu      sync.RWMutex
	current indexOptions
	watch   atomic.Bool
	resync  chan struct{}
	pending bool
	rebuild bool
	worker  sync.Mutex
	cancel  context.CancelCauseFunc
}

var errFoldersChanged = errors.New("included folders changed")

func (c *catalog) initSettings() error {
	if _, err := c.db.Exec(`
 CREATE TABLE IF NOT EXISTS index_settings(
 id INTEGER PRIMARY KEY CHECK(id=1), folders TEXT NOT NULL,
 cache_gib INTEGER NOT NULL CHECK(cache_gib BETWEEN 1 AND 20));
 INSERT OR IGNORE INTO index_settings(id,folders,cache_gib) VALUES(1,'["."]',12);
 CREATE TABLE IF NOT EXISTS index_requests(
 id INTEGER PRIMARY KEY CHECK(id=1), rebuild INTEGER NOT NULL CHECK(rebuild IN (0,1)));`); err != nil {
		return err
	}
	var raw string
	s := &c.settings
	s.resync = make(chan struct{}, 1)
	if err := c.db.QueryRow("SELECT folders,cache_gib FROM index_settings WHERE id=1").Scan(&raw, &s.current.CacheGiB); err != nil {
		return err
	}
	// A temporarily absent root remains selected across restarts. Never
	// silently fall back to indexing the entire library.
	if json.Unmarshal([]byte(raw), &s.current.Folders) != nil || !s.current.valid() {
		return errors.New("invalid catalog settings")
	}
	return c.db.QueryRow("SELECT count(*),coalesce(max(rebuild),0) FROM index_requests").Scan(&s.pending, &s.rebuild)
}

func (o indexOptions) valid() bool {
	if o.CacheGiB < 1 || o.CacheGiB > 20 || len(o.Folders) < 1 || len(o.Folders) > 64 {
		return false
	}
	slices.Sort(o.Folders)
	for i, p := range o.Folders {
		if p == "." {
			return len(o.Folders) == 1
		}
		if !validRelative(p) || strings.ContainsAny(p, "\r\n") || strings.ContainsRune(p, '\uFFFD') {
			return false
		}
		for _, parent := range o.Folders[:i] {
			if p == parent || strings.HasPrefix(p, parent+"/") {
				return false
			}
		}
	}
	return true
}

func (o indexOptions) includesFile(p string) bool {
	for _, root := range o.Folders {
		if root == "." || strings.HasPrefix(p, root+"/") {
			return true
		}
	}
	return false
}

func (c *catalog) includesFile(p string) bool {
	c.settings.mu.RLock()
	defer c.settings.mu.RUnlock()
	return validRelative(p) && c.settings.current.includesFile(p)
}

func (c *catalog) cacheGiB() int {
	c.settings.mu.RLock()
	defer c.settings.mu.RUnlock()
	return c.settings.current.CacheGiB
}

// Check every component, including those above a nested selection. A missing
// directory during reconciliation means an empty selection, never a fallback.
func (c *catalog) folderAvailable(p string) (bool, error) {
	if p == "." {
		return true, nil
	}
	local, err := filepath.Localize(p)
	if err != nil {
		return false, err
	}
	var parent string
	for segment := range strings.SplitSeq(p, "/") {
		parent = filepath.Join(parent, segment)
		info, err := c.root.Lstat(parent)
		if errors.Is(err, fs.ErrNotExist) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		if !info.IsDir() || isLink(info) {
			return false, nil
		}
	}
	f, err := c.root.Open(local)
	if err != nil {
		return false, err
	}
	defer f.Close()
	return exactName(f, local)
}

type passOptions struct {
	indexOptions
	rebuild bool
}

// There is one catalog writer. Folder updates interrupt its work, including
// long duplicate checks. The publication lock also covers the final COMMIT,
// so no in-flight snapshot can restore paths excluded by a successful POST.
func (c *catalog) beginPass(parent context.Context, full bool) (context.Context, passOptions, func(*error)) {
	s := &c.settings
	s.worker.Lock()
	s.mu.Lock()
	ctx, cancel := context.WithCancelCause(parent)
	s.cancel = cancel
	options := passOptions{s.current, s.rebuild}
	requested := s.pending
	if full {
		select {
		case <-s.resync:
		default:
		}
	} else if s.pending {
		cancel(errFoldersChanged)
	}
	s.mu.Unlock()
	return ctx, options, func(err *error) {
		s.mu.Lock()
		if context.Cause(ctx) == errFoldersChanged {
			*err = errFoldersChanged
		} else if full && *err == nil && requested && options.rebuild == s.rebuild {
			// A stronger request arriving during a normal scan remains queued.
			// A crash before this DELETE merely repeats the accepted work.
			if _, *err = c.db.ExecContext(ctx, "DELETE FROM index_requests WHERE id=1"); *err == nil {
				s.pending, s.rebuild = false, false
				select {
				case <-s.resync:
				default:
				}
			}
		}
		s.cancel = nil
		s.mu.Unlock()
		cancel(nil)
		s.worker.Unlock()
	}
}

func (c *catalog) saveSettings(ctx context.Context, next indexOptions) error {
	next.Folders = slices.Clone(next.Folders)
	if !next.valid() {
		return badQuery
	}
	s := &c.settings
	s.mu.Lock()
	defer s.mu.Unlock()
	changed := !slices.Equal(next.Folders, s.current.Folders)
	if !changed && next.CacheGiB == s.current.CacheGiB {
		return nil
	}
	if changed {
		for _, p := range next.Folders {
			ok, err := c.folderAvailable(p)
			if err != nil || !ok {
				return badQuery
			}
		}
	}
	raw, err := json.Marshal(next.Folders)
	if err != nil {
		return err
	}
	tx, err := c.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, "UPDATE index_settings SET folders=?,cache_gib=? WHERE id=1", string(raw), next.CacheGiB); err != nil {
		return err
	}
	if changed {
		// Keep hashes and previews for retained files. Clear the report until
		// the selected roots have been walked, including any newly added ones.
		// Old jobs for shared thumbnail keys are kept while any file uses them.
		if _, err = tx.ExecContext(ctx, `DELETE FROM files WHERE NOT EXISTS (
 SELECT 1 FROM json_each(?) WHERE value='.' OR instr(files.path,value||'/')=1)`, string(raw)); err != nil {
			return err
		}
		// The cache can have been cleared independently, leaving no preview
		// receipts to fire removal triggers for newly excluded files.
		for _, table := range []string{"smart_originals", "smart_jobs", "smart_faces", "smart_exif", "smart_tags", "smart_vectors", "smart_hash", "search_vectors"} {
			if _, err = tx.ExecContext(ctx, "DELETE FROM "+table+" WHERE NOT EXISTS(SELECT 1 FROM files WHERE thumb<>'' AND thumb="+table+".thumb)"); err != nil {
				return err
			}
		}
		if _, err = tx.ExecContext(ctx, `
 UPDATE previews SET state='remove',due=0 WHERE state<>'remove'
 AND NOT EXISTS(SELECT 1 FROM files WHERE thumb<>'' AND thumb=previews.key);
 DELETE FROM dirty;
 INSERT OR IGNORE INTO index_requests(id,rebuild) VALUES(1,0);
 UPDATE library SET report=NULL WHERE id=1;`); err != nil {
			return err
		}
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	s.current = next
	if changed {
		if s.cancel != nil {
			s.cancel(errFoldersChanged)
		}
		s.pending = true
		wake(s.resync)
	}
	wake(c.notice)
	return nil
}

func (c *catalog) currentSettings() adminSettings {
	s := &c.settings
	s.mu.RLock()
	defer s.mu.RUnlock()
	return c.settingsLocked()
}

func (c *catalog) settingsLocked() adminSettings {
	s := &c.settings
	return adminSettings{
		indexOptions: s.current, Watch: s.watch.Load(), WatchActive: c.observed.watching.Load(),
		Pending: s.pending, Rebuild: s.rebuild, Running: c.observed.running.Load(),
	}
}

// The common admin handler has authenticated the request, restricted
// methods to GET/POST, checked the media type and bounded the request body.
func (c *catalog) settingsAdmin(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodPost {
		var next indexOptions
		body := json.NewDecoder(r.Body)
		body.DisallowUnknownFields()
		if body.Decode(&next) != nil || body.Decode(&struct{}{}) != io.EOF {
			http.Error(w, "invalid settings", http.StatusBadRequest)
			return
		}
		if err := c.saveSettings(r.Context(), next); errors.Is(err, badQuery) {
			http.Error(w, "invalid folders or cache size", http.StatusBadRequest)
			return
		} else if err != nil {
			http.Error(w, "catalog unavailable", http.StatusServiceUnavailable)
			return
		}
	}
	_ = json.NewEncoder(w).Encode(c.currentSettings())
}

func (c *catalog) reconcileAdmin(w http.ResponseWriter, r *http.Request) {
	c.requestScan(w, r, false)
}

func (c *catalog) rebuildAdmin(w http.ResponseWriter, r *http.Request) {
	c.requestScan(w, r, true)
}

func (c *catalog) requestScan(w http.ResponseWriter, r *http.Request, rebuild bool) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		http.Error(w, "POST required", http.StatusMethodNotAllowed)
		return
	}
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	var in *struct {
		Confirm bool `json:"confirm"`
	}
	if decoder.Decode(&in) != nil || in == nil || in.Confirm != rebuild || decoder.Decode(&struct{}{}) != io.EOF {
		http.Error(w, "invalid request or missing confirmation", http.StatusBadRequest)
		return
	}
	s := &c.settings
	s.mu.Lock()
	if !s.pending || rebuild && !s.rebuild {
		if _, err := c.db.ExecContext(r.Context(), `INSERT INTO index_requests(id,rebuild) VALUES(1,?)
 ON CONFLICT(id) DO UPDATE SET rebuild=max(rebuild,excluded.rebuild)`, rebuild); err != nil {
			s.mu.Unlock()
			http.Error(w, "catalog unavailable", http.StatusServiceUnavailable)
			return
		}
		s.pending = true
		s.rebuild = s.rebuild || rebuild
	}
	result := c.settingsLocked()
	wake(s.resync)
	s.mu.Unlock()
	w.WriteHeader(http.StatusAccepted)
	_ = json.NewEncoder(w).Encode(result)
}
