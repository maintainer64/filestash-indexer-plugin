package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"image"
	"image/jpeg"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type mcpTestTransport string

func (token mcpTestTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	r := req.Clone(req.Context())
	r.Header.Set("Authorization", "Bearer "+string(token))
	return http.DefaultTransport.RoundTrip(r)
}

func issueTestKey(t *testing.T, state, name, folder string, previews bool) string {
	t.Helper()
	args := []string{"issue", "--state", state, "--name", name, "--folder", folder}
	if previews {
		args = append(args, "--previews")
	}
	must(t, runMCPCommand(args, io.Discard))
	secret, err := os.ReadFile(filepath.Join(state, "mcp-"+name+".token"))
	must(t, err)
	return string(secret)
}

func connectMCP(t *testing.T, endpoint, token string) *mcp.ClientSession {
	t.Helper()
	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	tr := &mcp.StreamableClientTransport{Endpoint: endpoint, DisableStandaloneSSE: true, MaxRetries: -1,
		HTTPClient: &http.Client{Transport: mcpTestTransport(token), Timeout: 5 * time.Second}}
	sess, err := client.Connect(t.Context(), tr, nil)
	must(t, err)
	t.Cleanup(func() { _ = sess.Close() })
	return sess
}

func TestMCPTransport(t *testing.T) {
	c, root, state := fixture(t)
	ctx := t.Context()
	const folder = "Shared/Поездка"
	const filename = "2026-08-30.JPG"
	imagePath := put(t, root, folder+"/"+filename, "image")
	put(t, root, folder+"/sub/copy.jpg", "image")
	put(t, root, folder+"/only.txt", "solo")
	put(t, root, folder+"2/hidden.jpg", "image")
	put(t, root, "private/another.txt", "solo")
	_, err := c.scan(ctx)
	must(t, err)
	cache := t.TempDir()
	dir, err := os.OpenRoot(cache)
	must(t, err)
	defer dir.Close()
	var key string
	must(t, c.db.QueryRow("SELECT thumb FROM files WHERE path=?", folder+"/"+filename).Scan(&key))
	var jpg bytes.Buffer
	must(t, jpeg.Encode(&jpg, image.NewRGBA(image.Rect(0, 0, 10, 10)), nil))
	seal := sha256.Sum256(append([]byte(key), jpg.Bytes()...))
	put(t, cache, key, string(seal[:])+jpg.String())

	srv := httptest.NewServer(mcpReader{catalog: c, cache: dir}.handler())
	defer srv.Close()
	token := issueTestKey(t, state, "photos", folder, true)
	metadata := issueTestKey(t, state, "metadata", folder, false)
	session := connectMCP(t, srv.URL+"/mcp", token)
	other := connectMCP(t, srv.URL+"/mcp", metadata)
	for client, want := range map[*mcp.ClientSession]int{session: 4, other: 3} {
		listed, err := client.ListTools(ctx, nil)
		must(t, err)
		if len(listed.Tools) != want {
			t.Fatalf("tools %d, want %d", len(listed.Tools), want)
		}
		for _, tool := range listed.Tools {
			if !tool.Annotations.ReadOnlyHint {
				t.Fatal("not read-only")
			}
		}
	}
	call := func(name string, args map[string]any, fail bool) *mcp.CallToolResult {
		t.Helper()
		out, err := session.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
		must(t, err)
		if out.IsError != fail {
			t.Fatalf("unexpected result %s: %+v", name, out.Content)
		}
		return out
	}
	data := func(name string, args map[string]any) string {
		t.Helper()
		result := call(name, args, false)
		b, err := json.Marshal(result.StructuredContent)
		must(t, err)
		if strings.Contains(string(b), "Shared") || strings.Contains(string(b), "private") || strings.Contains(string(b), "hidden") || bytes.Contains(b, []byte(key)) {
			t.Fatal("scope leak")
		}
		return string(b)
	}
	if s := data("catalog_status", map[string]any{}); !strings.Contains(s, `"files":3`) {
		t.Fatal(s)
	}
	search := map[string]any{"kind": "photo", "limit": 1, "order": "asc", "sort": "path", "from": "2001-01-01", "until": "2099-01-01T00:00:00Z"}
	if s := data("search_files", search); !strings.Contains(s, filename) || !strings.Contains(s, "next_offset") {
		t.Fatal(s)
	}
	if s := data("search_files", map[string]any{"time_field": "filename", "from": "2026-08-30", "until": "2026-08-31"}); !strings.Contains(s, filename) || strings.Contains(s, "copy.jpg") {
		t.Fatal(s)
	}
	call("search_files", map[string]any{"from": "2026-10-01", "until": "2026-08-01"}, true)
	search["offset"] = 1
	if s := data("search_files", search); !strings.Contains(s, "sub/copy.jpg") || strings.Contains(s, "next_offset") {
		t.Fatal(s)
	}
	for _, args := range []map[string]any{{"q": "Shared"}, {"folder": "sub", "q": "2026"}, {"until": "2001-01-01"}, {"from": "2099-01-01"}} {
		if s := data("search_files", args); s != `{"files":[]}` {
			t.Fatal(s)
		}
	}
	for _, bad := range []map[string]any{{"folder": "../private"}, {"folder": "/outside"}, {"from": "bad"}, {"limit": 101}, {"time_field": "other"}} {
		call("search_files", bad, true)
	}
	if s := data("find_duplicates", map[string]any{}); !strings.Contains(s, `"count":2`) || !strings.Contains(s, `"extra_logical_bytes":5`) || strings.Contains(s, "only.txt") {
		t.Fatal(s)
	}
	if s := data("find_duplicates", map[string]any{"folder": "sub"}); s != `{"groups":[]}` {
		t.Fatal(s)
	}
	call("find_duplicates", map[string]any{"folder": ".."}, true)
	// A cache hit is independent of the originals. No fallback to reading the source library.
	must(t, os.Remove(imagePath))
	args := map[string]any{"path": filename}
	out := call("get_thumbnail", args, false)
	img, ok := out.Content[0].(*mcp.ImageContent)
	if !ok || !bytes.Equal(img.Data, jpg.Bytes()) {
		t.Fatal("missing JPEG")
	}
	if result, e := other.CallTool(ctx, &mcp.CallToolParams{Name: "get_thumbnail", Arguments: args}); e == nil && !result.IsError {
		t.Fatal("preview with metadata-only key")
	}
	call("get_thumbnail", map[string]any{"path": "../../hidden.jpg"}, true)
	put(t, cache, key, "bad checksum"+jpg.String())
	call("get_thumbnail", args, true)
	flush(t, c, folder+"/"+filename)
	if s := data("find_duplicates", map[string]any{}); s != `{"groups":[]}` {
		t.Fatal("removed path", s)
	}
	if s := data("catalog_status", map[string]any{}); !strings.Contains(s, `"files":2`) {
		t.Fatal(s)
	}
	must(t, mcpCommand([]string{"revoke", "--state", state, "--name", "photos"}))
	if _, err := session.ListTools(ctx, nil); err == nil {
		t.Fatal("revoked client still active")
	}
	if _, err := other.ListTools(ctx, nil); err != nil {
		t.Fatal("other token stopped working")
	}
}

func TestMCPIsolation(t *testing.T) {
	c, root, state := fixture(t)
	token := issueTestKey(t, state, "client", ".", false)
	h := mcpReader{catalog: c}.handler()
	for _, tc := range []struct {
		path, key, origin string
		code              int
	}{
		{"/mcp", "", "", 401}, {"/mcp", "api-only", "", 401}, {"/mcp", token, "https://external.invalid", 403},
		{"/v1/thumbnails/ack", token, "", 404}, {"/mcp?token=wrong", token, "", 404},
	} {
		req := httptest.NewRequest("POST", tc.path, nil)
		if tc.origin != "" {
			req.Header.Set("Origin", tc.origin)
		}
		req.Header.Set("Authorization", "Bearer "+tc.key)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != tc.code {
			t.Fatalf("%s got %d want %d", tc.path, w.Code, tc.code)
		}
	}
	w := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/v1/files", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	c.handler("api-only").ServeHTTP(w, req)
	if w.Code != 401 {
		t.Fatal("MCP token accepted by API")
	}
	for _, dir := range []string{root, state} {
		stop, e := c.startMCP(0, dir, state)
		if e == nil {
			stop()
			t.Fatal("overlap accepted")
		}
	}
	api := put(t, state, "service.token", strings.Repeat("z", 40))
	if err := run([]string{"serve", "--root", root, "--state", state, "--token-file", filepath.Join(state, "mcp-client.token")}); err == nil || !strings.Contains(err.Error(), "MCP grants") {
		t.Fatal("MCP grant accepted as service token")
	}
	for _, flags := range [][]string{{"--mcp-port", "8335"}, {"--metrics-port", "8337", "--mcp-port", "8337"}, {"--mcp-cache", state}, {"--mcp-port", "65536"}} {
		if run(append([]string{"serve", "--root", root, "--state", state, "--token-file", api}, flags...)) == nil {
			t.Fatal("unsafe options accepted")
		}
	}
}
