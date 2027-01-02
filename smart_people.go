package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"strings"
	"unicode"
	"unicode/utf8"
)

func (c *catalog) initPeople() error {
	_, err := c.db.Exec(`
    -- A secondary index stores rowid after the indexed columns. Read just
    -- the first surviving example per group, also after unlink or split.
    CREATE INDEX IF NOT EXISTS smart_anchor ON smart_faces(person);
    CREATE TRIGGER IF NOT EXISTS smart_last_face AFTER DELETE ON smart_faces
    WHEN NOT EXISTS(SELECT 1 FROM smart_faces WHERE person=OLD.person)
    BEGIN DELETE FROM smart_people WHERE id=OLD.person; END;`)
	return err
}

// Conservative starting values for unit SFace vectors. Ambiguous matches
// become separate unnamed groups that the owner can merge explicitly.
const (
	faceScore        = 0.54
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

// No label propagation through a chain of looser and looser matches. The
// first surviving face is the stable representative. One indexed lookup per
// person serves every face of a new photo. Ignored groups also participate so
// that they stay hidden as new photos arrive. No group can win twice.
func storeFaces(ctx context.Context, tx *sql.Tx, key string, faces [][]float32) error {
	for _, v := range faces {
		if len(v) != 128 || !(math.Abs(dotVector(v, v)-1) < 0.001) {
			return errors.New("invalid face embedding")
		}
	}
	if len(faces) == 0 {
		_, err := tx.ExecContext(ctx, "DELETE FROM smart_faces WHERE thumb=?", key)
		return err
	}
	matches := make([]faceMatch, len(faces))
	previous := make([]faceMatch, len(faces))
	rows, err := tx.QueryContext(ctx, `
        SELECT p.id,0,(SELECT vector FROM smart_faces INDEXED BY smart_anchor
            WHERE person=p.id AND thumb<>? ORDER BY rowid LIMIT 1)
        FROM smart_people p
        UNION ALL SELECT person,1,vector FROM smart_faces WHERE thumb=?`, key, key)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var old bool
		var raw []byte
		if err = rows.Scan(&id, &old, &raw); err != nil {
			return err
		}
		if len(raw) != 128*4 {
			continue
		}
		anchor := unpackVector(raw)
		target := matches
		if old {
			target = previous
		}
		for i, v := range faces {
			target[i].observe(id, dotVector(v, anchor))
		}
	}
	if err = rows.Err(); err != nil {
		return err
	}
	// Preserve a manual split, name or ignore on re-analysis even when the
	// detector now returns the faces in a different order.
	winners := map[int64]int{}
	for i, old := range previous {
		if old.accepted(sameCaptureScore) {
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
		}
		if _, err = tx.ExecContext(ctx, "INSERT INTO smart_faces(thumb,n,person,vector) VALUES(?,?,?,?)", key, i, id, packVector(v)); err != nil {
			return err
		}
	}
	_, err = tx.ExecContext(ctx, "DELETE FROM smart_faces WHERE thumb=? AND n<0", key)
	return err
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
		(change.Target != 0 && change.Action != "merge") || (change.Path != "" && change.Action != "split") {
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
	case "merge":
		if change.Target <= 0 || change.Target > 1<<53-1 || change.Target == change.ID {
			return badQuery
		}
		if err = requireVisible(change.Target); err != nil {
			return err
		}
		var overlap bool
		if err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM smart_faces a JOIN smart_faces b
          ON a.thumb=b.thumb WHERE a.person=? AND b.person=?)`, change.ID, change.Target).Scan(&overlap); err != nil {
			return err
		}
		if overlap {
			return sql.ErrNoRows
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
		if err = tx.QueryRowContext(ctx, `SELECT f.thumb FROM files f WHERE f.path=? AND `+cleanSmart("f")+`
          AND EXISTS(SELECT 1 FROM smart_faces WHERE person=? AND thumb=f.thumb)
          AND EXISTS(SELECT 1 FROM smart_faces WHERE person=? AND thumb<>f.thumb)`, change.Path, change.ID, change.ID).Scan(&key); err != nil {
			return err
		}
		var id int64
		if err = tx.QueryRowContext(ctx, "INSERT INTO smart_people DEFAULT VALUES RETURNING id").Scan(&id); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, "UPDATE smart_faces SET person=? WHERE person=? AND thumb=?", id, change.ID, key)
	default:
		return badQuery
	}
	if err != nil {
		return err
	}
	return tx.Commit()
}

func (c *catalog) peopleAdmin(w http.ResponseWriter, r *http.Request) {
	type row struct {
		ID    int64  `json:"id"`
		Name  string `json:"name"`
		Count int    `json:"count"`
	}
	out := struct {
		People    []row `json:"people"`
		Truncated bool  `json:"truncated,omitempty"`
	}{People: []row{}}
	if !c.smartSettings().Faces {
		if r.Method == http.MethodPost {
			w.WriteHeader(http.StatusConflict)
			return
		}
		_ = json.NewEncoder(w).Encode(out)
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
	// Keep the response inside the authenticated Filestash proxy's 2 MiB
	// bound. Even when truncated, edits by exact ID remain possible.
	rows, err := c.db.QueryContext(ctx, `
        SELECT p.id,p.name,count(DISTINCT x.thumb) AS copies FROM smart_people p
        JOIN smart_faces x ON x.person=p.id
        WHERE p.ignored=0 AND EXISTS(SELECT 1 FROM files f WHERE f.thumb=x.thumb AND `+cleanSmart("f")+`)
        GROUP BY p.id ORDER BY (p.name<>'') DESC,copies DESC,p.id LIMIT 10001`)
	if err != nil {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	defer rows.Close()
	budget := (2 << 20) - 256
	for rows.Next() {
		var person row
		if err = rows.Scan(&person.ID, &person.Name, &person.Count); err != nil {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		data, _ := json.Marshal(person)
		budget -= len(data) + 1
		if len(out.People) >= 10000 || budget < 0 {
			out.Truncated = true
			break
		}
		out.People = append(out.People, person)
	}
	if rows.Err() != nil {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	_ = json.NewEncoder(w).Encode(out)
}
