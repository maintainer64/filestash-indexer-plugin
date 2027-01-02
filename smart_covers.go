package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"
)

// The path is relative to the index root and may change while the selected
// thumbnail stays the same. Legacy groups without boxes still have a count.
type personSummary struct {
	ID       int64       `json:"id"`
	Name     string      `json:"name"`
	Count    int         `json:"count"`
	Cover    string      `json:"cover,omitempty"`
	Box      *[4]float64 `json:"box,omitempty"`
	selected bool
}

type peopleResponse struct {
	People    []personSummary `json:"people"`
	Truncated bool            `json:"truncated,omitempty"`
}

func currentPortraitPhoto() string {
	return "f.kind='photo' AND f.stamp<>'' AND f.size>0 AND " + cleanSmart("f")
}

func portraitBox(raw string) *[4]float64 {
	var v []float64
	// Decoding a JSON null into a float silently produces zero.
	if raw == "" || strings.Contains(raw, "null") || json.Unmarshal([]byte(raw), &v) != nil || len(v) != 4 ||
		v[0] < 0 || v[1] < 0 ||
		v[2] <= 0 || v[3] <= 0 || v[0]+v[2] > 1 || v[1]+v[3] > 1 {
		return nil
	}
	return (*[4]float64)(v)
}

func setPersonCover(ctx context.Context, tx *sql.Tx, id int64, path string) error {
	if len(path) > 4096 || !validRelative(path) {
		return badQuery
	}
	// Resolve the current capture, membership and crop in the same
	// transaction. This never opens an original or accepts a client box.
	var key, raw string
	err := tx.QueryRowContext(ctx, `SELECT f.thumb,b.box FROM files f
        JOIN smart_faces x ON x.thumb=f.thumb
        JOIN smart_boxes b ON b.thumb=x.thumb AND b.n=x.n
        WHERE f.path=? AND x.person=? AND `+currentPortraitPhoto(), path, id).Scan(&key, &raw)
	if err != nil {
		return err
	}
	if portraitBox(raw) == nil {
		return sql.ErrNoRows
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO smart_covers(person,thumb) VALUES(?,?)
        ON CONFLICT(person) DO UPDATE SET thumb=excluded.thumb WHERE thumb<>excluded.thumb`, id, key)
	return err
}

func (p *personSummary) consider(path, raw string, selected bool) {
	if p.selected && !selected {
		return
	}
	box := portraitBox(raw)
	if box == nil || len(path) > 4096 || !validRelative(path) {
		return
	}
	if p.Box != nil && p.selected == selected {
		area, prev := box[2]*box[3], p.Box[2]*p.Box[3]
		if area < prev || (area == prev && path >= p.Cover) {
			return
		}
	}
	p.Cover, p.Box, p.selected = path, box, selected
}

func (c *catalog) personSummaries(ctx context.Context) (peopleResponse, error) {
	out := peopleResponse{People: []personSummary{}}
	// Rank groups before joining their crops. A single SQLite snapshot
	// keeps the count, path and face in sync during concurrent updates.
	rows, err := c.db.QueryContext(ctx, `WITH groups AS (
        SELECT p.id,p.name,count(DISTINCT x.thumb) AS copies FROM smart_people p
        JOIN smart_faces x ON x.person=p.id
        WHERE p.ignored=0 AND EXISTS(SELECT 1 FROM files f WHERE f.thumb=x.thumb AND `+currentPortraitPhoto()+`)
        GROUP BY p.id ORDER BY (p.name<>'') DESC,copies DESC,p.id LIMIT 10001
    )
    SELECT g.id,g.name,g.copies,f.path,coalesce(b.box,''),c.thumb IS NOT NULL
    FROM groups g JOIN smart_faces x ON x.person=g.id
    JOIN files f ON f.thumb=x.thumb
    LEFT JOIN smart_boxes b ON b.thumb=x.thumb AND b.n=x.n
    LEFT JOIN smart_covers c ON c.person=x.person AND c.thumb=x.thumb
    WHERE `+currentPortraitPhoto()+`
    ORDER BY (g.name<>'') DESC,g.copies DESC,g.id`)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	// Budget serialized bytes including escaped paths, box coordinates and
	// separators. Truncate only between complete groups.
	budget := (2 << 20) - 256
	var person personSummary
	appendGroup := func() bool {
		if person.ID == 0 {
			return true
		}
		raw, _ := json.Marshal(person)
		budget -= len(raw) + 1
		if budget < 0 || len(out.People) >= 10000 {
			out.Truncated = true
			return false
		}
		out.People = append(out.People, person)
		return true
	}
	for rows.Next() {
		var row personSummary
		var path, raw string
		var selected bool
		if err = rows.Scan(&row.ID, &row.Name, &row.Count, &path, &raw, &selected); err != nil {
			return out, err
		}
		if row.ID != person.ID {
			if !appendGroup() {
				return out, nil
			}
			person = row
		}
		person.consider(path, raw, selected)
	}
	if err = rows.Err(); err != nil {
		return out, err
	}
	appendGroup()
	return out, nil
}
