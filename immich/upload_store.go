package main

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const uploadDir = "Immich"

var errModeChanged = errors.New("settings changed during upload")

// Only the gateway writes receipts. Never write to Filestash's catalog or
// publish a phone checksum for an unverified version of a file.
type uploadInfo struct {
	Owner, Checksum, LiveID string
	Hidden                  bool
}

type uploadStore struct {
	catalog            *catalogReader
	settings           atomic.Pointer[pluginSettings]
	root, stage, state *os.File
	db                 *sql.DB
	slots              chan struct{}
	available          func(*os.File) (uint64, error)
	mu                 sync.Mutex // only publication, never the incoming transfer
}

func (s *uploadStore) Close() {
	if s.db != nil {
		s.db.Close()
	}
	for _, f := range []*os.File{s.root, s.stage, s.state} {
		if f != nil {
			f.Close()
		}
	}
}

func openUploads(c *catalogReader, stage, state string) (*uploadStore, error) {
	stage, state = filepath.Clean(stage), filepath.Clean(state)
	if !filepath.IsAbs(stage) || !filepath.IsAbs(state) || filepath.VolumeName(stage) != filepath.VolumeName(c.root.Name()) {
		return nil, os.ErrInvalid
	}
	for _, a := range []string{stage, state} {
		for _, b := range []string{c.root.Name(), c.thumbs.Name(), c.indexDir} {
			if overlaps(a, b) {
				return nil, os.ErrInvalid
			}
		}
	}
	if overlaps(stage, state) {
		return nil, os.ErrInvalid
	}
	s := &uploadStore{catalog: c, available: uploadAvailable, slots: make(chan struct{}, 3)}
	var err error
	defer func() {
		if err != nil {
			s.Close()
		}
	}()
	if s.stage, err = catalogDir(stage); err != nil {
		return nil, err
	}
	if s.root, err = catalogDir(filepath.Join(c.root.Name(), uploadDir)); err != nil {
		return nil, err
	}
	if s.state, err = catalogDir(state); err != nil {
		return nil, err
	}
	// The state directory is private to the service and administrators.
	p := filepath.ToSlash(filepath.Join(state, "uploads.sqlite"))
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	encoded := url.URL{Scheme: "file", Path: p, RawQuery: "mode=rwc&_pragma=busy_timeout(3000)&_pragma=trusted_schema(0)&_pragma=synchronous(FULL)"}
	s.db, err = sql.Open("sqlite", encoded.String())
	if err != nil {
		return nil, err
	}
	s.db.SetMaxOpenConns(1)
	_, err = s.db.Exec(`CREATE TABLE IF NOT EXISTS accounts(
        owner TEXT PRIMARY KEY, folder TEXT NOT NULL UNIQUE COLLATE NOCASE);
        CREATE TABLE IF NOT EXISTS receipts(
        owner TEXT NOT NULL, digest TEXT NOT NULL, id TEXT NOT NULL UNIQUE, path TEXT NOT NULL,
        checksum TEXT NOT NULL, hidden INTEGER NOT NULL, live TEXT NOT NULL,
        PRIMARY KEY(owner,digest));`)
	if err != nil {
		return nil, err
	}
	if err = s.loadSettings(); err != nil {
		return nil, err
	}
	return s, nil
}

func overlaps(a, b string) bool {
	x, err := filepath.Rel(a, b)
	y, err2 := filepath.Rel(b, a)
	return err == nil && filepath.IsLocal(x) || err2 == nil && filepath.IsLocal(y)
}

func (s *uploadStore) inScope(ctx context.Context) error {
	var enabled bool
	err := s.catalog.db.QueryRowContext(ctx, `SELECT EXISTS(
        SELECT 1 FROM library l,index_settings i,json_each(i.folders) f
        WHERE l.id=1 AND i.id=1 AND l.root=? AND f.type='text' AND f.value IN ('.',?))`, s.catalog.root.Name(), uploadDir).Scan(&enabled)
	if err != nil {
		return err
	}
	if !enabled {
		return errors.New("Immich folder is outside the active index")
	}
	return nil
}

var unsafeUserChar = regexp.MustCompile("[^a-z0-9_-]+")

func (s *uploadStore) folder(u User) (string, error) {
	if !livePhotoID.MatchString(u.ID) {
		return "", os.ErrInvalid
	}
	// Never accept a client-supplied directory. Pin the first safe slug to
	// the stable OIDC identity even when the display name/email changes.
	local, _, _ := strings.Cut(strings.ToLower(u.Email), "@")
	name := strings.Trim(unsafeUserChar.ReplaceAllString(local, "-"), "-_")
	if name == "" {
		name = "user"
	}
	name = name[:min(len(name), 32)] + "-" + u.ID[:8]
	if _, err := s.db.Exec("INSERT INTO accounts VALUES(?,?) ON CONFLICT(owner) DO NOTHING", u.ID, name); err != nil {
		return "", err
	}
	if err := s.db.QueryRow("SELECT folder FROM accounts WHERE owner=?", u.ID).Scan(&name); err != nil {
		return "", err
	}
	if !catalogPath(name) || unsafeUserChar.MatchString(name) {
		return "", os.ErrInvalid
	}
	return name, nil
}

func (s *uploadStore) decorate(ctx context.Context, items []Asset, ids map[string]int) error {
	rows, err := s.db.QueryContext(ctx, "SELECT id,owner,checksum,hidden,live FROM receipts")
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var info uploadInfo
		if err := rows.Scan(&id, &info.Owner, &info.Checksum, &info.Hidden, &info.LiveID); err != nil {
			return err
		}
		if i, ok := ids[id]; ok {
			items[i].Upload = info
		}
	}
	return rows.Err()
}

// A receipt is usable only while the same physical version exists. This
// also covers GET /assets/:id immediately after upload, before the watcher
// has settled. Media bytes always go through the normal catalog checks.
func (s *uploadStore) receipt(owner, id, digest string) (Asset, error) {
	var rel, expected string
	var info uploadInfo
	query := "SELECT id,path,owner,checksum,hidden,live FROM receipts WHERE owner=? AND id=?"
	key := id
	if digest != "" {
		query = "SELECT id,path,owner,checksum,hidden,live FROM receipts WHERE owner=? AND digest=?"
		key = digest
	}
	err := s.db.QueryRow(query, owner, key).Scan(&expected, &rel, &info.Owner, &info.Checksum, &info.Hidden, &info.LiveID)
	if err != nil {
		return Asset{}, err
	}
	a, err := s.physical(rel, "")
	if err != nil {
		return Asset{}, err
	}
	if a.ID != expected {
		return Asset{}, os.ErrNotExist
	}
	a.Upload = info
	return a, nil
}

func (s *uploadStore) physical(rel, digest string) (Asset, error) {
	if !strings.HasPrefix(rel, uploadDir+"/") && !strings.HasPrefix(rel, "iPhone/") { // prior releases
		return Asset{}, os.ErrInvalid
	}
	f, err := catalogOpen(s.catalog.root, rel)
	if err != nil {
		// NtCreateFile may report NTSTATUS instead of os.ErrNotExist.
		// Only treat a path as gone if the filesystem confirms it.
		if _, e := os.Lstat(filepath.Join(s.catalog.root.Name(), filepath.FromSlash(rel))); errors.Is(e, os.ErrNotExist) {
			return Asset{}, os.ErrNotExist
		}
		return Asset{}, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return Asset{}, err
	}
	stamp, created, err := catalogVersion(f)
	if err != nil {
		return Asset{}, err
	}
	if digest != "" {
		// Recovery after a crash between rename and SQLite commit. Never
		// infer identity from a name, date, or truncated hash alone.
		h := sha256.New()
		if _, err = io.Copy(h, f); err != nil {
			return Asset{}, err
		}
		if hex.EncodeToString(h.Sum(nil)) != digest {
			return Asset{}, os.ErrExist
		}
	}
	a := Asset{Path: rel, Name: path.Base(rel), Size: st.Size(), Stamp: stamp, Kind: "IMAGE",
		Created: time.UnixMilli(created).UTC(), Modified: time.UnixMilli(st.ModTime().UnixMilli()).UTC()}
	if slices.Contains(uploadVideos, path.Ext(rel)) {
		a.Kind = "VIDEO"
	}
	s.catalog.identify(&a)
	return a, nil
}

func (s *uploadStore) commit(ctx context.Context, u User, tmp *os.File, form uploadForm, revision int64) (Asset, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cfg := s.settings.Load()
	if !cfg.Enabled || !cfg.Uploads || revision != cfg.Revision {
		return Asset{}, false, errModeChanged
	}
	if err := s.inScope(ctx); err != nil {
		return Asset{}, false, err
	}
	if form.LiveID != "" {
		video, err := s.receipt(u.ID, form.LiveID, "")
		if err != nil || video.Kind != "VIDEO" {
			return Asset{}, false, os.ErrInvalid
		}
	}
	prior, err := s.receipt(u.ID, "", form.SHA256)
	if err == nil {
		// A retry can attach a missing movie or repair a receipt after
		// the phone restored the movie under a new versioned ID.
		if form.LiveID != "" && prior.Upload.LiveID != form.LiveID {
			if prior.Upload.LiveID != "" {
				_, oldErr := s.receipt(u.ID, prior.Upload.LiveID, "")
				if oldErr == nil {
					return prior, true, nil
				}
				if !errors.Is(oldErr, sql.ErrNoRows) && !errors.Is(oldErr, os.ErrNotExist) {
					return Asset{}, false, oldErr
				}
			}
			_, err = s.db.Exec("UPDATE receipts SET live=? WHERE id=?", form.LiveID, prior.ID)
			prior.Upload.LiveID = form.LiveID
		}
		return prior, true, err
	}
	if !errors.Is(err, sql.ErrNoRows) && !errors.Is(err, os.ErrNotExist) {
		return Asset{}, false, err
	}
	user, err := s.folder(u)
	if err != nil {
		return Asset{}, false, err
	}
	local := form.Created.Local()
	period := fmt.Sprintf("Q%d", 1+(local.Month()-1)/3)
	if cfg.Layout == "month" {
		period = local.Format("01")
	}
	var parts []string
	if sub, ok := strings.CutPrefix(cfg.Folder, uploadDir+"/"); ok {
		parts = append(parts, sub)
	}
	parts = append(parts, user, local.Format("2006"), period)
	rel := uploadDir
	dir := s.root
	for _, part := range parts {
		folder := filepath.Join(dir.Name(), part)
		if err = os.Mkdir(folder, 0700); err != nil && !errors.Is(err, os.ErrExist) {
			return Asset{}, false, err
		}
		dir, err = catalogDir(folder)
		if err != nil {
			return Asset{}, false, errors.New("invalid upload directory")
		}
		defer dir.Close()
		rel = path.Join(rel, part)
	}
	leaf := local.Format("2006-01-02_15-04-05.000") + "_" + form.SHA256[:16] + form.Ext
	rel = path.Join(rel, leaf)
	if err = ctx.Err(); err != nil {
		return Asset{}, false, err
	}
	// Once the rename begins, finish recording it even if the phone disconnects.
	err = publishUpload(tmp, dir, leaf, form.Created, form.Modified)
	verify := ""
	duplicate := errors.Is(err, os.ErrExist)
	if duplicate {
		verify = form.SHA256
	} else if err != nil {
		return Asset{}, false, err
	}
	a, err := s.physical(rel, verify)
	if err != nil {
		return Asset{}, false, err
	}
	if a.Size != form.Size {
		return Asset{}, false, os.ErrInvalid
	}
	_, err = s.db.Exec(`INSERT INTO receipts(owner,digest,id,path,checksum,hidden,live) VALUES(?,?,?,?,?,?,?)
         ON CONFLICT(owner,digest) DO UPDATE SET id=excluded.id,path=excluded.path,checksum=excluded.checksum,
         hidden=excluded.hidden,live=excluded.live`, u.ID, form.SHA256, a.ID, rel, form.SHA1, form.Hidden, form.LiveID)
	return a, duplicate, err
}
