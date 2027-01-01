package main

import (
	"cmp"
	"encoding/json"
	"io"
	"maps"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
)

// Each login has its own cursors. Only retain identifiers and revisions here,
// never copies of the library, media, serialized events or request bodies.
type syncState struct {
	mu          sync.Mutex
	seq         uint64
	user        User
	userRev     uint64
	known       map[string]syncEntry
	removed     map[string]uint64
	issued, ack map[string]uint64
}

type syncEntry struct {
	rev, seen uint64
	upload    uploadInfo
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

func (s *syncState) handle(w http.ResponseWriter, r *http.Request, assets []Asset, u User) {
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
		plan := s.plan(req, assets, u)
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
	if n := next["AssetDeleteV1"]; n > 0 {
		maps.DeleteFunc(s.removed, func(_ string, rev uint64) bool { return rev <= n })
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
	changed                         []syncRevision
	assetAfter, exifAfter, complete uint64
}

// The mobile client POSTs an ack for the final line of each batch *during*
// the stream. Build a lightweight snapshot under lock, then release the lock
// before writing to the network. Revisions survive reordering and retries.
func (s *syncState) plan(req syncRequest, assets []Asset, u User) syncPlan {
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
	// Use the same revision for an asset and its EXIF data, but acknowledge
	// them independently. A disabled entity type is skipped for this stream.
	p.assetAfter, p.exifAfter = math.MaxUint64, math.MaxUint64
	if slices.Contains(req.Types, "AssetsV2") {
		p.assetAfter = s.ack["AssetV2"]
	}
	if slices.Contains(req.Types, "AssetExifsV1") {
		p.exifAfter = s.ack["AssetExifV1"]
	}
	if after := min(p.assetAfter, p.exifAfter); after != math.MaxUint64 {
		s.track(&p, assets, after)
	}
	s.seq++
	p.complete = s.seq
	s.issued["SyncCompleteV1"] = s.seq
	return p
}

// The catalog ID identifies a file version. A replacement is therefore a
// removal followed by an insertion, even if the file name has not changed.
func (s *syncState) track(p *syncPlan, assets []Asset, after uint64) {
	if s.known == nil {
		p.changed = make([]syncRevision, 0, len(assets))
		s.known = make(map[string]syncEntry, len(assets))
		s.removed = make(map[string]uint64)
	}
	s.seq++
	marker := s.seq
	for i := range assets {
		id := assets[i].ID
		entry := s.known[id]
		if entry.rev == 0 || entry.upload != assets[i].Upload {
			entry.upload = assets[i].Upload
			s.seq++
			entry.rev = s.seq
			delete(s.removed, id)
		}
		entry.seen = marker
		s.known[id] = entry
		if entry.rev > after {
			p.changed = append(p.changed, syncRevision{entry.rev, i})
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
	if len(p.changed) > 0 {
		slices.SortFunc(p.changed, func(a, b syncRevision) int { return cmp.Compare(a.rev, b.rev) })
		last := p.changed[len(p.changed)-1].rev
		if last > p.assetAfter {
			s.issued["AssetV2"] = max(last, s.issued["AssetV2"])
		}
		if last > p.exifAfter {
			s.issued["AssetExifV1"] = max(last, s.issued["AssetExifV1"])
		}
	}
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
		if c.rev > p.assetAfter && !send(syncEvent{"AssetV2", syncAsset(assets[c.index], u), syncAck("AssetV2", c.rev)}) {
			return
		}
	}
	for _, c := range p.changed {
		if c.rev > p.exifAfter && !send(syncEvent{"AssetExifV1", syncExif(assets[c.index]), syncAck("AssetExifV1", c.rev)}) {
			return
		}
	}
	send(syncEvent{"SyncCompleteV1", struct{}{}, syncAck("SyncCompleteV1", p.complete)})
}
