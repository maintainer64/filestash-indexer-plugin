package main

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

func TestPublishUpload(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	catalogMust(t, err)
	stage := filepath.Join(base, "stage")
	dest := filepath.Join(base, "Снимки", "2026", "09")
	catalogMust(t, os.Mkdir(stage, 0700))
	catalogMust(t, os.MkdirAll(dest, 0700))
	dir, err := catalogDir(dest)
	catalogMust(t, err)
	defer dir.Close()
	available, err := uploadAvailable(dir)
	catalogMust(t, err)
	if available == 0 {
		t.Fatal("no available space on test volume")
	}

	const leaf = "20260910-120000.jpg"
	created := time.Date(2026, 9, 10, 12, 0, 0, 123000000, time.UTC)
	modified := created.Add(3 * time.Hour)
	publish := func(name, data string, wantErr error) {
		t.Helper()
		src, err := os.CreateTemp(stage, "photo-*")
		catalogMust(t, err)
		_, err = src.WriteString(data)
		catalogMust(t, err)
		err = publishUpload(src, dir, name, created, modified)
		if !errors.Is(err, wantErr) {
			t.Fatalf("publish %q: got %v, want %v", name, err, wantErr)
		}
		if err := src.Close(); !errors.Is(err, os.ErrClosed) {
			t.Fatalf("source still open after publish %q: %v", name, err)
		}
		if wantErr == nil {
			if _, err := os.Lstat(src.Name()); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("success left staging file: %v", err)
			}
		} else {
			b, err := os.ReadFile(src.Name())
			catalogMust(t, err)
			if string(b) != data {
				t.Fatal("lost staging file on failure")
			}
			catalogMust(t, os.Remove(src.Name()))
		}
	}
	for _, name := range []string{"", ".", "..", "../escape", "subdir/file", "dir\\file", "file:stream", "file."} {
		publish(name, "invalid", os.ErrInvalid)
	}
	publish(leaf, "original", nil)
	publish(leaf, "replacement", os.ErrExist)
	f, err := catalogOpen(dir, leaf)
	catalogMust(t, err)
	defer f.Close()
	b, err := io.ReadAll(f)
	catalogMust(t, err)
	if string(b) != "original" {
		t.Fatal("existing file was overwritten")
	}
	st, err := f.Stat()
	catalogMust(t, err)
	if !st.ModTime().Equal(modified) {
		t.Errorf("modified %v, want %v", st.ModTime(), modified)
	}
	_, got, err := catalogVersion(f)
	catalogMust(t, err)
	if runtime.GOOS == "linux" {
		created = modified
	}
	if got != created.UnixMilli() {
		t.Errorf("created %d, want %d", got, created.UnixMilli())
	}
}
