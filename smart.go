package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"runtime"
	"sync"
	"sync/atomic"
	"time"
)

type smartConfig struct {
	EXIF           bool `json:"exif"`
	Places         bool `json:"places"`
	Faces          bool `json:"faces"`
	Description    bool `json:"description"`
	Similar        bool `json:"similar"`
	Paused         bool `json:"paused"`
	ManualOnly     bool `json:"manual_only"`
	HighResolution bool `json:"high_resolution"`
	PauseBusy      bool `json:"pause_busy"`
	IntervalMS     int  `json:"interval_ms"`
	IdleMinutes    int  `json:"idle_minutes"`
}

func (s smartConfig) enabled() bool {
	return s.EXIF || s.Faces || s.Description || s.Similar
}
func (s smartConfig) valid() bool {
	return s.IntervalMS >= 250 && s.IntervalMS <= 60000 && s.IdleMinutes >= 1 && s.IdleMinutes <= 60 && (!s.Places || s.EXIF)
}
func (s smartConfig) active(m string) bool {
	switch m {
	case "faces":
		return s.Faces
	case "description":
		return s.Description
	case "similar":
		return s.Similar
	}
	return false
}

type smartState struct {
	faceIndex           faceIndex
	frames              []analysisFrame
	current             atomic.Pointer[smartConfig]
	mu                  sync.Mutex
	cache               *os.Root
	wake                chan struct{}
	installing, failure string
	ctx                 context.Context
	wg                  sync.WaitGroup
	busyUntil           atomic.Int64
	requests            chan textRequest
}

func (c *catalog) smartSettings() smartConfig {
	if p := c.smart.current.Load(); p != nil {
		return *p
	}
	return smartConfig{IntervalMS: 2000, IdleMinutes: 5, PauseBusy: true}
}

// Only an acknowledgement for a newly available cache key creates work.
// A receipt is durable across restarts, and independent of the preview LRU.
func (c *catalog) initSmart() error {
	c.smart.wake = make(chan struct{}, 1)
	c.smart.requests = make(chan textRequest, 1)
	_, err := c.db.Exec(`
 CREATE INDEX IF NOT EXISTS smart_dirty_tree ON dirty(path) WHERE tree=1;
 CREATE TABLE IF NOT EXISTS smart_config (id INTEGER PRIMARY KEY CHECK(id=1), data TEXT NOT NULL);
 CREATE TABLE IF NOT EXISTS smart_modules(module TEXT PRIMARY KEY,version TEXT NOT NULL,active INTEGER NOT NULL);
 -- Disable v0.6 tag jobs, including jobs pending at upgrade. The two
 -- retired tables below remain only for cleanup and rollback compatibility.
 UPDATE smart_modules SET active=0 WHERE module IN ('semantic','objects') AND active<>0;
 CREATE TABLE IF NOT EXISTS smart_jobs(thumb TEXT NOT NULL,module TEXT NOT NULL,version TEXT NOT NULL,
 state TEXT NOT NULL CHECK(state IN ('pending','done','missing','failed')), PRIMARY KEY(thumb,module));
 CREATE INDEX IF NOT EXISTS smart_due ON smart_jobs(state,module,thumb);
 CREATE TABLE IF NOT EXISTS smart_people(id INTEGER PRIMARY KEY AUTOINCREMENT,name TEXT NOT NULL DEFAULT '',ignored INTEGER NOT NULL DEFAULT 0);
 CREATE TABLE IF NOT EXISTS smart_faces(thumb TEXT NOT NULL,n INTEGER NOT NULL,person INTEGER NOT NULL,vector BLOB NOT NULL,PRIMARY KEY(thumb,n));
 CREATE INDEX IF NOT EXISTS smart_person ON smart_faces(person,thumb);
 CREATE TABLE IF NOT EXISTS smart_tags(thumb TEXT NOT NULL,module TEXT NOT NULL,tag TEXT NOT NULL,score REAL NOT NULL,PRIMARY KEY(thumb,module,tag));
 CREATE INDEX IF NOT EXISTS smart_tag ON smart_tags(tag,thumb);
 CREATE TABLE IF NOT EXISTS smart_hash(thumb TEXT PRIMARY KEY,hash INTEGER NOT NULL);
 CREATE TABLE IF NOT EXISTS search_vectors(thumb TEXT PRIMARY KEY, vector BLOB NOT NULL);
 CREATE TRIGGER IF NOT EXISTS search_vector_removed AFTER DELETE ON smart_jobs WHEN OLD.module='description' BEGIN
 DELETE FROM search_vectors WHERE thumb=OLD.thumb; END;
 CREATE TABLE IF NOT EXISTS smart_vectors(thumb TEXT PRIMARY KEY,vector BLOB NOT NULL);
 CREATE TRIGGER IF NOT EXISTS smart_removed AFTER INSERT ON previews WHEN NEW.state='remove' BEGIN
 DELETE FROM smart_jobs WHERE thumb=NEW.key; DELETE FROM smart_tags WHERE thumb=NEW.key;
 DELETE FROM smart_hash WHERE thumb=NEW.key; DELETE FROM smart_vectors WHERE thumb=NEW.key;
 DELETE FROM smart_faces WHERE thumb=NEW.key;
 END;
 CREATE TRIGGER IF NOT EXISTS smart_removed_update AFTER UPDATE OF state ON previews WHEN NEW.state='remove' BEGIN
 DELETE FROM smart_jobs WHERE thumb=NEW.key; DELETE FROM smart_tags WHERE thumb=NEW.key;
 DELETE FROM smart_hash WHERE thumb=NEW.key; DELETE FROM smart_vectors WHERE thumb=NEW.key;
 DELETE FROM smart_faces WHERE thumb=NEW.key;
 END;` + originalSchema)
	if err != nil {
		return err
	}
	var raw string
	cfg := c.smartSettings()
	if err = c.db.QueryRow("SELECT data FROM smart_config WHERE id=1").Scan(&raw); err == nil {
		if json.Unmarshal([]byte(raw), &cfg) != nil || !cfg.valid() {
			return errors.New("invalid smart settings")
		}
	} else if err != sql.ErrNoRows {
		return err
	}
	return c.setSmartSettings(cfg)
}

var smartVersions = map[string]string{"description": "siglip2-b16-224-8bit-1", "faces": "buffalo-l-scrfd-r50-1", "similar": "phash-1"}

func (c *catalog) setSmartSettings(cfg smartConfig) error {
	if !cfg.valid() {
		return badQuery
	}
	c.smart.mu.Lock()
	defer c.smart.mu.Unlock()
	tx, err := c.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	raw, _ := json.Marshal(cfg)
	_, err = tx.Exec("INSERT INTO smart_config VALUES(1,?) ON CONFLICT(id) DO UPDATE SET data=excluded.data WHERE data<>excluded.data", string(raw))
	if err != nil {
		return err
	}
	// AuraFace and Buffalo both output 512 floats, but in unrelated spaces.
	// Preserve old labels and boxes while excluding pre-upgrade exemplars from
	// all nearest-neighbor and merge comparisons. A new catalog has no rows.
	if _, err = tx.Exec(`UPDATE smart_faces SET vector=CAST(x'41555241' || vector AS BLOB)
 WHERE length(vector)=2048 AND EXISTS(
 SELECT 1 FROM smart_modules WHERE module='faces' AND version LIKE 'yunet%auraface%')`); err != nil {
		return err
	}
	for m, ver := range smartVersions {
		_, err = tx.Exec(`INSERT INTO smart_modules VALUES(?,?,?) ON CONFLICT(module) DO UPDATE SET version=excluded.version,active=excluded.active WHERE version<>excluded.version OR active<>excluded.active`, m, ver, cfg.active(m))
		if err != nil {
			return err
		}
		if cfg.active(m) {
			// In manual mode only resume work the owner already queued.
			// A stale pending job cannot commit a result under the new version.
			if _, err = tx.Exec(`UPDATE smart_jobs SET state=CASE
 WHEN ? AND module IN ('description','faces') AND state<>'pending' THEN 'missing'
 ELSE 'pending' END,version=? WHERE module=? AND version<>? AND (NOT ? OR state='pending')`, cfg.HighResolution, ver, m, ver, cfg.ManualOnly); err != nil {
				return err
			}
		}
	}
	if cfg.HighResolution {
		// A previous cache-only job is not permission to read an original.
		_, err = tx.Exec(`UPDATE smart_jobs SET state='missing' WHERE module IN ('faces','description') AND state='pending'
 AND NOT EXISTS(SELECT 1 FROM smart_originals o WHERE o.thumb=smart_jobs.thumb AND o.state IN ('waiting','received'))`)
		if err != nil {
			return err
		}
	}
	if err = tx.Commit(); err == nil {
		old := c.smartSettings()
		c.smart.current.Store(&cfg)
		if !cfg.canAnalyzeFrames() {
			c.smart.frames = nil
		}
		if old.Places && !cfg.Places {
			c.clearCities()
		}
		wake(c.smart.wake)
		if old != cfg {
			wake(c.notice)
		}
		if old.EXIF != cfg.EXIF || old.Places != cfg.Places {
			if cfg.Places && c.smart.ctx != nil {
				ctx := c.smart.ctx
				c.smart.wg.Go(func() { c.fillExifCities(ctx) })
			}
		}
	}
	return err
}

type smartStatus struct {
	Originals  originalProgress `json:"originals"`
	Inference  bool             `json:"inference"`
	Cache      bool             `json:"cache"`
	Config     smartConfig      `json:"config"`
	Ready      map[string]bool  `json:"ready"`
	Processed  int              `json:"processed"`
	Pending    int              `json:"pending"`
	Failed     int              `json:"failed"`
	Missing    int              `json:"missing"`
	Error      string           `json:"error,omitempty"`
	Installing string           `json:"installing,omitempty"`
}

func (c *catalog) smartStatus(ctx context.Context) (smartStatus, error) {
	c.smart.mu.Lock()
	s := smartStatus{Config: c.smartSettings(), Installing: c.smart.installing, Error: c.smart.failure}
	c.smart.mu.Unlock()
	s.Inference = runtime.GOOS == "windows" && runtime.GOARCH == "amd64"
	s.Cache = c.smart.cache != nil
	s.Ready = smartReady(c.smartDir)
	if c.smart.cache == nil && (s.Config.Faces || s.Config.Description || s.Config.Similar) {
		s.Error = "cache not configured (--smart-cache)"
	}
	err := c.db.QueryRowContext(ctx, `SELECT count(*) FILTER(WHERE n=0),count(*) FILTER(WHERE n=3),count(*) FILTER(WHERE n=2),count(*) FILTER(WHERE n=1)
 FROM (SELECT thumb,max(CASE state WHEN 'pending' THEN 3 WHEN 'failed' THEN 2 WHEN 'missing' THEN 1 ELSE 0 END) n
 FROM smart_jobs JOIN smart_modules USING(module) WHERE active=1 GROUP BY thumb)`).Scan(&s.Processed, &s.Pending, &s.Failed, &s.Missing)
	if err == nil {
		err = c.originalProgress(ctx, &s.Originals)
	}
	return s, err
}
func strictSmart(r *http.Request, v any) bool {
	d := json.NewDecoder(r.Body)
	d.DisallowUnknownFields()
	return d.Decode(v) == nil && d.Decode(&struct{}{}) == io.EOF
}

func (c *catalog) smartAdmin(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var err error
	if r.Method == "POST" {
		var in struct {
			Action string       `json:"action"`
			Module string       `json:"module"`
			Config *smartConfig `json:"config"`
		}
		if !strictSmart(r, &in) || (in.Action == "") != (in.Config != nil) || (in.Action != "install" && in.Module != "") {
			w.WriteHeader(400)
			return
		}
		switch in.Action {
		case "":
			err = c.setSmartSettings(*in.Config)
		case "sample_originals", "backfill_originals":
			err = c.queueOriginals(ctx, in.Action == "sample_originals")
		case "cancel_originals":
			err = c.cancelOriginals(ctx)
			wake(c.notice)
		case "sample":
			err = c.smartSample(ctx)
		case "backfill":
			err = c.smartBackfill(ctx)
		case "retry":
			c.smart.mu.Lock()
			c.smart.failure = ""
			c.smart.mu.Unlock()
			err = c.retryAnalysis(ctx)
		case "install":
			err = c.installSmart(in.Module)
		default:
			err = badQuery
		}
		if err == badQuery {
			w.WriteHeader(400)
			return
		}
		if err != nil {
			w.WriteHeader(409)
			return
		}
		wake(c.smart.wake)
	}
	s, err := c.smartStatus(ctx)
	if err != nil {
		w.WriteHeader(503)
		return
	}
	_ = json.NewEncoder(w).Encode(s)
}

func (c *catalog) startSmart(parent context.Context) func() {
	ctx, cancel := context.WithCancel(parent)
	s := &c.smart
	s.mu.Lock()
	s.ctx = ctx
	s.wg.Go(func() { c.fillExifCities(ctx) })
	if s.cache != nil {
		s.wg.Go(func() { c.smartWorker(ctx) })
	}
	s.mu.Unlock()
	return func() { s.mu.Lock(); s.ctx = nil; cancel(); s.mu.Unlock(); s.wg.Wait() }
}

func (c *catalog) smartWorker(ctx context.Context) {
	engine := newSmartEngine(c.smartDir)
	defer engine.close()
	var last time.Time
	var throttle time.Time
	var previous string
	var embedding []byte
	for ctx.Err() == nil {
		cfg := c.smartSettings()
		if !cfg.Description || (!last.IsZero() && time.Since(last) >= time.Duration(cfg.IdleMinutes)*time.Minute) {
			previous, embedding = "", nil
		}
		if !last.IsZero() && time.Since(last) >= time.Duration(cfg.IdleMinutes)*time.Minute {
			engine.close()
			c.smart.faceIndex = faceIndex{}
			last = time.Time{}
		}
		var delay time.Duration
		switch {
		case cfg.Paused || !(cfg.Faces || cfg.Description || cfg.Similar):
			previous, embedding = "", nil
			engine.close()
			c.smart.faceIndex = faceIndex{}
			last = time.Time{}
		case time.Now().Before(throttle):
			delay = max(time.Millisecond, time.Until(throttle))
		case cfg.PauseBusy && (time.Now().UnixMilli() < c.smart.busyUntil.Load() || engine.busy()):
			delay = 5 * time.Second
		default:
			worked, err := c.nextSmart(ctx, engine)
			if err != nil {
				delay = 10 * time.Second
			}
			if worked {
				last = time.Now()
				throttle = last.Add(time.Duration(cfg.IntervalMS) * time.Millisecond)
				if err == nil {
					continue
				}
			}
		}
		if delay == 0 && !last.IsZero() {
			delay = max(time.Millisecond, time.Until(last.Add(time.Duration(cfg.IdleMinutes)*time.Minute)))
		}
		var timer <-chan time.Time
		if delay > 0 {
			timer = time.After(delay)
		}
		select {
		case <-ctx.Done():
			return
		case req := <-c.smart.requests:
			if req.ctx.Err() != nil || !c.smartSettings().Description {
				req.reply <- nil
				continue
			}
			if req.text != previous || len(embedding) == 0 {
				v, err := engine.encodeSearchText(req.text)
				last = time.Now()
				if err != nil || len(v) != textOutputSize {
					c.smart.mu.Lock()
					c.smart.failure = "description: text encoder failed"
					c.smart.mu.Unlock()
					req.reply <- nil
					continue
				}
				previous, embedding = req.text, packVector(v)
			}
			req.reply <- embedding
		case <-c.smart.wake:
		case <-timer:
		}
	}
}

func (c *catalog) nextSmart(ctx context.Context, e *smartEngine) (worked bool, runErr error) {
	var key string
	var modules []string
	ready := smartReady(c.smartDir)
	frame := c.popFrame()
	key = frame.key
	// Keep a recovery path until all requested original-only modules have
	// recorded a terminal state. A cancelled process recovers at startup.
	unsettled := frame.key != ""
	if unsettled {
		defer func() {
			if unsettled && ctx.Err() == nil {
				c.recoverOriginal(ctx, frame.key, runErr)
			}
		}()
	}
	if key == "" {
		for m, ok := range ready {
			cfg := c.smartSettings()
			if !ok || !cfg.active(m) || (cfg.HighResolution && m != "similar") {
				continue
			}
			var candidate string
			err := c.db.QueryRowContext(ctx, "SELECT thumb FROM smart_jobs WHERE state='pending' AND module=? ORDER BY thumb LIMIT 1", m).Scan(&candidate)
			if err != nil && err != sql.ErrNoRows {
				return false, err
			}
			if candidate != "" && (key == "" || candidate < key) {
				key = candidate
			}
		}
		if key == "" {
			return false, nil
		}
	}
	rows, err := c.db.QueryContext(ctx, "SELECT module FROM smart_jobs WHERE thumb=? AND state='pending'", key)
	if err != nil {
		return false, err
	}
	unavailable := false
	for rows.Next() {
		var m string
		if err = rows.Scan(&m); err != nil {
			rows.Close()
			return false, err
		}
		cfg := c.smartSettings()
		if ready[m] && cfg.active(m) && (frame.key != "" || !cfg.HighResolution || m == "similar") {
			modules = append(modules, m)
		} else if m != "similar" {
			unavailable = true
		}
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return false, err
	}
	if len(modules) == 0 {
		return true, nil
	}
	pic, thumb := c.analysisInputs(key, frame.data, modules)
	for _, m := range modules {
		cfg := c.smartSettings()
		if cfg.Paused || ctx.Err() != nil {
			return true, nil
		}
		if !cfg.active(m) || (cfg.HighResolution && m != "similar" && frame.key == "") {
			if m != "similar" {
				unavailable = true
			}
			continue
		}
		state := "done"
		var out smartResult
		input := pic
		if m == "similar" {
			input = thumb
		}
		if input == nil {
			state = "missing"
		} else if out, err = e.analyze(input, m); err != nil {
			state = "failed"
			c.smart.mu.Lock()
			c.smart.failure = m + ": analysis failed"
			c.smart.mu.Unlock()
		}
		if err = c.storeSmart(ctx, key, m, state, out); err != nil {
			return false, err
		}
	}
	unsettled = unsettled && unavailable
	return true, nil
}

func (c *catalog) storeSmart(ctx context.Context, key, m, state string, r smartResult) error {
	tx, err := c.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.ExecContext(ctx, `UPDATE smart_jobs SET state=? WHERE thumb=? AND module=? AND state='pending' AND version=?
 AND EXISTS(SELECT 1 FROM smart_modules WHERE module=? AND active=1)
 AND EXISTS(SELECT 1 FROM files WHERE thumb<>'' AND thumb=? AND kind='photo')`, state, key, m, smartVersions[m], m, key)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil
	}
	if state == "done" {
		switch m {
		case "faces":
			err = c.smart.faceIndex.store(ctx, tx, key, r.faces)
			if err == nil {
				err = storeFaceBoxes(ctx, tx, key, r.boxes)
			}
		case "description":
			if len(r.vector) != textOutputSize {
				return errors.New("invalid image vector")
			}
			_, err = tx.ExecContext(ctx, "INSERT OR REPLACE INTO search_vectors VALUES(?,?)", key, packVector(r.vector))
		case "similar":
			_, err = tx.ExecContext(ctx, "INSERT OR REPLACE INTO smart_hash VALUES(?,?)", key, r.hash)
		}
		if err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (c *catalog) placesAdmin(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", "GET")
		w.WriteHeader(405)
		return
	}
	if cfg := c.smartSettings(); !cfg.EXIF || !cfg.Places {
		w.WriteHeader(403)
		return
	}
	type place struct {
		City    string `json:"city"`
		Country string `json:"country"`
		Count   int    `json:"count"`
	}
	places := []place{}
	// A Live Photo has a still and a MOV. Only the still carries this record.
	rows, err := c.db.QueryContext(r.Context(), `SELECT e.city,e.country,count(*) FROM files f JOIN smart_exif e ON e.thumb=f.thumb
 WHERE f.kind='photo' AND e.city<>'' AND `+cleanSmart("f")+` GROUP BY e.country,e.city ORDER BY count(*) DESC,e.country,e.city LIMIT 1001`)
	if err != nil {
		w.WriteHeader(503)
		return
	}
	defer rows.Close()
	for rows.Next() {
		var p place
		if err = rows.Scan(&p.City, &p.Country, &p.Count); err != nil {
			w.WriteHeader(503)
			return
		}
		places = append(places, p)
	}
	if rows.Err() != nil {
		w.WriteHeader(503)
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"places": places[:min(len(places), 1000)], "truncated": len(places) > 1000})
}

// Manual operation only. The portable 'previews' command writes a private
// cache without changing the catalog. Include its keys alongside receipts
// from the Windows producer. Never ask the producer to regenerate anything.
// Use the same stable ordering as smart-pilot. Limit unique thumbnails before
// joining modules, so all selected models see the same set. No directory walk.
func (c *catalog) smartSample(ctx context.Context) error {
	if c.smart.cache == nil {
		return errors.New("missing thumbnail cache")
	}
	_, err := c.db.ExecContext(ctx, `WITH sample AS MATERIALIZED (
 SELECT DISTINCT thumb FROM files WHERE thumb<>'' AND kind='photo'
 AND EXISTS(SELECT 1 FROM previews WHERE key=files.thumb AND state='ready')
 ORDER BY thumb LIMIT 500)
 INSERT INTO smart_jobs(thumb,module,version,state)
 SELECT thumb,module,version,'pending' FROM sample CROSS JOIN smart_modules WHERE active=1`+cacheAnalysisOnly+`
 ON CONFLICT(thumb,module) DO UPDATE SET state='pending',version=excluded.version
 WHERE smart_jobs.state='missing' OR smart_jobs.version<>excluded.version`)
	return err
}

func (c *catalog) smartBackfill(ctx context.Context) error {
	if c.smart.cache == nil {
		return errors.New("missing thumbnail cache")
	}
	dir, err := c.smart.cache.Open(".")
	if err != nil {
		return err
	}
	defer dir.Close()
	var keys []string
	for {
		names, e := dir.Readdirnames(1024)
		if e != nil && e != io.EOF {
			return e
		}
		for _, name := range names {
			if previewKey.MatchString(name) {
				keys = append(keys, name)
			}
		}
		if e == io.EOF {
			break
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
	}
	raw, err := json.Marshal(keys)
	if err != nil {
		return err
	}
	_, err = c.db.ExecContext(ctx, `WITH available(key) AS (
 SELECT key FROM previews WHERE state='ready' UNION SELECT value FROM json_each(?) WHERE type='text')
 INSERT INTO smart_jobs(thumb,module,version,state)
 SELECT key,module,version,'pending' FROM available CROSS JOIN smart_modules
 WHERE active=1`+cacheAnalysisOnly+` AND EXISTS(SELECT 1 FROM files WHERE thumb<>'' AND thumb=key AND kind='photo')
 ON CONFLICT(thumb,module) DO UPDATE SET state='pending',version=excluded.version WHERE smart_jobs.state='missing' OR smart_jobs.version<>excluded.version`, string(raw))
	return err
}
