package main

import (
	"bytes"
	"image"
	"image/draw"
	"image/jpeg"
	"math"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// Boxes use the orientation and fractional coordinates of the cached JPEG.
// Allow only rounding error along the bottom and right edges.
func validFaceBox(box []float64) bool {
	return len(box) == 4 && box[0] >= 0 && box[1] >= 0 && box[2] > 0 && box[3] > 0 &&
		box[0]+box[2] <= 1.00001 && box[1]+box[3] <= 1.00001
}

// Use the same deterministic cover for the REST portrait and mobile sync.
func betterPortrait(nextID string, next photoFace, prevID string, prev photoFace) bool {
	nextBox, prevBox := next.Box, prev.Box
	if !validFaceBox(nextBox) {
		return false
	}
	if prevID == "" || !validFaceBox(prevBox) {
		return true
	}
	if next.preferred != prev.preferred {
		return next.preferred
	}
	a, b := nextBox[2]*nextBox[3], prevBox[2]*prevBox[3]
	return a > b || (a == b && nextID < prevID)
}

// Immich 4.0.1 AssetResponseDto.people contains unique PersonResponseDto
// entries. The per-photo bounding boxes are sent separately by mobile sync.
func personDTO(face photoFace) map[string]any {
	var name, thumbnail any
	if face.Name != "" {
		name = face.Name
	}
	if validFaceBox(face.Box) {
		thumbnail = "/api/people/" + face.ID + "/thumbnail"
	}
	return map[string]any{
		"id": face.ID, "name": name, "thumbnailPath": thumbnail, "birthDate": nil,
		"isHidden": false, "isFavorite": false,
		"otherPeople": []any{}, "sharedBy": []any{}, "sharedWith": []any{},
	}
}

func assetPeopleDTO(a Asset, idx photoIndex) []any {
	out := []any{}
	if !idx.Faces || a.Upload.Hidden {
		return out
	}
	seen := make(map[string]bool)
	for _, face := range idx.People[a.ID] {
		if !livePhotoID.MatchString(face.ID) || seen[face.ID] {
			continue
		}
		seen[face.ID] = true
		out = append(out, personDTO(face))
	}
	return out
}

type portraitSource struct {
	asset *Asset
	face  photoFace
}

type personSummary struct {
	face      photoFace
	count     int
	lastAsset string
	covers    []portraitSource
}

// Keep a small ordered fallback list in case a JPEG was evicted. Different
// detections in one image must never cause repeated reads of that image.
func (p *personSummary) addCover(asset *Asset, face photoFace) {
	next := portraitSource{asset, face}
	for i, old := range p.covers {
		if betterPortrait(next.asset.ID, next.face, old.asset.ID, old.face) {
			p.covers[i], next = next, old
		}
		if old.asset == asset {
			return
		}
	}
	if len(p.covers) < 3 {
		p.covers = append(p.covers, next)
	}
}

// Work only from the current snapshot. A stale face row cannot grant access
// to an asset. Hold at most three cover candidates for one thumbnail request.
func visiblePeople(snap viewSnapshot, idx photoIndex, onlyID string, thumbnail bool) map[string]*personSummary {
	groups := make(map[string]*personSummary)
	if !idx.Faces {
		return groups
	}
	for assetID, faces := range idx.People {
		i, ok := snap.lookup[assetID]
		if !ok || snap.items[i].ID != assetID || snap.items[i].Upload.Hidden {
			continue
		}
		for _, face := range faces {
			if (onlyID != "" && face.ID != onlyID) || !livePhotoID.MatchString(face.ID) {
				continue
			}
			p := groups[face.ID]
			if p == nil {
				p = &personSummary{face: face}
				groups[face.ID] = p
			}
			if p.lastAsset != assetID {
				p.count++
				p.lastAsset = assetID
			}
			if !validFaceBox(face.Box) {
				continue
			}
			p.face.Box = face.Box
			if thumbnail {
				p.addCover(&snap.items[i], face)
			}
		}
	}
	return groups
}

func cropPortrait(src []byte, box []float64) []byte {
	if !validFaceBox(box) || len(src) > 1<<20 {
		return nil
	}
	cfg, err := jpeg.DecodeConfig(bytes.NewReader(src))
	if err != nil || cfg.Width > 400 || cfg.Height > 400 {
		return nil
	}
	w, h := float64(cfg.Width), float64(cfg.Height)
	if box[2]*w < 1 || box[3]*h < 1 {
		return nil
	}
	img, err := jpeg.Decode(bytes.NewReader(src))
	if err != nil {
		return nil
	}
	side := min(cfg.Width, cfg.Height, int(math.Ceil(1.35*max(box[2]*w, box[3]*h))))
	left := int(math.Round((box[0]+box[2]/2)*w - float64(side)/2))
	top := int(math.Round((box[1]+box[3]/2)*h - float64(side)/2))
	at := image.Pt(max(0, min(left, cfg.Width-side)), max(0, min(top, cfg.Height-side)))
	crop := image.NewRGBA(image.Rect(0, 0, side, side))
	draw.Draw(crop, crop.Bounds(), img, at, draw.Src)
	var out bytes.Buffer
	if jpeg.Encode(&out, crop, &jpeg.Options{Quality: 88}) != nil {
		return nil
	}
	return out.Bytes()
}

func peoplePage(q url.Values) (page, size int, ok bool) {
	page, size = 1, 500
	if q.Has("page") {
		page, _ = strconv.Atoi(q.Get("page"))
	}
	if q.Has("size") {
		size, _ = strconv.Atoi(q.Get("size"))
	}
	for _, key := range []string{"isHidden", "isFavorite", "withHidden"} {
		if q.Has(key) && q.Get(key) != "true" && q.Get(key) != "false" {
			return 0, 0, false
		}
	}
	for _, values := range q {
		if len(values) != 1 {
			return 0, 0, false
		}
	}
	return page, size, page > 0 && int64(page) <= 1<<53-1 && size > 0 && size <= 1000 &&
		!q.Has("closestAssetId") && !q.Has("closestPersonId")
}

func listPeople(w http.ResponseWriter, r *http.Request, snap viewSnapshot, idx photoIndex, search bool) {
	q, err := url.ParseQuery(r.URL.RawQuery)
	page, size, ok := peoplePage(q)
	name := strings.TrimSpace(q.Get("name"))
	if err != nil || !ok || !utf8.ValidString(name) || len(name) > 512 || (search && !q.Has("name")) {
		reject(w, http.StatusBadRequest)
		return
	}
	name = strings.ToLower(name)
	var groups []*personSummary
	if !q.Has("sharedById") && !q.Has("sharedWithId") && q.Get("isHidden") != "true" && q.Get("isFavorite") != "true" && (!search || name != "") {
		for _, p := range visiblePeople(snap, idx, "", false) {
			if name == "" || strings.Contains(strings.ToLower(p.face.Name), name) {
				groups = append(groups, p)
			}
		}
	}
	sort.Slice(groups, func(i, j int) bool {
		a, b := groups[i], groups[j]
		if (a.face.Name == "") != (b.face.Name == "") {
			return a.face.Name != ""
		}
		if a.count != b.count {
			return a.count > b.count
		}
		if a.face.Name != b.face.Name {
			return a.face.Name < b.face.Name
		}
		return a.face.ID < b.face.ID
	})
	if search {
		page, size = 1, 100
	}
	start := len(groups)
	if page-1 <= len(groups)/size {
		start = (page - 1) * size
	}
	stop := min(start+size, len(groups))
	people := make([]any, 0, stop-start)
	for _, p := range groups[start:stop] {
		people = append(people, personDTO(p.face))
	}
	if search {
		mobileResponse(w, r, people)
		return
	}
	mobileResponse(w, r, map[string]any{"people": people, "total": len(groups), "hidden": 0, "hasNextPage": stop < len(groups)})
}

func (v *viewServer) servePeople(w http.ResponseWriter, r *http.Request, snap viewSnapshot, _ User, idx photoIndex) bool {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		return false
	}
	switch r.URL.Path {
	case "/api/people", "/api/search/person":
		listPeople(w, r, snap, idx, r.URL.Path == "/api/search/person")
		return true
	}
	rest, ok := strings.CutPrefix(r.URL.Path, "/api/people/")
	if !ok {
		return false
	}
	id, op, slash := strings.Cut(rest, "/")
	if !livePhotoID.MatchString(id) || (slash && op != "statistics" && op != "thumbnail") {
		reject(w, http.StatusNotFound)
		return true
	}
	p := visiblePeople(snap, idx, id, op == "thumbnail")[id]
	if p == nil {
		reject(w, http.StatusNotFound)
		return true
	}
	switch op {
	case "":
		mobileResponse(w, r, personDTO(p.face))
	case "statistics":
		mobileResponse(w, r, map[string]int{"assets": p.count})
	case "thumbnail":
		for _, cover := range p.covers {
			if r.Context().Err() != nil {
				return true
			}
			raw, err := v.db.Thumbnail(r.Context(), *cover.asset)
			if err != nil {
				continue
			}
			if portrait := cropPortrait(raw, cover.face.Box); portrait != nil {
				w.Header().Set("Content-Type", "image/jpeg")
				http.ServeContent(w, r, "portrait.jpg", time.Time{}, bytes.NewReader(portrait))
				return true
			}
		}
		reject(w, http.StatusNotFound)
	}
	return true
}
