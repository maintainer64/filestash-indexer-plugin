package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"image/jpeg"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

// Only the indexer owns the schema, WAL, file selection and preview queue.
type catalogReader struct {
	db           *sql.DB
	observer     *sql.Conn
	indexDir     string
	root, thumbs *os.File
}

func catalogPath(s string) bool {
	if s == "." || !fs.ValidPath(s) || strings.ContainsAny(s, ":\\\x00\r\n?*<>|\"") {
		return false
	}
	for part := range strings.SplitSeq(s, "/") {
		if strings.HasSuffix(part, ".") || strings.HasSuffix(part, " ") {
			return false
		}
	}
	_, err := filepath.Localize(s)
	return err == nil
}

func catalogURI(file string) string {
	p := filepath.ToSlash(file)
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	// immutable would ignore live WAL changes. Keep the shared-memory
	// index read-only too, and never spill a sort to disk.
	u := url.URL{Scheme: "file", Path: p,
		RawQuery: "mode=ro&readonly_shm=1&_pragma=query_only(1)&_pragma=busy_timeout(3000)&_pragma=temp_store(MEMORY)&_pragma=trusted_schema(0)"}
	return u.String()
}

func openCatalog(db, root, thumbs string) (Library, error) {
	for _, name := range []string{db, root, thumbs} {
		if !filepath.IsAbs(name) || filepath.Clean(name) != name {
			return nil, os.ErrInvalid
		}
	}
	dirs := []string{filepath.Dir(db), root, thumbs}
	for i, dir := range dirs {
		for j, other := range dirs {
			if i == j {
				continue
			}
			rel, err := filepath.Rel(dir, other)
			if err == nil && filepath.IsLocal(rel) {
				return nil, errors.New("overlapping catalog paths")
			}
		}
	}

	// Require the live indexer's sidecars. Even a read-only SQLite client
	// can try to create them if a writable state directory is provided.
	state, err := catalogDir(filepath.Dir(db))
	if err != nil {
		return nil, err
	}
	defer state.Close()
	for _, suffix := range []string{"", "-wal", "-shm", "-journal"} {
		st, err := os.Lstat(db + suffix)
		if suffix == "-journal" && errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if !st.Mode().IsRegular() || catalogLink(st) || suffix == "-journal" {
			return nil, errors.New("unsafe or inactive catalog")
		}
	}

	c := &catalogReader{indexDir: filepath.Dir(db)}
	if c.root, err = catalogDir(root); err != nil {
		return nil, err
	}
	if c.thumbs, err = catalogDir(thumbs); err != nil {
		c.root.Close()
		return nil, err
	}
	if c.db, err = sql.Open("sqlite", catalogURI(db)); err != nil {
		c.thumbs.Close()
		c.root.Close()
		return nil, err
	}
	c.db.SetMaxOpenConns(5)
	var source, mode string
	err = c.db.QueryRow(`SELECT root FROM library WHERE id=1`).Scan(&source)
	if err == nil {
		err = c.db.QueryRow("PRAGMA journal_mode").Scan(&mode)
	}
	if err == nil && (source != root || mode != "wal") {
		err = errors.New("wrong library root or journal mode")
	}
	if err == nil {
		// SQLite's data_version is comparable only on the same connection.
		c.observer, err = c.db.Conn(context.Background())
	}
	if err != nil {
		c.Close()
		return nil, err
	}
	return c, nil
}

func (c *catalogReader) Close() error {
	if c.observer != nil {
		c.observer.Close()
	}
	return errors.Join(c.db.Close(), c.root.Close(), c.thumbs.Close())
}

func (c *catalogReader) Version(ctx context.Context) (int64, error) {
	var v int64
	err := c.observer.QueryRowContext(ctx, "PRAGMA data_version").Scan(&v)
	return v, err
}

// Resolve the active folder selection, exact dirty paths, dirty ancestors and
// version in one SQLite snapshot. Materialize just the pending directory moves
// to avoid scanning the entire notification queue once per file.
const catalogSelect = `
 WITH moved AS MATERIALIZED (SELECT path FROM dirty WHERE tree=1)
 SELECT path,kind,size,created,modified,stamp,thumb FROM files
 WHERE kind IN ('photo','video') AND size>0 AND stamp<>''
   AND (SELECT root FROM library WHERE id=1)=?
   AND EXISTS (SELECT 1 FROM json_each((SELECT folders FROM index_settings WHERE id=1))
               WHERE type='text' AND (value='.' OR instr(files.path,value||'/')=1))
   AND NOT EXISTS (SELECT 1 FROM dirty WHERE dirty.path=files.path)
   AND NOT EXISTS (SELECT 1 FROM moved WHERE instr(files.path,moved.path||'/')=1)`

type catalogScanner interface{ Scan(...any) error }

func (c *catalogReader) scan(row catalogScanner, withDuration bool) (Asset, string, error) {
	var a Asset
	var created, modified int64
	var thumb string
	fields := []any{&a.Path, &a.Kind, &a.Size, &created, &modified, &a.Stamp, &thumb, &a.durationMS}
	if !withDuration {
		fields = fields[:len(fields)-1]
	}
	if err := row.Scan(fields...); err != nil {
		return Asset{}, "", err
	}
	if !catalogPath(a.Path) {
		return Asset{}, "", os.ErrInvalid
	}
	a.Name = path.Base(a.Path)
	a.Created = time.UnixMilli(created).UTC()
	a.Modified = time.UnixMilli(modified).UTC()
	switch a.Kind {
	case "photo":
		a.Kind = "IMAGE"
	case "video":
		a.Kind = "VIDEO"
	default:
		return Asset{}, "", os.ErrInvalid
	}

	c.identify(&a)
	return a, thumb, nil
}

func (c *catalogReader) identify(a *Asset) {
	// Immich expects the UUIDv4 bit layout. Bind each stable ID to the indexed
	// version so a replacement cannot inherit an old URL. Use a separate
	// 32-byte synthetic checksum, distinct from 20-byte phone backup hashes.
	key := c.root.Name() + "\x00" + a.Path + "\x00" + a.Stamp
	id := sha256.Sum256([]byte("immich-view/id\x00" + key))
	id[6] = id[6]&0xf | 0x40
	id[8] = id[8]&0x3f | 0x80
	a.ID = fmt.Sprintf("%x-%x-%x-%x-%x", id[:4], id[4:6], id[6:8], id[8:10], id[10:16])
	check := sha256.Sum256([]byte("immich-view/checksum\x00" + key))
	a.Checksum = base64.StdEncoding.EncodeToString(check[:])
}

func (c *catalogReader) List(ctx context.Context) ([]Asset, error) {
	// A pair and both eligible file versions must come from one WAL snapshot.
	tx, err := c.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	// Durations are optional and must belong to this exact file version.
	// The mobile V2 API only accepts non-negative signed 32-bit milliseconds.
	var durations bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(
        SELECT 1 FROM sqlite_schema WHERE type='table' AND name='video_durations')`).Scan(&durations); err != nil {
		return nil, err
	}
	query := catalogSelect + " ORDER BY created DESC, path DESC"
	if durations {
		query = `SELECT f.*,coalesce(d.duration_ms,0)
          FROM (` + catalogSelect + `) f
          LEFT JOIN video_durations d ON f.kind='video' AND d.path=f.path AND d.stamp=f.stamp
            AND typeof(d.duration_ms)='integer' AND d.duration_ms BETWEEN 1 AND 2147483647
          ORDER BY f.created DESC,f.path DESC`
	}
	rows, err := tx.QueryContext(ctx, query, c.root.Name())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var assets []Asset
	for rows.Next() {
		a, _, err := c.scan(rows, durations)
		if errors.Is(err, os.ErrInvalid) {
			continue
		}
		if err != nil {
			return nil, err
		}
		assets = append(assets, a)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if err := indexedPairs(ctx, tx, assets); err != nil {
		return nil, err
	}
	return assets, tx.Commit()
}

// An asset from an earlier listing is never sufficient authority to open a file.
func (c *catalogReader) current(ctx context.Context, a Asset) (string, error) {
	row := c.db.QueryRowContext(ctx, catalogSelect+" AND path=?", c.root.Name(), a.Path)
	now, key, err := c.scan(row, false)
	// Pairing and duration can change independently of either physical file.
	a.durationMS = 0
	a.Upload = uploadInfo{}
	a.indexedVideoID = ""
	if err != nil || now != a {
		return "", os.ErrNotExist
	}
	return key, ctx.Err()
}

var catalogThumbKey = regexp.MustCompile(`^[a-f0-9]{64}\.thumb$`)

func (c *catalogReader) Thumbnail(ctx context.Context, a Asset) ([]byte, error) {
	key, err := c.current(ctx, a)
	if err != nil || !catalogThumbKey.MatchString(key) {
		return nil, os.ErrNotExist
	}
	f, err := catalogOpen(c.thumbs, key)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	// thumbnails-v1 = SHA256(key || JPEG) || JPEG. Never fall back to an
	// original or enqueue work on a cache miss.
	const max = sha256.Size + 1<<20
	raw, err := io.ReadAll(io.LimitReader(f, max+1))
	if err != nil || len(raw) <= sha256.Size || len(raw) > max {
		return nil, os.ErrNotExist
	}
	data := raw[sha256.Size:]
	h := sha256.New()
	h.Write([]byte(key))
	h.Write(data)
	if !bytes.Equal(raw[:sha256.Size], h.Sum(nil)) {
		return nil, os.ErrNotExist
	}
	cfg, err := jpeg.DecodeConfig(bytes.NewReader(data))
	if err != nil || cfg.Width < 1 || cfg.Height < 1 || cfg.Width > 400 || cfg.Height > 400 {
		return nil, os.ErrNotExist
	}
	if after, err := c.current(ctx, a); err != nil || after != key {
		return nil, os.ErrNotExist
	}
	return data, nil
}

func (c *catalogReader) Original(ctx context.Context, a Asset) (*os.File, error) {
	if _, err := c.current(ctx, a); err != nil {
		return nil, err
	}
	f, err := catalogOpen(c.root, a.Path)
	if err != nil {
		return nil, err
	}
	stamp, created, err := catalogVersion(f)
	info, statErr := f.Stat()
	if err != nil || statErr != nil || stamp != a.Stamp || created != a.Created.UnixMilli() ||
		info.Size() != a.Size || info.ModTime().UnixMilli() != a.Modified.UnixMilli() {
		f.Close()
		return nil, os.ErrNotExist
	}
	if _, err = c.current(ctx, a); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}
