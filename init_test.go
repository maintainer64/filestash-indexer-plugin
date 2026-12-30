package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestInitPrivateState(t *testing.T) {
	for _, admin := range []bool{false, true} {
		parent := t.TempDir()
		root := filepath.Join(parent, "Фото")
		state := filepath.Join(parent, "Private State")
		if runtime.GOOS != "windows" && admin {
			state += "?name + %23 #1"
		}
		put(t, root, "unchanged.txt", "original")
		args := []string{"--root", root, "--state", state}
		if admin {
			args = append(args, "--admin")
		}
		var out bytes.Buffer
		must(t, runInit(args, &out))
		var paths initResult
		must(t, json.Unmarshal(out.Bytes(), &paths))
		canonicalRoot, e := canonical(root)
		must(t, e)
		canonicalState, e := canonical(state)
		must(t, e)
		if paths.Root != canonicalRoot || paths.State != canonicalState || paths.TokenFile != filepath.Join(canonicalState, "api.token") || (paths.AdminTokenFile != "") != admin {
			t.Fatal("invalid paths")
		}
		seen := map[string]bool{}
		check := func(name string) {
			t.Helper()
			secret, e := serviceSecret(canonicalRoot, name)
			must(t, e)
			data, e := base64.RawURLEncoding.DecodeString(secret)
			if e != nil || len(data) != 32 || seen[secret] || strings.Contains(out.String(), secret) {
				t.Fatal("invalid, repeated or disclosed credential")
			}
			seen[secret] = true
			if runtime.GOOS != "windows" {
				info, e := os.Stat(name)
				must(t, e)
				if info.Mode().Perm() != 0600 {
					t.Fatal("insecure token permissions")
				}
			}
		}
		check(paths.TokenFile)
		if admin {
			if paths.AdminTokenFile != filepath.Join(canonicalState, "admin.token") {
				t.Fatal("admin path")
			}
			check(paths.AdminTokenFile)
		} else if _, err := os.Lstat(filepath.Join(state, "admin.token")); !os.IsNotExist(err) {
			t.Fatal("admin token created without --admin")
		}
		if runtime.GOOS != "windows" {
			info, e := os.Stat(state)
			must(t, e)
			if info.Mode().Perm() != 0700 {
				t.Fatal("insecure directory permissions")
			}
		}
		db, e := openGrantDB(canonicalState)
		must(t, e)
		var empty bool
		must(t, db.QueryRow("SELECT report IS NULL AND NOT EXISTS(SELECT 1 FROM files) FROM library WHERE root=?", canonicalRoot).Scan(&empty))
		must(t, db.Close())
		if !empty {
			t.Fatal("init scanned the library")
		}
		if e := run(append([]string{"init"}, args...)); e == nil {
			t.Fatal("adopted an existing state directory")
		}
		for _, name := range []string{paths.TokenFile, paths.AdminTokenFile} {
			if name != "" {
				data, e := os.ReadFile(name)
				must(t, e)
				if !seen[string(data)] {
					t.Fatal("overwrote existing credentials")
				}
			}
		}
	}
}

func TestInitRejectsUnsafePaths(t *testing.T) {
	parent := t.TempDir()
	root := filepath.Join(parent, "root")
	existing := filepath.Join(parent, "empty")
	must(t, os.Mkdir(existing, 0700))
	original := put(t, root, "original", "preserve")
	state := filepath.Join(parent, "new")
	for _, args := range [][]string{
		nil, {"--state", state}, {"--root", root}, {"--root", "relative", "--state", state}, {"--root", root, "--state", "relative"},
		{"--root", filepath.Join(parent, "missing"), "--state", state}, {"--root", original, "--state", state},
		{"--root", root, "--state", existing}, {"--root", root, "--state", filepath.Join(root, "nested")},
		{"--root", root, "--state", filepath.Join(state, "missing-parent")}, {"--root", root, "--state", state, "unexpected"},
		{"--root", root, "--state", state, "--admin=invalid"},
	} {
		if err := runInit(args, io.Discard); err == nil {
			t.Fatal("unsafe arguments accepted", args)
		}
	}
	if _, err := os.Lstat(state); !os.IsNotExist(err) {
		t.Fatal("created a directory on rejection")
	}
	files, err := os.ReadDir(existing)
	must(t, err)
	if len(files) != 0 {
		t.Fatal("wrote to an existing directory")
	}
	alias := filepath.Join(parent, "alias")
	if os.Symlink(root, alias) == nil {
		if err = runInit([]string{"--root", root, "--state", filepath.Join(alias, "nested")}, io.Discard); err == nil {
			t.Fatal("accepted symlinked parent in library")
		}
	}
	files, err = os.ReadDir(root)
	must(t, err)
	if len(files) != 1 || files[0].Name() != "original" {
		t.Fatal("wrote inside library")
	}
}

func TestInitExclusiveToken(t *testing.T) {
	state := t.TempDir()
	path := put(t, state, "api.token", "private")
	dir, err := os.OpenRoot(state)
	must(t, err)
	defer dir.Close()
	if err := writeInitToken(dir, "api.token"); err == nil {
		t.Fatal("replaced token")
	}
	data, err := os.ReadFile(path)
	must(t, err)
	if string(data) != "private" {
		t.Fatal("changed token")
	}
}
