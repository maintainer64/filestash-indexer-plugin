package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestMCPOriginalTransport(t *testing.T) {
	c, root, state := fixture(t)
	ctx := t.Context()
	const folder = "Shared/Документы"
	const filename = "note.bin"
	data := bytes.Repeat([]byte{0, 1, 0xfe, 0xff, 'A'}, 14000)
	put(t, root, folder+"/"+filename, string(data))
	put(t, root, folder+"/empty", "")
	put(t, root, folder+"2/private", "other")
	_, err := c.scan(ctx)
	must(t, err)
	must(t, runMCPCommand([]string{"issue", "--state", state, "--name", "download", "--folder", folder, "--originals"}, io.Discard))
	token, err := os.ReadFile(filepath.Join(state, "mcp-download.token"))
	must(t, err)
	cache, err := os.OpenRoot(t.TempDir())
	must(t, err)
	defer cache.Close()
	srv := httptest.NewServer(mcpReader{catalog: c, cache: cache}.handler())
	defer srv.Close()
	session := connectMCP(t, srv.URL+"/mcp", string(token))
	list, err := session.ListTools(ctx, nil)
	must(t, err)
	var hasReader bool
	for _, tool := range list.Tools {
		if tool.Name == "get_thumbnail" || !tool.Annotations.ReadOnlyHint {
			t.Fatal("unexpected tool or permissions")
		}
		hasReader = hasReader || tool.Name == "read_file"
	}
	if !hasReader {
		t.Fatal("missing read_file")
	}
	call := func(args map[string]any, fail bool) readFileResult {
		t.Helper()
		resp, e := session.CallTool(ctx, &mcp.CallToolParams{Name: "read_file", Arguments: args})
		must(t, e)
		if resp.IsError != fail {
			t.Fatalf("unexpected read outcome, expected failure=%t", fail)
		}
		var chunk readFileResult
		if !fail {
			raw, e := json.Marshal(resp.StructuredContent)
			must(t, e)
			must(t, json.Unmarshal(raw, &chunk))
		}
		return chunk
	}
	first := call(map[string]any{"path": filename, "size": maxReadChunk}, false)
	second := call(map[string]any{"path": filename, "offset": first.Next, "version": first.Version}, false)
	if first.EOF || first.Offset != 0 || first.Size != maxReadChunk || first.Next != maxReadChunk || first.Version == "" || first.Total != int64(len(data)) || second.Version != first.Version || !second.EOF || second.Next != first.Total || second.Offset != first.Next {
		t.Fatal("invalid chunk metadata")
	}
	a, err := base64.StdEncoding.DecodeString(first.Data)
	must(t, err)
	b, err := base64.StdEncoding.DecodeString(second.Data)
	must(t, err)
	if !bytes.Equal(append(a, b...), data) {
		t.Fatal("file reconstruction failed")
	}
	if empty := call(map[string]any{"path": "empty"}, false); !empty.EOF || empty.Size != 0 || empty.Data != "" {
		t.Fatal("empty file not handled")
	}
	for _, args := range []map[string]any{
		{"path": "../Документы2/private"}, {"path": "/" + filename}, {"path": "private"}, {"path": "NOTE.bin"},
		{"path": filename, "version": "old"}, {"path": filename, "offset": -1}, {"path": filename, "offset": len(data) + 1},
		{"path": filename, "size": 0}, {"path": filename, "size": -1}, {"path": filename, "size": maxReadChunk + 1},
	} {
		call(args, true)
	}
	for _, previews := range []bool{false, true} {
		name := "meta"
		if previews {
			name = "preview"
		}
		key := issueTestKey(t, state, name, folder, previews)
		client := connectMCP(t, srv.URL+"/mcp", key)
		tools, e := client.ListTools(ctx, nil)
		must(t, e)
		for _, tool := range tools.Tools {
			if tool.Name == "read_file" {
				t.Fatal("read_file visible without permission")
			}
		}
		if response, e := client.CallTool(ctx, &mcp.CallToolParams{Name: "read_file", Arguments: map[string]any{"path": filename}}); e == nil && !response.IsError {
			t.Fatal("read_file callable without permission")
		}
	}
}

func TestMCPOriginalSafety(t *testing.T) {
	c, root, _ := fixture(t)
	key := mcpGrant{Name: "test", Folder: "shared", Originals: true, Expires: time.Now().Add(time.Hour).Unix()}
	ctx := context.WithValue(t.Context(), grantContextKey{}, key)
	r := mcpReader{catalog: c}
	location := put(t, root, "shared/sub/file.txt", "old")
	_, err := c.scan(ctx)
	must(t, err)
	read := func(version string, fail bool) readFileResult {
		t.Helper()
		_, chunk, e := r.readFile(ctx, nil, readFileInput{Path: "sub/file.txt", Version: version})
		if (e != nil) != fail || (fail && chunk.Data != "") {
			t.Fatalf("unexpected outcome, want failure=%t, got %v", fail, e)
		}
		return chunk
	}
	old := read("", false)
	for _, j := range []notification{{"shared", true}, {"shared/sub/file.txt", false}} {
		must(t, c.enqueue(ctx, []notification{j}, time.Now()))
		read("", true)
		_, err = c.db.Exec("DELETE FROM dirty")
		must(t, err)
	}
	oldInfo, err := os.Stat(location)
	must(t, err)
	must(t, os.Remove(location))
	put(t, root, "shared/sub/file.txt", "new")
	must(t, os.Chtimes(location, oldInfo.ModTime(), oldInfo.ModTime()))
	read("", true)
	_, err = c.scan(ctx)
	must(t, err)
	read(old.Version, true)
	updated := read("", false)
	if updated.Data != base64.StdEncoding.EncodeToString([]byte("new")) {
		t.Fatal("wrong updated bytes")
	}
	alias := filepath.Join(root, "alias")
	must(t, os.Link(location, alias))
	read("", true)
	_, err = c.scan(ctx)
	must(t, err)
	read("", true)
	must(t, os.Remove(alias))
	_, err = c.scan(ctx)
	must(t, err)
	read("", false)
	if runtime.GOOS != "windows" {
		dir := filepath.Dir(location)
		moved := filepath.Join(root, "private")
		must(t, os.Rename(dir, moved))
		must(t, os.Symlink("../private", dir))
		read("", true)
		must(t, os.Remove(dir))
		must(t, os.Rename(moved, dir))
	}
	_, err = c.db.Exec("UPDATE files SET stamp=''")
	must(t, err)
	read("", true)
	_, err = c.scan(ctx)
	must(t, err)
	c.settings.mu.Lock()
	c.settings.current.Folders = []string{"different"}
	c.settings.mu.Unlock()
	read("", true)

	// Neither metadata-only nor preview grants can reach a filesystem path,
	// even when the tool is invoked directly outside the SDK dispatcher.
	r.catalog = &catalog{}
	for _, g := range []mcpGrant{{Folder: ".", Expires: key.Expires}, {Folder: ".", Expires: key.Expires, Previews: true}, {Folder: ".", Originals: true, Expires: 1}} {
		ctx = context.WithValue(t.Context(), grantContextKey{}, g)
		read("", true)
	}
	for _, p := range []string{"../private", "a\\b", "C:/file", "note:stream", strings.Repeat("/", 4)} {
		if _, _, err = r.readFile(context.WithValue(t.Context(), grantContextKey{}, key), nil, readFileInput{Path: p}); err == nil {
			t.Fatal("accepted unsafe path")
		}
	}
}
