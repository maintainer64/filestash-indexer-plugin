package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
)

const previewUsage = "usage: filestash-indexer previews --root ABS --state ABS --cache ABS"
const previewInputLimit = 32 << 20

type previewReport struct {
	Created      int   `json:"created"`
	Existing     int   `json:"existing"`
	Skipped      int   `json:"skipped"`
	CacheBytes   int64 `json:"cache_bytes"`
	LimitBytes   int64 `json:"limit_bytes"`
	LimitReached bool  `json:"limit_reached"`
}

func runPreviews(ctx context.Context, args []string, out io.Writer) error {
	opts := flag.NewFlagSet("previews", flag.ContinueOnError)
	opts.SetOutput(io.Discard)
	root := opts.String("root", "", "indexed library")
	state := opts.String("state", "", "existing state")
	cache := opts.String("cache", "", "dedicated private thumbnail directory")
	if err := opts.Parse(args); errors.Is(err, flag.ErrHelp) {
		_, err = fmt.Fprintln(out, previewUsage)
		return err
	} else if err != nil || opts.NArg() != 0 || !filepath.IsAbs(*root) || !filepath.IsAbs(*state) || !filepath.IsAbs(*cache) {
		return errors.New(previewUsage)
	}
	source, err := canonical(*root)
	if err != nil {
		return err
	}
	dbDir, err := canonical(*state)
	if err != nil {
		return err
	}
	c, err := openPreviewCatalog(ctx, source, dbDir)
	if err != nil {
		return err
	}
	defer c.close()
	dir, err := openPreviewCache(*cache, source, dbDir)
	if err != nil {
		return err
	}
	defer dir.Close()
	report, err := c.buildPreviews(ctx, dir, int64(c.cacheGiB())<<30)
	if err != nil {
		return err
	}
	return json.NewEncoder(out).Encode(report)
}

// Consume the existing snapshot without starting a scan, creating a database,
// or changing the queue used by a separate Filestash worker.
func openPreviewCatalog(ctx context.Context, source, state string) (*catalog, error) {
	db, err := openGrantDB(state)
	if err != nil {
		return nil, err
	}
	c := &catalog{db: db}
	if _, err = db.ExecContext(ctx, "PRAGMA query_only=ON"); err != nil {
		db.Close()
		return nil, err
	}
	var raw string
	err = db.QueryRowContext(ctx, `SELECT folders,cache_gib FROM index_settings,library
 WHERE index_settings.id=1 AND library.id=1 AND library.root=?
 AND json_extract(report,'$.completed_ms')>0`, source).Scan(&raw, &c.settings.current.CacheGiB)
	if err != nil || json.Unmarshal([]byte(raw), &c.settings.current.Folders) != nil || !c.settings.current.valid() {
		db.Close()
		return nil, errors.New("complete a scan for this root and state before generating previews")
	}
	c.root, err = os.OpenRoot(source)
	if err != nil {
		db.Close()
		return nil, err
	}
	return c, nil
}

func openPreviewCache(dest, source, state string) (*os.Root, error) {
	base, name, err := privateLocation(dest, source, state)
	if err != nil {
		return nil, err
	}
	parent, err := os.OpenRoot(base)
	if err != nil {
		return nil, err
	}
	defer parent.Close()
	st, err := parent.Lstat(name)
	if os.IsNotExist(err) {
		return createPrivateState(parent, name)
	}
	if err != nil {
		return nil, err
	}
	if !st.IsDir() || isLink(st) {
		return nil, errors.New("expected a directory without links at --cache")
	}
	for _, p := range []string{source, state} {
		info, e := os.Stat(p)
		if e != nil || os.SameFile(st, info) {
			return nil, errors.New("cache aliases root or state")
		}
	}
	dir, err := parent.OpenRoot(name)
	if err != nil {
		return nil, err
	}
	if err = checkPrivateDir(dir); err != nil {
		dir.Close()
		return nil, err
	}
	return dir, nil
}

// Only a hard crash should leave a staging name behind. A future run
// includes its bytes in the budget and can still publish the missing key.
var previewPart = regexp.MustCompile(`^\.filestash-indexer-[a-f0-9]{32}\.part$`)

// Complete the preflight before opening any original. Existing files count
// towards the byte limit, even when their versions are no longer indexed.
func inspectPreviewCache(ctx context.Context, dir *os.Root) (map[string]bool, int64, error) {
	f, err := dir.Open(".")
	if err != nil {
		return nil, 0, err
	}
	defer f.Close()
	existing := map[string]bool{}
	var used int64
	for {
		names, e := f.Readdirnames(256)
		for _, name := range names {
			if ctx.Err() != nil {
				return nil, 0, ctx.Err()
			}
			st, err := dir.Lstat(name)
			complete := previewKey.MatchString(name)
			if err != nil || (!complete && !previewPart.MatchString(name)) || isLink(st) || !st.Mode().IsRegular() || st.Size() < 0 || st.Size() > 1<<63-1-used {
				return nil, 0, errors.New("cache must contain only regular, versioned .thumb files")
			}
			used += st.Size()
			if complete {
				existing[name] = true
			}
		}
		if e == io.EOF {
			return existing, used, nil
		}
		if e != nil {
			return nil, 0, e
		}
	}
}

type previewCandidate struct {
	path, key     string
	created, size int64
}

func (c *catalog) previewPage(ctx context.Context, after previewCandidate) ([]previewCandidate, error) {
	query := "SELECT path,thumb,created,size FROM files WHERE kind='photo' AND thumb<>''"
	var args []any
	if after.path != "" {
		query += " AND (created,path)<(?,?)"
		args = []any{after.created, after.path}
	}
	rows, err := c.db.QueryContext(ctx, query+" ORDER BY created DESC,path DESC LIMIT 128", args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var page []previewCandidate
	for rows.Next() {
		var item previewCandidate
		if err = rows.Scan(&item.path, &item.key, &item.created, &item.size); err != nil {
			return nil, err
		}
		page = append(page, item)
	}
	return page, rows.Err()
}

func (c *catalog) buildPreviews(ctx context.Context, dir *os.Root, limit int64) (previewReport, error) {
	existing, used, err := inspectPreviewCache(ctx, dir)
	report := previewReport{CacheBytes: used, LimitBytes: limit}
	if err != nil {
		return report, err
	}
	names := previewNames{}
	var cursor previewCandidate
	for {
		if report.CacheBytes >= limit {
			report.LimitReached = true
			return report, nil
		}
		page, err := c.previewPage(ctx, cursor)
		if err != nil || len(page) == 0 {
			return report, err
		}
		for _, item := range page {
			if err := ctx.Err(); err != nil {
				return report, err
			}
			cursor = item
			if existing[item.key] {
				report.Existing++
				continue
			}
			if report.CacheBytes >= limit {
				report.LimitReached = true
				return report, nil
			}
			sealed := c.makePreview(ctx, item, names)
			if err := ctx.Err(); err != nil {
				return report, err
			}
			if sealed == nil {
				report.Skipped++
				continue
			}
			if int64(len(sealed)) > limit-report.CacheBytes {
				report.LimitReached = true
				return report, nil
			}
			if err = publishPreview(ctx, dir, item.key, bytes.NewReader(sealed)); err != nil {
				return report, err
			}
			report.CacheBytes += int64(len(sealed))
			report.Created++
			existing[item.key] = true
		}
	}
}

// Link exposes the completed file atomically and fails if a concurrent
// producer has already published this key. Only unlink our own staging name.
func publishPreview(ctx context.Context, dir *os.Root, key string, src io.Reader) (err error) {
	if !previewKey.MatchString(key) {
		return os.ErrInvalid
	}
	var nonce [16]byte
	if _, err = rand.Read(nonce[:]); err != nil {
		return err
	}
	part := fmt.Sprintf(".filestash-indexer-%x.part", nonce)
	f, err := dir.OpenFile(part, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, dir.Remove(part)) }()
	if _, err = io.Copy(f, src); err == nil {
		err = f.Sync()
	}
	if err = errors.Join(err, f.Close(), ctx.Err()); err != nil {
		return err
	}
	if err = dir.Link(part, key); err != nil {
		return fmt.Errorf("publish preview (cache must support hard links): %w", err)
	}
	return nil
}

// Check spelling against native directory listings, including parents on
// case-insensitive filesystems. Read each listing at most once during a run.
type previewNames map[string]map[string]bool

func (seen previewNames) exact(root *os.Root, p string) bool {
	parent := "."
	for part := range strings.SplitSeq(p, "/") {
		names, ok := seen[parent]
		if !ok {
			f, err := root.Open(filepath.FromSlash(parent))
			if err != nil {
				return false
			}
			entries, err := f.Readdirnames(-1)
			f.Close()
			if err != nil {
				return false
			}
			names = make(map[string]bool, len(entries))
			for _, entry := range entries {
				names[entry] = true
			}
			seen[parent] = names
		}
		if !names[part] {
			return false
		}
		parent = path.Join(parent, part)
	}
	return true
}

func (c *catalog) makePreview(ctx context.Context, item previewCandidate, names previewNames) []byte {
	if item.size <= 0 || item.size > previewInputLimit || !previewKey.MatchString(item.key) {
		return nil
	}
	mime := mediaType(item.path, item.size)
	switch mime {
	case "image/jpeg", "image/png", "image/gif":
	default:
		return nil
	}
	v, ok := c.indexedOriginal(ctx, item.path)
	if !ok || v.Size != item.size {
		return nil
	}
	if ok, err := c.folderAvailable(path.Dir(v.Path)); err != nil || !ok || !names.exact(c.root, v.Path) {
		return nil
	}
	data, err := c.readChunk(ctx, v, 0, v.Size)
	if err != nil {
		return nil
	}
	sealed := encodePreview(data, mime, item.key)
	if sealed == nil || ctx.Err() != nil {
		return nil
	}
	// Recheck the snapshot and derive the key from the current file handle.
	// A concurrent edit or a mismatched database key invalidates this result.
	after, ok := c.indexedOriginal(ctx, v.Path)
	if !ok || after != v {
		return nil
	}
	if ok, err := c.folderAvailable(path.Dir(v.Path)); err != nil || !ok {
		return nil
	}
	st, err := c.root.Lstat(filepath.FromSlash(v.Path))
	if err != nil || isLink(st) || !st.Mode().IsRegular() {
		return nil
	}
	actual, err := c.describe(v.Path, st, true)
	if err != nil || actual.stamp != v.stamp || actual.thumb != item.key {
		return nil
	}
	return sealed
}
