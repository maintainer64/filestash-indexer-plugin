package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func fixture(t *testing.T) (*catalog, string, string) {
	t.Helper()
	dir := t.TempDir()
	root, state := filepath.Join(dir, "Файлы"), filepath.Join(dir, "index")
	must(t, os.Mkdir(root, 0700))
	must(t, os.Mkdir(state, 0700))
	c, e := openCatalog(root, state)
	must(t, e)
	t.Cleanup(c.close)
	return c, root, state
}

func put(t *testing.T, root, p, body string) string {
	t.Helper()
	dst := filepath.Join(root, filepath.FromSlash(p))
	must(t, os.MkdirAll(filepath.Dir(dst), 0700))
	must(t, os.WriteFile(dst, []byte(body), 0600))
	return dst
}

func TestScanAndCache(t *testing.T) {
	c, root, state := fixture(t)
	ctx := t.Context()
	a := put(t, root, "A/one.jpg", "content")
	b := put(t, root, "B/two.HEIC", "content")
	put(t, root, "other", "1234567")
	put(t, root, "only.MOV", "unique")
	put(t, root, "empty", "")
	put(t, root, "blank", "")
	s, e := c.scan(ctx)
	must(t, e)
	if s.Files != 6 || s.Hashed != 3 || s.Reused != 0 || s.Groups != 1 || s.ExtraBytes != 7 || s.Skipped != 0 {
		t.Fatalf("%+v", s)
	}
	copies1, e := c.duplicates(ctx, url.Values{})
	must(t, e)
	item := copies1.([]copies)[0]
	if item.Paths[0] != "A/one.jpg" || item.Paths[1] != "B/two.HEIC" || item.Extra != 7 {
		t.Fatal(item)
	}
	c.close()
	c, e = openCatalog(root, state)
	must(t, e)
	defer c.close()
	s, e = c.scan(ctx)
	must(t, e)
	if s.Hashed != 0 || s.Reused != 3 || s.Groups != 1 {
		t.Fatalf("cache: %+v", s)
	}
	// Same size and last write time, different file identity.
	info, e := os.Stat(b)
	must(t, e)
	replacement := put(t, root, "replacement", "updated")
	must(t, os.Chtimes(replacement, info.ModTime(), info.ModTime()))
	must(t, os.Remove(b))
	must(t, os.Rename(replacement, b))
	s, e = c.scan(ctx)
	must(t, e)
	if s.Groups != 0 || s.Hashed != 1 {
		t.Fatalf("replacement: %+v", s)
	}
	must(t, os.Remove(a))
	s, e = c.scan(ctx)
	must(t, e)
	if s.Files != 5 {
		t.Fatalf("deleted file left in catalog: %+v", s)
	}
	list, e := c.list(ctx, url.Values{"q": {"one.jpg"}})
	must(t, e)
	if len(list.([]file)) != 0 {
		t.Fatal("removed file visible")
	}
}

func TestHardLinksNotSavings(t *testing.T) {
	c, root, _ := fixture(t)
	a := put(t, root, "one", "alias")
	must(t, os.Link(a, filepath.Join(root, "two")))
	s, e := c.scan(t.Context())
	must(t, e)
	if s.ExtraBytes != 0 || s.Groups != 0 || s.Skipped != 2 {
		t.Fatal(s)
	}
}

func TestNestedNamesAndSort(t *testing.T) {
	c, root, _ := fixture(t)
	p := put(t, root, "Дом/ПЛАН.Pdf", "abc")
	old := time.Now().Add(-24 * time.Hour)
	must(t, os.Chtimes(p, old, old))
	put(t, root, "Дом/2020/План.xlsx", "abcd")
	put(t, root, "Домики/план.jpg", "abcde")
	put(t, root, "Дом/фильм.MP4", "01")
	_, e := c.scan(t.Context())
	must(t, e)
	for _, test := range []struct {
		query string
		count int
		first string
	}{
		{"q=пЛаН&folder=Дом&sort=modified&order=asc", 2, "Дом/ПЛАН.Pdf"},
		{"kind=document&folder=Дом&recursive=false", 1, "Дом/ПЛАН.Pdf"},
		{"kind=photo", 1, "Домики/план.jpg"},
		{"sort=size&order=desc&limit=1&offset=1", 1, "Дом/2020/План.xlsx"},
		{"kind=video", 1, "Дом/фильм.MP4"},
		{"recursive=false", 0, ""},
	} {
		q, e := url.ParseQuery(test.query)
		must(t, e)
		v, e := c.list(t.Context(), q)
		must(t, e)
		list := v.([]file)
		if len(list) != test.count || (len(list) > 0 && list[0].Path != test.first) {
			t.Fatalf("%s %+v", test.query, list)
		}
	}
}

func TestGuardPaths(t *testing.T) {
	_, root, state := fixture(t)
	if err := run(nil); err == nil {
		t.Fatal("implicit invocation")
	}
	if err := run([]string{"serve", "--root", root, "--state", state}); err == nil {
		t.Fatal("no token")
	}
	_, e := openCatalog(root, root)
	if e == nil {
		t.Fatal("overlap")
	}
	nested := filepath.Join(root, "cache")
	must(t, os.Mkdir(nested, 0700))
	if _, e := openCatalog(root, nested); e == nil {
		t.Fatal("nested cache")
	}
	if _, e := openCatalog(t.TempDir(), state); e == nil {
		t.Fatal("foreign root")
	}
	files, e := os.ReadDir(nested)
	must(t, e)
	if len(files) != 0 {
		t.Fatal("wrote to source")
	}
}

func TestSkipSymlinks(t *testing.T) {
	c, root, state := fixture(t)
	if err := os.Symlink(state, filepath.Join(root, "outside")); err != nil {
		t.Skip("symlinks unavailable")
	}
	s, e := c.scan(t.Context())
	must(t, e)
	if s.Files != 0 {
		t.Fatal(s)
	}
}

func TestAPIAndCancel(t *testing.T) {
	c, root, _ := fixture(t)
	put(t, root, "hello.txt", "foo")
	put(t, root, "another.txt", "foo")
	_, e := c.scan(t.Context())
	must(t, e)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := c.scan(ctx); err == nil {
		t.Fatal("ignores cancellation")
	}
	const token = "test-bearer"
	handler := c.handler(token)
	for _, test := range []struct {
		method, route, key string
		status             int
	}{
		{"GET", "/healthz", "", 200},
		{"GET", "/v1/status", "", 401},
		{"GET", "/v1/files", "wrong", 401},
		{"GET", "/v1/duplicates", "", 401},
		{"GET", "/v1/files?sort=unsupported", token, 400},
		{"GET", "/v1/files?folder=../data", token, 400},
		{"GET", "/v1/files?limit=999999", token, 400},
		{"GET", "/v1/files", token, 200},
		{"GET", "/v1/status", token, 200},
		{"GET", "/v1/duplicates", token, 200},
		{"DELETE", "/v1/files", token, 405},
	} {
		req := httptest.NewRequest(test.method, test.route, nil)
		if test.key != "" {
			req.Header.Set("Authorization", "Bearer "+test.key)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		if w.Code != test.status {
			t.Fatalf("%s: %d %s", test.route, w.Code, w.Body)
		}
		if test.route == "/v1/files" && w.Code == 200 {
			var files []file
			must(t, json.Unmarshal(w.Body.Bytes(), &files))
			if len(files) != 2 {
				t.Fatal("lost previous snapshot")
			}
		}
	}
}

func TestProgressAndRestart(t *testing.T) {
	c, root, _ := fixture(t)
	for i := 0; i < 201; i++ {
		put(t, root, fmt.Sprintf("f%03d.txt", i), "same")
	}
	put(t, root, "final", "longer")
	put(t, root, "second", "longer")
	put(t, root, "single", "unique data")
	s, err := c.scan(t.Context())
	must(t, err)
	if s.Candidates != 203 || s.Checked != 203 || s.Groups != 2 || s.Files != 204 || s.Indexed <= 0 || s.Completed < s.Indexed {
		t.Fatal(s)
	}
	// Simulate a restart after publishing an incomplete report.
	_, err = c.db.Exec("UPDATE library SET report=json_set(report,'$.completed_ms',0)")
	must(t, err)
	s, err = c.scan(t.Context())
	must(t, err)
	if s.Reused != 203 || s.Groups != 2 {
		t.Fatal(s)
	}
	v, e := c.duplicates(t.Context(), url.Values{})
	must(t, e)
	if len(v.([]copies)) != 2 || len(v.([]copies)[0].Paths) != 201 {
		t.Fatal("lost a previously verified batch")
	}
}
