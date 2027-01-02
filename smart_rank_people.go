package main

import (
	"cmp"
	"context"
	"database/sql"
	"slices"
)

// Only reorder the existing, access-checked list. Keep even incompatible
// groups available in the picker. The merge transaction rechecks membership,
// model compatibility and same-photo conflicts before making any changes.
func (c *catalog) rankPortraits(ctx context.Context, out *peopleResponse, target int64) error {
	scores := make(map[int64]float64, len(out.People))
	for _, p := range out.People {
		scores[p.ID] = -1
	}
	if _, ok := scores[target]; !ok {
		return sql.ErrNoRows
	}
	// Use the same representative captures as the matcher. Read each vector
	// once, with memory bounded by the directory size.
	rows, err := c.db.QueryContext(ctx, `SELECT s.person,f.vector
 FROM smart_samples s INDEXED BY smart_selected
 CROSS JOIN smart_faces f INDEXED BY smart_person ON s.person=f.person AND s.thumb=f.thumb
 JOIN smart_people p ON s.person=p.id AND p.ignored=0
 WHERE s.selected=1 AND length(f.vector)=?
 AND EXISTS(SELECT 1 FROM files f WHERE f.thumb=s.thumb AND `+currentPortraitPhoto()+`)
 ORDER BY s.person`, faceDimensions*4)
	if err != nil {
		return err
	}
	defer rows.Close()
	// Keep a single unit vector per visible group. No biometric values are
	// returned by the API. Groups with no suitable examples stay at the end.
	centers := make(map[int64][]float32, len(scores))
	for rows.Next() {
		var id int64
		var raw []byte
		if err = rows.Scan(&id, &raw); err != nil {
			return err
		}
		if _, ok := scores[id]; !ok {
			continue
		}
		if centers[id] == nil {
			centers[id] = make([]float32, faceDimensions)
		}
		for j, x := range unpackVector(raw) {
			centers[id][j] += x
		}
	}
	if err = rows.Err(); err != nil {
		return err
	}
	ref, err := unitVector(centers[target], faceDimensions)
	if err != nil {
		return sql.ErrNoRows
	}
	for id, v := range centers {
		if vec, e := unitVector(v, faceDimensions); e == nil {
			scores[id] = dotVector(ref, vec)
		}
	}
	slices.SortStableFunc(out.People, func(a, b personSummary) int { return cmp.Compare(scores[b.ID], scores[a.ID]) })
	return nil
}
