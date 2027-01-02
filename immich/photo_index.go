package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// Count different photo versions, not face boxes or paths to the same
// thumbnail. A name is an explicit choice and bypasses this minimum.
const minimumFaces = 3

type portraitPhotos [minimumFaces]string

func (p *portraitPhotos) observe(thumb string) {
	for i, seen := range p {
		if seen == thumb {
			return
		}
		if seen == "" {
			p[i] = thumb
			return
		}
	}
}

type photoFace struct {
	ID, Name  string
	Box       []float64
	preferred bool
}

type photoIndex struct {
	Faces, Description bool
	People             map[string][]photoFace
	Rank               func(context.Context, string) (map[string]int, error)
	RankAsset          func(context.Context, string) (map[string]int, error)
}

// A separate, opt-in credential enables the shared index. There is no
// network discovery, environment proxy or redirect to an arbitrary host.
type rankingClient struct {
	catalog       *catalogReader
	key, endpoint string
	http          *http.Client
}

func newRankingClient(c *catalogReader, path string, port int) (*rankingClient, error) {
	if !filepath.IsAbs(path) || port < 1 || port > 65535 {
		return nil, os.ErrInvalid
	}
	f, canonical, err := openRankingKey(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	for _, p := range []string{c.root.Name(), c.thumbs.Name()} {
		rel, e := filepath.Rel(strings.ToLower(p), strings.ToLower(canonical))
		if e == nil && filepath.IsLocal(rel) {
			return nil, os.ErrInvalid
		}
	}
	token, err := readTokenContents(f)
	if err != nil {
		return nil, err
	}
	return &rankingClient{
		catalog: c, key: token, endpoint: fmt.Sprintf("http://127.0.0.1:%d/v1/photo-search", port),
		http: &http.Client{
			Timeout: 14 * time.Second, Transport: &http.Transport{MaxConnsPerHost: 4, IdleConnTimeout: 30 * time.Second},
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}, nil
}

func (c *rankingClient) enabled(ctx context.Context) (photoIndex, error) {
	if c == nil {
		return photoIndex{}, nil
	}
	var cfg photoIndex
	err := c.catalog.db.QueryRowContext(ctx, `SELECT coalesce(json_extract(data,'$.description'),0),coalesce(json_extract(data,'$.faces'),0)
 FROM smart_config WHERE id=1`).Scan(&cfg.Description, &cfg.Faces)
	return cfg, err
}

// Only join the current catalog's visible photo versions. A hidden identity,
// deleted photograph, pending move or unattached legacy signature gives no face.
func (c *rankingClient) forSnapshot(ctx context.Context, s viewSnapshot) (photoIndex, error) {
	cfg, err := c.enabled(ctx)
	if err != nil || c == nil {
		return cfg, err
	}
	if cfg.Description {
		cfg.Rank = func(ctx context.Context, q string) (map[string]int, error) { return c.rank(ctx, s, q, "") }
		cfg.RankAsset = func(ctx context.Context, id string) (map[string]int, error) {
			i, ok := s.lookup[id]
			if !ok || s.items[i].Upload.Hidden || s.items[i].Kind != "IMAGE" {
				return nil, nil
			}
			key, e := c.catalog.current(ctx, s.items[i])
			if e != nil || !catalogThumbKey.MatchString(key) {
				return nil, nil
			}
			return c.rank(ctx, s, "", key)
		}
	}
	if !cfg.Faces {
		return cfg, nil
	}
	// Older indexes do not have a cover table. A preference may only
	// prioritize a face already visible to this snapshot, never add a face.
	var hasCovers bool
	if err := c.catalog.db.QueryRowContext(ctx, `SELECT EXISTS(
        SELECT 1 FROM sqlite_schema WHERE type='table' AND name='smart_covers')`).Scan(&hasCovers); err != nil {
		return photoIndex{}, err
	}
	preferred := "0"
	if hasCovers {
		preferred = "EXISTS(SELECT 1 FROM smart_covers c WHERE c.person=p.id AND c.thumb=x.thumb)"
	}
	rows, err := c.catalog.db.QueryContext(ctx, `
 SELECT f.path,f.stamp,f.thumb,p.id,p.name,b.box,`+preferred+` FROM (`+catalogSelect+`) f
 JOIN smart_faces x ON f.thumb=x.thumb JOIN smart_people p ON x.person=p.id
 JOIN smart_boxes b ON b.thumb=x.thumb AND b.n=x.n
 WHERE f.kind='photo' AND f.thumb<>'' AND p.ignored=0 AND
 EXISTS(SELECT 1 FROM smart_config WHERE id=1 AND json_extract(data,'$.faces')=1)
 ORDER BY f.path,x.n`, c.catalog.root.Name())
	if err != nil {
		return photoIndex{}, err
	}
	defer rows.Close()
	cfg.People = make(map[string][]photoFace)
	captures := make(map[string]portraitPhotos)
	for rows.Next() {
		var a Asset
		var id int64
		var thumb, name, raw string
		var selected bool
		if err := rows.Scan(&a.Path, &a.Stamp, &thumb, &id, &name, &raw, &selected); err != nil {
			return photoIndex{}, err
		}
		c.catalog.identify(&a)
		i, ok := s.lookup[a.ID]
		if !ok || s.items[i].Upload.Hidden || s.items[i].Kind != "IMAGE" || id <= 0 {
			continue
		}
		var box []float64
		if json.Unmarshal([]byte(raw), &box) != nil || !validFaceBox(box) {
			continue
		}
		h := sha256.Sum256([]byte(fmt.Sprintf("immich-view/person\x00%s\x00%d", c.catalog.root.Name(), id)))
		h[6] = h[6]&15 | 0x40
		h[8] = h[8]&63 | 0x80
		pid := fmt.Sprintf("%x-%x-%x-%x-%x", h[:4], h[4:6], h[6:8], h[8:10], h[10:16])
		if name == "" {
			seen := captures[pid]
			seen.observe(thumb)
			captures[pid] = seen
		}
		cfg.People[a.ID] = append(cfg.People[a.ID], photoFace{ID: pid, Name: name, Box: box, preferred: selected})
	}
	if err := rows.Err(); err != nil {
		return photoIndex{}, err
	}
	// Filter once before publishing the immutable snapshot. REST, search,
	// details and mobile deltas must agree on both people and their links.
	// The indexer retains every observation for future matches. The third
	// visible capture publishes all three even if the files did not change.
	for id, faces := range cfg.People {
		faces = slices.DeleteFunc(faces, func(face photoFace) bool {
			return face.Name == "" && captures[face.ID][minimumFaces-1] == ""
		})
		if len(faces) == 0 {
			delete(cfg.People, id)
		} else {
			cfg.People[id] = faces
		}
	}
	return cfg, nil
}

// The indexer uses the same ranking function as Filestash. Intersect its
// ordered, version-bound UUIDs with this device's snapshot before paging.
func (c *rankingClient) rank(ctx context.Context, s viewSnapshot, query, reference string) (map[string]int, error) {
	body, err := json.Marshal(map[string]string{"q": query, "reference": reference})
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.key)
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	expected := fmt.Sprintf("%x", sha256.Sum256([]byte(c.catalog.root.Name())))
	if resp.StatusCode != 200 || resp.Header.Get("X-Indexer-Root-SHA256") != expected {
		return nil, errors.New("unavailable or mismatched photo index")
	}
	var ids []string
	dec := json.NewDecoder(io.LimitReader(resp.Body, 4<<20))
	if dec.Decode(&ids) != nil || ids == nil || len(ids) > 100000 || dec.Decode(new(any)) != io.EOF {
		return nil, errors.New("invalid search results")
	}
	ranks := make(map[string]int, len(ids))
	for pos, id := range ids {
		if i, ok := s.lookup[id]; ok && !s.items[i].Upload.Hidden {
			ranks[id] = pos
		}
	}
	return ranks, nil
}
