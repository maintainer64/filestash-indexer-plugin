package main

import (
	"context"
	"encoding/json"
	"net/http"
	"path"
	"time"
)

// New files join the queue at publish time. Upgrading a database never
// starts a walk of the existing archive. NULL is pending, 0 is an inspected
// but unavailable duration. A replacement at the same path gets a new job.
const durationSchema = `
 CREATE TABLE IF NOT EXISTS video_durations(
  path TEXT PRIMARY KEY, stamp TEXT NOT NULL,
  duration_ms INTEGER CHECK(duration_ms BETWEEN 0 AND 2147483647));
 CREATE INDEX IF NOT EXISTS duration_queue ON video_durations(duration_ms) WHERE duration_ms IS NULL;
 CREATE TRIGGER IF NOT EXISTS remove_duration AFTER DELETE ON files BEGIN
   DELETE FROM video_durations WHERE path=OLD.path;
 END;`

const queueDuration = `INSERT INTO video_durations(path,stamp) VALUES(?,?)
 ON CONFLICT(path) DO UPDATE SET stamp=excluded.stamp,duration_ms=NULL
 WHERE stamp<>excluded.stamp`

type durationStats struct {
	Total   int `json:"total"`
	Ready   int `json:"ready"`
	Pending int `json:"pending"`
	Unknown int `json:"unknown"`
}

func (c *catalog) durationAdmin(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if r.Method == http.MethodPost {
		var request struct {
			Action string `json:"action"`
		}
		if !strictSmart(r, &request) || request.Action != "backfill" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		// Enqueue only versions missing from the index. Use a short transaction,
		// no filesystem access here. The worker reads newest insertions first.
		_, err := c.db.ExecContext(ctx, `INSERT INTO video_durations(path,stamp)
   SELECT path,stamp FROM files WHERE kind='video' AND stamp<>'' AND size>0
   ORDER BY created,path
   ON CONFLICT(path) DO UPDATE SET stamp=excluded.stamp,duration_ms=NULL
   WHERE video_durations.stamp<>excluded.stamp`)
		if err != nil {
			w.WriteHeader(503)
			return
		}
		wake(c.live)
	}
	var s durationStats
	err := c.db.QueryRowContext(ctx, `SELECT count(*),count(*) FILTER(WHERE d.duration_ms>0),
 count(*) FILTER(WHERE d.path IS NOT NULL AND d.duration_ms IS NULL),
 count(*) FILTER(WHERE d.duration_ms=0)
 FROM files f LEFT JOIN video_durations d ON f.path=d.path AND f.stamp=d.stamp WHERE f.kind='video'`).Scan(&s.Total, &s.Ready, &s.Pending, &s.Unknown)
	if err != nil {
		w.WriteHeader(503)
		return
	}
	_ = json.NewEncoder(w).Encode(s)
}

const finishDuration = `UPDATE video_durations SET duration_ms=? WHERE path=? AND stamp=? AND duration_ms IS NULL`

// Shares the existing serial metadata worker with Live Photos. Never do
// media I/O under the SQLite lock. A busy or moved source stays pending
// until another notification or startup, without a periodic retry loop.
func (c *catalog) durationBatch(ctx context.Context, before int64) ([]liveJob, error) {
	rows, err := c.db.QueryContext(ctx, `SELECT d.rowid,f.path,f.stamp,f.size,f.created,f.modified
 FROM video_durations d JOIN files f ON f.path=d.path AND f.stamp=d.stamp
 WHERE d.duration_ms IS NULL AND d.rowid<? AND f.kind='video' AND `+smartNotDirty("f")+`
 ORDER BY d.rowid DESC LIMIT 16`, before)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var jobs []liveJob
	for rows.Next() {
		var j liveJob
		if err = rows.Scan(&j.row, &j.Path, &j.stamp, &j.Size, &j.Created, &j.Modified); err != nil {
			return nil, err
		}
		jobs = append(jobs, j)
	}
	return jobs, rows.Err()
}

func (c *catalog) probeDuration(j *liveJob) bool {
	if !validRelative(j.Path) || !c.includesFile(j.Path) {
		return false
	}
	f, st, err := c.open(&j.file)
	if err != nil {
		return false
	}
	defer f.Close()
	if st != j.stamp {
		return false
	}
	j.DurationMS = videoDurationMS(f, j.Size, path.Ext(j.Path))
	return stable(f, &j.file, st)
}

func (c *catalog) scanDurations(ctx context.Context, delay time.Duration) error {
	before := int64(1<<63 - 1)
	for {
		if delay > 0 && len(c.live) > 0 {
			return nil
		}
		jobs, err := c.durationBatch(ctx, before)
		if err != nil || len(jobs) == 0 {
			return err
		}
		before = jobs[len(jobs)-1].row
		ready := jobs[:0]
		for _, j := range jobs {
			if err := ctx.Err(); err != nil {
				return err
			}
			if c.probeDuration(&j) {
				ready = append(ready, j)
			}
			if delay > 0 {
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-time.After(delay):
				}
			}
		}
		if len(ready) == 0 {
			continue
		}
		tx, err := c.db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		for _, j := range ready {
			if _, err = tx.ExecContext(ctx, finishDuration, j.DurationMS, j.Path, j.stamp); err != nil {
				tx.Rollback()
				return err
			}
		}
		if err = tx.Commit(); err != nil {
			return err
		}
	}
}
