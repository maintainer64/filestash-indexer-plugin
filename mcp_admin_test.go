package main

import (
	"crypto/sha256"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestMCPClientAdmin(t *testing.T) {
	c, _, state := fixture(t)
	api := c.api("worker", adminAPI{token: "admin", mcpPort: 8338})
	call := func(method, body, key string, status int) string {
		t.Helper()
		req := httptest.NewRequest(method, "/v1/admin/mcp", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+key)
		req.Header.Set("Content-Type", "application/json; charset=utf-8")
		w := httptest.NewRecorder()
		api.ServeHTTP(w, req)
		if w.Code != status {
			t.Fatalf("got HTTP %d, want %d", w.Code, status)
		}
		if status == 200 && w.Header().Get("Cache-Control") != "no-store" {
			t.Fatal("admin response can be cached")
		}
		return strings.TrimSpace(w.Body.String())
	}
	const issue = `{"action":"issue","name":"phone","folder":"Trips","ttl_hours":2,"previews":true,"originals":true}`
	call("POST", issue, "worker", 401)
	if call("GET", "", "admin", 200) != `{"clients":[]}` {
		t.Fatal("unexpected initial list")
	}
	for _, bad := range []string{
		`{}`, `{"action":"issue","name":"x"}`, `{"action":"issue","name":"x","folder":".."}`,
		`{"action":"issue","name":"x","folder":".","originals":false,"originals":true}`,
		`{"action":"issue","name":"x","folder":".","Originals":true}`,
		`{"action":"issue","name":"x","folder":".","ttl_hours":0}`, `{"action":"issue","name":"x","folder":".","ttl_hours":8761}`,
		`{"action":"issue","name":"x","folder":".","ttl_hours":1.5}`,
		`{"action":"issue","name":"x","folder":".","originals":null}`,
		`{"action":"issue","name":"x","folder":".","token":"unauthorized"}`,
		`{"action":"revoke","name":"x","folder":"."}`, issue + "{}",
	} {
		call("POST", bad, "admin", 400)
	}
	start := time.Now()
	var response map[string]string
	must(t, json.Unmarshal([]byte(call("POST", issue, "admin", 200)), &response))
	token := response["token"]
	if len(response) != 1 || len(token) != mcpTokenSize {
		t.Fatal("invalid issuance response")
	}
	if _, err := os.Lstat(filepath.Join(state, "mcp-phone.token")); !os.IsNotExist(err) {
		t.Fatal("web issuance wrote a token file")
	}
	g, err := c.authenticateMCP(t.Context(), token)
	must(t, err)
	if !g.Originals || !g.Previews || g.Name != "phone" || g.Folder != "Trips" || g.Expires < start.Add(2*time.Hour).Unix() || g.Expires > time.Now().Add(2*time.Hour).Unix() {
		t.Fatal("wrong grant")
	}
	call("GET", "", token, 401)
	if strings.Contains(call("POST", issue, "admin", 409), token) {
		t.Fatal("duplicate issuance leaked secret")
	}
	expected, err := json.Marshal(map[string][]mcpGrant{"clients": {g}})
	must(t, err)
	if call("GET", "", "admin", 200) != string(expected) {
		t.Fatal("list exposes fields beyond public grants")
	}
	const revoke = `{"action":"revoke","name":"phone"}`
	if call("POST", revoke, "admin", 200) != `{"revoked":true}` {
		t.Fatal("invalid revocation response")
	}
	call("POST", revoke, "admin", 404)
	if _, err = c.authenticateMCP(t.Context(), token); err == nil {
		t.Fatal("revoked admin key remains valid")
	}
	cli := issueTestKey(t, state, "phone", "Trips", false)
	call("POST", revoke, "admin", 200)
	b, err := os.ReadFile(filepath.Join(state, "mcp-phone.token"))
	must(t, err)
	if string(b) != cli {
		t.Fatal("admin revoke changed CLI credential file")
	}
	if _, err = c.authenticateMCP(t.Context(), cli); err == nil {
		t.Fatal("CLI credential remains valid after web revocation")
	}
}

func TestMCPGrantMigration(t *testing.T) {
	c, _, state := fixture(t)
	const token = "fsi_0123456789012345678901234567890123456789012"
	digest := sha256.Sum256([]byte(token))
	_, err := c.db.Exec(`CREATE TABLE mcp_clients(name TEXT PRIMARY KEY,folder TEXT NOT NULL,previews INTEGER NOT NULL,expires INTEGER NOT NULL,token_hash BLOB UNIQUE NOT NULL)`)
	must(t, err)
	_, err = c.db.Exec("INSERT INTO mcp_clients VALUES('legacy','Trips',1,?,?)", time.Now().Add(time.Hour).Unix(), digest[:])
	must(t, err)
	stop, err := c.startMCP(0, "", state)
	must(t, err)
	defer stop()
	g, err := c.authenticateMCP(t.Context(), token)
	must(t, err)
	if g.Originals || g.Faces || g.Semantic || g.Locations || !g.Previews || g.Folder != "Trips" {
		t.Fatal("migration changed old permissions")
	}
	_, err = prepareMCP(t.Context(), c.db, true)
	must(t, err)
	grants, err := listMCP(t.Context(), c.db)
	must(t, err)
	if len(grants) != 1 || grants[0] != g {
		t.Fatal("migration lost or changed key")
	}
}
