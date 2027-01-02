package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"log"
	"net/http"
)

func (c *catalog) initExif() error {
	// A thumbnail key identifies a particular file version and may be shared
	// by hard links. Remove metadata on the last unlink, never on cache eviction.
	_, err := c.db.Exec(`
 CREATE TABLE IF NOT EXISTS smart_exif(
   thumb TEXT PRIMARY KEY, version INTEGER NOT NULL DEFAULT 1,
   taken TEXT NOT NULL DEFAULT '', camera TEXT NOT NULL DEFAULT '',
   lat REAL, lon REAL, altitude REAL, city TEXT NOT NULL DEFAULT '',
   country TEXT NOT NULL DEFAULT '', city_aliases TEXT NOT NULL DEFAULT '',
   located INTEGER NOT NULL DEFAULT 0);
 CREATE INDEX IF NOT EXISTS smart_location_pending ON smart_exif(thumb)
   WHERE located=0 AND lat IS NOT NULL AND lon IS NOT NULL;
 CREATE TRIGGER IF NOT EXISTS smart_exif_expire AFTER UPDATE OF state ON previews
   WHEN NEW.state='remove'
   BEGIN DELETE FROM smart_exif WHERE thumb=NEW.key; END;
 CREATE TRIGGER IF NOT EXISTS smart_exif_expire_after_clear AFTER INSERT ON previews
   WHEN NEW.state='remove'
   BEGIN DELETE FROM smart_exif WHERE thumb=NEW.key; END;`)
	return err
}

func (c *catalog) exifAPI(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost || len(r.Header.Values("Origin")) != 0 ||
		r.URL.RawQuery != "" || r.Header.Get("Content-Type") != "application/json" {
		http.Error(w, "invalid metadata request", http.StatusBadRequest)
		return
	}
	var p exifPhoto
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
	d.DisallowUnknownFields()
	if d.Decode(&p) != nil || d.Decode(&struct{}{}) != io.EOF || !previewKey.MatchString(p.Thumb) || !p.valid() {
		http.Error(w, "invalid metadata", http.StatusBadRequest)
		return
	}
	if err := c.storeExif(r.Context(), p); err == sql.ErrNoRows {
		// A foreground request can outrun the file watcher's settle time.
		http.Error(w, "version not indexed", http.StatusConflict)
		return
	} else if err != nil {
		http.Error(w, "metadata unavailable", http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = io.WriteString(w, "{}")
}

func (c *catalog) storeExif(ctx context.Context, p exifPhoto) error {
	cfg := c.smartSettings()
	if !cfg.EXIF {
		return nil
	}
	var city cityRecord
	located := false
	if !cfg.Places {
		p.Lat, p.Lon, p.Altitude = nil, nil, nil
	} else if p.Lat != nil && p.Lon != nil {
		if grid := c.exifGrid(ctx, false); grid != nil {
			city = grid.nearest(*p.Lat, *p.Lon)
			located = true
		}
	}
	// A setting can change while the local dictionary is loading.
	c.smart.mu.Lock()
	defer c.smart.mu.Unlock()
	if cfg := c.smartSettings(); !cfg.EXIF {
		return nil
	} else if !cfg.Places {
		p.Lat, p.Lon, p.Altitude = nil, nil, nil
		city, located = cityRecord{}, false
	}
	// Receipts may arrive before the thumbnail acknowledgement. Check the
	// current catalog mapping atomically; stale keys cannot resurrect rows.
	res, err := c.db.ExecContext(ctx, `INSERT INTO smart_exif
 (thumb,version,taken,camera,lat,lon,altitude,city,country,city_aliases,located)
 SELECT ?,?,?,?,?,?,?,?,?,?,? WHERE EXISTS (
 SELECT 1 FROM files f WHERE f.kind='photo' AND f.thumb=? AND `+cleanSmart("f")+`)
 ON CONFLICT(thumb) DO UPDATE SET version=excluded.version,taken=excluded.taken,camera=excluded.camera,
 lat=excluded.lat,lon=excluded.lon,altitude=excluded.altitude,city=excluded.city,country=excluded.country,
 city_aliases=excluded.city_aliases,located=excluded.located
 WHERE excluded.version>smart_exif.version OR (excluded.version=smart_exif.version
 AND smart_exif.lat IS NULL AND excluded.lat IS NOT NULL)`,
		p.Thumb, p.Version, p.Taken, p.Camera, p.Lat, p.Lon, p.Altitude, city.name, city.country, city.aliases, located, p.Thumb)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n != 0 {
		return err
	}
	// A replay of a completed receipt is a successful no-op.
	var exists int
	return c.db.QueryRowContext(ctx, "SELECT 1 FROM smart_exif WHERE thumb=?", p.Thumb).Scan(&exists)
}

// Reconcile cached coordinates after installation even if the original and
// thumbnail are offline. No timer, file traversal or calls to the Internet.
func (c *catalog) fillExifCities(ctx context.Context) {
	c.geo.filling.Lock()
	defer c.geo.filling.Unlock()
	if s := c.smartSettings(); !s.EXIF || !s.Places {
		return
	}
	grid := c.exifGrid(ctx, true)
	if grid == nil {
		return
	}
	for ctx.Err() == nil {
		if s := c.smartSettings(); !s.EXIF || !s.Places {
			return
		}
		done, err := c.fillExifBatch(ctx, grid)
		if err != nil && ctx.Err() == nil {
			log.Print("could not finish local city lookup")
		}
		if done || err != nil {
			return
		}
	}
}

func (c *catalog) fillExifBatch(ctx context.Context, grid cityGrid) (bool, error) {
	type item struct {
		key      string
		lat, lon float64
		city     cityRecord
	}
	const limit = 64
	rows, err := c.db.QueryContext(ctx, `SELECT thumb,lat,lon FROM smart_exif
 WHERE located=0 AND lat IS NOT NULL AND lon IS NOT NULL LIMIT ?`, limit)
	if err != nil {
		return false, err
	}
	var batch []item
	for rows.Next() {
		var b item
		if err := rows.Scan(&b.key, &b.lat, &b.lon); err != nil {
			rows.Close()
			return false, err
		}
		batch = append(batch, b)
	}
	if err = rows.Err(); err != nil || len(batch) == 0 {
		return true, err
	}
	for i, b := range batch {
		batch[i].city = grid.nearest(b.lat, b.lon)
	}
	tx, err := c.db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	stmt, err := tx.PrepareContext(ctx, `UPDATE smart_exif SET city=?,country=?,city_aliases=?,located=1
 WHERE thumb=? AND located=0 AND lat=? AND lon=?`)
	if err != nil {
		return false, err
	}
	defer stmt.Close()
	for _, b := range batch {
		if _, err = stmt.ExecContext(ctx, b.city.name, b.city.country, b.city.aliases, b.key, b.lat, b.lon); err != nil {
			return false, err
		}
	}
	return len(batch) < limit, tx.Commit()
}
