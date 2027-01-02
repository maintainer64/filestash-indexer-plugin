package main

import (
	"cmp"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Each login has its own cursors. Only retain identifiers and revisions here,
// never copies of the library, media, serialized events or request bodies.
type syncState struct {
	mu               sync.Mutex
	seq              uint64
	user             User
	userRev          uint64
	known            map[string]syncEntry
	removed          map[string]uint64
	issued, ack      map[string]uint64
	people           syncRecords[[32]byte]
	faces            syncRecords[[4]uint16]
	photoTime        int64
	preferencesRev   uint64
	preferencesFaces bool
}

type syncEntry struct {
	rev, exifRev, seen uint64
	upload             uploadInfo
	durationMS         int32
}

type syncEvent struct {
	Type string `json:"type"`
	Data any    `json:"data"`
	Ack  string `json:"ack"`
}

type syncRequest struct {
	Types []string `json:"types"`
	Reset bool     `json:"reset"`
	Acks  []string `json:"acks"`
}

func (s *syncState) handle(w http.ResponseWriter, r *http.Request, assets []Asset, u User, indexes ...photoIndex) {
	stream := r.URL.Path == "/api/sync/stream"
	if !stream && r.URL.Path != "/api/sync/ack" {
		http.NotFound(w, r)
		return
	}
	if !stream && (r.Method == http.MethodGet || r.Method == http.MethodHead) {
		mobileResponse(w, r, s.checkpoints())
		return
	}
	if r.Method != http.MethodPost && (stream || r.Method != http.MethodDelete) {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 128<<10))
	var req syncRequest
	if err != nil || (len(body) > 0 && json.Unmarshal(body, &req) != nil) {
		http.Error(w, "invalid sync request", http.StatusBadRequest)
		return
	}
	switch {
	case stream:
		if req.Types == nil {
			http.Error(w, "missing sync types", http.StatusBadRequest)
			return
		}
		plan := s.plan(req, assets, u, indexes...)
		w.Header().Set("Content-Type", "application/jsonlines+json")
		w.Header().Set("X-Accel-Buffering", "no")
		plan.write(w, r, assets, u)
	case r.Method == http.MethodDelete:
		s.clear(req.Types)
		w.WriteHeader(http.StatusNoContent)
	default:
		if !s.accept(req.Acks) {
			http.Error(w, "invalid sync acknowledgements", http.StatusBadRequest)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

func syncAck(kind string, rev uint64) string {
	return kind + "|" + strconv.FormatUint(rev, 10)
}

func (s *syncState) checkpoints() []map[string]string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]map[string]string, 0, len(s.ack))
	for _, kind := range slices.Sorted(maps.Keys(s.ack)) {
		out = append(out, map[string]string{"type": kind, "ack": syncAck(kind, s.ack[kind])})
	}
	return out
}

func (s *syncState) clear(types []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if types == nil {
		clear(s.ack)
		clear(s.issued)
	}
	for _, kind := range types {
		delete(s.ack, kind)
		delete(s.issued, kind)
	}
}

func (s *syncState) accept(acks []string) bool {
	if acks == nil || len(acks) > 1000 {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	// Validate the whole batch before committing any checkpoint. Late or
	// duplicate acks cannot rewind a device or advance it past an issued ID.
	next := make(map[string]uint64)
	for _, raw := range acks {
		kind, id, ok := strings.Cut(raw, "|")
		n, err := strconv.ParseUint(id, 10, 64)
		if !ok || err != nil || n == 0 || n > s.issued[kind] {
			return false
		}
		next[kind] = max(next[kind], n)
	}
	for kind, n := range next {
		s.ack[kind] = max(s.ack[kind], n)
	}
	for kind, removed := range map[string]map[string]uint64{
		"AssetDeleteV1": s.removed, "PersonDeleteV1": s.people.removed, "AssetFaceDeleteV1": s.faces.removed,
	} {
		if n := next[kind]; n > 0 {
			maps.DeleteFunc(removed, func(_ string, rev uint64) bool { return rev <= n })
		}
	}
	return true
}

type syncRevision struct {
	rev   uint64
	index int
}

type syncRemoval struct {
	rev uint64
	id  string
}

type syncPlan struct {
	profiles                        []syncEvent
	removed                         []syncRemoval
	changed, exifChanged            []syncRevision
	assetAfter, exifAfter, complete uint64
	people, faces                   syncDelta
	preferences                     *syncEvent
}

// The mobile client POSTs an ack for the final line of each batch *during*
// the stream. Build a lightweight snapshot under lock, then release the lock
// before writing to the network. Revisions survive reordering and retries.
func (s *syncState) plan(req syncRequest, assets []Asset, u User, indexes ...photoIndex) syncPlan {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ack == nil || req.Reset {
		s.ack = make(map[string]uint64)
		s.issued = make(map[string]uint64)
	}
	if s.userRev == 0 || s.user != u {
		s.seq++
		s.user, s.userRev = u, s.seq
	}
	var p syncPlan
	for _, pair := range [][2]string{{"AuthUsersV1", "AuthUserV1"}, {"AuthUsersV2", "AuthUserV2"}, {"UsersV1", "UserV1"}} {
		kind := pair[1]
		if slices.Contains(req.Types, pair[0]) && s.ack[kind] < s.userRev {
			s.issued[kind] = s.userRev
			p.profiles = append(p.profiles, syncEvent{kind, syncProfile(u, kind), syncAck(kind, s.userRev)})
		}
	}
	// Duration can arrive after the initial sync. Track the two cursors
	// separately so this update never resends unchanged EXIF records.
	p.assetAfter, p.exifAfter = math.MaxUint64, math.MaxUint64
	if slices.Contains(req.Types, "AssetsV2") {
		p.assetAfter = s.ack["AssetV2"]
	}
	if slices.Contains(req.Types, "AssetExifsV1") {
		p.exifAfter = s.ack["AssetExifV1"]
	}
	if min(p.assetAfter, p.exifAfter) != math.MaxUint64 {
		s.track(&p, assets)
	}
	if len(indexes) > 0 {
		s.trackPhotos(&p, req.Types, assets, u, indexes[0])
		// The mobile people store reads minimumFaces from synced preferences.
		const kind = "UserMetadataV1"
		if slices.Contains(req.Types, kind) {
			if s.preferencesRev < s.userRev || s.preferencesFaces != indexes[0].Faces {
				s.seq++
				s.preferencesRev, s.preferencesFaces = s.seq, indexes[0].Faces
			}
			if s.ack[kind] < s.preferencesRev {
				s.issued[kind] = s.preferencesRev
				data := map[string]any{"userId": u.ID, "key": "preferences", "value": mobilePreferences(s.preferencesFaces)}
				p.preferences = &syncEvent{kind, data, syncAck(kind, s.preferencesRev)}
			}
		}
	}
	s.seq++
	p.complete = s.seq
	s.issued["SyncCompleteV1"] = s.seq
	return p
}

// The catalog ID identifies a file version. A replacement is therefore a
// removal followed by an insertion, even if the file name has not changed.
func (s *syncState) track(p *syncPlan, assets []Asset) {
	if s.known == nil {
		if p.assetAfter != math.MaxUint64 {
			p.changed = make([]syncRevision, 0, len(assets))
		}
		if p.exifAfter != math.MaxUint64 {
			p.exifChanged = make([]syncRevision, 0, len(assets))
		}
		s.known = make(map[string]syncEntry, len(assets))
		s.removed = make(map[string]uint64)
	}
	s.seq++
	marker := s.seq
	for i := range assets {
		id := assets[i].ID
		entry := s.known[id]
		newVersion := entry.rev == 0 || entry.upload != assets[i].Upload
		if newVersion || entry.durationMS != assets[i].durationMS {
			s.seq++
			entry.rev = s.seq
			entry.durationMS = assets[i].durationMS
			if newVersion {
				entry.exifRev = s.seq
				entry.upload = assets[i].Upload
				delete(s.removed, id)
			}
		}
		entry.seen = marker
		s.known[id] = entry
		if entry.rev > p.assetAfter {
			p.changed = append(p.changed, syncRevision{entry.rev, i})
		}
		if entry.exifRev > p.exifAfter {
			p.exifChanged = append(p.exifChanged, syncRevision{entry.exifRev, i})
		}
	}
	for id, entry := range s.known {
		if entry.seen != marker {
			delete(s.known, id)
			s.seq++
			s.removed[id] = s.seq
		}
	}
	if p.assetAfter != math.MaxUint64 {
		for id, rev := range s.removed {
			p.removed = append(p.removed, syncRemoval{rev, id})
			s.issued["AssetDeleteV1"] = max(s.issued["AssetDeleteV1"], rev)
		}
	}
	issue := func(kind string, updates []syncRevision) {
		if n := len(updates); n > 0 {
			slices.SortFunc(updates, func(a, b syncRevision) int { return cmp.Compare(a.rev, b.rev) })
			s.issued[kind] = max(s.issued[kind], updates[n-1].rev)
		}
	}
	issue("AssetV2", p.changed)
	issue("AssetExifV1", p.exifChanged)
	slices.SortFunc(p.removed, func(a, b syncRemoval) int { return cmp.Compare(a.rev, b.rev) })
}

func (p syncPlan) write(w http.ResponseWriter, r *http.Request, assets []Asset, u User) {
	enc := json.NewEncoder(w)
	send := func(e syncEvent) bool {
		return r.Context().Err() == nil && enc.Encode(e) == nil
	}
	for _, e := range p.profiles {
		if !send(e) {
			return
		}
	}
	for _, d := range p.removed {
		if !send(syncEvent{"AssetDeleteV1", map[string]string{"assetId": d.id}, syncAck("AssetDeleteV1", d.rev)}) {
			return
		}
	}
	for _, c := range p.changed {
		if !send(syncEvent{"AssetV2", syncAsset(assets[c.index], u), syncAck("AssetV2", c.rev)}) {
			return
		}
	}
	for _, c := range p.exifChanged {
		if !send(syncEvent{"AssetExifV1", syncExif(assets[c.index]), syncAck("AssetExifV1", c.rev)}) {
			return
		}
	}
	for _, delta := range []*syncDelta{&p.people, &p.faces} {
		for _, d := range delta.removed {
			if !send(syncEvent{delta.deleteKind, map[string]string{delta.deleteID: d.id}, syncAck(delta.deleteKind, d.rev)}) {
				return
			}
		}
		for _, change := range delta.changed {
			if !send(syncEvent{delta.kind, change.data, syncAck(delta.kind, change.rev)}) {
				return
			}
		}
	}
	if p.preferences != nil && !send(*p.preferences) {
		return
	}
	send(syncEvent{"SyncCompleteV1", struct{}{}, syncAck("SyncCompleteV1", p.complete)})
}

// People and asset faces have independent checkpoints. Each device stores
// only revisions and fingerprints, never names or thumbnail contents.
type syncRecords[T comparable] struct {
	known   map[string]syncRecord[T]
	removed map[string]uint64
}

type syncRecord[T comparable] struct {
	signature T
	rev, seen uint64
	updated   int64
}

type syncDelta struct {
	kind, deleteKind, deleteID string
	removed                    []syncRemoval
	changed                    []syncUpdate
}

type syncUpdate struct {
	rev  uint64
	data any
}

func (rows *syncRecords[T]) observe(s *syncState, marker uint64, id string, signature T) syncRecord[T] {
	if rows.known == nil {
		rows.known = make(map[string]syncRecord[T])
		rows.removed = make(map[string]uint64)
	}
	rec := rows.known[id]
	if rec.rev == 0 || rec.signature != signature {
		s.seq++
		rec.rev, rec.signature, rec.updated = s.seq, signature, s.photoTime
		delete(rows.removed, id)
	}
	rec.seen = marker
	rows.known[id] = rec
	return rec
}

func (rows *syncRecords[T]) finish(s *syncState, marker uint64, d *syncDelta) {
	for id, rec := range rows.known {
		if rec.seen != marker {
			delete(rows.known, id)
			s.seq++
			rows.removed[id] = s.seq
		}
	}
	for id, rev := range rows.removed {
		d.removed = append(d.removed, syncRemoval{rev, id})
		s.issued[d.deleteKind] = max(s.issued[d.deleteKind], rev)
	}
	// The app acknowledges only the last item per same-type batch.
	slices.SortFunc(d.removed, func(a, b syncRemoval) int { return cmp.Compare(a.rev, b.rev) })
	slices.SortFunc(d.changed, func(a, b syncUpdate) int { return cmp.Compare(a.rev, b.rev) })
	if n := len(d.changed); n > 0 {
		s.issued[d.kind] = max(s.issued[d.kind], d.changed[n-1].rev)
	}
}

func photoFaceID(assetID, personID string) string {
	id := sha256.Sum256([]byte("immich-view/asset-face\x00" + assetID + "\x00" + personID))
	id[6] = id[6]&0xf | 0x40
	id[8] = id[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", id[:4], id[4:6], id[6:8], id[8:10], id[10:16])
}

func (s *syncState) trackPhotos(p *syncPlan, types []string, assets []Asset, u User, index photoIndex) {
	people := slices.Contains(types, "PeopleV1")
	if people {
		p.people = syncDelta{kind: "PersonV1", deleteKind: "PersonDeleteV1", deleteID: "personId"}
	}
	for _, version := range []string{"V3", "V2"} {
		if slices.Contains(types, "AssetFaces"+version) {
			p.faces = syncDelta{kind: "AssetFace" + version, deleteKind: "AssetFaceDeleteV1", deleteID: "assetFaceId"}
			break
		}
	}
	if !people && p.faces.kind == "" {
		return
	}
	s.seq++
	marker := s.seq
	// The mobile client keys its portrait cache by updatedAt in milliseconds.
	// Keep that timestamp stable across retries, including a reordered list.
	s.photoTime = max(s.photoTime+1, time.Now().UnixMilli())
	type portrait struct {
		assetID string
		face    photoFace
	}
	portraits := make(map[string]portrait)
	if index.Faces && len(index.People) > 0 {
		for i := range assets {
			asset := &assets[i]
			if asset.Upload.Hidden || asset.Kind != "IMAGE" {
				continue
			}
			for _, face := range index.People[asset.ID] {
				if !livePhotoID.MatchString(face.ID) {
					continue
				}
				if people {
					prev, seen := portraits[face.ID]
					if !seen {
						prev.face.Name = face.Name
					}
					if betterPortrait(asset.ID, face, prev.assetID, prev.face) {
						prev.assetID, prev.face = asset.ID, face
					}
					portraits[face.ID] = prev
				}
				if p.faces.kind != "" {
					id := photoFaceID(asset.ID, face.ID)
					if s.faces.known[id].seen == marker {
						continue
					}
					box := syncFaceBox(face.Box)
					rec := s.faces.observe(s, marker, id, box)
					if rec.rev > s.ack[p.faces.kind] {
						p.faces.changed = append(p.faces.changed, syncUpdate{rec.rev, syncAssetFace(id, asset.ID, face.ID, box)})
					}
				}
			}
		}
	}
	if people {
		for id, portrait := range portraits {
			cover := ""
			if portrait.assetID != "" {
				// Immich's faceAssetId references the asset-face row, not the media ID.
				cover = photoFaceID(portrait.assetID, id)
			}
			signature := sha256.Sum256([]byte(fmt.Sprintf("%s\x00%s\x00%v\x00%s", u.ID, cover, syncFaceBox(portrait.face.Box), portrait.face.Name)))
			rec := s.people.observe(s, marker, id, signature)
			if rec.rev > s.ack[p.people.kind] {
				p.people.changed = append(p.people.changed, syncUpdate{rec.rev, syncPerson(id, portrait.face.Name, cover, u.ID, rec.updated)})
			}
		}
		s.people.finish(s, marker, &p.people)
	}
	if p.faces.kind != "" {
		s.faces.finish(s, marker, &p.faces)
	}
}
