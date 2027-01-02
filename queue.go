package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
)

const settle = 4 * time.Second

func (c *catalog) initQueue() error {
	tx, err := c.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var n int
	if err = tx.QueryRow("SELECT count(*) FROM pragma_table_info('files') WHERE name='thumb'").Scan(&n); err != nil {
		return err
	}
	if n == 0 {
		if _, err = tx.Exec("ALTER TABLE files ADD COLUMN thumb TEXT NOT NULL DEFAULT ''"); err != nil {
			return err
		}
	}
	_, err = tx.Exec(`
 CREATE INDEX IF NOT EXISTS by_size ON files(size);
 CREATE INDEX IF NOT EXISTS by_thumb ON files(thumb) WHERE thumb<>'';
 CREATE TABLE IF NOT EXISTS dirty(
 id INTEGER PRIMARY KEY AUTOINCREMENT,path TEXT NOT NULL UNIQUE,due INTEGER NOT NULL,tree INTEGER NOT NULL);
 CREATE INDEX IF NOT EXISTS dirty_due ON dirty(due,id);
 CREATE TABLE IF NOT EXISTS previews(
 id INTEGER PRIMARY KEY AUTOINCREMENT, key TEXT NOT NULL UNIQUE,
 state TEXT NOT NULL CHECK(state IN ('new','ready','retry','remove')),
 due INTEGER NOT NULL DEFAULT 0);
 CREATE INDEX IF NOT EXISTS previews_due ON previews(state,due,id);

 -- Rebuild on open for existing databases. Long polls and batch requests
 -- then read four counters regardless of the size of the library.
 CREATE TABLE IF NOT EXISTS preview_counts(state TEXT PRIMARY KEY, n INTEGER NOT NULL CHECK(n>=0));
 INSERT OR REPLACE INTO preview_counts(state,n)
 SELECT column1,(SELECT count(*) FROM previews WHERE state=column1)
 FROM (VALUES('new'),('retry'),('ready'),('remove'));
 CREATE TRIGGER IF NOT EXISTS preview_insert AFTER INSERT ON previews BEGIN
   UPDATE preview_counts SET n=n+1 WHERE state=NEW.state;
 END;
 CREATE TRIGGER IF NOT EXISTS preview_delete AFTER DELETE ON previews BEGIN
   UPDATE preview_counts SET n=n-1 WHERE state=OLD.state;
 END;
 CREATE TRIGGER IF NOT EXISTS preview_update AFTER UPDATE OF state ON previews WHEN NEW.state<>OLD.state BEGIN
   UPDATE preview_counts SET n=n-1 WHERE state=OLD.state;
   UPDATE preview_counts SET n=n+1 WHERE state=NEW.state;
 END;`)
	if err != nil {
		return err
	}
	return tx.Commit()
}

func wake(ch chan struct{}) {
	select {
	case ch <- struct{}{}:
	default:
	}
}

// Rows are replaced with new IDs. A concurrent write while a worker is busy
// cannot be acknowledged by the worker processing the old notification.
func (c *catalog) enqueue(ctx context.Context, paths []notification, at time.Time) error {
	c.settings.mu.RLock()
	defer c.settings.mu.RUnlock()
	options := c.settings.current
	seen := map[string]bool{}
	for _, v := range paths {
		if !validRelative(v.path) {
			return badQuery
		}
		if options.includesFile(v.path) {
			seen[v.path] = seen[v.path] || v.tree
		} else if v.tree {
			// A parent rename can move a selected subtree in or out of
			// view. Queue the selected roots, never the unrelated siblings.
			for _, root := range options.Folders {
				if root == v.path || strings.HasPrefix(root, v.path+"/") {
					seen[root] = true
				}
			}
		}
	}
	if len(seen) == 0 {
		return nil
	}
	tx, err := c.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	st, err := tx.PrepareContext(ctx, `INSERT INTO dirty(path,due,tree) VALUES(?,?,?)
 ON CONFLICT(path) DO UPDATE SET id=excluded.id,due=excluded.due,tree=max(tree,excluded.tree)`)
	if err != nil {
		return err
	}
	defer st.Close()
	for path, tree := range seen {
		if _, err = st.ExecContext(ctx, path, at.Add(settle).UnixMilli(), tree); err != nil {
			return err
		}
	}
	if err = tx.Commit(); err == nil {
		wake(c.work)
	}
	return err
}

type notification struct {
	path string
	tree bool
}
type dirtyPath struct {
	id int64
	notification
}

func (c *catalog) due(ctx context.Context, now int64) ([]dirtyPath, error) {
	rows, err := c.db.QueryContext(ctx, "SELECT id,path,tree FROM dirty WHERE due<=? ORDER BY due,id LIMIT 128", now)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var jobs []dirtyPath
	for rows.Next() {
		var j dirtyPath
		if err = rows.Scan(&j.id, &j.path, &j.tree); err != nil {
			return nil, err
		}
		if !validRelative(j.path) {
			return nil, badQuery
		}
		jobs = append(jobs, j)
	}
	return jobs, rows.Err()
}

// A thumbnail job contains a reference to one version only. The API cannot
// request a new filesystem path, delete an original or serve thumbnail bytes.
type thumbTask struct {
	FrameOnly bool   `json:"frame_only,omitempty"`
	ID        int64  `json:"id"`
	Key       string `json:"key"`
	Path      string `json:"path,omitempty"`
	Size      int64  `json:"bytes,omitempty"`
	Modified  int64  `json:"modified_ms,omitempty"`
	Remove    bool   `json:"remove,omitempty"`
}
type thumbBatch struct {
	Analysis bool        `json:"analysis,omitempty"`
	Frames   bool        `json:"frames,omitempty"`
	EXIF     bool        `json:"exif,omitempty"`
	Places   bool        `json:"places,omitempty"`
	CacheGiB int         `json:"cache_gib"`
	Tasks    []thumbTask `json:"tasks"`
	Total    int64       `json:"total"`
	Ready    int64       `json:"ready"`
	Failed   int64       `json:"failed"`
}
type receipt struct {
	Key   string `json:"key,omitempty"`
	ID    int64  `json:"id"`
	State string `json:"state"`
}

func (c *catalog) tasks(ctx context.Context, removeOnly bool) (thumbBatch, error) {
	var out thumbBatch
	// Prefer removing expired keys, then newly changed files over a large backfill.
	q := `SELECT id,key,state FROM previews WHERE state='remove' AND due=0 ORDER BY id DESC LIMIT 24`
	var args []any
	if !removeOnly {
		// Bound the sort even on the initial 45k-item warm-up.
		q = `SELECT * FROM (` + q + `)
            UNION ALL SELECT * FROM (SELECT id,key,state FROM previews WHERE state='new' AND due=0 ORDER BY id DESC LIMIT 24)
            UNION ALL SELECT * FROM (SELECT id,key,state FROM previews WHERE state='retry' AND due<=? ORDER BY due,id LIMIT 24)`
		args = append(args, time.Now().UnixMilli())
	}
	rows, err := c.db.QueryContext(ctx, `WITH work AS (`+q+`)
 SELECT id,key,state='remove',coalesce(path,''),coalesce(size,0),coalesce(modified,0)
 FROM work LEFT JOIN files ON files.rowid=(SELECT rowid FROM files WHERE thumb<>'' AND thumb=key LIMIT 1)
 WHERE (state='remove')=(path IS NULL) ORDER BY state='remove' DESC,id DESC LIMIT 24`, args...)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var job thumbTask
		if err = rows.Scan(&job.ID, &job.Key, &job.Remove, &job.Path, &job.Size, &job.Modified); err != nil {
			return out, err
		}
		out.Tasks = append(out.Tasks, job)
	}
	return out, rows.Err()
}

func (c *catalog) thumbs(ctx context.Context, r *http.Request) (any, error) {
	q := r.URL.Query()
	if q.Has("after") {
		cursor, err := strconv.ParseInt(q.Get("after"), 10, 64)
		if err != nil || cursor < 0 {
			return nil, badQuery
		}
		// SSD-only consistency check on Filestash startup. Never reopen originals.
		rows, err := c.db.QueryContext(ctx, "SELECT id,key FROM previews WHERE state='ready' AND due=0 AND id>? ORDER BY id LIMIT 500", cursor)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		var keys []thumbTask
		for rows.Next() {
			var j thumbTask
			if err = rows.Scan(&j.ID, &j.Key); err != nil {
				return nil, err
			}
			keys = append(keys, j)
		}
		return keys, rows.Err()
	}
	removeOnly := q.Get("remove") == "1"
	next := func() (thumbBatch, error) {
		var frames bool
		var capacity int
		if q.Get("frames") == "1" {
			frames, capacity = c.frameCapacity()
		}
		automatic := frames && !c.smartSettings().ManualOnly
		// A manually queued original also prepares the missing preview. Give
		// it priority before a normal preview would reopen the same file.
		allowOriginals := frames && (!removeOnly || q.Get("originals") == "1")
		if allowOriginals && !automatic {
			tasks, err := c.originalTasks(ctx, capacity)
			if err != nil || len(tasks) > 0 {
				return thumbBatch{Tasks: tasks}, err
			}
		}
		b, err := c.tasks(ctx, removeOnly || (automatic && capacity == 0))
		b.Frames = automatic
		if automatic && capacity > 0 && len(b.Tasks) > capacity {
			b.Tasks = b.Tasks[:capacity]
		}
		// Upgraded warmers can submit originals without writing a thumbnail
		// at the SSD warm limit. Older clients require removal-only batches.
		if err == nil && allowOriginals && automatic && len(b.Tasks) == 0 {
			b.Tasks, err = c.originalTasks(ctx, capacity)
		}
		return b, err
	}
	batch, err := next()
	if err != nil {
		return nil, err
	}
	if len(batch.Tasks) == 0 && q.Get("wait") == "1" {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-c.notice:
		case <-time.After(time.Minute):
		}
		batch, err = next()
		if err != nil {
			return nil, err
		}
	}
	err = c.db.QueryRowContext(ctx, `SELECT sum(n),sum(n) FILTER(WHERE state='ready'),sum(n) FILTER(WHERE state='retry') FROM preview_counts WHERE state<>'remove'`).Scan(&batch.Total, &batch.Ready, &batch.Failed)
	// Scope can shrink while an outstanding long poll reads the counters.
	c.settings.mu.RLock()
	batch.CacheGiB = c.settings.current.CacheGiB
	batch.Tasks = slices.DeleteFunc(batch.Tasks, func(job thumbTask) bool {
		return !job.Remove && !c.settings.current.includesFile(job.Path)
	})
	c.settings.mu.RUnlock()
	sc := c.smartSettings()
	batch.Analysis = sc.Faces || sc.Description || sc.Similar
	batch.EXIF = sc.EXIF
	batch.Places = sc.EXIF && sc.Places
	return batch, err
}

// A preview receipt covers only pHash in original-only mode. Face and
// description work starts on an actual frame handoff, never on a cache hit.
const cacheAnalysisOnly = ` AND (module='similar' OR NOT EXISTS(
 SELECT 1 FROM smart_config WHERE id=1 AND json_extract(data,'$.high_resolution'))) `

const smartSubmission = `INSERT INTO smart_jobs(thumb,module,version,state)
 SELECT ?,module,version,'pending' FROM smart_modules WHERE active=1`
const smartSubmissionConditions = `
 AND NOT EXISTS(SELECT 1 FROM smart_config WHERE id=1 AND json_extract(data,'$.manual_only'))
 AND EXISTS(SELECT 1 FROM files WHERE thumb<>'' AND thumb=? AND kind='photo')
 ON CONFLICT(thumb,module) DO UPDATE SET state='pending',version=excluded.version
 WHERE smart_jobs.state='missing' OR smart_jobs.version<>excluded.version`

const frameSmartJobs = smartSubmission + smartSubmissionConditions
const previewSmartJobs = smartSubmission + cacheAnalysisOnly + smartSubmissionConditions

func (c *catalog) ack(ctx context.Context, r *http.Request) (any, error) {
	if r.Header.Get("Content-Type") != "application/json" {
		return nil, badQuery
	}
	var done []receipt
	d := json.NewDecoder(http.MaxBytesReader(nil, r.Body, 32768))
	d.DisallowUnknownFields()
	if d.Decode(&done) != nil || len(done) < 1 || len(done) > 500 || d.Decode(&struct{}{}) != io.EOF {
		return nil, badQuery
	}
	tx, err := c.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	for _, v := range done {
		// A foreground preview can repopulate a key after LRU eviction.
		// It has no warmer receipt ID and cannot acknowledge a different job.
		if v.State == "cached" && v.ID == 0 && previewKey.MatchString(v.Key) {
			_, err = tx.ExecContext(ctx, previewSmartJobs, v.Key, v.Key)
			if err != nil {
				return nil, err
			}
			continue
		}
		if v.ID <= 0 || v.Key != "" {
			return nil, badQuery
		}
		switch v.State {
		case "frame_sent":
			// A successful frame POST has already consumed the job atomically.
			continue
		case "frame_failed":
			// A pause rejects frame uploads already in flight. Keep those
			// receipts waiting for resume, using the transaction's settings.
			var paused bool
			if err = tx.QueryRowContext(ctx, "SELECT json_extract(data,'$.paused') FROM smart_config WHERE id=1").Scan(&paused); err != nil {
				return nil, err
			}
			if paused {
				continue
			}
			err = receiveOriginal(ctx, tx, v.ID, "", "fallback")
			if errors.Is(err, sql.ErrNoRows) {
				err = nil
			}
		case "removed":
			_, err = tx.ExecContext(ctx, "DELETE FROM previews WHERE id=? AND state='remove'", v.ID)
		case "ready":
			_, err = tx.ExecContext(ctx, "UPDATE previews SET state='ready',due=0 WHERE id=? AND state IN ('new','retry')", v.ID)
			if err == nil {
				_, err = tx.ExecContext(ctx, `INSERT INTO smart_jobs(thumb,module,version,state)
 SELECT key,module,version,'pending' FROM previews CROSS JOIN smart_modules WHERE id=? AND state='ready' AND active=1`+cacheAnalysisOnly+`
 AND NOT EXISTS(SELECT 1 FROM smart_config WHERE id=1 AND json_extract(data,'$.manual_only'))
 AND EXISTS(SELECT 1 FROM files WHERE thumb<>'' AND thumb=key AND kind='photo')
 ON CONFLICT(thumb,module) DO UPDATE SET state='pending',version=excluded.version
 WHERE smart_jobs.state='missing' OR smart_jobs.version<>excluded.version`, v.ID)
			}
		case "retry":
			_, err = tx.ExecContext(ctx, "UPDATE previews SET state='retry',due=? WHERE id=? AND state IN ('new','retry')", time.Now().Add(24*time.Hour).UnixMilli(), v.ID)
		case "missing":
			_, err = tx.ExecContext(ctx, "UPDATE previews SET state='new',due=0 WHERE id=? AND state='ready'", v.ID)
		default:
			return nil, badQuery
		}
		if err != nil {
			return nil, err
		}
	}
	if err = tx.Commit(); err == nil {
		wake(c.smart.wake)
		for _, v := range done {
			if v.State == "missing" {
				wake(c.notice)
				break
			}
		}
	}
	return struct{}{}, err
}

// Bound a single blocked path's impact on unrelated notifications.
func (c *catalog) postpone(ctx context.Context, j dirtyPath) error {
	_, err := c.db.ExecContext(ctx, "UPDATE dirty SET due=? WHERE id=?", time.Now().Add(30*time.Second).UnixMilli(), j.id)
	return err
}

func (c *catalog) nextDue(ctx context.Context) (time.Duration, error) {
	var ms int64
	err := c.db.QueryRowContext(ctx, "SELECT due FROM dirty ORDER BY due LIMIT 1").Scan(&ms)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	return max(time.Millisecond, time.Until(time.UnixMilli(ms))), nil
}
