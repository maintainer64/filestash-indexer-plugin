package main

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"
)

func liveFiles(t *testing.T, c *catalog, params string) []file {
	t.Helper()
	r := httptest.NewRequest("GET", "/v1/files?live=1&"+params, nil)
	r.Header.Set("Authorization", "Bearer test")
	w := httptest.NewRecorder()
	c.handler("test").ServeHTTP(w, r)
	if w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	var got []file
	must(t, json.Unmarshal(w.Body.Bytes(), &got))
	return got
}

func TestLiveFilesAcrossUpdates(t *testing.T) {
	c, root, _ := fixture(t)
	ctx := t.Context()
	const p = "Album/Alice.HEIC"
	const v = "Album/renamed.mov"
	still := liveTestHEIC(liveTestID)
	motion := liveTestMOV(strings.ToLower(liveTestID))
	put(t, root, p, string(still))
	put(t, root, "Other/Alice.MOV", string(motion))
	_, err := c.scan(ctx)
	must(t, err)
	must(t, c.scanLive(ctx, 0))
	if got := liveFiles(t, c, ""); len(got) != 2 || got[0].LiveVideo != nil || got[1].LiveVideo != nil {
		t.Fatal(got)
	}
	var pending int
	must(t, c.db.QueryRow("SELECT count(*) FROM live_parts WHERE content IS NULL").Scan(&pending))
	if pending != 1 {
		t.Fatal("a photo with no MOV in the folder was read")
	}
	movie := put(t, root, v, string(motion))
	flush(t, c, v)
	must(t, c.scanLive(ctx, 0))
	check := func(want bool) {
		t.Helper()
		got := liveFiles(t, c, "folder=Album&sort=path&order=asc")
		if len(got) == 0 || got[0].Path != p || (got[0].LiveVideo != nil) != want {
			t.Fatalf("paired=%v %+v", want, got)
		}
		if want && (len(got) != 1 || got[0].LiveVideo.Path != v || got[0].LiveVideo.Size != int64(len(motion)) || got[0].LiveVideo.Modified == 0) {
			t.Fatal(got)
		}
	}
	check(true)
	all := liveFiles(t, c, "folder=Album&sort=path&order=asc&companions=1")
	if len(all) != 2 || all[0].LiveVideo == nil || all[0].LiveVideo.Path != v ||
		all[1].LiveStill == nil || all[1].LiveStill.Path != p || all[1].LiveStill.Size != int64(len(still)) ||
		all[1].LiveStill.Modified != all[0].Modified || all[0].LiveStill != nil || all[1].LiveVideo != nil {
		t.Fatal("invalid reverse association", all)
	}
	for _, q := range []string{"q=renamed", "kind=video", "from=2000-01-01&q=renamed"} {
		if got := liveFiles(t, c, "folder=Album&"+q); len(got) != 1 || got[0].Path != v {
			t.Fatal(got)
		}
	}
	if got := liveFiles(t, c, "sort=path&order=asc&limit=1&offset=1"); len(got) != 1 || got[0].Path != "Other/Alice.MOV" {
		t.Fatal(got)
	}
	raw, err := c.filePage(ctx, url.Values{"live": {"1"}}, "Album/")
	must(t, err)
	if len(raw) != 2 || raw[0].LiveVideo != nil || raw[1].LiveVideo != nil {
		t.Fatal("leaked live data into MCP")
	}
	// No pending work or row rewrites after an unchanged reconciliation.
	_, err = c.scan(ctx)
	must(t, err)
	for _, m := range []bool{true, false} {
		j, e := c.liveBatch(ctx, m, 1<<63-1)
		must(t, e)
		if len(j) != 0 {
			t.Fatal(j)
		}
	}
	must(t, c.enqueue(ctx, []notification{{"Album", true}}, time.Now().Add(-settle)))
	check(false)
	flush(t, c, "Album")
	check(true)
	dup := put(t, root, "Album/more.jpg", string(liveTestJPEG(liveTestID)))
	flush(t, c, "Album/more.jpg")
	must(t, c.scanLive(ctx, 0))
	check(false)
	must(t, os.Remove(dup))
	flush(t, c, "Album/more.jpg")
	check(true)
	other := liveTestMOV("ff" + liveTestID[2:])
	must(t, os.WriteFile(movie, other, 0600))
	flush(t, c, v)
	check(false)
	must(t, c.scanLive(ctx, 0))
	check(false)
	must(t, os.Remove(movie))
	flush(t, c, v)
	if got := liveFiles(t, c, "folder=Album"); len(got) != 1 || got[0].LiveVideo != nil {
		t.Fatal(got)
	}
}

func TestLiveWorkerMigrationAndPendingUpdates(t *testing.T) {
	c, root, state := fixture(t)
	const photo = "Immich/user/2026/Q4/x.jpg"
	const video = "Immich/user/2026/Q4/y.mov"
	put(t, root, photo, string(liveTestJPEG(liveTestID)))
	put(t, root, video, string(liveTestMOV(liveTestID)))
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	_, err := c.scan(ctx)
	must(t, err)
	_, err = c.db.Exec("DROP VIEW live_pairs;DROP TRIGGER remove_live;DROP TABLE live_parts")
	must(t, err)
	c.close()
	c, err = openCatalog(root, state)
	must(t, err)
	defer c.close()
	done := make(chan struct{})
	go func() { defer close(done); c.liveWorker(ctx) }()
	defer func() { cancel(); <-done }()
	must(t, c.reconcile(ctx))
	deadline := time.Now().Add(5 * time.Second)
	for {
		got := liveFiles(t, c, "kind=photo")
		if len(got) == 1 && got[0].LiveVideo != nil && got[0].LiveStamp != "" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal(got)
		}
		time.Sleep(10 * time.Millisecond)
	}
	w := httptest.NewRecorder()
	c.metrics(w, httptest.NewRequest("GET", "/metrics", nil))
	if !strings.Contains(w.Body.String(), "library_live_photos 1\n") || !strings.Contains(w.Body.String(), "library_live_metadata_pending 0\n") {
		t.Fatal(w.Body.String())
	}
	raw, err := c.list(ctx, url.Values{})
	must(t, err)
	if got := raw.([]file); len(got) != 2 || got[0].LiveStamp != "" || got[1].LiveStamp != "" {
		t.Fatal("legacy endpoint changed")
	}
}
