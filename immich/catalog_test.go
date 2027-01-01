package main

import (
	"bytes"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"image"
	"image/jpeg"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func catalogMust(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

type catalogFixture struct {
	t                  *testing.T
	file, root, thumbs string
	writer             *sql.DB
}

func (f catalogFixture) exec(query string, args ...any) {
	f.t.Helper()
	_, err := f.writer.Exec(query, args...)
	catalogMust(f.t, err)
}

func newCatalogFixture(t *testing.T) catalogFixture {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	catalogMust(t, err)
	f := catalogFixture{t: t, file: filepath.Join(base, "index #10%", "catalog.sqlite"),
		root: filepath.Join(base, "Files"), thumbs: filepath.Join(base, "thumbnails-v1")}
	for _, dir := range []string{filepath.Dir(f.file), f.root, f.thumbs} {
		catalogMust(t, os.Mkdir(dir, 0700))
	}
	name, _, _ := strings.Cut(catalogURI(f.file), "?")
	f.writer, err = sql.Open("sqlite", name+"?mode=rwc")
	catalogMust(t, err)
	t.Cleanup(func() { f.writer.Close() })
	f.writer.SetMaxOpenConns(1)
	f.exec(`PRAGMA journal_mode=WAL;
	CREATE TABLE library(id INTEGER PRIMARY KEY, root TEXT);
	CREATE TABLE index_settings(id INTEGER PRIMARY KEY,folders TEXT);
	INSERT INTO index_settings VALUES(1,'["."]');
	CREATE TABLE files(path TEXT PRIMARY KEY, kind TEXT, size INTEGER,
		created INTEGER, modified INTEGER, stamp TEXT, thumb TEXT);
	CREATE INDEX by_creation ON files(created,path);
	CREATE TABLE dirty(path TEXT UNIQUE, tree INTEGER)`)
	f.exec("INSERT INTO library VALUES(1,?)", f.root)
	return f
}

func (f catalogFixture) reader() *catalogReader {
	f.t.Helper()
	r, err := openCatalog(f.file, f.root, f.thumbs)
	catalogMust(f.t, err)
	f.t.Cleanup(func() { catalogMust(f.t, r.Close()) })
	return r.(*catalogReader)
}

func (f catalogFixture) first(r *catalogReader) Asset {
	f.t.Helper()
	assets, err := r.List(f.t.Context())
	catalogMust(f.t, err)
	if len(assets) != 1 {
		f.t.Fatalf("expected one asset, got %v", assets)
	}
	return assets[0]
}

func TestCatalogReadOnlyLiveWAL(t *testing.T) {
	f := newCatalogFixture(t)
	f.exec(`INSERT INTO files VALUES
	('а/one.jpg','photo',5,11,12,'a',''),
	('а/two.MOV','video',6,12,13,'b',''),
	('а/file.txt','document',8,13,13,'c',''),
	('а/missing-id.jpg','photo',1,14,14,'',''),
	('а/empty.mp4','video',0,15,15,'e',''),
	('а/../out.jpg','photo',1,13,13,'f',''),
	('а/stream.jpg:copy','photo',1,13,13,'g',''),
	('а-other/3.jpg','photo',5,8,8,'h','')`)
	f.exec(`UPDATE index_settings SET folders='["а"]'`)
	r := f.reader()
	var ro int
	catalogMust(t, r.db.QueryRow("PRAGMA query_only").Scan(&ro))
	if ro != 1 {
		t.Fatal("reader can write")
	}
	if _, err := r.db.Exec("DELETE FROM files"); err == nil {
		t.Fatal("write succeeded")
	}
	items, err := r.List(t.Context())
	catalogMust(t, err)
	if len(items) != 2 || items[0].Name != "two.MOV" || items[0].Kind != "VIDEO" ||
		items[1].Kind != "IMAGE" || items[1].Created.UnixMilli() != 11 || items[1].Modified.UnixMilli() != 12 {
		t.Fatalf("wrong list %v", items)
	}
	a := items[1]
	check, err := base64.StdEncoding.DecodeString(a.Checksum)
	catalogMust(t, err)
	if len(a.ID) != 36 || a.ID[14] != '4' || len(check) != 32 {
		t.Fatal("invalid ID or checksum")
	}
	f.exec("INSERT INTO dirty VALUES('а/two.MOV',0)")
	if f.first(r) != a {
		t.Fatal("unstable ID")
	}
	f.exec("UPDATE files SET stamp='changed' WHERE path=?", a.Path)
	if f.first(r).ID == a.ID {
		t.Fatal("replacement reused ID")
	}
	f.exec("INSERT INTO dirty VALUES('а',1)")
	items, err = r.List(t.Context())
	catalogMust(t, err)
	if len(items) != 0 {
		t.Fatal("pending directory visible")
	}
}

// Separate processes exercise SQLite's real read-only SHM mapping. Two
// connections in one Go process could share the writer's writable mapping.
func TestCatalogReadOnlyProcess(t *testing.T) {
	if os.Getenv("IMMICH_VIEW_WAL_TEST_CHILD") == "1" {
		args := os.Args[len(os.Args)-3:]
		f := catalogFixture{t: t, file: args[0], root: args[1], thumbs: args[2]}
		if a := f.first(f.reader()); a.Path != "wal.jpg" {
			t.Fatal("missed the live WAL")
		}
		return
	}
	f := newCatalogFixture(t)
	f.exec("INSERT INTO files VALUES ('wal.jpg','photo',4,10,10,'version','')")
	before := map[string][]byte{}
	for _, name := range []string{f.file, f.file + "-shm", f.file + "-wal"} {
		data, err := os.ReadFile(name)
		catalogMust(t, err)
		before[name] = data
	}
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestCatalogReadOnlyProcess$", "--", f.file, f.root, f.thumbs)
	cmd.Env = append(os.Environ(), "IMMICH_VIEW_WAL_TEST_CHILD=1")
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("read-only process: %v\n%s", err, output)
	}
	for name, data := range before {
		after, err := os.ReadFile(name)
		catalogMust(t, err)
		if !bytes.Equal(after, data) {
			t.Fatalf("reader modified %s", name)
		}
	}
}

func TestCatalogRefusesMissingSidecarsAndWrongRoot(t *testing.T) {
	f := newCatalogFixture(t)
	other := filepath.Join(filepath.Dir(f.root), "other")
	catalogMust(t, os.Mkdir(other, 0700))
	if r, err := openCatalog(f.file, other, f.thumbs); err == nil {
		r.Close()
		t.Fatal("accepted wrong root")
	}
	catalogMust(t, f.writer.Close())
	if r, err := openCatalog(f.file, f.root, f.thumbs); err == nil {
		r.Close()
		t.Fatal("opened offline catalog")
	}
	for _, suffix := range []string{"-wal", "-shm"} {
		if _, err := os.Lstat(f.file + suffix); !os.IsNotExist(err) {
			t.Fatal("created sidecar", suffix)
		}
	}
}

func TestCatalogCacheOnly(t *testing.T) {
	f := newCatalogFixture(t)
	key := strings.Repeat("a", 64) + ".thumb"
	f.exec("INSERT INTO files VALUES ('album/image.jpg','photo',100,11,12,'x',?)", key)
	r := f.reader()
	a := f.first(r)
	wantMissing := func() {
		t.Helper()
		if _, err := r.Thumbnail(t.Context(), a); err == nil {
			t.Fatal("returned invalid preview")
		}
	}
	wantMissing()
	var jpegData bytes.Buffer
	catalogMust(t, jpeg.Encode(&jpegData, image.NewGray(image.Rect(0, 0, 4, 4)), nil))
	sum := sha256.Sum256(append([]byte(key), jpegData.Bytes()...))
	raw := append(sum[:], jpegData.Bytes()...)
	name := filepath.Join(f.thumbs, key)
	catalogMust(t, os.WriteFile(name, raw, 0600))
	got, err := r.Thumbnail(t.Context(), a)
	catalogMust(t, err)
	if !bytes.Equal(got, jpegData.Bytes()) {
		t.Fatal("incorrect thumbnail payload")
	}
	f.exec("INSERT INTO dirty VALUES ('album',1)")
	wantMissing()
	f.exec("DELETE FROM dirty")
	f.exec("UPDATE index_settings SET folders='[\"other\"]'")
	wantMissing()
	f.exec("UPDATE index_settings SET folders='[\".\"]'")
	raw[0] ^= 1
	catalogMust(t, os.WriteFile(name, raw, 0600))
	wantMissing()
}

func (f catalogFixture) indexOriginal() string {
	f.t.Helper()
	name := filepath.Join(f.root, "album", "1.jpg")
	catalogMust(f.t, os.Mkdir(filepath.Dir(name), 0700))
	catalogMust(f.t, os.WriteFile(name, []byte("photo"), 0600))
	src, err := os.Open(name)
	catalogMust(f.t, err)
	defer src.Close()
	stamp, created, err := catalogVersion(src)
	catalogMust(f.t, err)
	info, err := src.Stat()
	catalogMust(f.t, err)
	f.exec("INSERT INTO files VALUES ('album/1.jpg','photo',5,?,?,?,'')", created, info.ModTime().UnixMilli(), stamp)
	return name
}

func TestCatalogOriginalVersionAndScope(t *testing.T) {
	f := newCatalogFixture(t)
	name := f.indexOriginal()
	r := f.reader()
	a := f.first(r)
	src, err := r.Original(t.Context(), a)
	catalogMust(t, err)
	got, err := io.ReadAll(src)
	catalogMust(t, err)
	catalogMust(t, src.Close())
	if string(got) != "photo" {
		t.Fatal("wrong original")
	}
	wantDenied := func(item Asset) {
		t.Helper()
		if opened, err := r.Original(t.Context(), item); err == nil {
			opened.Close()
			t.Fatal("returned stale or unauthorized file")
		}
	}
	forged := a
	forged.ID = "foreign"
	wantDenied(forged)
	f.exec("INSERT INTO dirty VALUES ('album/1.jpg',0)")
	wantDenied(a)
	f.exec("DELETE FROM dirty")
	f.exec(`UPDATE index_settings SET folders='["private"]'`)
	wantDenied(a)
	f.exec(`UPDATE index_settings SET folders='["."]'`)
	catalogMust(t, os.WriteFile(name, []byte("other"), 0600))
	catalogMust(t, os.Chtimes(name, a.Modified, a.Modified))
	wantDenied(a)
}

func TestCatalogRejectsLinks(t *testing.T) {
	f := newCatalogFixture(t)
	name := f.indexOriginal()
	r := f.reader()
	alias := filepath.Join(f.root, "hard.jpg")
	catalogMust(t, os.Link(name, alias))
	if opened, err := catalogOpen(r.root, "hard.jpg"); err == nil {
		opened.Close()
		t.Fatal("accepted hard link")
	}
	catalogMust(t, os.Remove(alias))
	if err := os.Symlink(filepath.Dir(name), filepath.Join(f.root, "link")); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	if opened, err := catalogOpen(r.root, "link/1.jpg"); err == nil {
		opened.Close()
		t.Fatal("accepted symlinked parent inside the library")
	}
}
