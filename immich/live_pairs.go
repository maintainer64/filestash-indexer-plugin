package main

import (
	"context"
	"database/sql"
	"path"
)

type livePair struct {
	Photo           string `json:"photo"`
	Video           string `json:"video"`
	PhotoStamp      string `json:"photo_stamp"`
	VideoStamp      string `json:"video_stamp"`
	PhotoBytes      int64  `json:"photo_bytes"`
	VideoBytes      int64  `json:"video_bytes"`
	PhotoModifiedMS int64  `json:"photo_modified_ms"`
	VideoModifiedMS int64  `json:"video_modified_ms"`
}

// Older indexers have no live_pairs view. The indexer resolves one-to-one
// matches by embedded identifier. Only accept the exact versions already
// selected by catalogSelect, including its folder and dirty-path checks.
func indexedPairs(ctx context.Context, tx *sql.Tx, items []Asset) error {
	var available bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(
		SELECT 1 FROM sqlite_schema WHERE type='view' AND name='live_pairs')`).Scan(&available); err != nil || !available {
		return err
	}
	rows, err := tx.QueryContext(ctx, "SELECT photo,video,photo_stamp,video_stamp FROM live_pairs")
	if err != nil {
		return err
	}
	defer rows.Close()
	var paths map[string]int
	for rows.Next() {
		var pair livePair
		if err := rows.Scan(&pair.Photo, &pair.Video, &pair.PhotoStamp, &pair.VideoStamp); err != nil {
			return err
		}
		if paths == nil {
			paths = make(map[string]int, len(items))
			for i := range items {
				paths[items[i].Path] = i
			}
		}
		i, photo := paths[pair.Photo]
		j, video := paths[pair.Video]
		if photo && video && items[i].Kind == "IMAGE" && items[j].Kind == "VIDEO" &&
			items[i].Stamp == pair.PhotoStamp && items[j].Stamp == pair.VideoStamp &&
			path.Dir(pair.Photo) == path.Dir(pair.Video) {
			items[i].indexedVideoID = items[j].ID
		}
	}
	return rows.Err()
}

// Resolve receipts first, independent of row order. Only confirmed receipts
// are exported to the local Filestash backend. Every client-facing route
// uses the same resulting LiveID and Hidden fields, including delta sync.
func (s *viewSnapshot) linkLivePhotos() {
	s.receiptPairs = []livePair{}
	claimed := make(map[string]bool)
	for i := range s.items {
		p := &s.items[i]
		if p.Upload.LiveID == "" {
			continue
		}
		j, ok := s.lookup[p.Upload.LiveID]
		if !ok || p.Kind != "IMAGE" || s.items[j].Kind != "VIDEO" ||
			p.Upload.Owner == "" || s.items[j].Upload.Owner != p.Upload.Owner {
			p.Upload.LiveID = ""
			continue
		}
		v := &s.items[j]
		v.Upload.Hidden = true
		claimed[v.ID] = true
		s.receiptPairs = append(s.receiptPairs, livePair{
			Photo: p.Path, Video: v.Path, PhotoStamp: p.Stamp, VideoStamp: v.Stamp,
			PhotoBytes: p.Size, VideoBytes: v.Size,
			PhotoModifiedMS: p.Modified.UnixMilli(), VideoModifiedMS: v.Modified.UnixMilli(),
		})
	}
	for i := range s.items {
		p := &s.items[i]
		if p.indexedVideoID == "" || p.Upload.LiveID != "" || claimed[p.indexedVideoID] {
			continue
		}
		if j, ok := s.lookup[p.indexedVideoID]; ok {
			p.Upload.LiveID = p.indexedVideoID
			s.items[j].Upload.Hidden = true
		}
	}
}
