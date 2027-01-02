package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

func (c *catalog) initPeople() error {
	_, err := c.db.Exec(`
    CREATE TABLE IF NOT EXISTS smart_boxes(
       thumb TEXT NOT NULL,n INTEGER NOT NULL,box TEXT NOT NULL,PRIMARY KEY(thumb,n));
    CREATE TABLE IF NOT EXISTS smart_covers(
       person INTEGER PRIMARY KEY REFERENCES smart_people(id) ON DELETE CASCADE,thumb TEXT NOT NULL);
    -- Foreign key enforcement is connection-specific. Keep cleanup reliable
    -- even on connections opened without PRAGMA foreign_keys.
    CREATE TRIGGER IF NOT EXISTS smart_cover_removed AFTER DELETE ON smart_people
    BEGIN DELETE FROM smart_covers WHERE person=OLD.id; END;
    CREATE TRIGGER IF NOT EXISTS smart_cover_ignored AFTER UPDATE OF ignored ON smart_people
    WHEN NEW.ignored<>0 BEGIN DELETE FROM smart_covers WHERE person=NEW.id; END;
    CREATE TRIGGER IF NOT EXISTS smart_cover_unlinked AFTER DELETE ON smart_faces
    BEGIN DELETE FROM smart_covers WHERE person=OLD.person AND thumb=OLD.thumb; END;
    CREATE TRIGGER IF NOT EXISTS smart_box_removed AFTER DELETE ON smart_faces
    BEGIN DELETE FROM smart_boxes WHERE thumb=OLD.thumb AND n=OLD.n; END;
    CREATE TRIGGER IF NOT EXISTS smart_box_replaced AFTER UPDATE OF n ON smart_faces WHEN OLD.n<>NEW.n
    BEGIN DELETE FROM smart_boxes WHERE thumb=OLD.thumb AND n=OLD.n; END;
    -- Filter by model size before selecting each person's first examples.
    -- The trailing rowid in the index keeps their order stable.
    CREATE INDEX IF NOT EXISTS smart_face_model ON smart_faces(person,length(vector));
    CREATE TRIGGER IF NOT EXISTS smart_last_face AFTER DELETE ON smart_faces
    WHEN NOT EXISTS(SELECT 1 FROM smart_faces WHERE person=OLD.person)
    BEGIN DELETE FROM smart_people WHERE id=OLD.person; END;`)
	return err
}

// Conservative starting values for unit AuraFace vectors. Ambiguous matches
// become separate unnamed groups that the owner can merge explicitly.
const (
	legacyFaceBytes  = 128 * 4 // SFace vectors belong to a separate embedding space
	faceScore        = 0.47
	faceMargin       = 0.04
	sameCaptureScore = 0.86
)

type faceMatch struct {
	id            int64
	first, second float64
}

func (m *faceMatch) observe(id int64, value float64) {
	if value > m.first {
		m.id, m.first, m.second = id, value, m.first
	} else if value > m.second {
		m.second = value
	}
}

func (m faceMatch) accepted(limit float64) bool {
	return m.id > 0 && m.first >= limit && m.first-m.second >= faceMargin
}

// The earliest surviving face anchors each group. Only examples that match
// that anchor directly may vote, so a chain of later matches cannot drift.
// Treat near-identical captures as a single reference.
type faceReferences [][]float32

func (refs faceReferences) add(v []float32) faceReferences {
	for i, ref := range refs {
		s := dotVector(ref, v)
		if (i == 0 && s < faceScore) || s >= sameCaptureScore {
			return refs
		}
	}
	return append(refs, v)
}

// Give each group exactly one score. If the original view is weak, two
// independent views must both clear the unchanged threshold and margin.
func (refs faceReferences) score(v []float32) float64 {
	direct := dotVector(refs[0], v)
	var best, second float64
	for _, ref := range refs[1:] {
		s := dotVector(ref, v)
		if s > best {
			best, second = s, best
		} else if s > second {
			second = s
		}
	}
	if direct >= faceScore {
		direct = max(direct, (direct+best)/2)
	}
	return max(direct, second)
}

// Inspect at most four indexed rows per group. Keep ignored people in the
// competition so newly matched photos of them also remain hidden.
func matchFaceGroups(ctx context.Context, tx *sql.Tx, key string, faces [][]float32, matches []faceMatch) error {
	rows, err := tx.QueryContext(ctx, `
        SELECT p.id,f.vector FROM smart_people p CROSS JOIN smart_faces f
        WHERE f.rowid IN (SELECT rowid FROM smart_faces INDEXED BY smart_face_model
            WHERE person=p.id AND thumb<>? AND length(vector)=? ORDER BY rowid LIMIT 4)
        ORDER BY p.id,f.rowid`, key, faceDimensions*4)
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
			matches[i].observe(group, refs.score(v))
		}
	}
	for rows.Next() {
		var id int64
		var raw []byte
		if err = rows.Scan(&id, &raw); err != nil {
			return err
		}
		if id != group {
			score()
			refs = refs[:0]
			group = id
		}
		if len(raw) == faceDimensions*4 {
			refs = refs.add(unpackVector(raw))
		}
	}
	score()
	return rows.Err()
}

func storeFaces(ctx context.Context, tx *sql.Tx, key string, faces [][]float32) error {
	for _, v := range faces {
		if len(v) != faceDimensions || !(math.Abs(dotVector(v, v)-1) < 0.001) {
			return errors.New("invalid face embedding")
		}
	}
	// Re-running the same detector to fill missing boxes should not
	// reclassify a single existing photo, even with lookalikes in frame.
	previous := make([]faceMatch, len(faces))
	exact := make([]int64, len(faces))
	rows, err := tx.QueryContext(ctx, "SELECT n,person,vector FROM smart_faces WHERE thumb=?", key)
	if err != nil {
		return err
	}
	defer rows.Close()
	var oldCount, identical int
	for rows.Next() {
		var n int
		var id int64
		var raw []byte
		if err = rows.Scan(&n, &id, &raw); err != nil {
			return err
		}
		oldCount++
		if len(raw) == legacyFaceBytes {
			// We cannot prove a correspondence between SFace and AuraFace.
			// Preserve the entire previous capture, including manually split,
			// named and hidden identities, even if no face is detected now.
			return nil
		}
		if len(raw) != faceDimensions*4 {
			return errors.New("unexpected stored face dimensions")
		}
		prior := unpackVector(raw)
		for i, v := range faces {
			if slices.Equal(prior, v) {
				if i == n {
					identical++
				}
				if exact[i] == 0 || i == n {
					exact[i] = id
				}
			}
			previous[i].observe(id, dotVector(v, prior))
		}
	}
	if err = rows.Err(); err != nil {
		return err
	}
	if identical == len(faces) && identical == oldCount {
		return nil
	}
	if len(faces) == 0 {
		_, err = tx.ExecContext(ctx, "DELETE FROM smart_faces WHERE thumb=?", key)
		return err
	}
	matches := make([]faceMatch, len(faces))
	if err = matchFaceGroups(ctx, tx, key, faces, matches); err != nil {
		return err
	}
	// Preserve a manual split, name or ignore on re-analysis even when the
	// detector now returns the faces in a different order.
	winners := map[int64]int{}
	for i, old := range previous {
		if exact[i] != 0 {
			matches[i] = faceMatch{id: exact[i], first: 3}
		} else if old.accepted(sameCaptureScore) {
			old.first++ // These matches outrank comparisons to other images.
			matches[i] = old
		}
		m := matches[i]
		if j, ok := winners[m.id]; m.accepted(faceScore) && (!ok || matches[j].first < m.first) {
			winners[m.id] = i
		}
	}
	// Retain previous rows inside this transaction until replacements exist.
	// The last-face trigger may then discard only truly orphaned groups.
	if _, err = tx.ExecContext(ctx, "UPDATE smart_faces SET n=-n-1 WHERE thumb=?", key); err != nil {
		return err
	}
	for i, v := range faces {
		id := matches[i].id
		if winner, ok := winners[id]; !ok || winner != i {
			if err = tx.QueryRowContext(ctx, "INSERT INTO smart_people DEFAULT VALUES RETURNING id").Scan(&id); err != nil {
				return err
			}
		} else if oldCount > 0 {
			// Keep the surviving anchor's rowid even if detections reordered.
			res, e := tx.ExecContext(ctx, `UPDATE smart_faces SET n=?,vector=?
                WHERE thumb=? AND person=? AND n<0`, i, packVector(v), key, id)
			if e != nil {
				return e
			}
			if n, e := res.RowsAffected(); e != nil {
				return e
			} else if n > 0 {
				continue
			}
		}
		if _, err = tx.ExecContext(ctx, "INSERT INTO smart_faces(thumb,n,person,vector) VALUES(?,?,?,?)", key, i, id, packVector(v)); err != nil {
			return err
		}
	}
	_, err = tx.ExecContext(ctx, "DELETE FROM smart_faces WHERE thumb=? AND n<0", key)
	return err
}

// The boxes are paired by detection index in the same transaction as the
// embeddings. Never publish partial or out-of-frame coordinates.
func storeFaceBoxes(ctx context.Context, tx *sql.Tx, key string, boxes [][4]float64) error {
	var count, legacy int
	if err := tx.QueryRowContext(ctx, `SELECT count(*),count(*) FILTER(WHERE length(vector)=?)
        FROM smart_faces WHERE thumb=?`, legacyFaceBytes, key).Scan(&count, &legacy); err != nil {
		return err
	}
	// Detection order may differ between model generations.
	if legacy > 0 {
		return nil
	}
	if count != len(boxes) {
		return errors.New("unexpected face box count")
	}
	for n, box := range boxes {
		x, y, w, h := box[0], box[1], box[2], box[3]
		if !(x >= 0 && y >= 0 && w > 0 && h > 0 && x+w <= 1 && y+h <= 1) {
			return errors.New("invalid face box")
		}
		raw, err := json.Marshal(box)
		if err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, `INSERT INTO smart_boxes(thumb,n,box) VALUES (?,?,?)
                ON CONFLICT(thumb,n) DO UPDATE SET box=excluded.box WHERE box<>excluded.box`, key, n, string(raw)); err != nil {
			return err
		}
	}
	return nil
}

type personChange struct {
	Action string  `json:"action"`
	ID     int64   `json:"id"`
	Name   *string `json:"name,omitempty"`
	Target int64   `json:"target,omitempty"`
	Path   string  `json:"path,omitempty"`
}

func (c *catalog) editPerson(ctx context.Context, change personChange) error {
	if change.ID <= 0 || change.ID > 1<<53-1 || (change.Name != nil && change.Action != "rename") ||
		(change.Target != 0 && change.Action != "merge") || (change.Path != "" && change.Action != "split" && change.Action != "cover") {
		return badQuery
	}
	tx, err := c.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	requireVisible := func(id int64) error {
		return tx.QueryRowContext(ctx, "SELECT id FROM smart_people WHERE id=? AND ignored=0", id).Scan(&id)
	}
	if err = requireVisible(change.ID); err != nil {
		return err
	}
	switch change.Action {
	case "rename":
		if change.Name == nil || !utf8.ValidString(*change.Name) || utf8.RuneCountInString(*change.Name) > 64 || strings.IndexFunc(*change.Name, unicode.IsControl) >= 0 {
			return badQuery
		}
		_, err = tx.ExecContext(ctx, "UPDATE smart_people SET name=? WHERE id=?", strings.TrimSpace(*change.Name), change.ID)
	case "ignore":
		_, err = tx.ExecContext(ctx, "UPDATE smart_people SET ignored=1,name='' WHERE id=?", change.ID)
	case "cover":
		err = setPersonCover(ctx, tx, change.ID, change.Path)
	case "merge":
		if change.Target <= 0 || change.Target > 1<<53-1 || change.Target == change.ID {
			return badQuery
		}
		if err = requireVisible(change.Target); err != nil {
			return err
		}
		var overlap bool
		// A manual merge must not make new detections inherit an old name.
		if err = tx.QueryRowContext(ctx, `SELECT count(DISTINCT length(vector))>1 FROM smart_faces
             WHERE person IN (?,?)`, change.ID, change.Target).Scan(&overlap); err != nil {
			return err
		}
		if overlap {
			return sql.ErrNoRows
		}
		if err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM smart_faces a JOIN smart_faces b
          ON a.thumb=b.thumb WHERE a.person=? AND b.person=?)`, change.ID, change.Target).Scan(&overlap); err != nil {
			return err
		}
		if overlap {
			return sql.ErrNoRows
		}
		// The target's explicit choices win. Transfer the source's name and
		// portrait independently when either is missing on the target.
		if _, err = tx.ExecContext(ctx, `UPDATE smart_people SET name=(SELECT name FROM smart_people WHERE id=?)
            WHERE id=? AND name=''`, change.ID, change.Target); err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, `INSERT INTO smart_covers(person,thumb)
            SELECT ?,thumb FROM smart_covers WHERE person=? ON CONFLICT(person) DO NOTHING`, change.Target, change.ID); err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, "UPDATE smart_faces SET person=? WHERE person=?", change.Target, change.ID); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, "DELETE FROM smart_people WHERE id=?", change.ID)
	case "split":
		if len(change.Path) > 4096 || !validRelative(change.Path) {
			return badQuery
		}
		// Resolve strictly against the current index version, without opening
		// an original or accepting a path that is about to disappear.
		var key string
		if err = tx.QueryRowContext(ctx, `SELECT f.thumb FROM files f WHERE f.path=? AND `+currentPortraitPhoto()+`
          AND EXISTS(SELECT 1 FROM smart_faces WHERE person=? AND thumb=f.thumb)
          AND EXISTS(SELECT 1 FROM smart_faces WHERE person=? AND thumb<>f.thumb)`, change.Path, change.ID, change.ID).Scan(&key); err != nil {
			return err
		}
		var id int64
		if err = tx.QueryRowContext(ctx, "INSERT INTO smart_people DEFAULT VALUES RETURNING id").Scan(&id); err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, "UPDATE smart_faces SET person=? WHERE person=? AND thumb=?", id, change.ID, key); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, "UPDATE smart_covers SET person=? WHERE person=? AND thumb=?", id, change.ID, key)
	default:
		return badQuery
	}
	if err != nil {
		return err
	}
	return tx.Commit()
}

func (c *catalog) peopleAdmin(w http.ResponseWriter, r *http.Request) {
	if !c.smartSettings().Faces {
		if r.Method == http.MethodPost {
			w.WriteHeader(http.StatusConflict)
			return
		}
		_ = json.NewEncoder(w).Encode(peopleResponse{People: []personSummary{}})
		return
	}
	ctx := r.Context()
	if r.Method == http.MethodPost {
		var change personChange
		if !strictSmart(r, &change) {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if err := c.editPerson(ctx, change); err != nil {
			switch {
			case errors.Is(err, badQuery):
				w.WriteHeader(http.StatusBadRequest)
			case errors.Is(err, sql.ErrNoRows):
				w.WriteHeader(http.StatusConflict)
			default:
				w.WriteHeader(http.StatusServiceUnavailable)
			}
			return
		}
	}
	out, err := c.personSummaries(ctx)
	if err != nil {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	_ = json.NewEncoder(w).Encode(out)
}
