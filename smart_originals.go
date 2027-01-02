package main

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// Queue a new photo version even if the warmer is at its SSD budget. Existing
// archives require an explicit request. A lost preview, retry or LRU eviction
// does not by itself authorize another analysis of a completed original.
const automaticOriginal = `
 INSERT INTO smart_originals(thumb,state)
 SELECT ?1,'waiting'
 WHERE EXISTS(SELECT 1 FROM files WHERE thumb<>'' AND thumb=?1 AND kind='photo')
 AND EXISTS(SELECT 1 FROM smart_modules m WHERE active=1 AND module IN ('faces','description')
  AND NOT EXISTS(SELECT 1 FROM smart_jobs j WHERE j.thumb=?1 AND j.module=m.module
  AND j.state='done' AND j.version=m.version))
 ON CONFLICT(thumb) DO NOTHING;`

// A received frame exists only in RAM. Reclaim interrupted jobs at startup
// and when pausing clears the buffer. No periodic scan or stored image bytes.
const interruptedOriginals = `
 UPDATE smart_originals SET state='waiting' WHERE state='received' AND thumb IN (
  SELECT thumb FROM smart_jobs WHERE state='pending' AND module IN ('faces','description'));`

const originalSchema = `
 CREATE TABLE IF NOT EXISTS smart_originals(
 id INTEGER PRIMARY KEY AUTOINCREMENT,thumb TEXT NOT NULL UNIQUE,
 state TEXT NOT NULL CHECK(state IN ('waiting','received','fallback')));
 CREATE INDEX IF NOT EXISTS smart_waiting ON smart_originals(state,id);
 CREATE TRIGGER IF NOT EXISTS original_removed AFTER INSERT ON previews WHEN NEW.state='remove'
 BEGIN DELETE FROM smart_originals WHERE thumb=NEW.key; END;
 CREATE TRIGGER IF NOT EXISTS original_changed AFTER UPDATE OF state ON previews WHEN NEW.state='remove'
 BEGIN DELETE FROM smart_originals WHERE thumb=NEW.key; END;
 DROP TRIGGER IF EXISTS original_satisfied;
 CREATE TRIGGER IF NOT EXISTS original_paused AFTER UPDATE OF data ON smart_config
 WHEN json_extract(NEW.data,'$.paused') OR NOT json_extract(NEW.data,'$.high_resolution')
 OR (NOT json_extract(NEW.data,'$.faces') AND NOT json_extract(NEW.data,'$.description'))
 BEGIN ` + interruptedOriginals + ` END;` + interruptedOriginals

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
	if waiting && sample {
		return errors.New("original analysis already active")
	}
	if !waiting {
		// Preserve jobs already accepted into RAM until the worker finishes.
		if _, err = tx.ExecContext(ctx, `DELETE FROM smart_originals WHERE state<>'received'
 OR NOT EXISTS(SELECT 1 FROM smart_jobs j WHERE j.thumb=smart_originals.thumb
 AND j.state='pending' AND j.module IN ('faces','description'))`); err != nil {
			return err
		}
	}
	// Deduplicate hard links before random sampling. A full request can join
	// an existing import, including the first catalog publication.
	query := `INSERT INTO smart_originals(thumb,state)
 SELECT f.thumb,'waiting' FROM files f WHERE ` + currentPortraitPhoto() + `
 AND NOT EXISTS(SELECT 1 FROM smart_originals o WHERE o.thumb=f.thumb)
 AND EXISTS(SELECT 1 FROM smart_modules m WHERE active=1 AND module IN ('faces','description')
  AND NOT EXISTS(SELECT 1 FROM smart_jobs j WHERE j.thumb=f.thumb AND j.module=m.module
  AND j.state='done' AND j.version=m.version))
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
	// "fallback" is a legacy wire field. A missing original is a visible
	// failure, never permission to infer faces or descriptions from SSD.
	_, err = tx.ExecContext(ctx, `INSERT INTO smart_jobs(thumb,module,version,state)
 SELECT ?,module,version,CASE WHEN ?='fallback' AND module<>'similar' THEN 'failed' ELSE 'pending' END
 FROM smart_modules WHERE active=1
 AND EXISTS(SELECT 1 FROM files f WHERE f.thumb=? AND `+currentPortraitPhoto()+`)
 ON CONFLICT(thumb,module) DO UPDATE SET state=excluded.state,version=excluded.version
 WHERE smart_jobs.state<>'done' OR smart_jobs.version<>excluded.version`, actual, state, actual)
	return err
}

// Retry is an explicit action. Give failed jobs a new receipt ID so late
// acknowledgements cannot finish the next attempt. Retain completed modules.
func (c *catalog) retryAnalysis(ctx context.Context) error {
	tx, err := c.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	_, err = tx.ExecContext(ctx, `INSERT INTO smart_originals(thumb,state)
 SELECT thumb,'waiting' FROM (
  SELECT thumb FROM smart_jobs JOIN smart_modules USING(module)
  WHERE active=1 AND module IN ('faces','description') AND state IN ('missing','failed')
  UNION SELECT thumb FROM smart_originals WHERE state='fallback'
 ) WHERE EXISTS(SELECT 1 FROM smart_config WHERE id=1 AND json_extract(data,'$.high_resolution'))
 AND EXISTS(SELECT 1 FROM smart_modules WHERE active=1 AND module IN ('faces','description'))
 ON CONFLICT(thumb) DO UPDATE SET state='waiting',id=excluded.id WHERE smart_originals.state<>'waiting'`)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE smart_jobs SET state='pending' WHERE state IN ('missing','failed')
 AND module IN(SELECT module FROM smart_modules WHERE active=1)`)
	if err != nil {
		return err
	}
	if err = tx.Commit(); err == nil {
		wake(c.notice)
	}
	return err
}

func (c *catalog) cancelOriginals(ctx context.Context) error {
	tx, err := c.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, `UPDATE smart_jobs SET state='missing' WHERE state='pending'
 AND module IN ('faces','description') AND thumb IN (SELECT thumb FROM smart_originals WHERE state='waiting')`); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, "DELETE FROM smart_originals WHERE state='waiting'"); err != nil {
		return err
	}
	return tx.Commit()
}

// A failed write, interrupted worker or disappearing model must not leave
// a received receipt pointing to RAM that no longer holds the source.
func (c *catalog) recoverOriginal(ctx context.Context, key string, runErr error) {
	// A deterministic storage/validation failure must not cause an endless
	// loop of re-reading the same original. Require an explicit retry.
	if runErr != nil {
		_, err := c.db.ExecContext(ctx, `UPDATE smart_jobs SET state='failed'
 WHERE thumb=? AND module IN ('faces','description') AND state='pending'`, key)
		c.smart.mu.Lock()
		c.smart.failure = "could not store original analysis"
		if err != nil {
			c.smart.failure = "could not record an interrupted frame"
		}
		c.smart.mu.Unlock()
		return
	}
	res, err := c.db.ExecContext(ctx, `UPDATE smart_originals SET state='waiting'
 WHERE thumb=? AND state='received'
 AND EXISTS (SELECT 1 FROM smart_jobs WHERE thumb=? AND module IN ('faces','description') AND state='pending')`, key, key)
	if err != nil {
		c.smart.mu.Lock()
		c.smart.failure = "could not requeue an interrupted frame"
		c.smart.mu.Unlock()
		return
	}
	if n, _ := res.RowsAffected(); n > 0 {
		wake(c.notice)
	}
}
