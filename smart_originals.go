package main

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// Only an explicit administrator action queues a read of an existing original.
// The warmer resolves the key back to an authorized handle, verifies it before
// and after decoding and returns only the bounded image. Keep the latest batch
// for progress reporting. Never persist pixels or enqueue a recurring scan.
const originalSchema = `
 CREATE TABLE IF NOT EXISTS smart_originals(
 id INTEGER PRIMARY KEY AUTOINCREMENT,thumb TEXT NOT NULL UNIQUE,
 state TEXT NOT NULL CHECK(state IN ('waiting','received','fallback')));
 CREATE INDEX IF NOT EXISTS smart_waiting ON smart_originals(state,id);
 CREATE TRIGGER IF NOT EXISTS original_removed AFTER INSERT ON previews WHEN NEW.state='remove'
 BEGIN DELETE FROM smart_originals WHERE thumb=NEW.key; END;
 CREATE TRIGGER IF NOT EXISTS original_changed AFTER UPDATE OF state ON previews WHEN NEW.state='remove'
 BEGIN DELETE FROM smart_originals WHERE thumb=NEW.key; END;
 -- A foreground preview or cache operation can finish before an optional
 -- archive read. Stop requesting that original once its work is covered.
 CREATE TRIGGER IF NOT EXISTS original_satisfied AFTER UPDATE OF state ON smart_jobs
 WHEN NEW.state='done' AND NEW.module IN ('faces','description') BEGIN
 UPDATE smart_originals SET state='fallback' WHERE thumb=NEW.thumb AND state='waiting'
 AND NOT EXISTS(SELECT 1 FROM smart_modules m WHERE active=1 AND module IN ('faces','description')
  AND NOT EXISTS(SELECT 1 FROM smart_jobs j WHERE j.thumb=NEW.thumb AND j.module=m.module
  AND j.state IN ('done','pending') AND j.version=m.version));
 END;`

type originalProgress struct {
	Total    int `json:"total"`
	Waiting  int `json:"waiting"`
	Received int `json:"received"`
	Fallback int `json:"fallback"`
}

func (c *catalog) originalProgress(ctx context.Context, p *originalProgress) error {
	return c.db.QueryRowContext(ctx, `SELECT count(*),count(*) FILTER(WHERE state='waiting'),
 count(*) FILTER(WHERE state='received'),count(*) FILTER(WHERE state='fallback') FROM smart_originals`).
		Scan(&p.Total, &p.Waiting, &p.Received, &p.Fallback)
}

func (c *catalog) queueOriginals(ctx context.Context, sample bool) error {
	cfg, ready := c.smartSettings(), smartReady(c.smartDir)
	if c.smart.cache == nil || !cfg.canAnalyzeFrames() || (cfg.Faces && !ready["faces"]) || (cfg.Description && !ready["description"]) {
		return errors.New("original analysis unavailable")
	}
	return c.selectOriginals(ctx, sample)
}

func (c *catalog) selectOriginals(ctx context.Context, sample bool) error {
	tx, err := c.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var waiting bool
	if err = tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM smart_originals WHERE state='waiting')").Scan(&waiting); err != nil {
		return err
	}
	if waiting {
		return errors.New("original analysis already active")
	}
	if _, err = tx.ExecContext(ctx, "DELETE FROM smart_originals"); err != nil {
		return err
	}
	// Deduplicate hard links before random sampling. Never replace a completed
	// module or touch a version already pending in the ordinary queue.
	query := `INSERT INTO smart_originals(thumb,state)
 SELECT f.thumb,'waiting' FROM files f WHERE ` + currentPortraitPhoto() + `
 AND EXISTS(SELECT 1 FROM smart_modules m WHERE active=1 AND module IN ('faces','description')
  AND NOT EXISTS(SELECT 1 FROM smart_jobs j WHERE j.thumb=f.thumb AND j.module=m.module
  AND j.state IN ('done','pending') AND j.version=m.version))
 GROUP BY f.thumb`
	if sample {
		query += " ORDER BY random() LIMIT 500"
	}
	if _, err = tx.ExecContext(ctx, query); err != nil {
		return err
	}
	if err = tx.Commit(); err == nil {
		wake(c.notice)
	}
	return err
}

// Jobs have a separate sequence and receipt namespace from normal previews.
// Limit the batch to a few seconds of work even while the RAM queue is empty.
func (c *catalog) originalTasks(ctx context.Context, capacity int) ([]thumbTask, error) {
	cfg := c.smartSettings()
	if capacity < 1 || (cfg.PauseBusy && time.Now().UnixMilli() < c.smart.busyUntil.Load()) {
		return nil, nil
	}
	rows, err := c.db.QueryContext(ctx, `SELECT o.id,o.thumb,f.path,f.size,f.modified FROM smart_originals o
 JOIN files f ON f.rowid=(SELECT rowid FROM files a WHERE a.thumb<>'' AND a.thumb=o.thumb AND a.kind='photo' LIMIT 1)
 WHERE o.state='waiting' AND `+currentPortraitPhoto()+` ORDER BY o.id LIMIT ?`, min(4, capacity))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var tasks []thumbTask
	for rows.Next() {
		j := thumbTask{FrameOnly: true}
		if err = rows.Scan(&j.ID, &j.Key, &j.Path, &j.Size, &j.Modified); err != nil {
			return nil, err
		}
		tasks = append(tasks, j)
	}
	return tasks, rows.Err()
}

// A deliberate sample is allowed in manual mode. A stale or cancelled ID
// cannot authorize an arbitrary frame, even when the version is still current.
func receiveOriginal(ctx context.Context, tx *sql.Tx, job int64, key, state string) error {
	var actual string
	err := tx.QueryRowContext(ctx, `UPDATE smart_originals SET state=? WHERE id=? AND state='waiting' AND (thumb=? OR ?='')
 RETURNING thumb`, state, job, key, key).Scan(&actual)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO smart_jobs(thumb,module,version,state)
 SELECT ?,module,version,'pending' FROM smart_modules WHERE active=1
 AND EXISTS(SELECT 1 FROM files f WHERE f.thumb=? AND `+currentPortraitPhoto()+`)
 ON CONFLICT(thumb,module) DO UPDATE SET state='pending',version=excluded.version
 WHERE smart_jobs.state IN ('missing','failed') OR smart_jobs.version<>excluded.version`, actual, actual)
	return err
}
