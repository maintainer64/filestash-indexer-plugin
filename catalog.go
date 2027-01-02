package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

type catalog struct {
	smart    smartState
	smartDir string
	geo      exifCities
	root     *os.Root
	db       *sql.DB
	observed scanState
	settings settingsState
	notice   chan struct{}
	work     chan struct{}
	live     chan struct{}
}
type file struct {
	Path                 string      `json:"path"`
	Kind                 string      `json:"kind"`
	Size                 int64       `json:"bytes"`
	Created              int64       `json:"created_ms"`
	Modified             int64       `json:"modified_ms"`
	DurationMS           int64       `json:"duration_ms,omitempty"`
	LiveStill            *motionFile `json:"live_still,omitempty"`
	LiveVideo            *motionFile `json:"live_video,omitempty"`
	LiveStamp            string      `json:"live_stamp,omitempty"`
	Smart                *smartInfo  `json:"smart,omitempty"`
	stamp, digest, thumb string
	duplicate            bool
}

type totals struct{ Files, Bytes int64 }

type stats struct {
	Started    int64             `json:"started_ms,omitempty"`
	Kinds      map[string]totals `json:"totals,omitempty"`
	Indexed    int64             `json:"indexed_ms"`
	Candidates int               `json:"candidates"`
	Checked    int               `json:"checked"`
	Files      int               `json:"files"`
	Hashed     int               `json:"hashed"`
	Reused     int               `json:"reused"`
	Skipped    int               `json:"skipped"`
	Groups     int               `json:"groups"`
	ExtraBytes int64             `json:"extra_logical_bytes"`
	Completed  int64             `json:"completed_ms"`
}

func canonical(p string) (string, error) {
	if !filepath.IsAbs(p) {
		return "", errors.New("absolute path required")
	}
	return filepath.EvalSymlinks(filepath.Clean(p))
}

func within(dir, target string) bool {
	rel, err := filepath.Rel(strings.ToLower(dir), strings.ToLower(target))
	return err == nil && (rel == "." || filepath.IsLocal(rel))
}

func openCatalog(folder, state string) (*catalog, error) {
	source, err := canonical(folder)
	if err != nil {
		return nil, err
	}
	dest, err := canonical(state)
	if err != nil {
		return nil, err
	}
	if within(source, dest) || within(dest, source) {
		return nil, errors.New("root and state must be separate directories")
	}
	r, err := os.OpenRoot(source)
	if err != nil {
		return nil, err
	}
	c := &catalog{root: r, notice: make(chan struct{}, 1), work: make(chan struct{}, 1), live: make(chan struct{}, 1)}
	if err = c.init(source, dest); err != nil {
		c.close()
		return nil, err
	}
	return c, nil
}

func checkCatalogPaths(state string) error {
	// SQLite owns this private directory, never a file underneath the library.
	for _, s := range []string{"", "-wal", "-shm", "-journal"} {
		i, e := os.Lstat(filepath.Join(state, "catalog.sqlite"+s))
		if errors.Is(e, fs.ErrNotExist) {
			continue
		}
		if e != nil {
			return e
		}
		if !i.Mode().IsRegular() || isLink(i) {
			return errors.New("unsafe database path")
		}
	}
	return nil
}

// Use a file URI for both clients, including spaces and literal URI delimiters.
func catalogDSN(state string, create bool) string {
	name := filepath.ToSlash(filepath.Join(state, "catalog.sqlite"))
	if !strings.HasPrefix(name, "/") {
		name = "/" + name
	}
	mode := "rw"
	if create {
		mode = "rwc"
	}
	u := url.URL{Scheme: "file", Path: name, RawQuery: "mode=" + mode + "&_pragma=busy_timeout(5000)"}
	return u.String()
}

func (c *catalog) init(source, state string) error {
	if err := checkCatalogPaths(state); err != nil {
		return err
	}
	var err error
	c.db, err = sql.Open("sqlite", catalogDSN(state, true))
	if err != nil {
		return err
	}
	c.db.SetMaxOpenConns(1)
	_, err = c.db.Exec(`
 PRAGMA journal_mode=WAL;
 PRAGMA temp_store=MEMORY;
 PRAGMA busy_timeout=5000;
 CREATE TABLE IF NOT EXISTS library(id INTEGER PRIMARY KEY CHECK(id=1),root TEXT NOT NULL,report TEXT);
 CREATE TABLE IF NOT EXISTS files(
 path TEXT PRIMARY KEY, folded TEXT NOT NULL, kind TEXT NOT NULL, size INTEGER NOT NULL,
 created INTEGER NOT NULL, modified INTEGER NOT NULL, stamp TEXT NOT NULL, digest TEXT NOT NULL, duplicate INTEGER NOT NULL
 );
 CREATE INDEX IF NOT EXISTS by_creation ON files(created, path);
 CREATE INDEX IF NOT EXISTS by_modified ON files(modified, path);
 CREATE INDEX IF NOT EXISTS copies ON files(digest) WHERE duplicate=1;
 `)
	if err != nil {
		return err
	}
	if _, err = c.db.Exec("INSERT OR IGNORE INTO library(id,root) VALUES(1,?)", source); err != nil {
		return err
	}
	var original string
	if err = c.db.QueryRow("SELECT root FROM library").Scan(&original); err != nil {
		return err
	}
	if original != source {
		return errors.New("state belongs to a different library")
	}
	if err = c.initQueue(); err != nil {
		return err
	}
	if err = c.initLive(); err != nil {
		return err
	}
	if err = c.initSettings(); err != nil {
		return err
	}
	c.smartDir = filepath.Join(state, "smart")
	if err = c.initSmart(); err != nil {
		return err
	}
	if err = c.initPeople(); err != nil {
		return err
	}
	return c.initExif()
}
func (c *catalog) close() {
	if c.db != nil {
		c.db.Close()
	}
	c.root.Close()
}

func kind(name string) string {
	switch strings.ToLower(path.Ext(name)) {
	case ".jpg", ".jpeg", ".jfif", ".heic", ".heif", ".avif", ".webp", ".png", ".gif", ".tiff", ".tif", ".bmp", ".dng", ".cr2", ".nef", ".arw":
		return "photo"
	case ".mov", ".mp4", ".avi", ".mkv", ".m4v", ".webm", ".wmv", ".mts", ".3gp":
		return "video"
	case ".pdf", ".txt", ".md", ".doc", ".docx", ".xls", ".xlsx", ".ppt", ".pptx", ".odt", ".ods", ".odp", ".rtf", ".csv":
		return "document"
	}
	return "other"
}

func (c *catalog) scan(ctx context.Context) (result stats, err error) {
	ctx, options, finish := c.beginPass(ctx, true)
	defer finish(&err)
	s := stats{Started: time.Now().UnixMilli(), Kinds: make(map[string]totals)}
	old, err := c.previous(ctx)
	if err != nil {
		return s, err
	}
	var files []file
	sizes := make(map[int64][]int)
	visit := func(p string, d fs.DirEntry, e error) error {
		if e != nil {
			return e
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if p == "." {
			return nil
		}
		info, e := d.Info()
		if e != nil {
			return e
		}
		if isLink(info) {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if !info.Mode().IsRegular() || !options.includesFile(p) {
			return nil
		}
		v, e := c.describe(p, info, false)
		if e != nil {
			if !c.observed.watching.Load() {
				return e
			}
			// A writer can be active during startup. Keep its old record
			// and retry just this path instead of walking the drive again.
			if err := c.enqueue(ctx, []notification{{p, false}}, time.Now()); err != nil {
				return err
			}
			prev, ok := old[p]
			if !ok {
				return nil
			}
			v = prev
			v.duplicate = false
			v.stamp, v.digest = "", ""
		}
		b := s.Kinds[v.Kind]
		b.Files++
		b.Bytes += v.Size
		s.Kinds[v.Kind] = b
		files = append(files, v)
		sizes[v.Size] = append(sizes[v.Size], len(files)-1)
		return nil
	}
	for _, root := range options.Folders {
		ok, err := c.folderAvailable(root)
		if err != nil {
			return s, fmt.Errorf("folder: %w", err)
		}
		if !ok {
			continue
		}
		if err := fs.WalkDir(c.root.FS(), root, visit); err != nil {
			return s, fmt.Errorf("walk: %w", err)
		}
	}
	s.Files = len(files)
	return c.verify(ctx, files, sizes, old, s, options.rebuild)
}

// A first library can take hours to verify. Expose the complete walk immediately,
// then add only whole, verified size buckets. Later scans remain atomic.
func (c *catalog) verify(ctx context.Context, files []file, sizes map[int64][]int, old map[string]file, s stats, rebuild bool) (stats, error) {
	var finished int64
	if err := c.db.QueryRowContext(ctx, "SELECT coalesce(json_extract(report,'$.completed_ms'),0) FROM library WHERE id=1").Scan(&finished); err != nil {
		return s, err
	}
	initial := finished == 0
	s.Indexed = time.Now().UnixMilli()
	lengths := make([]int64, 0)
	for n, ids := range sizes {
		if n <= 0 || len(ids) < 2 {
			continue
		}
		s.Candidates += len(ids)
		lengths = append(lengths, n)
	}
	slices.Sort(lengths)
	if initial {
		if err := c.publish(ctx, files, maps.Clone(old), s); err != nil {
			return s, err
		}
	}
	// A rebuild ignores the saved fingerprints, without invalidating the
	// published snapshot or the versioned thumbnails if the scan fails.
	var known map[string]file
	if !rebuild {
		known = byStamp(old)
	}
	buf := make([]byte, 256*1024)
	var batch []file
	last := time.Now()
	for _, n := range lengths {
		if err := c.verifySize(ctx, files, sizes[n], known, buf, &s); err != nil {
			return s, err
		}
		if initial {
			for _, i := range sizes[n] {
				batch = append(batch, files[i])
			}
			if len(batch) >= 200 || time.Since(last) >= 10*time.Second {
				if err := c.publish(ctx, batch, nil, s); err != nil {
					return s, err
				}
				batch = batch[:0]
				last = time.Now()
			}
		}
	}
	s.Completed = time.Now().UnixMilli()
	if initial {
		return s, c.publish(ctx, batch, nil, s)
	}
	return s, c.publish(ctx, files, old, s)
}

func unchanged(v, old file) bool {
	return old.duplicate && v.stamp == old.stamp && v.digest == old.digest
}

func (c *catalog) previous(ctx context.Context) (map[string]file, error) {
	m := make(map[string]file)
	return m, c.loadFiles(ctx, m, "")
}

func (c *catalog) loadFiles(ctx context.Context, m map[string]file, filter string, args ...any) error {
	rows, e := c.db.QueryContext(ctx, "SELECT path,kind,size,created,modified,stamp,digest,duplicate,thumb FROM files "+filter, args...)
	if e != nil {
		return e
	}
	defer rows.Close()

	for rows.Next() {
		var v file
		if err := rows.Scan(&v.Path, &v.Kind, &v.Size, &v.Created, &v.Modified, &v.stamp, &v.digest, &v.duplicate, &v.thumb); err != nil {
			return err
		}
		m[v.Path] = v
	}
	return rows.Err()
}

func byStamp(old map[string]file) map[string]file {
	cache := make(map[string]file)
	for _, v := range old {
		if v.digest != "" && v.stamp != "" {
			cache[v.stamp] = v
		}
	}
	return cache
}

func (c *catalog) verifySize(ctx context.Context, files []file, ids []int, known map[string]file, buf []byte, s *stats) error {
	groups := make(map[string][]int)
	linked := map[linkedFile]bool{}
	for _, i := range ids {
		if err := ctx.Err(); err != nil {
			return err
		}
		v := &files[i]
		// Only untouched neighbours enter this routine with a digest.
		reused := v.digest != ""
		var e error
		if !reused {
			reused, e = c.fingerprint(ctx, v, known, buf)
		}
		if e != nil {
			if id, ok := e.(linkedFile); ok {
				linked[id] = true
			}
			s.Skipped++
			continue
		}
		if reused {
			s.Reused++
		} else {
			s.Hashed++
		}
		groups[v.digest] = append(groups[v.digest], i)
	}
	for _, ids := range groups {
		if len(linked) != 0 {
			ids = slices.DeleteFunc(ids, func(i int) bool {
				v := &files[i]
				end := strings.LastIndexByte(v.stamp, ':')
				if end < 0 || !linked[linkedFile(v.stamp[:end])] {
					return false
				}
				v.digest, v.stamp = "", ""
				s.Skipped++
				return true
			})
		}
		if len(ids) < 2 {
			continue
		}
		first := &files[ids[0]]
		for _, i := range ids[1:] {
			if err := ctx.Err(); err != nil {
				return err
			}
			v := &files[i]
			cached := unchanged(*first, known[first.stamp]) && unchanged(*v, known[v.stamp])
			if !cached && !c.equal(ctx, first, v, buf) {
				v.digest = ""
				s.Skipped++
				continue
			}
			if !first.duplicate {
				s.Groups++
			}
			first.duplicate = true
			v.duplicate = true
			s.ExtraBytes += v.Size
		}
	}
	s.Checked += len(ids)
	return nil
}
