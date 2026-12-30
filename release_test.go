package main

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Run against the exact artifact before publishing. All originals, client
// credentials, ports and the database belong to this test only.
func TestPackagedIndexer(t *testing.T) {
	exe := os.Getenv("INDEXER_SMOKE_EXE")
	if exe == "" {
		t.Skip("set INDEXER_SMOKE_EXE to the absolute path of the test binary")
	}
	if !filepath.IsAbs(exe) {
		t.Fatal("absolute path required")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	root, state := t.TempDir(), t.TempDir()
	secret := put(t, state, "api.token", rand.Text()+rand.Text())
	put(t, root, "outside.jpg", "private")
	put(t, root, "Album/a.jpg", "test")
	// Reserve two distinct free loopback ports before starting the binary.
	api, err := net.Listen("tcp4", "127.0.0.1:0")
	must(t, err)
	defer api.Close()
	rpc, err := net.Listen("tcp4", "127.0.0.1:0")
	must(t, err)
	defer rpc.Close()
	endpoint := "http://" + rpc.Addr().String() + "/mcp"
	args := []string{"serve", "--root", root, "--state", state, "--token-file", secret, "--port", strings.TrimPrefix(api.Addr().String(), "127.0.0.1:"), "--mcp-port", strings.TrimPrefix(rpc.Addr().String(), "127.0.0.1:")}
	// Exercise the default Windows subscription with no scheduling flags.
	cmd := exec.CommandContext(ctx, exe, args...)
	cmd.Stderr = os.Stderr
	api.Close()
	rpc.Close()
	must(t, cmd.Start())
	defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
	wait := func(check func() bool) {
		t.Helper()
		for !check() {
			select {
			case <-ctx.Done():
				t.Fatal("timed out waiting for packaged indexer")
			case <-time.After(250 * time.Millisecond):
			}
		}
	}
	wait(func() bool {
		conn, err := net.DialTimeout("tcp4", rpc.Addr().String(), time.Second)
		if err != nil {
			return false
		}
		conn.Close()
		return true
	})
	cli := func(action string, extra ...string) {
		t.Helper()
		params := append([]string{"mcp", action, "--state", state, "--name", "smoke"}, extra...)
		if b, err := exec.CommandContext(ctx, exe, params...).CombinedOutput(); err != nil {
			t.Fatalf("%s: %v %s", action, err, b)
		}
	}
	cli("issue", "--folder", "Album")
	token, err := os.ReadFile(filepath.Join(state, "mcp-smoke.token"))
	must(t, err)
	client := connectMCP(t, endpoint, string(token))
	defer client.Close()
	tools, err := client.ListTools(ctx, nil)
	must(t, err)
	if len(tools.Tools) != 3 {
		t.Fatal("unexpected tools")
	}
	query := func(name string, dest any) {
		t.Helper()
		res, err := client.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: map[string]any{}})
		must(t, err)
		if res.IsError {
			t.Fatal("tool failed", name)
		}
		data, err := json.Marshal(res.StructuredContent)
		must(t, err)
		must(t, json.Unmarshal(data, dest))
	}
	wait(func() bool {
		var s scopeStats
		query("catalog_status", &s)
		return s.Indexed && s.Files == 1 && s.Watching == nativeWatch
	})
	if nativeWatch {
		b := put(t, root, "Album/b.jpg", "test")
		wait(func() bool {
			var res duplicateResult
			query("find_duplicates", &res)
			return len(res.Groups) == 1 && res.Groups[0].Count == 2
		})
		newPath := filepath.Join(root, "Album", "renamed.jpg")
		must(t, os.Rename(b, newPath))
		wait(func() bool {
			var res fileResult
			query("search_files", &res)
			return len(res.Files) == 2 && (res.Files[0].Path == "renamed.jpg" || res.Files[1].Path == "renamed.jpg")
		})
		must(t, os.Remove(newPath))
		wait(func() bool { var s scopeStats; query("catalog_status", &s); return s.Files == 1 && s.Pending == 0 })
	}
	cli("revoke")
	if _, err := client.ListTools(ctx, nil); err == nil {
		t.Fatal("revoked key remained valid")
	}
}
