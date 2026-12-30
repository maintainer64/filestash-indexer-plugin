package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestNativeNotificationsAndWriter(t *testing.T) {
	c, root, _ := fixture(t)
	must(t, os.Mkdir(filepath.Join(root, "Album"), 0700))
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	ready := make(chan struct{})
	done := make(chan error, 1)
	events := make(chan []notification, 8)
	go func() {
		done <- watchDirectory(ctx, c.root, ready, func(b []notification) error {
			select {
			case events <- b:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		})
	}()
	select {
	case <-ready:
	case err := <-done:
		t.Fatalf("startup: %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	name := "Album/Пример.jpg"
	local := filepath.Join(root, filepath.FromSlash(name))
	f, e := os.Create(local)
	must(t, e)
	defer f.Close()
	_, e = f.WriteString("content")
	must(t, e)
	st, e := f.Stat()
	must(t, e)
	if _, e = c.describe(name, st, true); e == nil {
		t.Fatal("indexed a file while a writer was active")
	}
	must(t, f.Close())
	st, e = os.Stat(local)
	must(t, e)
	_, e = c.describe(name, st, true)
	must(t, e)
	for {
		select {
		case batch := <-events:
			for _, v := range batch {
				if v.path == name && v.tree {
					cancel()
					select {
					case err := <-done:
						if !errors.Is(err, context.Canceled) {
							t.Fatal(err)
						}
					case <-time.After(3 * time.Second):
						t.Fatal("watcher did not stop")
					}
					return
				}
			}
		case err := <-done:
			t.Fatalf("watch error: %v", err)
		case <-ctx.Done():
			t.Fatal("missing recursive create notification")
		}
	}
}

func TestNativeCaseOnlyMove(t *testing.T) {
	c, root, _ := fixture(t)
	from := put(t, root, "test.jpg", "bytes")
	_, e := c.scan(t.Context())
	must(t, e)
	must(t, os.Rename(from, filepath.Join(root, "TEST.jpg")))
	flush(t, c, "test.jpg", "TEST.jpg")
	files, e := c.previous(t.Context())
	must(t, e)
	if len(files) != 1 || files["TEST.jpg"].Size != 5 {
		t.Fatal(files)
	}
}

func TestNativeLateModifyAfterRename(t *testing.T) {
	c, root, _ := fixture(t)
	ctx := t.Context()
	old := put(t, root, "old.jpg", "image")
	_, err := c.scan(ctx)
	must(t, err)
	must(t, os.Rename(old, filepath.Join(root, "OLD.jpg")))
	flush(t, c, "old.jpg", "OLD.jpg")
	must(t, c.enqueue(ctx, []notification{{"old.jpg", false}}, time.Now().Add(-time.Minute)))
	flush(t, c)
	files, err := c.previous(ctx)
	must(t, err)
	if len(files) != 1 || files["OLD.jpg"].Size != 5 {
		t.Fatal(files)
	}
}

func TestNativeImportWithActiveWriter(t *testing.T) {
	c, root, _ := fixture(t)
	ctx := t.Context()
	c.observed.watching.Store(true)
	must(t, c.reconcile(ctx))
	put(t, root, "folder/ok.jpg", "complete")
	writer, err := os.Create(filepath.Join(root, "folder", "busy.txt"))
	must(t, err)
	defer writer.Close()
	_, err = writer.WriteString("active")
	must(t, err)
	flush(t, c, "folder", "folder/busy.txt")
	queued, err := c.due(ctx, time.Now().Add(time.Minute).UnixMilli())
	must(t, err)
	if len(queued) != 1 || queued[0].path != "folder/busy.txt" || report(t, c).Files != 1 {
		t.Fatal(queued)
	}
	must(t, c.reconcile(ctx))
	queued, err = c.due(ctx, time.Now().Add(time.Minute).UnixMilli())
	must(t, err)
	if len(queued) != 1 || report(t, c).Files != 1 {
		t.Fatal("reconcile lost pending writer", queued)
	}
	must(t, writer.Close())
	must(t, c.apply(ctx, queued))
	if s := report(t, c); s.Files != 2 {
		t.Fatal(s)
	}
}
