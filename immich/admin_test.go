package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestAdminControls(t *testing.T) {
	p := newUploadPhone(t)
	s := p.v.uploads
	key := randomValue()
	h := p.v.adminHandler(key)
	call := func(m, token, body string, want int, mutate func(*http.Request)) pluginSettings {
		t.Helper()
		w := httptest.NewRecorder()
		r := httptest.NewRequest(m, "http://"+adminListen+"/v1/admin/immich", strings.NewReader(body))
		r.RemoteAddr = "127.0.0.1:41234"
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Authorization", "Bearer "+token)
		if mutate != nil {
			mutate(r)
		}
		h.ServeHTTP(w, r)
		if w.Code != want || strings.Contains(w.Body.String(), key) {
			t.Fatalf("%s got %d want %d", m, w.Code, want)
		}
		var cfg pluginSettings
		if want == 200 {
			catalogMust(t, json.Unmarshal(w.Body.Bytes(), &cfg))
		}
		return cfg
	}
	call("GET", "", "", 403, nil)
	call("GET", key, "", 403, func(r *http.Request) { r.RemoteAddr = "192.0.2.7:42233" })
	call("GET", key, "", 403, func(r *http.Request) { r.Host = testHost })
	call("GET", key, "", 403, func(r *http.Request) { r.Header.Set("Origin", "https://files.example.org") })
	call("GET", key, "", 403, func(r *http.Request) { r.Header.Set("X-Forwarded-For", "127.0.0.1") })
	call("GET", key, "", 403, func(r *http.Request) { r.AddCookie(p.cookie) })
	call("GET", key, "", 403, func(r *http.Request) { r.URL.Path = "/api/server/ping" })
	call("DELETE", key, "", 405, nil)
	call("POST", key, "{}", 400, nil)
	call("POST", key, "{}", 415, func(r *http.Request) { r.Header.Set("Content-Type", "text/plain") })
	if requestTo(p.v, "GET", "/v1/admin/immich", "", p.cookie).Code != 404 {
		t.Fatal("admin API on public endpoint")
	}
	cfg := call("GET", key, "", 200, nil)
	post := func(c pluginSettings, code int) pluginSettings {
		raw, e := json.Marshal(c)
		catalogMust(t, e)
		return call("POST", key, string(raw), code, nil)
	}
	for _, bad := range []string{"", "Immich/CON", "..", "Other", "Immich/../../outside", "Immich/a/b", "Immich/A:B", "Immich/Photos.", "Immich/" + strings.Repeat("a", 49)} {
		invalid := cfg
		invalid.Folder = bad
		post(invalid, 400)
	}
	invalid := cfg
	invalid.Layout = "day"
	post(invalid, 400)
	invalid = cfg
	invalid.Enabled = false
	post(invalid, 400)
	off := cfg
	off.Enabled = false
	off.Uploads = false
	paused := post(off, 200)
	post(off, 409)
	if paused.Revision != cfg.Revision+1 || paused.Enabled || paused.Uploads {
		t.Fatal("bad off state")
	}
	p.send(httptest.NewRequest("GET", "/api/server/ping", nil), nil, 503)
	p.send(httptest.NewRequest("GET", "/api/users/me", nil), p.cookie, 503)
	p.send(formRequest(t, "foo.jpg", phoneJPEG(t, 20)), p.cookie, 503)
	paused.Enabled = true
	view := post(paused, 200)
	p.send(httptest.NewRequest("GET", "/api/server/ping", nil), nil, 200)
	p.send(formRequest(t, "foo.jpg", phoneJPEG(t, 20)), p.cookie, 405)
	view.Layout = "month"
	view.Folder = "Immich/Семья"
	view.Uploads = true
	saved := post(view, 200)
	stage, state := s.stage.Name(), s.state.Name()
	s.Close()
	restored, err := openUploads(s.catalog, stage, state)
	catalogMust(t, err)
	restored.available = s.available
	p.v.uploads = restored
	if *restored.settings.Load() != saved {
		t.Fatal("did not persist")
	}
	data := phoneJPEG(t, 200)
	a := p.upload("test.jpg", data, 201)
	// Folder selection uses the phone timestamp. On Linux the catalog
	// reports mtime, which can be in a different month after editing.
	captured, err := time.Parse(time.RFC3339Nano, phoneCaptureTime)
	catalogMust(t, err)
	want := captured.Local().Format("/2006/01/2006-01-02_15-04-05.000_")
	if !strings.HasPrefix(a.Path, "Immich/Семья/") || !strings.Contains(a.Path, want) {
		t.Fatalf("unexpected monthly path %s, expected %s", a.Path, want)
	}
	saved.Folder = uploadDir
	saved.Layout = "quarter"
	if _, code := restored.saveSettings(saved); code != 200 {
		t.Fatal(code)
	}
	if p.upload("retry.jpg", data, 200).ID != a.ID {
		t.Fatal("moved or duplicated old file")
	}
}

func TestDisableBeforeCommit(t *testing.T) {
	p := newUploadPhone(t)
	p.v.uploads.available = func(*os.File) (uint64, error) {
		cfg := *p.v.uploads.settings.Load()
		cfg.Uploads = false
		if _, code := p.v.uploads.saveSettings(cfg); code != 200 {
			t.Fatal(code)
		}
		return 100 << 30, nil
	}
	p.send(formRequest(t, "test.jpg", phoneJPEG(t, 29)), p.cookie, 409)
	entries, err := os.ReadDir(filepath.Join(p.root, uploadDir))
	catalogMust(t, err)
	if len(entries) > 0 {
		t.Fatal("published after disable")
	}
}

func TestControlFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "admin.token")
	if _, err := readAdminToken(path); err == nil {
		t.Fatal("missing token accepted")
	}
	catalogMust(t, os.WriteFile(path, []byte("bad"), 0600))
	if _, err := readAdminToken(path); err == nil {
		t.Fatal("short token accepted")
	}
	want := randomValue()
	catalogMust(t, os.WriteFile(path, []byte(want), 0600))
	if got, err := readAdminToken(path); err != nil || want != got {
		t.Fatal("valid token rejected")
	}
}
