package main

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"image/jpeg"
	"io"
	"net/http"
	"slices"
	"strconv"
	"time"
)

// Transient inputs are local to the preview producer and the analysis worker.
// Only versioned jobs are durable. After a restart the ordinary sealed preview
// can satisfy the same job without a second read of the original.
const (
	frameEdge     = 1600
	maxFrameBytes = 2 << 20
	maxFrames     = 12
	frameLifetime = 2 * time.Minute
)

type analysisFrame struct {
	key     string
	data    []byte
	expires time.Time
}

func (cfg smartConfig) canAnalyzeFrames() bool {
	return cfg.HighResolution && !cfg.Paused && (cfg.Faces || cfg.Description)
}

// Apply back pressure to the background warmer, not interactive browsing.
// Removals can still run while the buffer is full.
func (c *catalog) frameCapacity() (bool, int) {
	cfg := c.smartSettings()
	if c.smart.cache == nil || !cfg.canAnalyzeFrames() {
		return false, 0
	}
	ready := smartReady(c.smartDir)
	if !(cfg.Faces && ready["faces"] || cfg.Description && ready["description"]) {
		return false, 0
	}
	c.smart.mu.Lock()
	defer c.smart.mu.Unlock()
	return true, maxFrames - len(c.smart.frames)
}

func (c *catalog) frameAPI(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	key := q.Get("key")
	var job int64
	if q.Has("job") {
		var err error
		job, err = strconv.ParseInt(q.Get("job"), 10, 64)
		if err != nil || job < 1 || len(q["job"]) != 1 {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		q.Del("job")
	}
	if len(r.Header.Values("Origin")) != 0 || len(q) != 1 || len(q["key"]) != 1 || !previewKey.MatchString(key) ||
		r.Header.Get("Content-Type") != "image/jpeg" || r.ContentLength > maxFrameBytes {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	if c.smart.cache == nil || !c.smartSettings().canAnalyzeFrames() || job == 0 && c.smartSettings().ManualOnly {
		w.WriteHeader(http.StatusConflict)
		return
	}
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxFrameBytes))
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	cfg, err := jpeg.DecodeConfig(bytes.NewReader(data))
	if err != nil || cfg.Width < 1 || cfg.Height < 1 || max(cfg.Width, cfg.Height) > frameEdge || max(cfg.Width, cfg.Height) <= 400 {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	// io.ReadAll can leave spare capacity. Bound retained bytes even for
	// incompressible frames from a large burst.
	if cap(data) > maxFrameBytes {
		data = bytes.Clone(data)
	}
	err = c.offerFrame(r.Context(), key, data, job)
	if errors.Is(err, sql.ErrNoRows) {
		w.WriteHeader(http.StatusConflict)
		return
	}
	if err != nil {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (c *catalog) offerFrame(ctx context.Context, key string, data []byte, job int64) error {
	s := &c.smart
	s.mu.Lock()
	defer s.mu.Unlock()
	if !c.smartSettings().canAnalyzeFrames() || job == 0 && c.smartSettings().ManualOnly || len(s.frames) >= maxFrames {
		return sql.ErrNoRows
	}
	for _, f := range s.frames {
		if f.key == key {
			if job != 0 {
				return sql.ErrNoRows
			}
			return nil
		}
	}
	tx, err := c.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// Accept only the producer's exact, clean, in-scope photo. Never accept
	// a path, replace a completed result, or depend on the subsequent batch ack.
	var one int
	if err = tx.QueryRowContext(ctx, "SELECT 1 FROM files f WHERE f.thumb=? AND "+currentPortraitPhoto()+" LIMIT 1", key).Scan(&one); err != nil {
		return err
	}
	if job > 0 {
		err = receiveOriginal(ctx, tx, job, key, "received")
	} else {
		_, err = tx.ExecContext(ctx, cachedSmartJobs, key, key)
		if err == nil {
			_, err = tx.ExecContext(ctx, "UPDATE smart_originals SET state='received' WHERE state='waiting' AND thumb=?", key)
		}
	}
	if err != nil {
		return err
	}
	if err = tx.QueryRowContext(ctx, `SELECT 1 FROM smart_jobs j JOIN smart_modules m USING(module)
 WHERE j.thumb=? AND j.state='pending' AND m.active=1 AND j.version=m.version
 AND j.module IN ('faces','description') LIMIT 1`, key).Scan(&one); err != nil {
		// A re-created preview can already have complete results.
		if errors.Is(err, sql.ErrNoRows) {
			return tx.Commit()
		}
		return err
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	expiry := time.Now().Add(frameLifetime)
	s.frames = append(s.frames, analysisFrame{key, data, expiry})
	time.AfterFunc(frameLifetime, func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if len(s.frames) > 0 && !s.frames[0].expires.After(expiry) {
			s.frames = slices.DeleteFunc(s.frames, func(f analysisFrame) bool { return !f.expires.After(expiry) })
			wake(c.notice)
		}
	})
	wake(s.wake)
	return nil
}

func (c *catalog) popFrame() analysisFrame { return c.takeFrame("") }
func (c *catalog) takeFrame(key string) analysisFrame {
	s := &c.smart
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.frames) == 0 {
		return analysisFrame{}
	}
	i := 0
	if key != "" {
		i = slices.IndexFunc(s.frames, func(f analysisFrame) bool { return f.key == key })
		if i < 0 {
			return analysisFrame{}
		}
	}
	f := s.frames[i]
	s.frames = slices.Delete(s.frames, i, i+1)
	wake(c.notice)
	return f
}

func decodeAnalysisImage(raw []byte) *smartImage {
	img, err := jpeg.Decode(bytes.NewReader(raw))
	if err != nil {
		return nil
	}
	return smartPixels(img)
}

// The perceptual hash must stay comparable with older copies, so compute
// it from the normal cached JPEG even when a larger image is available.
func (c *catalog) analysisInputs(key string, frame []byte, modules []string) (image, thumbnail *smartImage) {
	if len(frame) > 0 && c.smartSettings().canAnalyzeFrames() && (slices.Contains(modules, "faces") || slices.Contains(modules, "description")) {
		image = decodeAnalysisImage(frame)
	}
	if image == nil || slices.Contains(modules, "similar") {
		if raw, err := readSmartThumb(c.smart.cache, key); err == nil {
			thumbnail = decodeAnalysisImage(raw)
		}
		if image == nil {
			image = thumbnail
		}
	}
	return
}
