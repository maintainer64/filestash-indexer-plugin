package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func requestSettings(t *testing.T, c *catalog, method, body string, want int) adminSettings {
	t.Helper()
	req := httptest.NewRequest(method, "/v1/admin/settings", strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer management")
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	w := httptest.NewRecorder()
	c.api("worker", adminAPI{token: "management"}).ServeHTTP(w, req)
	if w.Code != want {
		t.Fatalf("settings %d: %s", w.Code, w.Body.String())
	}
	var got adminSettings
	if want == 200 {
		must(t, json.Unmarshal(w.Body.Bytes(), &got))
	}
	return got
}

func TestSettingsPersistAndLimitIndex(t *testing.T) {
	c, root, state := fixture(t)
	ctx := t.Context()
	a := put(t, root, "Photos/a.jpg", "same")
	b := put(t, root, "Photos2/b.jpg", "same")
	put(t, root, "Важное/Docs/file.txt", "unique")
	put(t, root, "Важное/Other/file.txt", "private")
	put(t, root, "top.txt", "top")
	s, err := c.scan(ctx)
	must(t, err)
	if s.Files != 5 || s.Groups != 1 {
		t.Fatal(s)
	}
	before, err := c.previous(ctx)
	must(t, err)
	got := requestSettings(t, c, "GET", "", 200)
	if !slices.Equal(got.Folders, []string{"."}) || got.CacheGiB != 12 || got.Watch || got.WatchActive || got.Pending {
		t.Fatal(got)
	}
	must(t, c.enqueue(ctx, []notification{{"Photos2/b.jpg", true}}, time.Now()))
	got = requestSettings(t, c, "POST", `{"folders":["Важное/Docs","Photos"], "cache_gib":6}`, 200)
	if !got.Pending || got.CacheGiB != 6 || !slices.Equal(got.Folders, []string{"Photos", "Важное/Docs"}) {
		t.Fatal(got)
	}
	// Scope reduction is effective in the same transaction as the write.
	current, err := c.previous(ctx)
	must(t, err)
	if len(current) != 2 || current["Photos/a.jpg"].digest != before["Photos/a.jpg"].digest || current["Важное/Docs/file.txt"].stamp == "" {
		t.Fatal(current)
	}
	if c.includesFile("Photos2/b.jpg") || c.includesFile("../bad") || !c.includesFile("Photos/a.jpg") {
		t.Fatal("bad scope")
	}
	var cleared bool
	must(t, c.db.QueryRow("SELECT report IS NULL AND NOT EXISTS (SELECT 1 FROM dirty) FROM library").Scan(&cleared))
	if !cleared {
		t.Fatal("stale report or queue")
	}
	batch, err := c.tasks(ctx, false)
	must(t, err)
	if len(batch.Tasks) != 2 || !batch.Tasks[0].Remove || batch.Tasks[0].Key != before["Photos2/b.jpg"].thumb || batch.Tasks[0].Path != "" || batch.Tasks[1].Path != "Photos/a.jpg" {
		t.Fatal(batch)
	}
	for _, p := range []string{a, b} {
		content, e := os.ReadFile(p)
		must(t, e)
		if string(content) != "same" {
			t.Fatal("original changed")
		}
	}
	c.close()
	c, err = openCatalog(root, state)
	must(t, err)
	defer c.close()
	s, err = c.scan(ctx)
	must(t, err)
	if s.Files != 2 || s.Groups != 0 || s.Candidates != 0 || s.Hashed != 0 || c.cacheGiB() != 6 {
		t.Fatal(s)
	}
	got = requestSettings(t, c, "GET", "", 200)
	if got.Pending || !slices.Equal(got.Folders, []string{"Photos", "Важное/Docs"}) {
		t.Fatal(got)
	}
	put(t, root, "Важное/Docs/absent.txt", "announced by parent")
	put(t, root, "Важное/Other/excluded.txt", "outside")
	must(t, c.enqueue(ctx, []notification{{"Важное", true}, {"Важное/Other/excluded.txt", true}, {"Photos2", true}}, time.Now().Add(-time.Minute)))
	jobs, err := c.due(ctx, time.Now().UnixMilli())
	must(t, err)
	if len(jobs) != 1 || jobs[0].path != "Важное/Docs" || !jobs[0].tree {
		t.Fatal(jobs)
	}
	must(t, c.apply(ctx, jobs))
	if report(t, c).Files != 3 {
		t.Fatal("missing parent change")
	}
	must(t, os.Rename(filepath.Join(root, "Важное"), filepath.Join(root, "Moved")))
	flush(t, c, "Важное", "Moved")
	if report(t, c).Files != 1 {
		t.Fatal("moved subtree still visible")
	}
	s, err = c.scan(ctx)
	must(t, err)
	if s.Files != 1 {
		t.Fatal(s)
	}
	requestSettings(t, c, "POST", `{"folders":["."],"cache_gib":20}`, 200)
	s, err = c.scan(ctx)
	must(t, err)
	if s.Files != 7 || s.Groups != 1 {
		t.Fatal(s)
	}
}

func TestSettingsValidation(t *testing.T) {
	c, root, _ := fixture(t)
	put(t, root, "Docs/nested/file.txt", "data")
	for _, body := range []string{
		`{}`, `{"folders":[],"cache_gib":12}`, `{"folders":["."],"cache_gib":0}`, `{"folders":["."],"cache_gib":21}`,
		`{"folders":[".","Docs"],"cache_gib":12}`, `{"folders":["Docs","Docs"],"cache_gib":12}`,
		`{"folders":["Docs/nested","Docs"],"cache_gib":12}`, `{"folders":["Docs"],"cache_gib":1,"watch":false}`,
		`{"folders":["."],"cache_gib":1} {}`,
	} {
		requestSettings(t, c, "POST", body, 400)
	}
	for _, p := range []string{"", "..", "./Docs", "/Docs", "Docs/", "Docs//nested", "Docs/../Docs", "C:/Docs", "C:\\Docs", "Docs:nested", "Missing", "Docs/nested/file.txt"} {
		data, err := json.Marshal(indexOptions{[]string{p}, 12})
		must(t, err)
		requestSettings(t, c, "POST", string(data), 400)
	}
	if os.Symlink(filepath.Join(root, "Docs"), filepath.Join(root, "shortcut")) == nil {
		requestSettings(t, c, "POST", `{"folders":["shortcut/nested"],"cache_gib":1}`, 400)
	}
	got := requestSettings(t, c, "GET", "", 200)
	if got.CacheGiB != 12 || got.Pending || !slices.Equal(got.Folders, []string{"."}) {
		t.Fatal(got)
	}
}

func TestSettingsCancelStalePassAndWakeWorker(t *testing.T) {
	c, root, _ := fixture(t)
	ctx := t.Context()
	put(t, root, "allowed/new.txt", "text")
	put(t, root, "outside.txt", "private")
	_, err := c.scan(ctx)
	must(t, err)
	old, err := c.previous(ctx)
	must(t, err)
	pass, _, finish := c.beginPass(ctx, false)
	requestSettings(t, c, "POST", `{"folders":["allowed"],"cache_gib":1}`, 200)
	if !errors.Is(context.Cause(pass), errFoldersChanged) {
		t.Fatal("stale worker remained live")
	}
	err = c.publish(pass, []file{old["outside.txt"]}, nil, stats{})
	finish(&err)
	if !errors.Is(err, errFoldersChanged) {
		t.Fatal(err)
	}
	current, err := c.previous(ctx)
	must(t, err)
	if len(current) != 1 || current["outside.txt"].Path != "" {
		t.Fatal("stale worker restored excluded path")
	}
	must(t, c.reconcile(ctx))
	before := report(t, c)
	select {
	case <-c.notice:
	default:
	}
	wait, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		b, e := c.thumbs(wait, httptest.NewRequest("GET", "/v1/thumbnails?wait=1", nil))
		if e == nil && b.(thumbBatch).CacheGiB != 17 {
			e = errors.New("old cache size")
		}
		done <- e
	}()
	requestSettings(t, c, "POST", `{"folders":["allowed"],"cache_gib":17}`, 200)
	must(t, <-done)
	if len(c.settings.resync) != 0 || before.Indexed != report(t, c).Indexed {
		t.Fatal("cache-only change requested a walk")
	}
}

func TestSettingsResyncEventAndManual(t *testing.T) {
	for _, watch := range []bool{false, true} {
		c, root, _ := fixture(t)
		put(t, root, "allowed/a.txt", "text")
		put(t, root, "outside.txt", "private")
		ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
		done := make(chan error, 1)
		go func() {
			if watch {
				done <- c.events(ctx)
				return
			}
			c.monitor(ctx, false)
			done <- ctx.Err()
		}()
		wait := func(n int) {
			t.Helper()
			for {
				var ok bool
				must(t, c.db.QueryRow("SELECT coalesce(json_extract(report,'$.completed_ms'),0)>0 AND coalesce(json_extract(report,'$.files'),0)=? FROM library", n).Scan(&ok))
				if ok {
					return
				}
				if ctx.Err() != nil {
					t.Fatal(ctx.Err())
				}
				time.Sleep(10 * time.Millisecond)
			}
		}
		wait(2)
		// There are no scheduled walks. A file without a notification is
		// discovered only on explicit request.
		put(t, root, "unannounced.txt", "not yet indexed")
		time.Sleep(75 * time.Millisecond)
		if report(t, c).Files != 2 {
			t.Fatal("idle process rescanned the library")
		}
		requestCatalogPass(t, c, "reconcile", "{}", 202)
		wait(3)
		requestSettings(t, c, "POST", `{"folders":["allowed"],"cache_gib":12}`, 200)
		wait(1)
		cancel()
		if e := <-done; !errors.Is(e, context.Canceled) {
			t.Fatal(e)
		}
	}
}

func requestCatalogPass(t *testing.T, c *catalog, path, body string, want int) adminSettings {
	t.Helper()
	req := httptest.NewRequest("POST", "/v1/admin/"+path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer management")
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	c.api("worker", adminAPI{token: "management"}).ServeHTTP(w, req)
	if w.Code != want {
		t.Fatalf("request %d: %s", w.Code, w.Body.String())
	}
	var result adminSettings
	if want == 202 {
		must(t, json.Unmarshal(w.Body.Bytes(), &result))
	}
	return result
}

func TestManualRebuildRetainsSnapshotAndPreviews(t *testing.T) {
	c, root, state := fixture(t)
	ctx := t.Context()
	put(t, root, "one.jpg", "duplicate")
	put(t, root, "two.jpg", "duplicate")
	s, err := c.scan(ctx)
	must(t, err)
	if s.Hashed != 2 || s.Groups != 1 {
		t.Fatal(s)
	}
	_, err = c.db.Exec("UPDATE previews SET state='ready'")
	must(t, err)
	for _, body := range []string{"{}", "null", `{"confirm":false}`, `{"confirm":true,"path":"x"}`} {
		requestCatalogPass(t, c, "rebuild", body, 400)
	}
	if c.currentSettings().Pending {
		t.Fatal("missing confirmation accepted")
	}
	if got := requestCatalogPass(t, c, "reconcile", "{}", 202); !got.Pending || got.Rebuild {
		t.Fatal(got)
	}
	if got := requestCatalogPass(t, c, "rebuild", `{"confirm":true}`, 202); !got.Rebuild {
		t.Fatal(got)
	}
	if got := requestCatalogPass(t, c, "reconcile", "{}", 202); !got.Rebuild {
		t.Fatal("downgraded rebuild")
	}
	if report(t, c).Indexed != s.Indexed {
		t.Fatal("old snapshot dropped")
	}
	c.close()
	c, err = openCatalog(root, state)
	must(t, err)
	defer c.close()
	if !c.currentSettings().Rebuild {
		t.Fatal("lost rebuild request")
	}
	stopped, cancel := context.WithCancel(ctx)
	cancel()
	if _, err = c.scan(stopped); err == nil {
		t.Fatal("cancellation ignored")
	}
	if report(t, c).Indexed != s.Indexed || !c.currentSettings().Rebuild {
		t.Fatal("cancelled rebuild discarded snapshot or request")
	}
	s, err = c.scan(ctx)
	must(t, err)
	if s.Hashed != 2 || s.Reused != 0 || s.Groups != 1 || c.currentSettings().Pending {
		t.Fatal(s)
	}
	batch, err := c.tasks(ctx, false)
	must(t, err)
	if len(batch.Tasks) != 0 {
		t.Fatal("unchanged thumbnails enqueued")
	}
	requestCatalogPass(t, c, "reconcile", "{}", 202)
	s, err = c.scan(ctx)
	must(t, err)
	if s.Hashed != 0 || s.Reused != 2 || c.currentSettings().Pending {
		t.Fatal(s)
	}
}
