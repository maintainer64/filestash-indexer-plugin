package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sync/atomic"
	"time"
)

type scanState struct {
	running    atomic.Bool
	errors     atomic.Uint64
	deferred   atomic.Uint64
	watching   atomic.Bool
	reconciled atomic.Int64
}

// This listener has no routes into the file API. Each scrape reads just the
// committed report and queue counts on the SSD. No access to originals.
func (c *catalog) metrics(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/metrics" || r.Method != "GET" {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()
	var raw string
	var s *stats
	if err := c.db.QueryRowContext(ctx, "SELECT coalesce(report,'null') FROM library WHERE id=1").Scan(&raw); err != nil || json.Unmarshal([]byte(raw), &s) != nil {
		http.Error(w, "metrics unavailable", 503)
		return
	}
	running := 0
	if c.observed.running.Load() {
		running = 1
	}
	var events, pending, remove, retry int64
	if err := c.db.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM dirty),
 (SELECT n FROM preview_counts WHERE state='new'),
 (SELECT n FROM preview_counts WHERE state='remove'),
 (SELECT n FROM preview_counts WHERE state='retry')`).Scan(&events, &pending, &remove, &retry); err != nil {
		http.Error(w, "queue unavailable", 503)
		return
	}
	fmt.Fprintf(w, "library_scan_running %d\n# TYPE library_scan_failures_total counter\nlibrary_scan_failures_total %d\n", running, c.observed.errors.Load())
	watch := 0
	if c.observed.watching.Load() {
		watch = 1
	}
	fmt.Fprintf(w, "library_watch_active %d\nlibrary_last_reconcile_timestamp_seconds %d\nlibrary_queue_paths %d\nlibrary_queue_thumbnails %d\nlibrary_queue_removals %d\nlibrary_queue_retries %d\nlibrary_path_deferrals_total %d\n", watch, c.observed.reconciled.Load(), events, pending, remove, retry, c.observed.deferred.Load())
	var pairs, movies, photos int
	if err := c.db.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM live_pairs),
 (SELECT count(*) FROM live_parts WHERE movie=1 AND content IS NULL AND stamp<>''),
 (SELECT count(*) FROM live_parts WHERE movie=0 AND content IS NULL AND stamp<>'' AND folder IN
  (SELECT folder FROM live_parts WHERE movie=1 AND content>''))`).Scan(&pairs, &movies, &photos); err == nil {
		fmt.Fprintf(w, "library_live_photos %d\nlibrary_live_metadata_pending %d\n", pairs, movies+photos)
	}
	if s == nil {
		return
	}
	fmt.Fprintf(w, "library_files %d\nlibrary_indexed_timestamp_seconds %.3f\n", s.Files, float64(s.Indexed)/1000)
	fmt.Fprintf(w, "library_duplicate_groups %d\nlibrary_duplicate_extra_bytes %d\n", s.Groups, s.ExtraBytes)
	fmt.Fprintf(w, "library_candidates %d\nlibrary_checked %d\nlibrary_skipped %d\nlibrary_hashed %d\nlibrary_reused %d\n", s.Candidates, s.Checked, s.Skipped, s.Hashed, s.Reused)
	if s.Completed > 0 {
		fmt.Fprintf(w, "library_completed_timestamp_seconds %.3f\n", float64(s.Completed)/1000)
		if s.Started > 0 {
			fmt.Fprintf(w, "library_scan_duration_seconds %.3f\n", float64(s.Completed-s.Started)/1000)
		}
	}
	if s.Started > 0 {
		for _, k := range []string{"photo", "video", "document", "other"} {
			v := s.Kinds[k]
			fmt.Fprintf(w, "library_files_by_kind{kind=%q} %d\nlibrary_bytes{kind=%q} %d\n", k, v.Files, k, v.Bytes)
		}
	}
}
