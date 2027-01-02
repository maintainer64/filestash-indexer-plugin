package main

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"
)

func durationQueue(t *testing.T, c *catalog, want int) []liveJob {
	t.Helper()
	jobs, err := c.durationBatch(t.Context(), math.MaxInt64)
	must(t, err)
	if len(jobs) != want {
		t.Fatalf("got %d duration jobs, want %d", len(jobs), want)
	}
	return jobs
}

func TestDurationFileLifecycle(t *testing.T) {
	ctx := t.Context()
	c, root, _ := fixture(t)
	_, err := c.scan(ctx)
	must(t, err)
	const clip = "Сообщения/клип.MP4"
	filePath := put(t, root, clip, string(durationTestMovie(0, 1000, 12345)))
	flush(t, c, clip)
	job := durationQueue(t, c, 1)[0]
	if job.Path != clip || job.stamp == "" {
		t.Fatal("wrong job", job)
	}
	check := func(want int64) {
		t.Helper()
		for _, extra := range []string{"", "&live=1", "&live=1&companions=1", "&kind=video&q=" + url.QueryEscape("клип")} {
			r := httptest.NewRequest("GET", "/v1/files?sort=path&limit=1"+extra, nil)
			r.Header.Set("Authorization", "Bearer test")
			w := httptest.NewRecorder()
			c.handler("test").ServeHTTP(w, r)
			var rows []struct {
				Path     string `json:"path"`
				Duration int64  `json:"duration_ms"`
			}
			must(t, json.Unmarshal(w.Body.Bytes(), &rows))
			if w.Code != 200 || len(rows) != 1 || rows[0].Path != clip || rows[0].Duration != want ||
				strings.Contains(w.Body.String(), `"stamp"`) {
				t.Fatalf("%s want %dms: %s", extra, want, w.Body)
			}
		}
	}
	check(0)
	must(t, c.scanDurations(ctx, 0))
	check(12345)
	durationQueue(t, c, 0)
	// An unchanged notification or a reconciliation must not schedule a reread.
	flush(t, c, clip)
	_, err = c.scan(ctx)
	must(t, err)
	durationQueue(t, c, 0)
	check(12345)
	// A stale metadata row must not bleed into any feed variant.
	_, err = c.db.Exec("UPDATE video_durations SET stamp='old-version' WHERE path=?", clip)
	must(t, err)
	check(0)
	_, err = c.db.Exec("UPDATE video_durations SET stamp=? WHERE path=?", job.stamp, clip)
	must(t, err)
	// Simulate a delayed result for an old version at exactly the same path.
	must(t, os.Remove(filePath))
	put(t, root, clip, string(durationTestMovie(1, 1000, 98123)))
	flush(t, c, clip)
	next := durationQueue(t, c, 1)[0]
	if next.stamp == job.stamp || c.probeDuration(&job) {
		t.Fatal("stale version probed")
	}
	_, err = c.db.Exec(finishDuration, 12345, clip, job.stamp)
	must(t, err)
	check(0)
	durationQueue(t, c, 1)
	must(t, c.scanDurations(ctx, 0))
	check(98123)
	must(t, os.Remove(filePath))
	flush(t, c, clip)
	var count int
	must(t, c.db.QueryRow("SELECT count(*) FROM video_durations").Scan(&count))
	if count != 0 || len(liveFiles(t, c, "")) != 0 {
		t.Fatal("stale duration after deletion")
	}
}

func TestDurationDefersUnsettledFolderAndDrainsMultipleBatches(t *testing.T) {
	c, root, _ := fixture(t)
	ctx := t.Context()
	for i := 0; i < 18; i++ {
		put(t, root, fmt.Sprintf("clips/%02d.mp4", i), string(durationTestMovie(0, 1000, 1234)))
	}
	_, err := c.scan(ctx)
	must(t, err)
	must(t, c.enqueue(ctx, []notification{{path: "clips", tree: true}}, time.Now().Add(-settle)))
	durationQueue(t, c, 0)
	must(t, c.scanDurations(ctx, 0))
	flush(t, c, "clips")
	durationQueue(t, c, 16)
	must(t, c.scanDurations(ctx, 0))
	durationQueue(t, c, 0)
	var ready int
	must(t, c.db.QueryRow("SELECT count(*) FROM video_durations WHERE duration_ms=1234").Scan(&ready))
	if ready != 18 {
		t.Fatalf("only %d of 18 videos completed", ready)
	}
}

func TestDurationBackfillRequiresAdminAndSkipsKnown(t *testing.T) {
	c, root, state := fixture(t)
	ctx := t.Context()
	put(t, root, "old.mp4", string(durationTestMovie(0, 1000, 2323)))
	put(t, root, "bad.mp4", "unsupported media")
	put(t, root, "pic.jpg", "not a video")
	_, err := c.scan(ctx)
	must(t, err)
	// Reopen an existing index that predates video duration support.
	_, err = c.db.Exec("DROP TRIGGER remove_duration; DROP TABLE video_durations")
	must(t, err)
	c.close()
	c, err = openCatalog(root, state)
	must(t, err)
	defer c.close()
	_, err = c.scan(ctx)
	must(t, err)
	durationQueue(t, c, 0)
	const route = "/v1/admin/video-durations"
	const backfill = `{"action":"backfill"}`
	h := c.api("feed", adminAPI{token: "admin", photoToken: "search"})
	call := func(method, key, body, rootID string, want int) durationStats {
		t.Helper()
		req := httptest.NewRequest(method, route, strings.NewReader(body))
		if key != "" {
			req.Header.Set("Authorization", "Bearer "+key)
		}
		req.Header.Set("Content-Type", "application/json")
		if rootID != "" {
			req.Header.Set("X-Indexer-Root-SHA256", rootID)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != want || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("duration admin got %d, want %d: %s", w.Code, want, w.Body)
		}
		var result durationStats
		if w.Code == 200 {
			must(t, json.Unmarshal(w.Body.Bytes(), &result))
			if w.Header().Get("X-Indexer-Root-SHA256") != c.rootID() {
				t.Fatal("wrong catalog")
			}
		}
		return result
	}
	for _, key := range []string{"", "feed", "search", "fsi_invalid"} {
		call("POST", key, backfill, "", 401)
		call("GET", key, "", "", 401)
	}
	call("POST", "admin", backfill, "wrong", 409)
	for _, body := range []string{"", "{}", `{"action":"reset"}`, `{"action":"backfill","path":"bad.mp4"}`, backfill + "{}"} {
		call("POST", "admin", body, "", 400)
	}
	if got := call("GET", "admin", "", "", 200); got != (durationStats{Total: 2}) {
		t.Fatal("unexpected automatic backfill", got)
	}
	durationQueue(t, c, 0)
	// Discard the initial scan wakeup before issuing the manual request.
	select {
	case <-c.live:
	default:
	}
	if got := call("POST", "admin", backfill, c.rootID(), 200); got != (durationStats{Total: 2, Pending: 2}) {
		t.Fatal("missing jobs", got)
	}
	durationQueue(t, c, 2)
	// One command wakes the existing metadata worker. It should consume the
	// queue without a second request, scan, or manual wakeup.
	worker, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { defer close(done); c.liveWorker(worker) }()
	defer func() { cancel(); <-done }()
	deadline := time.Now().Add(5 * time.Second)
	for {
		stats := call("GET", "admin", "", "", 200)
		if stats.Pending == 0 {
			if stats != (durationStats{Total: 2, Ready: 1, Unknown: 1}) {
				t.Fatal("wrong final stats", stats)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("backfill stalled", stats)
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	<-done
	// Unknown is a completed negative result too.
	if got := call("POST", "admin", backfill, c.rootID(), 200); got != (durationStats{Total: 2, Ready: 1, Unknown: 1}) {
		t.Fatal("repeated work", got)
	}
	durationQueue(t, c, 0)
	if videos := liveFiles(t, c, "kind=video&sort=path&order=asc"); len(videos) != 2 || videos[0].DurationMS != 0 || videos[1].DurationMS != 2323 {
		t.Fatal(videos)
	}
}

func TestDurationLivePhotoUsesMovieProbe(t *testing.T) {
	c, root, _ := fixture(t)
	ctx := t.Context()
	// Both movie header and Apple identifier belong to the same moov atom.
	combined := liveTestBox("moov", durationTestMovie(0, 1000, 1542)[8:], liveTestMOV(liveTestID)[8:])
	put(t, root, "album/photo.heic", string(liveTestHEIC(liveTestID)))
	put(t, root, "album/renamed.MOV", string(combined))
	_, err := c.scan(ctx)
	must(t, err)
	durationQueue(t, c, 1)
	must(t, c.scanLive(ctx, 0))
	// No separate duration scan has run. The existing MOV probe must complete
	// both jobs while retaining the forward and reverse associations.
	durationQueue(t, c, 0)
	all := liveFiles(t, c, "companions=1&sort=path&order=asc")
	if len(all) != 2 || all[0].LiveVideo == nil || all[0].DurationMS != 0 || all[1].LiveStill == nil || all[1].DurationMS != 1542 {
		t.Fatal("wrong pair details", all)
	}
	if got := liveFiles(t, c, ""); len(got) != 1 || got[0].Kind != "photo" || got[0].LiveVideo == nil {
		t.Fatal("pair no longer collapsed", got)
	}
	if got := liveFiles(t, c, "kind=video"); len(got) != 1 || got[0].DurationMS != 1542 {
		t.Fatal("no duration on standalone movie", got)
	}
}
