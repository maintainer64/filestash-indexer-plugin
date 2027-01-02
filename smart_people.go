package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"slices"
	"strconv"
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
	if err != nil {
		return err
	}
	return c.initFaceProfiles()
}

// Similarity is 1 - cosine distance on L2-normalized feature vectors.
// Immich's buffalo_l default maximum distance is 0.5. Keep the old limit
// for the optional AuraFace model; the two vector spaces must stay separate.
func faceThreshold() float64 {
	if strings.HasPrefix(smartVersions["faces"], "buffalo") {
		return .5
	}
	return .47
}

const (
	legacyFaceBytes  = 128 * 4   // SFace
	legacyAuraBytes  = 4 + 512*4 // tagged AuraFace vectors
	faceMargin       = 0.04
	sameCaptureScore = 0.86
)

type faceMatch struct {
	id            int64
	first, second float64
	indirect      bool
	profile       faceReferences
	near          []faceNeighbor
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

// Single-shot users (pilot, tests) never share a cache across databases.
func storeFaces(ctx context.Context, tx *sql.Tx, key string, faces [][]float32) error {
	return new(faceIndex).store(ctx, tx, key, faces)
}

func (index *faceIndex) store(ctx context.Context, tx *sql.Tx, key string, faces [][]float32) error {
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
		if len(raw) == legacyFaceBytes || len(raw) == legacyAuraBytes {
			// We cannot prove a correspondence across embedding models.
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
	limit := faceThreshold()
	if err = index.match(ctx, tx, key, faces, matches, limit); err != nil {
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
		if j, ok := winners[m.id]; m.accepted(limit) && (!ok || matches[j].first < m.first) {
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
		role := supportingView
		if matches[i].indirect {
			role = indirectView
		}
		if winner, ok := winners[id]; !ok || winner != i {
			role = seedView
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
		if err = matches[i].profile.register(ctx, tx, id, faceView{key: key, v: v, role: role}); err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, "INSERT INTO smart_faces(thumb,n,person,vector) VALUES(?,?,?,?)", key, i, id, packVector(v)); err != nil {
			return err
		}
	}
	if _, err = tx.ExecContext(ctx, "DELETE FROM smart_faces WHERE thumb=? AND n<0", key); err != nil || oldCount > 0 {
		return err
	}
	// All detections on this capture are now known. Check overlap against
	// the complete set before revisiting older automatic assignments.
	for i, m := range matches {
		if j, ok := winners[m.id]; ok && i == j && !m.indirect {
			if err := m.reconcile(ctx, tx, faces[i], limit); err != nil {
				return err
			}
		}
	}
	return nil
}

// The boxes are paired by detection index in the same transaction as the
// embeddings. Never publish partial or out-of-frame coordinates.
func storeFaceBoxes(ctx context.Context, tx *sql.Tx, key string, boxes [][4]float64) error {
	var count, legacy int
	if err := tx.QueryRowContext(ctx, `SELECT count(*),count(*) FILTER(WHERE length(vector) IN (?,?))
        FROM smart_faces WHERE thumb=?`, legacyFaceBytes, legacyAuraBytes, key).Scan(&count, &legacy); err != nil {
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
	Action  string  `json:"action"`
	ID      int64   `json:"id"`
	Name    *string `json:"name,omitempty"`
	Target  int64   `json:"target,omitempty"`
	Sources []int64 `json:"sources,omitempty"`
	Path    string  `json:"path,omitempty"`
}

func (c *catalog) editPerson(ctx context.Context, change personChange) error {
	if (change.Sources != nil && change.Action != "merge_many") || change.ID <= 0 || change.ID > 1<<53-1 || (change.Name != nil && change.Action != "rename") ||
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
	pin := change.ID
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
	case "merge", "merge_many":
		target, sources := change.ID, change.Sources
		if change.Action == "merge" {
			target, sources = change.Target, []int64{change.ID}
		}
		if len(sources) < 1 || len(sources) > 50 || target <= 0 || target > 1<<53-1 {
			return badQuery
		}
		pin = target
		if err = requireVisible(target); err != nil {
			return err
		}
		seen := map[int64]bool{target: true}
		for _, source := range sources {
			if source <= 0 || source > 1<<53-1 || seen[source] {
				return badQuery
			}
			seen[source] = true
		}
		if err = refreshFaceProfiles(ctx, tx); err != nil {
			return err
		}
		// Each check includes all earlier sources inside this transaction.
		// Abort the entire selection if any pair shared a capture.
		for _, source := range sources {
			if err = requireVisible(source); err != nil {
				return err
			}
			var overlap bool
			// A manual merge must not make new detections inherit an old name.
			if err = tx.QueryRowContext(ctx, `SELECT count(DISTINCT length(vector))>1 FROM smart_faces
             WHERE person IN (?,?)`, source, target).Scan(&overlap); err != nil {
				return err
			}
			if overlap {
				return sql.ErrNoRows
			}
			if err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM smart_faces a JOIN smart_faces b
          ON a.thumb=b.thumb WHERE a.person=? AND b.person=?)`, source, target).Scan(&overlap); err != nil {
				return err
			}
			if overlap {
				return sql.ErrNoRows
			}
			// The target's explicit choices win. Transfer the source's name and
			// portrait independently when either is missing on the target.
			if _, err = tx.ExecContext(ctx, `UPDATE smart_people SET name=(SELECT name FROM smart_people WHERE id=?)
            WHERE id=? AND name=''`, source, target); err != nil {
				return err
			}
			if _, err = tx.ExecContext(ctx, `INSERT INTO smart_covers(person,thumb)
            SELECT ?,thumb FROM smart_covers WHERE person=? ON CONFLICT(person) DO NOTHING`, target, source); err != nil {
				return err
			}
			if _, err = tx.ExecContext(ctx, "UPDATE smart_faces SET person=? WHERE person=?", target, source); err != nil {
				return err
			}
			_, err = tx.ExecContext(ctx, "DELETE FROM smart_people WHERE id=?", source)

			if err != nil {
				return err
			}
		}
		err = refreshFaceProfiles(ctx, tx)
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
		if _, err = tx.ExecContext(ctx, "INSERT OR IGNORE INTO smart_pinned(person) VALUES(?)", id); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, "UPDATE smart_covers SET person=? WHERE person=? AND thumb=?", id, change.ID, key)
		if err == nil {
			err = refreshFaceProfiles(ctx, tx)
		}
	default:
		return badQuery
	}
	if err != nil {
		return err
	}
	// Never dissolve an explicitly edited identity on an automatic pass.
	if _, err = tx.ExecContext(ctx, "INSERT OR IGNORE INTO smart_pinned(person) VALUES(?)", pin); err != nil {
		return err
	}
	return tx.Commit()
}

func (c *catalog) peopleAdmin(w http.ResponseWriter, r *http.Request) {
	var similarTo int64
	if r.URL.RawQuery != "" {
		id, err := strconv.ParseInt(strings.TrimPrefix(r.URL.RawQuery, "similar_to="), 10, 64)
		if err != nil || id < 1 || id > 1<<53-1 || r.URL.RawQuery != "similar_to="+strconv.FormatInt(id, 10) {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		similarTo = id
	}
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
	if err == nil && similarTo != 0 {
		err = c.rankPortraits(ctx, &out, similarTo)
		if errors.Is(err, sql.ErrNoRows) {
			w.WriteHeader(http.StatusNotFound)
			return
		}
	}
	if err != nil {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	_ = json.NewEncoder(w).Encode(out)
}
