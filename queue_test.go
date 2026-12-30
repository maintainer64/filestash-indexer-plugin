package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf16"
)

func flush(t *testing.T, c *catalog, paths ...string) {
	t.Helper()
	now := time.Now()
	var batch []notification
	for _, p := range paths {
		batch = append(batch, notification{p, true})
	}
	must(t, c.enqueue(t.Context(), batch, now.Add(-settle)))
	jobs, err := c.due(t.Context(), now.UnixMilli())
	must(t, err)
	must(t, c.apply(t.Context(), jobs))
}
func report(t *testing.T, c *catalog) stats {
	t.Helper()
	var raw string
	var s stats
	must(t, c.db.QueryRow("SELECT report FROM library").Scan(&raw))
	must(t, json.Unmarshal([]byte(raw), &s))
	return s
}
func TestDebounceAndDurableRevision(t *testing.T) {
	c, root, state := fixture(t)
	ctx := t.Context()
	_, e := c.scan(ctx)
	must(t, e)
	now := time.Now()
	put(t, root, "p.jpg", "first")
	batch := []notification{{"p.jpg", true}, {"p.jpg", false}}
	must(t, c.enqueue(ctx, batch, now))
	js, e := c.due(ctx, now.UnixMilli())
	must(t, e)
	if len(js) != 0 {
		t.Fatal("early")
	}
	js, e = c.due(ctx, now.Add(settle).UnixMilli())
	must(t, e)
	if len(js) != 1 || !js[0].tree {
		t.Fatal(js)
	}
	must(t, c.enqueue(ctx, batch, now.Add(time.Second)))
	must(t, c.apply(ctx, js))
	c.close()
	c, e = openCatalog(root, state)
	must(t, e)
	defer c.close()
	newer, e := c.due(ctx, now.Add(time.Minute).UnixMilli())
	must(t, e)
	if len(newer) != 1 || newer[0].id == js[0].id {
		t.Fatal("overlapping write was lost")
	}
	r := report(t, c)
	must(t, c.apply(ctx, newer))
	if report(t, c).Indexed != r.Indexed {
		t.Fatal("no-op notification republished the catalog")
	}
	if err := c.enqueue(ctx, []notification{{"../outside.jpg", true}}, now); err == nil {
		t.Fatal("unsafe path")
	}
}

func TestDeltaOnlyTouchesAffectedFoldersAndBuckets(t *testing.T) {
	c, root, _ := fixture(t)
	ctx := t.Context()
	a := put(t, root, "Дом/кот.jpg", "image")
	b := put(t, root, "Домик/copy.jpg", "image")
	put(t, root, "separate/keep.jpg", "other file")
	put(t, root, "separate/other.jpg", "other file")
	_, e := c.scan(ctx)
	must(t, e)
	old, e := c.previous(ctx)
	must(t, e)
	// Make the unrelated folder inaccessible. No event was delivered for it.
	must(t, os.Rename(filepath.Join(root, "separate"), filepath.Join(root, "invisible")))
	put(t, root, "Дом/new.txt", "x")
	flush(t, c, "Дом/new.txt")
	s := report(t, c)
	if s.Files != 5 || s.Groups != 2 || s.Candidates != 4 || s.Hashed != 0 || s.Reused != 0 {
		t.Fatal(s)
	}
	// Modified directory notices alone never rescan descendants.
	put(t, root, "Дом/unannounced", "y")
	must(t, c.enqueue(ctx, []notification{{"Дом", false}}, time.Now().Add(-time.Minute)))
	js, e := c.due(ctx, time.Now().UnixMilli())
	must(t, e)
	must(t, c.apply(ctx, js))
	if report(t, c).Files != 5 {
		t.Fatal("directory mtime triggered a walk")
	}
	must(t, os.Remove(a))
	flush(t, c, "Дом/кот.jpg")
	s = report(t, c)
	if s.Files != 4 || s.Candidates != 2 || s.Checked != 2 || s.Groups != 1 || s.ExtraBytes != 10 || s.Hashed != 0 {
		t.Fatal(s)
	}
	next, e := c.previous(ctx)
	must(t, e)
	if next["separate/keep.jpg"] != old["separate/keep.jpg"] || next["Домик/copy.jpg"].duplicate {
		t.Fatal("unrelated file or duplicate metadata")
	}
	put(t, root, "Дом/new.txt", "image")
	flush(t, c, "Дом/new.txt")
	s = report(t, c)
	if s.Hashed != 1 || s.Reused != 1 || s.Groups != 2 || s.ExtraBytes != 15 {
		t.Fatal(s)
	}
	must(t, os.Rename(filepath.Dir(b), filepath.Join(root, "Moved")))
	flush(t, c, "Домик", "Moved", "Moved/copy.jpg")
	v, e := c.duplicates(ctx, url.Values{})
	must(t, e)
	if len(v.([]copies)) != 2 || v.([]copies)[1].Paths[0] != "Moved/copy.jpg" {
		t.Fatal(v)
	}
	must(t, os.Remove(filepath.Join(root, "Moved", "copy.jpg")))
	must(t, os.Remove(filepath.Join(root, "Moved")))
	flush(t, c, "Moved")
	s = report(t, c)
	if s.Files != 3 || s.Groups != 1 || s.Kinds["photo"].Files != 2 || s.Checked != 2 {
		t.Fatal(s)
	}
}

func TestThumbnailQueueAndAuth(t *testing.T) {
	c, root, state := fixture(t)
	ctx := t.Context()
	put(t, root, "a.jpg", "something")
	put(t, root, "b.txt", "q")
	_, e := c.scan(ctx)
	must(t, e)
	call := func(method, path, body, token string, want int) []byte {
		t.Helper()
		req := httptest.NewRequest(method, "/v1/thumbnails"+path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		c.handler("secret").ServeHTTP(w, req)
		if w.Code != want {
			t.Fatalf("status %d %s", w.Code, w.Body.String())
		}
		return w.Body.Bytes()
	}
	call("GET", "", "", "wrong", 401)
	call("POST", "/ack", "[]", "wrong", 401)
	call("POST", "/ack", `[{"id":1,"state":"ready","path":"outside.jpg"}]`, "secret", 400)
	call("POST", "/ack", `[{"id":1,"state":"arbitrary"}]`, "secret", 400)
	var b thumbBatch
	must(t, json.Unmarshal(call("GET", "", "", "secret", 200), &b))
	if b.Total != 1 || len(b.Tasks) != 1 || b.Tasks[0].Path != "a.jpg" || len(b.Tasks[0].Key) != 70 {
		t.Fatal(b)
	}
	job := b.Tasks[0]
	ack := func(id int64, kind string) {
		call("POST", "/ack", fmt.Sprintf(`[{"id":%d,"state":%q}]`, id, kind), "secret", 200)
	}
	ack(job.ID, "ready")
	c.close()
	c, e = openCatalog(root, state)
	must(t, e)
	defer c.close()
	_, e = c.scan(ctx)
	must(t, e)
	must(t, json.Unmarshal(call("GET", "", "", "secret", 200), &b))
	if b.Ready != 1 || len(b.Tasks) != 0 {
		t.Fatal("restart regenerated", b)
	}
	if !bytes.Contains(call("GET", "?after=0", "", "secret", 200), []byte(job.Key)) {
		t.Fatal("missing receipt")
	}
	ack(job.ID, "missing")
	ack(job.ID, "retry")
	must(t, json.Unmarshal(call("GET", "", "", "secret", 200), &b))
	if b.Failed != 1 || len(b.Tasks) != 0 {
		t.Fatal("retry flood", b)
	}
	put(t, root, "a.jpg", "changed length")
	flush(t, c, "a.jpg")
	ack(job.ID, "ready")
	must(t, json.Unmarshal(call("GET", "", "", "secret", 200), &b))
	if len(b.Tasks) != 2 || !b.Tasks[0].Remove || b.Tasks[0].Key != job.Key || b.Tasks[1].Key == job.Key {
		t.Fatal(b)
	}
	ack(b.Tasks[0].ID, "removed")
	ack(b.Tasks[1].ID, "ready")
	must(t, os.Remove(filepath.Join(root, "a.jpg")))
	flush(t, c, "a.jpg")
	must(t, json.Unmarshal(call("GET", "?remove=1", "", "secret", 200), &b))
	if b.Total != 0 || len(b.Tasks) != 1 || !b.Tasks[0].Remove || b.Tasks[0].Path != "" {
		t.Fatal(b)
	}
}

func TestParseWindowsChanges(t *testing.T) {
	makeEntry := func(path string, action uint32) []byte {
		u := utf16.Encode([]rune(path))
		b := make([]byte, (12+len(u)*2+3)&^3)
		binary.LittleEndian.PutUint32(b[4:], action)
		binary.LittleEndian.PutUint32(b[8:], uint32(2*len(u)))
		for i, v := range u {
			binary.LittleEndian.PutUint16(b[12+i*2:], v)
		}
		return b
	}
	a, b := makeEntry("Файл.jpg", 4), makeEntry("Папка\\📷.jpg", 5)
	binary.LittleEndian.PutUint32(a, uint32(len(a)))
	entries, err := parseEvents(append(a, b...))
	must(t, err)
	if len(entries) != 2 || entries[1].path != "Папка/📷.jpg" || !entries[0].tree {
		t.Fatal(entries)
	}
	for _, unsafe := range [][]byte{nil, a, b[:12], makeEntry("../bad", 1), makeEntry("a:secret", 1), makeEntry("x", 8)} {
		if _, e := parseEvents(unsafe); e == nil {
			t.Fatal("no gap")
		}
	}
}

func TestWatchIdleAndBurst(t *testing.T) {
	c, root, _ := fixture(t)
	ctx, cancel := context.WithCancel(t.Context())
	batches := make(chan []notification, 64)
	done := make(chan error, 2)
	c.observed.watching.Store(true)
	go func() { done <- c.events(ctx) }()
	go func() { done <- c.collect(ctx, batches) }()
	defer func() {
		cancel()
		for range 2 {
			select {
			case err := <-done:
				if !errors.Is(err, context.Canceled) {
					t.Errorf("event loop: %v", err)
				}
			case <-time.After(2 * time.Second):
				t.Error("event loop blocked")
			}
		}
	}()
	waitFor := func(ok func() bool) {
		t.Helper()
		end := time.Now().Add(5 * time.Second)
		for !ok() {
			if time.Now().After(end) {
				t.Fatal("timed out waiting for changes")
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	waitFor(func() bool { return c.observed.reconciled.Load() > 0 })
	changes := func() int64 {
		var n int64
		must(t, c.db.QueryRow("SELECT total_changes()").Scan(&n))
		return n
	}
	n := changes()
	put(t, root, "pending.jpg", "ready")
	for i := range 40 {
		batches <- []notification{{"pending.jpg", i == 0}}
	}
	waitFor(func() bool { return changes() > n })
	if changes() != n+1 {
		t.Fatal("burst caused repeated writes")
	}
	jobs, e := c.due(ctx, time.Now().Add(time.Minute).UnixMilli())
	must(t, e)
	if len(jobs) != 1 || !jobs[0].tree {
		t.Fatal(jobs)
	}
	// Skip the normal settle delay for this synthetic test.
	_, e = c.db.Exec("UPDATE dirty SET due=0")
	must(t, e)
	wake(c.work)
	waitFor(func() bool { return report(t, c).Files == 1 })
	n = changes()
	put(t, root, "not-notified.jpg", "invisible")
	for range 3 {
		resp := httptest.NewRecorder()
		c.metrics(resp, httptest.NewRequest("GET", "/metrics", nil))
		for _, sample := range []string{"library_watch_active 1", "library_queue_paths 0", "library_queue_thumbnails 1", "library_queue_removals 0"} {
			if !strings.Contains(resp.Body.String(), sample) {
				t.Fatal(resp.Body.String())
			}
		}
		time.Sleep(90 * time.Millisecond)
	}
	if changes() != n || report(t, c).Files != 1 {
		t.Fatal("idle watch wrote to SQLite or rescanned")
	}
}

func TestMigrateCatalogAndBackfill(t *testing.T) {
	c, root, state := fixture(t)
	ctx := t.Context()
	put(t, root, "a.jpg", "copy")
	put(t, root, "b.jpg", "copy")
	_, e := c.scan(ctx)
	must(t, e)
	_, e = c.db.Exec("DROP INDEX by_thumb; DROP INDEX by_size; ALTER TABLE files DROP COLUMN thumb; DROP TABLE previews; DROP TABLE dirty")
	must(t, e)
	c.close()
	c, e = openCatalog(root, state)
	must(t, e)
	defer c.close()
	s, e := c.scan(ctx)
	must(t, e)
	b, e := c.tasks(ctx, false)
	must(t, e)
	if s.Hashed != 0 || s.Reused != 2 || s.Groups != 1 || len(b.Tasks) != 2 {
		t.Fatal(s, b)
	}
}

func TestHardLinkInvalidatesPreviouslyVerifiedSource(t *testing.T) {
	c, root, _ := fixture(t)
	source := put(t, root, "source", "duplicate")
	put(t, root, "copy", "duplicate")
	ctx := t.Context()
	_, e := c.scan(ctx)
	must(t, e)
	alias := filepath.Join(root, "alias")
	must(t, os.Link(source, alias))
	flush(t, c, "alias")
	s := report(t, c)
	if s.Groups != 0 || s.ExtraBytes != 0 || s.Skipped != 2 || s.Hashed != 0 {
		t.Fatal(s)
	}
	must(t, os.Remove(alias))
	flush(t, c, "alias")
	s = report(t, c)
	if s.Groups != 1 || s.ExtraBytes != 9 || s.Skipped != 0 {
		t.Fatal(s)
	}
}

func TestPreviewCountsTransactional(t *testing.T) {
	c, root, _ := fixture(t)
	ctx := t.Context()
	put(t, root, "one.jpg", "one")
	put(t, root, "two.jpg", "two")
	_, err := c.scan(ctx)
	must(t, err)
	check := func() {
		t.Helper()
		var matches int
		must(t, c.db.QueryRow("SELECT count(*) FROM preview_counts pc WHERE n=(SELECT count(*) FROM previews p WHERE p.state=pc.state)").Scan(&matches))
		if matches != 4 {
			t.Fatal("preview counts drifted")
		}
	}
	check()
	b, err := c.tasks(ctx, false)
	must(t, err)
	r := httptest.NewRequest("POST", "/", strings.NewReader(fmt.Sprintf(`[{"id":%d,"state":"ready"},{"id":2,"state":"bad"}]`, b.Tasks[0].ID)))
	r.Header.Set("Content-Type", "application/json")
	if _, err := c.ack(ctx, r); !errors.Is(err, badQuery) {
		t.Fatal(err)
	}
	check()
	var n int
	must(t, c.db.QueryRow("SELECT n FROM preview_counts WHERE state='new'").Scan(&n))
	if n != 2 {
		t.Fatal("partial acknowledgement committed")
	}
	must(t, os.Remove(filepath.Join(root, "one.jpg")))
	flush(t, c, "one.jpg")
	check()
	if _, err = c.db.Exec("DELETE FROM previews WHERE state='remove'"); err != nil {
		t.Fatal(err)
	}
	check()
}

func TestDeltaReplacedAncestor(t *testing.T) {
	c, root, _ := fixture(t)
	child := put(t, root, "folder/nested/file.jpg", "image")
	_, err := c.scan(t.Context())
	must(t, err)
	must(t, os.Remove(child))
	must(t, os.Remove(filepath.Dir(child)))
	put(t, root, "folder/nested", "regular")
	flush(t, c, "folder/nested/file.jpg")
	if s := report(t, c); s.Files != 0 {
		t.Fatal(s)
	}
}
