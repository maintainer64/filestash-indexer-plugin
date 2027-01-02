package main

import (
	"context"
	"database/sql"
	"slices"
)

// Local adaptation of Immich's density-based recognition algorithm:
// https://docs.immich.app/features/facial-recognition/
// Every detection, even an isolated one, has a visible person immediately.
// Density is a requirement for automatic consolidation, never for display.
func initFaceClusters(tx *sql.Tx) error {
	_, err := tx.Exec(`
    CREATE TABLE IF NOT EXISTS smart_pinned(person INTEGER PRIMARY KEY);
    -- Old catalogs have no record of who was merged or split by hand.
    INSERT OR IGNORE INTO smart_pinned
      SELECT id FROM smart_people WHERE NOT EXISTS (SELECT 1 FROM smart_profile_versions WHERE version=3);
    INSERT OR IGNORE INTO smart_profile_versions VALUES(3);
    CREATE TRIGGER IF NOT EXISTS smart_pinned_remove AFTER DELETE ON smart_people BEGIN
      DELETE FROM smart_pinned WHERE person=OLD.id;
    END;
    CREATE TABLE IF NOT EXISTS smart_changed_profiles(person INTEGER PRIMARY KEY);
    CREATE TABLE IF NOT EXISTS smart_profile_epoch(id INTEGER PRIMARY KEY CHECK(id=1),stamp INTEGER NOT NULL);
    INSERT OR IGNORE INTO smart_profile_epoch VALUES(1,random());
    CREATE TRIGGER IF NOT EXISTS smart_selected_add AFTER INSERT ON smart_samples WHEN NEW.selected=1 BEGIN
      INSERT OR IGNORE INTO smart_changed_profiles VALUES(NEW.person);
    END;
    CREATE TRIGGER IF NOT EXISTS smart_selected_change AFTER UPDATE ON smart_samples
    WHEN OLD.selected=1 OR NEW.selected=1 BEGIN
      INSERT OR IGNORE INTO smart_changed_profiles VALUES(OLD.person),(NEW.person);
    END;
    CREATE TRIGGER IF NOT EXISTS smart_selected_remove AFTER DELETE ON smart_samples WHEN OLD.selected=1 BEGIN
      INSERT OR IGNORE INTO smart_changed_profiles VALUES(OLD.person);
    END;`)
	return err
}

// The single analysis worker holds at most 128 MiB of reference vectors.
// Larger libraries transparently use the streaming matcher. SQL remains
// authoritative. Only selected examples and their assignment live in RAM.
const maxFaceReferences = 65536

type faceIndex struct {
	groups map[int64]faceReferences
	size   int
	epoch  int64
}

const profileSQL = `SELECT s.person,s.thumb,s.role,f.vector FROM smart_samples s INDEXED BY smart_selected
 CROSS JOIN smart_faces f INDEXED BY smart_person ON f.person=s.person AND f.thumb=s.thumb
 WHERE s.selected=1 AND length(f.vector)=?`

func readFaceProfiles(ctx context.Context, tx *sql.Tx, changed bool, visit func(int64, faceReferences)) error {
	query := profileSQL
	if changed {
		query += " AND s.person IN (SELECT person FROM smart_changed_profiles)"
	}
	rows, err := tx.QueryContext(ctx, query+" ORDER BY s.person,s.role DESC,s.thumb", faceDimensions*4)
	if err != nil {
		return err
	}
	defer rows.Close()
	var person int64
	var refs faceReferences
	for rows.Next() {
		var id int64
		var ref faceView
		var raw []byte
		if err := rows.Scan(&id, &ref.key, &ref.role, &raw); err != nil {
			return err
		}
		if person != id {
			if len(refs) > 0 {
				visit(person, refs)
			}
			person, refs = id, nil
		}
		ref.v = unpackVector(raw)
		refs = append(refs, ref)
	}
	if err = rows.Err(); err != nil {
		return err
	}
	if len(refs) > 0 {
		visit(person, refs)
	}
	return nil
}

// Changes to the chosen examples (including manual edits, deletions and
// replacements) are tracked in the same transaction as the faces. A new
// random epoch when consuming the changes makes a failed commit, rollback,
// or a second index user invalidate speculative state even if IDs recur.
func (index *faceIndex) sync(ctx context.Context, tx *sql.Tx) (err error) {
	var stamp int64
	if err = tx.QueryRowContext(ctx, "SELECT stamp FROM smart_profile_epoch WHERE id=1").Scan(&stamp); err != nil {
		return err
	}
	delta := index.groups != nil && index.epoch == stamp
	defer func() {
		if err != nil {
			*index = faceIndex{}
		}
	}()
	if delta {
		rows, e := tx.QueryContext(ctx, "SELECT person FROM smart_changed_profiles")
		if e != nil {
			return e
		}
		dirty := false
		for rows.Next() {
			var id int64
			if e = rows.Scan(&id); e != nil {
				rows.Close()
				return e
			}
			dirty = true
			index.size -= len(index.groups[id])
			delete(index.groups, id)
		}
		e = rows.Err()
		rows.Close()
		if e != nil || !dirty {
			return e
		}
	} else {
		// Check the compact partial index before loading any blobs. An
		// oversized collection needs only one streaming pass, not two.
		var stream bool
		if err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM smart_samples
			INDEXED BY smart_selected WHERE selected=1 LIMIT 1 OFFSET ?)`, maxFaceReferences).Scan(&stream); err != nil || stream {
			*index = faceIndex{}
			return err
		}
		*index = faceIndex{groups: make(map[int64]faceReferences)}
	}
	if err = readFaceProfiles(ctx, tx, delta, func(id int64, refs faceReferences) {
		index.size += len(refs)
		if index.size <= maxFaceReferences {
			index.groups[id] = refs
		}
	}); err != nil {
		return err
	}
	if index.size > maxFaceReferences {
		*index = faceIndex{}
	}
	if _, err = tx.ExecContext(ctx, "DELETE FROM smart_changed_profiles"); err != nil {
		return err
	}
	return tx.QueryRowContext(ctx, "UPDATE smart_profile_epoch SET stamp=random() WHERE id=1 RETURNING stamp").Scan(&index.epoch)
}

type faceNeighbor struct {
	id    int64
	score float64
	refs  faceReferences
}

func (m *faceMatch) neighbor(n faceNeighbor) {
	// As in Immich, bound the neighborhood rather than materializing
	// all edges in the gallery. Keep deterministic ordering for ties.
	const k = 8
	i := 0
	for i < len(m.near) && (m.near[i].score > n.score || (m.near[i].score == n.score && m.near[i].id < n.id)) {
		i++
	}
	if i >= k {
		return
	}
	if len(m.near) < k {
		m.near = append(m.near, faceNeighbor{})
	}
	copy(m.near[i+1:], m.near[i:])
	m.near[i] = n
}

// Ignored people still compete, so new matches remain hidden.
func (index *faceIndex) match(ctx context.Context, tx *sql.Tx, key string, faces [][]float32, matches []faceMatch, limit float64) error {
	if err := refreshFaceProfiles(ctx, tx); err != nil {
		return err
	}
	if err := index.sync(ctx, tx); err != nil {
		return err
	}
	visit := func(id int64, refs faceReferences) {
		if i := slices.IndexFunc(refs, func(r faceView) bool { return r.key == key }); i >= 0 {
			refs = append(slices.Clone(refs[:i]), refs[i+1:]...)
		}
		for i, v := range faces {
			m := &matches[i]
			score, direct, nearest := refs.score(v, limit)
			if nearest >= limit {
				m.neighbor(faceNeighbor{id, nearest, refs})
			}
			if score > m.first {
				m.indirect = !direct
				if direct {
					m.profile = refs
				}
			}
			m.observe(id, score)
		}
	}
	if index.groups == nil {
		return readFaceProfiles(ctx, tx, false, visit)
	}
	for id, refs := range index.groups {
		if err := ctx.Err(); err != nil {
			return err
		}
		visit(id, refs)
	}
	return nil
}

// The new observation and a distinct older view must both support the
// other group. For a singleton this gives three mutually adjacent points
// (including itself). For a larger profile require two distinct edges on
// both sides, with adjacent endpoints inside each profile. Every vertex
// then has two independent neighbors. Neither an isolated bridge nor
// near-duplicate frames from a burst can connect two identities.
func (m faceMatch) denseLink(v []float32, other faceReferences, limit float64) bool {
	for _, left := range m.profile {
		if s := dotVector(v, left.v); s < limit || s >= sameCaptureScore {
			continue
		}
		for i, right := range other {
			if dotVector(v, right.v) < limit {
				continue
			}
			for j, prior := range other {
				if len(other) > 1 {
					if i == j {
						continue
					}
					if s := dotVector(right.v, prior.v); s < limit || s >= sameCaptureScore {
						continue
					}
				}
				if dotVector(left.v, prior.v) >= limit {
					return true
				}
			}
		}
	}
	return false
}

// Second pass, limited to the incoming face's neighborhood. Only a core
// point can repair a fragmented identity. A border match can be displayed
// but cannot join groups. We never delete a named, hidden or edited group.
// Additional competing dense clusters make the decision ambiguous.
func (m faceMatch) reconcile(ctx context.Context, tx *sql.Tx, v []float32, limit float64) error {
	if len(m.near) < 2 {
		return nil
	}
	var other int64
	for _, n := range m.near {
		if n.id == m.id || !m.denseLink(v, n.refs, limit) {
			continue
		}
		if other != 0 {
			return nil
		}
		other = n.id
	}
	if other == 0 {
		return nil
	}
	var canJoin bool
	if err := tx.QueryRowContext(ctx, `
    SELECT EXISTS(
      SELECT 1 FROM smart_people src,smart_people dst
      WHERE src.id=? AND dst.id=? AND src.name='' AND src.ignored=0 AND dst.ignored=0
      AND NOT EXISTS(SELECT 1 FROM smart_pinned WHERE person=src.id)
      AND NOT EXISTS(SELECT 1 FROM smart_covers WHERE person=src.id)
      AND NOT EXISTS(SELECT 1 FROM smart_faces a JOIN smart_faces b ON a.thumb=b.thumb
                     WHERE a.person=src.id AND b.person=dst.id)
      AND NOT EXISTS(SELECT 1 FROM smart_faces WHERE person=src.id AND length(vector)<>?)
      AND (SELECT count(*) FROM smart_faces WHERE person=src.id)
        <= (SELECT count(*) FROM smart_faces WHERE person=dst.id)
    )`, other, m.id, faceDimensions*4).Scan(&canJoin); err != nil || !canJoin {
		return err
	}

	// Automatically linked captures do not become independent identity
	// anchors. A manual merge remains the only way to add such an anchor.
	if _, err := tx.ExecContext(ctx, "UPDATE smart_samples SET role=? WHERE person=? AND role=?", supportingView, other, seedView); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "UPDATE smart_faces SET person=? WHERE person=?", m.id, other); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM smart_people WHERE id=?", other); err != nil {
		return err
	}
	return refreshFaceProfiles(ctx, tx)
}
