package main

import (
	"context"
	"database/sql"
	"log"
	"path"
	"strings"
	"time"
)

// A null content ID is work to do, an empty one a cached negative result.
// Jobs and original versions change atomically. The parser never runs in a
// request handler or while a transaction locks the catalog.
const queueLive = `INSERT INTO live_parts(path,stamp,folder,movie) VALUES(?,?,?,?)
 ON CONFLICT(path) DO UPDATE SET stamp=excluded.stamp,content=NULL
 WHERE live_parts.stamp<>excluded.stamp`

func putLive(ctx context.Context, stmt *sql.Stmt, v file) error {
	ext := strings.ToLower(path.Ext(v.Path))
	switch ext {
	case ".mov", ".heic", ".heif", ".jpg", ".jpeg", ".jfif":
	default:
		return nil
	}
	_, err := stmt.ExecContext(ctx, v.Path, v.stamp, path.Dir(v.Path), ext == ".mov")
	return err
}

func (c *catalog) initLive() error {
	ctx := context.Background()
	tx, err := c.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var exists bool
	if err = tx.QueryRow("SELECT EXISTS(SELECT 1 FROM sqlite_schema WHERE type='table' AND name='live_parts')").Scan(&exists); err != nil {
		return err
	}
	if _, err = tx.Exec(durationSchema + `
 CREATE TABLE IF NOT EXISTS live_parts(
 path TEXT PRIMARY KEY, stamp TEXT NOT NULL, folder TEXT NOT NULL, movie INTEGER NOT NULL, content TEXT);
 CREATE INDEX IF NOT EXISTS live_pending ON live_parts(movie) WHERE content IS NULL AND stamp<>'';
 CREATE INDEX IF NOT EXISTS live_ids ON live_parts(folder,content,movie) WHERE content>'';
 CREATE INDEX IF NOT EXISTS live_movies ON live_parts(folder) WHERE movie=1 AND content>'';
 CREATE TRIGGER IF NOT EXISTS remove_live AFTER DELETE ON files BEGIN
   DELETE FROM live_parts WHERE path=OLD.path;
 END;
 CREATE VIEW IF NOT EXISTS live_pairs AS
 SELECT max(CASE WHEN movie=0 THEN path END) AS photo,
        max(CASE WHEN movie=1 THEN path END) AS video,
        max(CASE WHEN movie=0 THEN stamp END) AS photo_stamp,
        max(CASE WHEN movie=1 THEN stamp END) AS video_stamp
 FROM live_parts WHERE content>'' GROUP BY folder,content
 HAVING count(*)=2 AND sum(movie)=1;`); err != nil {
		return err
	}
	if !exists {
		// One-time upgrade from a previous index. No filesystem traversal.
		rows, e := tx.Query("SELECT path,stamp FROM files WHERE kind IN ('photo','video')")
		if e != nil {
			return e
		}
		var prev []file
		for rows.Next() {
			var v file
			if e = rows.Scan(&v.Path, &v.stamp); e != nil {
				rows.Close()
				return e
			}
			prev = append(prev, v)
		}
		if e = rows.Err(); e != nil {
			return e
		}
		stmt, e := tx.Prepare(queueLive)
		if e != nil {
			return e
		}
		defer stmt.Close()
		for _, v := range prev {
			if e = putLive(ctx, stmt, v); e != nil {
				return e
			}
		}
	}
	return tx.Commit()
}

// Probe MOVs first. A folder of plain stills need never wake the HDD to
// inspect photos. When a matching movie eventually arrives, wake this queue.
func (c *catalog) liveBatch(ctx context.Context, movie bool, before int64) ([]liveJob, error) {
	query := `SELECT l.rowid,l.path,l.stamp,f.size,f.created,f.modified
 FROM live_parts l JOIN files f ON f.path=l.path AND f.stamp=l.stamp
 WHERE l.content IS NULL AND l.stamp<>'' AND l.movie=? AND l.rowid<?
 AND NOT EXISTS(SELECT 1 FROM dirty d WHERE d.path=l.path)`
	if !movie {
		query += ` AND l.folder IN (SELECT folder FROM live_parts WHERE movie=1 AND content>'')`
	}
	rows, err := c.db.QueryContext(ctx, query+" ORDER BY l.rowid DESC LIMIT 32", movie, before)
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

type liveJob struct {
	file
	row int64
	id  string
}

func (c *catalog) probeLive(j *liveJob) bool {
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
	j.id = liveContentID(f, j.Size, path.Ext(j.Path))
	if strings.EqualFold(path.Ext(j.Path), ".mov") {
		j.DurationMS = videoDurationMS(f, j.Size, path.Ext(j.Path))
	}
	return stable(f, &j.file, st)
}

func (c *catalog) saveLive(ctx context.Context, jobs []liveJob) error {
	if len(jobs) == 0 {
		return nil
	}
	tx, err := c.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, j := range jobs {
		if strings.EqualFold(path.Ext(j.Path), ".mov") {
			if _, err = tx.ExecContext(ctx, finishDuration, j.DurationMS, j.Path, j.stamp); err != nil {
				return err
			}
		}
		if _, err = tx.ExecContext(ctx, `UPDATE live_parts SET content=? WHERE path=? AND stamp=? AND content IS NULL`, j.id, j.Path, j.stamp); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (c *catalog) scanLive(ctx context.Context, delay time.Duration) error {
	for _, movie := range []bool{true, false} {
		before := int64(1<<63 - 1)
		for {
			jobs, err := c.liveBatch(ctx, movie, before)
			if err != nil {
				return err
			}
			if len(jobs) == 0 {
				break
			}
			before = jobs[len(jobs)-1].row
			ready := jobs[:0]
			for _, j := range jobs {
				if err = ctx.Err(); err != nil {
					return err
				}
				if c.probeLive(&j) {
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
			if err = c.saveLive(ctx, ready); err != nil {
				return err
			}
			// A new import should not sit behind the entire migration.
			if delay > 0 && len(c.live) > 0 {
				return nil
			}
		}
	}
	return nil
}

func (c *catalog) liveWorker(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-c.live:
			err := c.scanLive(ctx, 30*time.Millisecond)
			if err == nil {
				err = c.scanDurations(ctx, 75*time.Millisecond)
			}
			if err != nil && ctx.Err() == nil {
				log.Print("media metadata update failed; retaining pending metadata")
				select {
				case <-ctx.Done():
					return
				case <-time.After(time.Minute):
					wake(c.live)
				}
			}
		}
	}
}
