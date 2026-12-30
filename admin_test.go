package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

func TestAdminSeparation(t *testing.T) {
	c, root, state := fixture(t)
	app := strings.Repeat("X", 48)
	secret := strings.Repeat("A", 48)
	handler := c.api(app, adminAPI{token: secret, mcpPort: 8338, previews: true})
	request := func(h http.Handler, method, path, body, token string, origin bool, want int) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		if origin {
			req.Header.Set("Origin", "http://127.0.0.1")
		}
		res := httptest.NewRecorder()
		h.ServeHTTP(res, req)
		if res.Code != want || res.Header().Get("Cache-Control") != "no-store" || strings.Contains(res.Body.String(), secret) {
			t.Fatalf("%s %s got %d, want %d", method, path, res.Code, want)
		}
		return res
	}
	for _, endpoint := range []string{"mcp", "settings", "reconcile", "rebuild", "cache"} {
		path := "/v1/admin/" + endpoint
		request(c.handler(app), "GET", path, "", app, false, 404)
		request(handler, "POST", path, "{}", app, false, 401)
		request(handler, "POST", path, "{}", "fsi_invalid", false, 401)
		request(handler, "GET", path, "", secret, true, 401)
		request(handler, "DELETE", path, "", secret, false, 405)
		request(handler, "GET", path+"?token=not-allowed", "", secret, false, 401)
	}
	request(handler, "GET", "/v1/files", "", secret, false, 401)
	r := request(handler, "GET", "/v1/admin/mcp", "", secret, false, 200)
	if r.Header().Get("X-MCP-Port") != "8338" || r.Header().Get("X-MCP-Previews") != "true" {
		t.Fatal("MCP configuration not visible")
	}
	request(handler, "GET", "/v1/admin/settings", "", secret, false, 200)
	media := put(t, root, "photo.jpg", "untouched")
	_, err := c.scan(t.Context())
	must(t, err)
	count := func(want int) {
		t.Helper()
		var n int
		if c.db.QueryRow("SELECT count(*) FROM previews").Scan(&n) != nil || n != want {
			t.Fatal("unexpected job count", n)
		}
	}
	count(1)
	const clearPath = "/v1/admin/cache"
	const confirm = `{"confirm":true}`
	request(handler, "GET", clearPath, "", secret, false, 405)
	for _, body := range []string{"", "{}", `{"confirm":false}`, `{"confirm":true,"confirm":false}`,
		`{"confirm":true,"path":"photo.jpg"}`, confirm + "{}", strings.Repeat(" ", 32<<10) + confirm} {
		request(handler, "POST", clearPath, body, secret, false, 400)
	}
	mismatch := httptest.NewRequest("POST", clearPath, strings.NewReader(confirm))
	mismatch.Header.Set("Authorization", "Bearer "+secret)
	mismatch.Header.Set("Content-Type", "application/json")
	mismatch.Header.Set("X-Indexer-Root-SHA256", "wrong")
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, mismatch)
	if w.Code != http.StatusConflict {
		t.Fatal("mismatched root accepted", w.Code)
	}
	count(1)
	_, err = c.db.Exec(`INSERT INTO previews(key,state) VALUES ('a','ready'),('b','retry'),('c','remove')`)
	must(t, err)
	must(t, c.enqueue(t.Context(), []notification{{"pending.txt", false}}, time.Now()))
	before := report(t, c)
	select {
	case <-c.notice:
	default:
	}
	response := request(handler, "POST", clearPath, confirm, secret, false, 200)
	if response.Body.String() != `{"clear":true}` || response.Header().Get("X-Indexer-Root-SHA256") != c.rootID() {
		t.Fatal("unexpected cache acknowledgement")
	}
	select {
	case <-c.notice:
	default:
		t.Fatal("worker not notified")
	}
	count(0)
	var intact bool
	must(t, c.db.QueryRow(`SELECT (SELECT sum(n) FROM preview_counts)=0
		AND EXISTS (SELECT 1 FROM dirty WHERE path='pending.txt')
		AND EXISTS (SELECT 1 FROM files WHERE path='photo.jpg' AND thumb<>'')`).Scan(&intact))
	if !intact || report(t, c).Indexed != before.Indexed {
		t.Fatal("unexpected change outside the preview queue")
	}
	_, err = c.scan(t.Context())
	must(t, err)
	count(0)
	if b, e := os.ReadFile(media); e != nil || string(b) != "untouched" {
		t.Fatal("changed original")
	}
	file := put(t, state, "api", app)
	if err = run([]string{"serve", "--state", state, "--root", root, "--token-file", file, "--admin-token-file", file, "--port", "8335"}); err == nil || !strings.Contains(err.Error(), "separate") {
		t.Fatal("shared credential was not rejected")
	}
}
