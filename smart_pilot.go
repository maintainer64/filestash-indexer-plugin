package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"image/jpeg"
	"io"
	"os"
	"slices"
	"strings"
	"time"
)

// Aggregate-only benchmark. The production DB is opened read-only, and
// vectors, labels, group assignments and cache keys never leave memory.
type pilotReport struct {
	Photos          int              `json:"photos"`
	Missing         int              `json:"missing"`
	Faces           int              `json:"faces"`
	Grouped         int              `json:"people_with_multiple_photos"`
	PhotosWithFaces int              `json:"photos_with_faces"`
	Objects         int              `json:"photos_with_objects"`
	Scenes          int              `json:"photos_with_scenes"`
	Elapsed         int64            `json:"elapsed_ms"`
	First           int64            `json:"first_ms"`
	Median          int64            `json:"median_ms"`
	P95             int64            `json:"p95_ms"`
	ModuleMS        map[string]int64 `json:"module_total_ms"`
}

func smartPilot(ctx context.Context, args []string, out io.Writer) error {
	const usage = "smart-pilot --state ABS --cache ABS --models ABS --limit 1..500"
	fs := flag.NewFlagSet("smart-pilot", flag.ContinueOnError)
	state := fs.String("state", "", "read-only catalog directory")
	cache := fs.String("cache", "", "private thumbnail cache")
	models := fs.String("models", "", "directory with approved models")
	limit := fs.Int("limit", 0, "maximum sample count")
	if fs.Parse(args) != nil || fs.NArg() != 0 || *limit < 1 || *limit > 500 || !privateSmartDir(*state) || !privateSmartDir(*cache) || !privateSmartDir(*models) {
		return errors.New(usage)
	}
	if err := checkCatalogPaths(*state); err != nil {
		return err
	}
	dsn := strings.Replace(catalogDSN(*state, false), "mode=rw&", "mode=ro&", 1)
	db, err := sql.Open("sqlite", dsn+"&_pragma=query_only(1)")
	if err != nil {
		return err
	}
	defer db.Close()
	rows, err := db.QueryContext(ctx, `SELECT DISTINCT thumb FROM files WHERE thumb<>'' AND kind='photo' AND
 EXISTS(SELECT 1 FROM previews WHERE key=files.thumb AND state='ready') ORDER BY thumb LIMIT ?`, *limit)
	if err != nil {
		return err
	}
	defer rows.Close()
	var keys []string
	for rows.Next() {
		var key string
		if err = rows.Scan(&key); err != nil {
			return err
		}
		keys = append(keys, key)
	}
	if err = rows.Err(); err != nil {
		return err
	}
	root, err := os.OpenRoot(*cache)
	if err != nil {
		return err
	}
	defer root.Close()
	backgroundPriority()
	report, err := runPilot(ctx, root, keys, newSmartEngine(*models))
	if err != nil {
		return err
	}
	if err = json.NewEncoder(out).Encode(report); err != nil {
		return err
	}
	if report.Photos == 0 {
		return errors.New("no usable cached photos")
	}
	return nil
}

func runPilot(ctx context.Context, root *os.Root, keys []string, e *smartEngine) (pilotReport, error) {
	report := pilotReport{ModuleMS: map[string]int64{}}
	defer e.close()
	tmp, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		return report, err
	}
	defer tmp.Close()
	tmp.SetMaxOpenConns(1)
	c := catalog{db: tmp}
	if _, err = tmp.Exec("CREATE TABLE dirty(path TEXT,tree INTEGER); CREATE TABLE previews(key TEXT,state TEXT)"); err != nil {
		return report, err
	}
	if err = c.initSmart(); err != nil {
		return report, err
	}
	if err = c.initPeople(); err != nil {
		return report, err
	}
	start := time.Now()
	var times []int64
	for _, key := range keys {
		if err = ctx.Err(); err != nil {
			return report, err
		}
		before := time.Now()
		raw, err := readSmartThumb(root, key)
		if err != nil {
			report.Missing++
			continue
		}
		img, err := jpeg.Decode(bytes.NewReader(raw))
		if err != nil {
			report.Missing++
			continue
		}
		pic := smartPixels(img)
		for _, m := range []string{"similar", "faces", "objects", "semantic"} {
			at := time.Now()
			r, err := e.analyze(pic, m)
			if err != nil {
				return report, fmt.Errorf("%s: %w", m, err)
			}
			report.ModuleMS[m] += time.Since(at).Microseconds()
			if len(r.faces) > 0 {
				tx, err := tmp.BeginTx(ctx, nil)
				if err != nil {
					return report, err
				}
				if err = storeFaces(ctx, tx, key, r.faces); err != nil {
					tx.Rollback()
					return report, err
				}
				if err = tx.Commit(); err != nil {
					return report, err
				}
				report.Faces += len(r.faces)
				report.PhotosWithFaces++
			}
			if len(r.tags) > 0 {
				if m == "objects" {
					report.Objects++
				} else {
					report.Scenes++
				}
			}
		}
		report.Photos++
		times = append(times, time.Since(before).Milliseconds())
	}
	if len(times) > 0 {
		report.First = times[0]
		slices.Sort(times)
		report.Median = times[len(times)/2]
		report.P95 = times[len(times)*95/100]
	}
	report.Elapsed = time.Since(start).Milliseconds()
	for m, t := range report.ModuleMS {
		report.ModuleMS[m] = t / 1000
	}
	err = tmp.QueryRow("SELECT count(*) FROM (SELECT person FROM smart_faces GROUP BY person HAVING count(*)>1)").Scan(&report.Grouped)
	return report, err
}
