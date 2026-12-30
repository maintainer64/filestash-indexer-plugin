package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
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
	request(handler, "POST", "/v1/admin/cache", `{"confirm":true}`, secret, false, 404)
	count(1)
	if b, e := os.ReadFile(media); e != nil || string(b) != "untouched" {
		t.Fatal("changed original")
	}
	file := put(t, state, "api", app)
	if err = run([]string{"serve", "--state", state, "--root", root, "--token-file", file, "--admin-token-file", file, "--port", "8335"}); err == nil || !strings.Contains(err.Error(), "separate") {
		t.Fatal("shared credential was not rejected")
	}
}
