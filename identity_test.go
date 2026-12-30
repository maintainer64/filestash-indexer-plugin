package main

import (
	"crypto/sha256"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestRootBindingAndEscapedState(t *testing.T) {
	dir := t.TempDir()
	name := "state + %23 #1"
	if runtime.GOOS != "windows" {
		name += "?dir"
	}
	root, state := filepath.Join(dir, "Library"), filepath.Join(dir, name)
	must(t, os.Mkdir(root, 0700))
	must(t, os.Mkdir(state, 0700))
	c, e := openCatalog(root, state)
	must(t, e)
	defer c.close()
	_, e = os.Stat(filepath.Join(state, "catalog.sqlite"))
	must(t, e)
	g, e := openGrantDB(state)
	must(t, e)
	g.Close()
	actual, _ := filepath.EvalSymlinks(root)
	id := fmt.Sprintf("%x", sha256.Sum256([]byte(actual)))
	h := c.api("feed", adminAPI{token: "admin"})
	for _, tc := range []struct{ path, key, want string }{{"/healthz", "", ""}, {"/v1/status", "wrong", ""}, {"/v1/status", "feed", id}, {"/v1/files", "feed", id}, {"/v1/duplicates", "feed", id}, {"/v1/admin/settings", "admin", id}} {
		r := httptest.NewRequest("GET", tc.path, nil)
		r.Header.Set("Authorization", "Bearer "+tc.key)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Header().Get("X-Indexer-Root-SHA256") != tc.want {
			t.Fatal(tc.path, w.Code)
		}
	}
	r := httptest.NewRequest("POST", "/v1/admin/settings", strings.NewReader(`{"folders":["."],"cache_gib":2}`))
	r.Header.Set("Authorization", "Bearer admin")
	r.Header.Set("X-Indexer-Root-SHA256", "wrong")
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 409 || c.cacheGiB() != 12 {
		t.Fatal("changed the wrong catalogue")
	}
}
