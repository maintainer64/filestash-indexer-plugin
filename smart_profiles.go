package main

import (
	"cmp"
	"context"
	"database/sql"
	"math"
	"slices"
)

// A sample is just a reference to an existing vector. The selected subset is
// the only part read for each recognition. A manual merge keeps the seeds of
// both identities. Indirect automatic matches cannot recruit more people.
const (
	faceViews      = 12
	indirectView   = 0
	supportingView = 1
	seedView       = 2
)

func (c *catalog) initFaceProfiles() error {
	tx, err := c.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var migrate bool
	if err = tx.QueryRow("SELECT NOT EXISTS(SELECT 1 FROM sqlite_schema WHERE type='table' AND name='smart_samples')").Scan(&migrate); err != nil {
		return err
	}
	_, err = tx.Exec(`
 CREATE TABLE IF NOT EXISTS smart_samples(
 person INTEGER NOT NULL,thumb TEXT NOT NULL,role INTEGER NOT NULL,selected INTEGER NOT NULL DEFAULT 0,
 PRIMARY KEY(person,thumb)) WITHOUT ROWID;
 CREATE INDEX IF NOT EXISTS smart_selected ON smart_samples(person,role DESC,thumb) WHERE selected=1;
 CREATE TABLE IF NOT EXISTS smart_refresh(person INTEGER PRIMARY KEY);
 -- Current writers register the sample before writing its vector. Keep
 -- tracking inserts made by older binaries during a rollback.
 CREATE TRIGGER IF NOT EXISTS smart_sample_added AFTER INSERT ON smart_faces
 WHEN length(NEW.vector)=2048 AND NOT EXISTS
   (SELECT 1 FROM smart_samples WHERE person=NEW.person AND thumb=NEW.thumb) BEGIN
   INSERT INTO smart_samples(person,thumb,role) VALUES(NEW.person,NEW.thumb,1);
   INSERT OR IGNORE INTO smart_refresh VALUES(NEW.person);
 END;
 CREATE TRIGGER IF NOT EXISTS smart_sample_replaced AFTER UPDATE OF vector ON smart_faces
 WHEN OLD.vector<>NEW.vector BEGIN
   INSERT OR IGNORE INTO smart_refresh VALUES(NEW.person);
 END;
 CREATE TRIGGER IF NOT EXISTS smart_sample_deleted AFTER DELETE ON smart_faces BEGIN
   INSERT OR IGNORE INTO smart_refresh SELECT person FROM smart_samples WHERE person=OLD.person AND thumb=OLD.thumb AND selected=1;
   DELETE FROM smart_samples WHERE person=OLD.person AND thumb=OLD.thumb;
 END;
 CREATE TRIGGER IF NOT EXISTS smart_profile_deleted AFTER DELETE ON smart_people BEGIN
   DELETE FROM smart_samples WHERE person=OLD.id;
   DELETE FROM smart_refresh WHERE person=OLD.id;
 END;
 CREATE TRIGGER IF NOT EXISTS smart_sample_moved AFTER UPDATE OF person ON smart_faces WHEN OLD.person<>NEW.person BEGIN
   -- An explicit split into a new identity confirms that capture as a seed.
   UPDATE smart_samples SET person=NEW.person,selected=0,
      role=CASE WHEN EXISTS(SELECT 1 FROM smart_samples WHERE person=NEW.person) THEN role ELSE 2 END
      WHERE person=OLD.person AND thumb=OLD.thumb;
   INSERT OR IGNORE INTO smart_refresh VALUES(OLD.person),(NEW.person);
 END;`)
	if err != nil {
		return err
	}
	// Rebalance legacy selections once. IDs, names, hidden people, splits and
	// manually combined groups are never changed by a profile upgrade.
	if _, err = tx.Exec(`CREATE TABLE IF NOT EXISTS smart_profile_versions (version INTEGER PRIMARY KEY);
 INSERT OR IGNORE INTO smart_refresh SELECT person FROM smart_samples
 WHERE NOT EXISTS (SELECT 1 FROM smart_profile_versions WHERE version=2)
 GROUP BY person HAVING count(*)>12;
 INSERT OR IGNORE INTO smart_profile_versions VALUES(2);`); err != nil {
		return err
	}
	if migrate {
		// Old catalogs have no merge history. Keep their first view as the
		// seed and require independent corroboration for other examples.
		if _, err = tx.Exec(`INSERT INTO smart_samples(person,thumb,role)
 SELECT DISTINCT person,thumb,1 FROM smart_faces WHERE length(vector)=2048;
 INSERT OR IGNORE INTO smart_refresh SELECT DISTINCT person FROM smart_samples;`); err != nil {
			return err
		}
	}
	if err = refreshFaceProfiles(context.Background(), tx); err != nil {
		return err
	}
	return tx.Commit()
}

type faceView struct {
	key  string
	v    []float32
	role int
}
type faceReferences []faceView

// Keep one view per burst. When a full profile is rebuilt, prefer a distinct
// angle over a redundant pair. Seeds sort first and cannot be evicted by
// supporting examples. Keep the earliest seed stable.
func (refs faceReferences) slot(view faceView) int {
	nearest := -1.0
	for _, ref := range refs {
		d := dotVector(ref.v, view.v)
		if d >= sameCaptureScore {
			return -1
		}
		nearest = max(nearest, d)
	}
	if len(refs) < faceViews {
		return len(refs)
	}
	replace := -1
	for i := 1; i < len(refs); i++ {
		if refs[i].role > view.role {
			continue
		}
		for j := 0; j < i; j++ {
			if d := dotVector(refs[i].v, refs[j].v); d > nearest {
				nearest, replace = d, i
			}
		}
	}
	return replace
}

// The matcher already loaded this person's selected vectors. Reuse them
// rather than rereading a growing burst of near-identical captures.
func (refs faceReferences) register(ctx context.Context, tx *sql.Tx, id int64, view faceView) error {
	selected := view.role == seedView
	if view.role == supportingView {
		slot := refs.slot(view)
		selected = slot >= 0
		if selected && slot < len(refs) {
			if _, err := tx.ExecContext(ctx, "UPDATE smart_samples SET selected=0 WHERE person=? AND thumb=?", id, refs[slot].key); err != nil {
				return err
			}
		}
	}
	_, err := tx.ExecContext(ctx, "INSERT INTO smart_samples(person,thumb,role,selected) VALUES(?,?,?,?)", id, view.key, view.role, selected)
	return err
}

// Score one identity once. A good angle need not look like the first
// capture. Require independent corroboration before trusting a non-seed.
// Consensus-only assignments never become references for the next photo.
func (refs faceReferences) score(v []float32) (float64, bool) {
	var first, support float64
	var top [3]float64
	var nearest [3][]float32
	for _, ref := range refs {
		s := dotVector(ref.v, v)
		if ref.role == seedView {
			first = max(first, s)
		} else {
			support = max(support, s)
		}
		for i, x := range top {
			if s > x {
				copy(top[i+1:], top[i:2])
				copy(nearest[i+1:], nearest[i:2])
				top[i], nearest[i] = s, ref.v
				break
			}
		}
	}
	direct := first >= faceScore
	score := first
	if direct {
		score = max(score, (first+support)/2)
	}
	if top[0] < faceScore || top[1] < .41 {
		return score, direct
	}
	// Two views can confirm a third picture. Preserve the threshold on
	// their mean, and the existing margin over every competing identity.
	mean := (top[0] + top[1]) / 2
	if mean >= faceScore {
		score = max(score, mean)
	}
	if top[2] >= .36 && mean >= faceScore {
		// Cosine against the normalized mean of the three nearest views.
		// Cap the advantage over a competing single portrait at one margin.
		a, b, c := nearest[0], nearest[1], nearest[2]
		norm2 := 3 + 2*(dotVector(a, b)+dotVector(a, c)+dotVector(b, c))
		if norm2 > 0 {
			consensus := (top[0] + top[1] + top[2]) / math.Sqrt(norm2)
			score = max(score, min(1, top[0]+faceMargin, consensus))
		}
	}
	return score, direct
}

// Always keep the first seed. Taking only maximally different examples
// from a large merge overrepresents outliers. Use the center of the
// non-indirect examples to prioritize representative captures, then
// reserve the remaining slots for the most diverse seed views.
func (views faceReferences) representatives() faceReferences {
	if len(views) == 0 {
		return nil
	}
	views[0].role = seedView
	var refs faceReferences
	if len(views) > faceViews {
		var sum [faceDimensions]float32
		for _, view := range views {
			for i, x := range view.v {
				sum[i] += x
			}
		}
		type example struct {
			score float64
			id    int
		}
		order := make([]example, 0, len(views)-1)
		for i := 1; i < len(views); i++ {
			order = append(order, example{dotVector(views[i].v, sum[:]), i})
		}
		slices.SortStableFunc(order, func(a, b example) int { return cmp.Compare(b.score, a.score) })
		refs = append(refs, views[0])
		for _, e := range order {
			view := views[e.id]
			if refs.slot(view) >= 0 {
				refs = append(refs, view)
			}
			if len(refs) >= faceViews/2 {
				break
			}
		}
	}
	fixed := len(refs)
	for _, view := range views {
		if slot := refs.slot(view); slot == len(refs) {
			refs = append(refs, view)
		} else if slot >= fixed {
			refs[slot] = view
		}
	}
	return refs
}

// Keep the bounded selection in SQLite so that a restart cannot turn a
// two-view inference into a seed. Rebuild only groups touched by edits or
// removals. New captures are admitted incrementally by register.
func refreshFaceProfiles(ctx context.Context, tx *sql.Tx) error {
	rows, err := tx.QueryContext(ctx, "SELECT person FROM smart_refresh")
	if err != nil {
		return err
	}
	var ids []int64
	for rows.Next() {
		var id int64
		if err = rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		ids = append(ids, id)
	}
	err = rows.Err()
	rows.Close()
	if err != nil || len(ids) == 0 {
		return err
	}
	for _, id := range ids {
		rows, err = tx.QueryContext(ctx, `SELECT f.thumb,f.vector,s.role FROM smart_samples s
     JOIN smart_faces f ON f.person=s.person AND f.thumb=s.thumb
     WHERE s.person=? AND length(f.vector)=? AND s.role<>? ORDER BY s.role DESC,f.rowid`, id, faceDimensions*4, indirectView)
		if err != nil {
			return err
		}
		var refs faceReferences
		for rows.Next() {
			var view faceView
			var raw []byte
			if err = rows.Scan(&view.key, &raw, &view.role); err != nil {
				rows.Close()
				return err
			}
			view.v = unpackVector(raw)
			refs = append(refs, view)
		}
		refs = refs.representatives()
		err = rows.Err()
		rows.Close()
		if err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, "UPDATE smart_samples SET selected=0 WHERE person=? AND selected=1", id); err != nil {
			return err
		}
		for _, view := range refs {
			if _, err = tx.ExecContext(ctx, "UPDATE smart_samples SET selected=1,role=? WHERE person=? AND thumb=?", view.role, id, view.key); err != nil {
				return err
			}
		}
	}
	_, err = tx.ExecContext(ctx, "DELETE FROM smart_refresh")
	return err
}

// Ignored people still compete, so new matches stay hidden.
func matchFaceGroups(ctx context.Context, tx *sql.Tx, key string, faces [][]float32, matches []faceMatch) error {
	if err := refreshFaceProfiles(ctx, tx); err != nil {
		return err
	}
	// Force the (person,thumb) lookup. SQLite can otherwise use
	// (person,length(vector)) and scan the entire group for each sample.
	rows, err := tx.QueryContext(ctx, `SELECT s.person,s.thumb,s.role,f.vector FROM smart_samples s INDEXED BY smart_selected
 CROSS JOIN smart_faces f INDEXED BY smart_person ON f.person=s.person AND f.thumb=s.thumb
 WHERE s.selected=1 AND s.thumb<>? AND length(f.vector)=? ORDER BY s.person,s.role DESC`, key, faceDimensions*4)
	if err != nil {
		return err
	}
	defer rows.Close()
	var group int64
	var refs faceReferences
	score := func() {
		if len(refs) == 0 {
			return
		}
		for i, v := range faces {
			value, direct := refs.score(v)
			if value > matches[i].first {
				matches[i].indirect = !direct
				if direct {
					matches[i].profile = append(matches[i].profile[:0], refs...)
				}
			}
			matches[i].observe(group, value)
		}
	}
	for rows.Next() {
		var id int64
		var thumb string
		var role int
		var raw []byte
		if err = rows.Scan(&id, &thumb, &role, &raw); err != nil {
			return err
		}
		if id != group {
			score()
			refs = refs[:0]
			group = id
		}
		refs = append(refs, faceView{key: thumb, role: role, v: unpackVector(raw)})
	}
	score()
	return rows.Err()
}
