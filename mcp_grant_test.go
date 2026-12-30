package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestGrantLifecycle(t *testing.T) {
	c, _, state := fixture(t)
	ctx := t.Context()
	var out bytes.Buffer
	list := []string{"list", "--state", state}
	must(t, runMCPCommand(list, &out))
	if out.String() != "[]\n" {
		t.Fatal("expected no clients")
	}
	out.Reset()
	issue := []string{"issue", "--state", state, "--name", "mac", "--folder", "Trips/Лето", "--previews", "--ttl", "2h"}
	minExpiry := time.Now().Add(2 * time.Hour).Unix()
	must(t, runMCPCommand(issue, &out))
	path := filepath.Join(state, "mcp-mac.token")
	info, err := os.Stat(path)
	must(t, err)
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0600 {
		t.Fatal("secret file has unsafe permissions")
	}
	token, err := os.ReadFile(path)
	must(t, err)
	if !bytes.HasPrefix(token, []byte("fsi_")) || len(token) != 47 || bytes.Contains(out.Bytes(), token) {
		t.Fatal("invalid or exposed token")
	}
	grant, err := c.authenticateMCP(ctx, string(token))
	must(t, err)
	if grant.Name != "mac" || grant.Folder != "Trips/Лето" || !grant.Previews || grant.Expires < minExpiry || grant.Expires > time.Now().Add(2*time.Hour).Unix() {
		t.Fatal("incorrect grant")
	}
	var issued struct {
		mcpGrant
		TokenFile string `json:"token_file"`
	}
	must(t, json.Unmarshal(out.Bytes(), &issued))
	if issued.mcpGrant != grant || issued.TokenFile == "" {
		t.Fatal("incomplete issue receipt")
	}
	var stored []byte
	must(t, c.db.QueryRow("SELECT token_hash FROM mcp_clients WHERE name='mac'").Scan(&stored))
	want := sha256.Sum256(token)
	if !bytes.Equal(stored, want[:]) {
		t.Fatal("credential was not stored as a digest")
	}
	out.Reset()
	must(t, runMCPCommand(list, &out))
	expected, err := json.Marshal([]mcpGrant{grant})
	must(t, err)
	if !bytes.Equal(bytes.TrimSpace(out.Bytes()), expected) {
		t.Fatal("list should expose only public client metadata")
	}
	for _, wrong := range []string{"", "Bearer " + string(token), string(token) + " ", "fsi_" + strings.Repeat("x", 43)} {
		if _, err := c.authenticateMCP(ctx, wrong); err == nil {
			t.Fatal("accepted invalid credential")
		}
	}
	revoke := []string{"revoke", "--state", state, "--name", "mac"}
	must(t, mcpCommand(revoke))
	if _, err := c.authenticateMCP(ctx, string(token)); err == nil {
		t.Fatal("revoked token still works")
	}
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("matching token file was not removed")
	}
	if err := mcpCommand(revoke); err == nil {
		t.Fatal("unknown client")
	}
	issue = []string{"issue", "--state", state, "--name", "mac", "--folder", "."}
	minExpiry = time.Now().Add(720 * time.Hour).Unix()
	must(t, runMCPCommand(issue, &out))
	fresh, err := os.ReadFile(path)
	must(t, err)
	g, err := c.authenticateMCP(ctx, string(fresh))
	must(t, err)
	if bytes.Equal(token, fresh) || g.Previews || g.Folder != "." || g.Expires < minExpiry || g.Expires > time.Now().Add(720*time.Hour).Unix() {
		t.Fatal("unexpected defaults or reused credential")
	}
	_, err = c.db.Exec("UPDATE mcp_clients SET expires=?", time.Now().Unix())
	must(t, err)
	if _, err := c.authenticateMCP(ctx, string(fresh)); err == nil {
		t.Fatal("expired credential still works")
	}
}

func TestGrantFileConflicts(t *testing.T) {
	c, _, state := fixture(t)
	path := put(t, state, "mcp-phone.token", "unrelated")
	issue := []string{"issue", "--state", state, "--name", "phone", "--folder", "Trips"}
	var out bytes.Buffer
	if err := runMCPCommand(issue, &out); err == nil {
		t.Fatal("overwrote unrelated file")
	}
	b, err := os.ReadFile(path)
	must(t, err)
	if string(b) != "unrelated" {
		t.Fatal("changed unrelated file")
	}
	must(t, os.Remove(path))
	must(t, runMCPCommand(issue, &out))
	token, err := os.ReadFile(path)
	must(t, err)
	must(t, os.Remove(path))
	if err := runMCPCommand(issue, &out); err == nil {
		t.Fatal("duplicate name accepted")
	}
	if _, err = c.authenticateMCP(t.Context(), string(token)); err != nil {
		t.Fatal("original credential was invalidated")
	}
	replacement := strings.Repeat("x", len(token))
	put(t, state, "mcp-phone.token", replacement)
	if err = mcpCommand([]string{"revoke", "--state", state, "--name", "phone"}); err == nil {
		t.Fatal("no warning for replaced credential file")
	}
	b, err = os.ReadFile(path)
	must(t, err)
	if string(b) != replacement {
		t.Fatal("removed replacement file")
	}
	if _, err = c.authenticateMCP(t.Context(), string(token)); err == nil {
		t.Fatal("file conflict prevented revocation")
	}
}

func TestGrantValidation(t *testing.T) {
	_, _, state := fixture(t)
	for _, args := range [][]string{
		nil, {"unknown"}, {"list", "--state", "."}, {"list", "--state", state, "--name", "mac"},
		{"issue", "--state", state, "--name", "mac"}, {"issue", "--state", state, "--folder", "."},
		{"revoke", "--state", state, "--name", "../escape"},
	} {
		if mcpCommand(args) == nil {
			t.Fatal("invalid command accepted")
		}
	}
	for _, v := range []struct{ name, folder, ttl string }{
		{"../x", ".", "1h"}, {"x:y", ".", "1h"}, {strings.Repeat("x", 65), ".", "1h"},
		{"mac", "/", "1h"}, {"mac", "Trips/", "1h"}, {"mac", "a/../b", "1h"}, {"mac", "C:\\Trips", "1h"},
		{"mac", ".", "0s"}, {"mac", ".", "-1h"}, {"mac", ".", "9000h"},
	} {
		if mcpCommand([]string{"issue", "--state", state, "--name", v.name, "--folder", v.folder, "--ttl", v.ttl}) == nil {
			t.Fatal("invalid grant accepted")
		}
	}
	empty := t.TempDir()
	if mcpCommand([]string{"issue", "--state", empty, "--name", "mac", "--folder", "."}) == nil {
		t.Fatal("accepted uninitialized state")
	}
	files, err := os.ReadDir(empty)
	must(t, err)
	if len(files) != 0 {
		t.Fatal("created files in uninitialized state")
	}
}

func TestGrantOfflineLibrary(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "originals")
	state := filepath.Join(base, "Каталог #1 100%")
	must(t, os.Mkdir(root, 0700))
	must(t, os.Mkdir(state, 0700))
	c, err := openCatalog(root, state)
	must(t, err)
	c.close()
	must(t, os.Remove(root))

	var out bytes.Buffer
	issue := []string{"issue", "--state", state, "--name", "laptop", "--folder", "Trips"}
	must(t, runMCPCommand(issue, &out))
	must(t, os.Remove(filepath.Join(state, "mcp-laptop.token")))
	must(t, mcpCommand([]string{"revoke", "--state", state, "--name", "laptop"}))
	if _, err = os.Stat(root); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("credential management recreated the library")
	}
	if runtime.GOOS == "windows" {
		return // Windows symlink creation may require elevation.
	}
	linked := t.TempDir()
	must(t, os.Symlink(filepath.Join(state, "catalog.sqlite"), filepath.Join(linked, "catalog.sqlite")))
	issue[2] = linked
	if runMCPCommand(issue, &out) == nil {
		t.Fatal("accepted linked catalog")
	}
}
