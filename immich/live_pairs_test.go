package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Mirror only the indexer's public view. A separate writer represents the
// indexer discovering a pair after the assets have already synced.
func (f catalogFixture) liveView() {
	f.exec(`CREATE TABLE matches(photo TEXT, video TEXT, photo_stamp TEXT, video_stamp TEXT);
		CREATE VIEW live_pairs AS SELECT photo,video,photo_stamp,video_stamp FROM matches`)
}

func (f catalogFixture) pair(photo, video string) {
	f.exec(`INSERT INTO matches SELECT p.path,v.path,p.stamp,v.stamp
		FROM files p, files v WHERE p.path=? AND v.path=?`, photo, video)
}

func (p uploadPhone) details(id, want string) {
	p.t.Helper()
	raw := p.send(httptest.NewRequest("GET", "/api/assets/"+id, nil), p.cookie, 200)
	checkMobileFields(p.t, raw, want)
}

func (p uploadPhone) syncChanges() (map[string]json.RawMessage, []string) {
	p.t.Helper()
	stream := p.send(httptest.NewRequest("POST", "/api/sync/stream", strings.NewReader(`{"types":["AssetsV2"]}`)), p.cookie, 200)
	changes := map[string]json.RawMessage{}
	var acks, deleted []string
	dec := json.NewDecoder(bytes.NewReader(stream))
	for dec.More() {
		var event struct {
			Type, Ack string
			Data      json.RawMessage
		}
		catalogMust(p.t, dec.Decode(&event))
		var data struct{ ID, AssetID string }
		catalogMust(p.t, json.Unmarshal(event.Data, &data))
		switch event.Type {
		case "AssetV2":
			changes[data.ID] = event.Data
		case "AssetDeleteV1":
			deleted = append(deleted, data.AssetID)
		case "SyncCompleteV1":
		default:
			p.t.Fatalf("unexpected event %s", event.Type)
		}
		acks = append(acks, event.Ack)
	}
	raw, err := json.Marshal(syncRequest{Acks: acks})
	catalogMust(p.t, err)
	p.send(httptest.NewRequest("POST", "/api/sync/ack", bytes.NewReader(raw)), p.cookie, 204)
	return changes, deleted
}

func TestIndexedLivePhoto(t *testing.T) {
	f := newCatalogFixture(t)
	f.indexOriginal()
	const videoPath = "album/another-name.MOV"
	clip := []byte("\x00\x00\x00\x10ftypqt  \x00\x00\x00\x00")
	name := filepath.Join(f.root, videoPath)
	catalogMust(t, os.WriteFile(name, clip, 0600))
	file, err := os.Open(name)
	catalogMust(t, err)
	stamp, created, err := catalogVersion(file)
	catalogMust(t, err)
	info, err := file.Stat()
	catalogMust(t, err)
	catalogMust(t, file.Close())
	f.exec("INSERT INTO files VALUES(?,'video',?,?,?,?,'')", videoPath, len(clip), created, info.ModTime().UnixMilli(), stamp)

	// Read-only deployment without an upload store or any receipts.
	p := uploadPhone{catalogFixture: f, v: testView(t, f.reader())}
	p.cookie = p.login(mobileTestUser)
	changes, _ := p.syncChanges()
	var photo, video string
	for id, raw := range changes {
		var item struct{ Type string }
		catalogMust(t, json.Unmarshal(raw, &item))
		checkMobileFields(t, raw, `{"visibility":"timeline","livePhotoVideoId":null}`)
		if item.Type == "IMAGE" {
			photo = id
		} else {
			video = id
		}
	}
	if photo == "" || video == "" {
		t.Fatal("missing original assets")
	}
	f.liveView()
	f.pair("album/1.jpg", videoPath)
	live := `{"visibility":"timeline","livePhotoVideoId":"` + video + `"}`
	hidden := `{"visibility":"hidden","livePhotoVideoId":null}`
	changes, removed := p.syncChanges()
	if len(removed) != 0 || len(changes) != 2 {
		t.Fatalf("expected a pair update: %v %v", changes, removed)
	}
	checkMobileFields(t, changes[photo], live)
	checkMobileFields(t, changes[video], hidden)
	p.details(photo, live)
	p.details(video, hidden)
	checkMobileFields(t, requestTo(p.v, "GET", "/api/assets/statistics", "", p.cookie).Body.Bytes(),
		`{"images":1,"videos":0,"total":1}`)
	for query, count := range map[string]int{`{}`: 1, `{"isMotion":true}`: 1, `{"isMotion":false}`: 0, `{"type":"VIDEO"}`: 0} {
		raw := p.send(httptest.NewRequest("POST", "/api/search/metadata", strings.NewReader(query)), p.cookie, 200)
		var result struct {
			Assets struct {
				Items []json.RawMessage
				Count int
			}
		}
		catalogMust(t, json.Unmarshal(raw, &result))
		if len(result.Assets.Items) != count || result.Assets.Count != count {
			t.Fatalf("unexpected search for %s: %s", query, raw)
		}
		if count == 1 {
			checkMobileFields(t, result.Assets.Items[0], live)
		}
	}

	play := "/api/assets/" + video + "/video/playback"
	p.send(httptest.NewRequest("GET", play, nil), nil, 401)
	p.send(httptest.NewRequest("GET", "/api/assets/"+photo+"/video/playback", nil), p.cookie, 404)
	if raw := p.send(httptest.NewRequest("GET", "/api/assets/"+photo+"/original", nil), p.cookie, 200); string(raw) != "photo" {
		t.Fatal("photo original changed")
	}
	head := requestTo(p.v, "HEAD", play, "", p.cookie)
	if head.Code != 200 || head.Body.Len() != 0 || head.Header().Get("Accept-Ranges") != "bytes" ||
		head.Header().Get("Content-Length") != "16" || head.Header().Get("Content-Type") != "video/quicktime" {
		t.Fatalf("bad playback HEAD: %d %v", head.Code, head.Header())
	}
	r := httptest.NewRequest("GET", externalURL+play, nil)
	r.AddCookie(p.cookie)
	r.Header.Set("X-Forwarded-Proto", "https")
	r.Header.Set("Range", "bytes=4-7")
	w := httptest.NewRecorder()
	p.v.ServeHTTP(w, r)
	if w.Code != http.StatusPartialContent || w.Header().Get("Content-Range") != "bytes 4-7/16" || w.Body.String() != "ftyp" {
		t.Fatalf("unexpected range: %d %v %q", w.Code, w.Header(), w.Body)
	}

	f.exec("INSERT INTO dirty VALUES(?,0)", videoPath)
	p.send(httptest.NewRequest("GET", play, nil), p.cookie, 404)
	changes, removed = p.syncChanges()
	if len(removed) != 1 || removed[0] != video || len(changes) != 1 {
		t.Fatalf("missing removal: %v %v", changes, removed)
	}
	checkMobileFields(t, changes[photo], `{"livePhotoVideoId":null}`)
	f.exec("DELETE FROM dirty")
	p.details(photo, live)
	f.exec("INSERT INTO dirty VALUES('album/1.jpg',0)")
	p.details(video, `{"visibility":"timeline"}`)
	f.exec("DELETE FROM dirty")
	for _, field := range []string{"photo_stamp", "video_stamp"} {
		f.exec("UPDATE matches SET " + field + "='old'")
		p.details(photo, `{"livePhotoVideoId":null}`)
		p.details(video, `{"visibility":"timeline"}`)
		f.exec("DELETE FROM matches")
		f.pair("album/1.jpg", videoPath)
		p.details(photo, live)
	}
	f.exec(`UPDATE index_settings SET folders='["other"]'`)
	p.send(httptest.NewRequest("GET", play, nil), p.cookie, 404)
	p.send(httptest.NewRequest("GET", "/api/assets/"+photo, nil), p.cookie, 404)
}

func TestLivePhotoReceiptPriorityAndAdmin(t *testing.T) {
	p := newUploadPhone(t)
	p.liveView()
	still := phoneJPEG(t, 123)
	clip := []byte("\x00\x00\x00\x10ftypqt  \x00\x00\x00\x00")
	v := p.upload("A.mov", clip, 201)
	a := p.upload("A.jpg", still, 201)
	b := p.upload("B.jpg", phoneJPEG(t, 33), 201)
	w := p.upload("B.mov", append(clip, 1), 201)
	p.index(a, b, v, w)
	p.pair(a.Path, w.Path)
	p.pair(b.Path, v.Path)
	key := randomValue()
	h := p.v.adminHandler(key)
	const route = "/v1/admin/live-pairs"
	read := func(method, token string, status int) []livePair {
		t.Helper()
		r := httptest.NewRequest(method, "http://"+adminListen+route, nil)
		r.RemoteAddr = "127.0.0.1:41234"
		r.Header.Set("Authorization", "Bearer "+token)
		res := httptest.NewRecorder()
		h.ServeHTTP(res, r)
		if res.Code != status {
			t.Fatalf("%s returned %d", method, res.Code)
		}
		if status != 200 {
			return nil
		}
		var pairs []livePair
		catalogMust(t, json.Unmarshal(res.Body.Bytes(), &pairs))
		if pairs == nil || strings.Contains(res.Body.String(), p.root) || strings.Contains(res.Body.String(), "checksum") {
			t.Fatalf("invalid admin response %s", res.Body)
		}
		return pairs
	}
	read("GET", "", 403)
	read("POST", key, 405)
	p.send(httptest.NewRequest("GET", route, nil), p.cookie, 404)
	if pairs := read("GET", key, 200); len(pairs) != 0 {
		t.Fatalf("exported inferred pairs: %v", pairs)
	}
	p.details(a.ID, `{"livePhotoVideoId":"`+w.ID+`"}`)
	p.details(b.ID, `{"livePhotoVideoId":"`+v.ID+`"}`)
	// Same bytes, no catalog changes. A late receipt must update both ends
	// of each conflicting inferred link immediately.
	p.upload("A.jpg", still, 200, "livePhotoVideoId", v.ID)
	p.details(a.ID, `{"livePhotoVideoId":"`+v.ID+`"}`)
	// Replaying the same photo with a different movie must preserve a
	// previously accepted explicit pair while its movie still exists.
	p.upload("A.jpg", still, 200, "livePhotoVideoId", w.ID)
	p.details(a.ID, `{"livePhotoVideoId":"`+v.ID+`"}`)
	p.details(b.ID, `{"livePhotoVideoId":null}`)
	p.details(v.ID, `{"visibility":"hidden"}`)
	p.details(w.ID, `{"visibility":"timeline"}`)
	want := livePair{
		Photo: a.Path, Video: v.Path, PhotoStamp: a.Stamp, VideoStamp: v.Stamp,
		PhotoBytes: a.Size, VideoBytes: v.Size,
		PhotoModifiedMS: a.Modified.UnixMilli(), VideoModifiedMS: v.Modified.UnixMilli(),
	}
	if pairs := read("GET", key, 200); len(pairs) != 1 || pairs[0] != want {
		t.Fatalf("wrong explicit pairs: %v", pairs)
	}
	p.exec("INSERT INTO dirty VALUES(?,1)", uploadDir)
	if pairs := read("GET", key, 200); len(pairs) != 0 {
		t.Fatalf("exported dirty pair: %v", pairs)
	}
}

func TestLivePhotoPendingAndRestoredMovie(t *testing.T) {
	p := newUploadPhone(t)
	still := phoneJPEG(t, 12)
	clip := []byte("\x00\x00\x00\x10ftypqt  \x00\x00\x00\x00")
	v := p.upload("v.mov", clip, 201)
	a := p.upload("a.jpg", still, 201, "livePhotoVideoId", v.ID)
	p.details(a.ID, `{"livePhotoVideoId":null}`)
	p.index(a)
	p.details(a.ID, `{"livePhotoVideoId":null}`)
	p.index(v)
	p.details(a.ID, `{"livePhotoVideoId":"`+v.ID+`"}`)
	p.exec("DELETE FROM files WHERE path=?", v.Path)
	catalogMust(t, os.Remove(filepath.Join(p.root, filepath.FromSlash(v.Path))))
	p.details(a.ID, `{"livePhotoVideoId":null}`)
	restored := p.upload("restored.mov", clip, 201)
	p.index(restored)
	p.upload("a.jpg", still, 200, "livePhotoVideoId", restored.ID)
	p.details(a.ID, `{"livePhotoVideoId":"`+restored.ID+`"}`)
	p.details(restored.ID, `{"visibility":"hidden"}`)
}
