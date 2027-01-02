package main

import (
	"cmp"
	"context"
	"encoding/json"
	"maps"
	"slices"
	"strings"
)

// A nil old map applies a batch after the first complete traversal.
func (c *catalog) publish(ctx context.Context, files []file, old map[string]file, s stats, done ...dirtyPath) error {
	c.settings.mu.RLock()
	defer c.settings.mu.RUnlock()
	tx, e := c.db.BeginTx(ctx, nil)
	if e != nil {
		return e
	}
	defer tx.Rollback()
	put, e := tx.PrepareContext(ctx, "INSERT OR REPLACE INTO files(path,folded,kind,size,created,modified,stamp,digest,duplicate,thumb) VALUES(?,?,?,?,?,?,?,?,?,?)")
	if e != nil {
		return e
	}
	defer put.Close()
	live, e := tx.PrepareContext(ctx, queueLive)
	if e != nil {
		return e
	}
	defer live.Close()
	affected := map[string]int64{}
	changed := false
	for _, v := range files {
		prev := old[v.Path]
		delete(old, v.Path)
		if prev == v {
			continue
		}
		changed = true
		if v.Kind == "video" && v.Size > 0 && v.stamp != "" && v.stamp != prev.stamp {
			if _, e = tx.ExecContext(ctx, queueDuration, v.Path, v.stamp); e != nil {
				return e
			}
		}
		if e = putLive(ctx, live, v); e != nil {
			return e
		}
		// A verification-only batch cannot change an already published key.
		if old != nil && v.thumb != prev.thumb {
			if prev.thumb != "" {
				if _, ok := affected[prev.thumb]; !ok {
					affected[prev.thumb] = 0
				}
			}
			if v.thumb != "" {
				affected[v.thumb] = max(affected[v.thumb], v.Created)
			}
		}
		if _, e := put.ExecContext(ctx, v.Path, strings.ToLower(v.Path), v.Kind, v.Size, v.Created, v.Modified, v.stamp, v.digest, v.duplicate, v.thumb); e != nil {
			return e
		}
	}
	for p, prev := range old {
		changed = true
		if prev.thumb != "" {
			if _, ok := affected[prev.thumb]; !ok {
				affected[prev.thumb] = 0
			}
		}
		if _, e := tx.ExecContext(ctx, "DELETE FROM files WHERE path=?", p); e != nil {
			return e
		}
	}
	// Update the queue in the same transaction. A move or a second path
	// referring to the same key must not drop an existing SSD entry.
	// Higher job IDs are served first. Make the initial backlog newest-first too.
	keys := slices.Sorted(maps.Keys(affected))
	slices.SortStableFunc(keys, func(a, b string) int { return cmp.Compare(affected[a], affected[b]) })
	analysis := c.smartSettings()
	for _, key := range keys {
		var linked bool
		var state string
		if e = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM files WHERE thumb<>'' AND thumb=?),
         coalesce((SELECT state FROM previews WHERE key=?),'')`, key, key).Scan(&linked, &state); e != nil {
			return e
		}
		if linked && state != "" && state != "remove" || !linked && state == "remove" {
			continue
		}
		state = "remove"
		if linked {
			state = "new"
		}
		// Allocate a fresh receipt ID for each change of intent. UPSERT
		// also fires the counter triggers on an existing key.
		if _, e = tx.ExecContext(ctx, `INSERT INTO previews(key,state) VALUES(?,?)
 ON CONFLICT(key) DO UPDATE SET id=excluded.id,state=excluded.state,due=0`, key, state); e != nil {
			return e
		}
		// Commit original analysis with the new preview until the producer
		// hands off a frame. No second read if preview generation succeeds.
		if linked && analysis.HighResolution && !analysis.ManualOnly && (analysis.Faces || analysis.Description) {
			if _, e = tx.ExecContext(ctx, automaticOriginal, key); e != nil {
				return e
			}
		}
	}
	for _, j := range done {
		if _, e = tx.ExecContext(ctx, "DELETE FROM dirty WHERE id=?", j.id); e != nil {
			return e
		}
	}
	if !changed && len(done) > 0 {
		return tx.Commit()
	}
	data, e := json.Marshal(s)
	if e != nil {
		return e
	}
	if _, e = tx.ExecContext(ctx, "UPDATE library SET report=? WHERE id=1", string(data)); e != nil {
		return e
	}
	e = tx.Commit()
	if e == nil && len(affected) > 0 {
		wake(c.notice)
	}
	return e
}
