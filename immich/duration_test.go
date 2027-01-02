package main

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
)

const durationSchema = "CREATE TABLE video_durations(path TEXT PRIMARY KEY, stamp TEXT NOT NULL, duration_ms INTEGER)"

func TestVideoDurationFollowsCatalogVersion(t *testing.T) {
	f := newCatalogFixture(t)
	f.exec(`INSERT INTO files VALUES ('clip.mov','video',5,10,11,'v',''),('still.jpg','photo',7,11,12,'s','')`)
	v := testView(t, f.reader())
	var phone syncState
	load := func() []Asset {
		t.Helper()
		snap, err := v.snapshot(t.Context(), "")
		catalogMust(t, err)
		if len(snap.items) != 2 || snap.items[0].Name != "still.jpg" || snap.items[0].durationMS != 0 || snap.items[1].Name != "clip.mov" {
			t.Fatal("changed scope or order", snap.items)
		}
		return snap.items
	}
	// Connect to an older index, then let the writer upgrade it live.
	assets := load()
	id := assets[1].ID
	first := syncLines(t, &phone, assets, syncBoth, "AssetV2", "AssetV2", "AssetExifV1", "AssetExifV1")
	for _, e := range first[:2] {
		if duration, ok := e.Data.(map[string]any)["duration"]; !ok || duration != nil {
			t.Fatal("unknown duration must be null")
		}
	}
	syncConfirm(t, &phone, first...)
	f.exec(durationSchema)
	f.exec(`INSERT INTO video_durations VALUES ('clip.mov','old',16000),('still.jpg','s',2500)`)
	syncLines(t, &phone, load(), syncBoth)
	for _, bad := range []any{nil, 0, -5, 2147483648, "broken", 123.5} {
		f.exec("UPDATE video_durations SET stamp='v',duration_ms=? WHERE path='clip.mov'", bad)
		syncLines(t, &phone, load(), syncBoth)
	}
	f.exec("UPDATE video_durations SET duration_ms=19876 WHERE path='clip.mov'")
	next := load()
	if assets[1].durationMS != 0 || next[1].ID != id || next[1].durationMS != 19876 {
		t.Fatal("duration changed identity or mutated an older snapshot")
	}
	// An EXIF-only request must neither send a spurious EXIF event nor
	// consume the pending asset revision.
	syncLines(t, &phone, next, `{"types":["AssetExifsV1"]}`)
	delta := syncLines(t, &phone, next, syncBoth, "AssetV2")
	row := delta[0].Data.(map[string]any)
	if row["id"] != id || row["duration"] != float64(19876) {
		t.Fatal("wrong video delta", row)
	}
	retry := syncLines(t, &phone, next, syncBoth, "AssetV2")
	if retry[0].Ack != delta[0].Ack {
		t.Fatal("unstable retry")
	}
	syncConfirm(t, &phone, retry...)
	syncLines(t, &phone, load(), syncBoth)
	f.exec("DELETE FROM video_durations WHERE path='clip.mov'")
	clear := syncLines(t, &phone, load(), syncBoth, "AssetV2")
	if d, ok := clear[0].Data.(map[string]any)["duration"]; !ok || d != nil {
		t.Fatal("stale duration")
	}
}

func TestVideoDurationRESTAndPlayback(t *testing.T) {
	p := newUploadPhone(t)
	movie := []byte("\x00\x00\x00\x10ftypqt  \x00\x00\x00\x00")
	video := p.upload("clip.mov", movie, 201, "duration", "999999")
	path := "/api/assets/" + video.ID
	detail := func(duration string) {
		t.Helper()
		data := p.send(httptest.NewRequest("GET", path, nil), p.cookie, 200)
		checkMobileFields(t, data, `{"id":"`+video.ID+`","type":"VIDEO","duration":`+duration+`}`)
	}
	detail("null")
	p.index(video)
	detail("null")
	p.exec(durationSchema)
	p.exec("INSERT INTO video_durations VALUES(?,?,?)", video.Path, video.Stamp, 64990)
	detail("64990")
	data := p.send(httptest.NewRequest("POST", "/api/search/metadata", strings.NewReader(`{"type":"VIDEO"}`)), p.cookie, 200)
	var result struct {
		Assets struct{ Items []json.RawMessage }
	}
	catalogMust(t, json.Unmarshal(data, &result))
	if len(result.Assets.Items) != 1 {
		t.Fatal("missing video")
	}
	checkMobileFields(t, result.Assets.Items[0], `{"id":"`+video.ID+`","duration":64990}`)
	got := p.send(httptest.NewRequest("GET", path+"/video/playback", nil), p.cookie, 200)
	if !bytes.Equal(got, movie) {
		t.Fatal("duration broke access to original")
	}
}

func TestDurationCannotSkipUnconfirmedExif(t *testing.T) {
	var phone syncState
	video, photo := syncFixture("video"), syncFixture("photo")
	video.Kind = "VIDEO"
	assets := []Asset{video, photo}
	first := syncLines(t, &phone, assets, syncBoth, "AssetV2", "AssetV2", "AssetExifV1", "AssetExifV1")
	syncConfirm(t, &phone, first[1])
	assets[0].durationMS = 2501
	delta := syncLines(t, &phone, assets, syncBoth, "AssetV2", "AssetExifV1", "AssetExifV1")
	if delta[1].Ack != first[2].Ack || delta[2].Ack != first[3].Ack {
		t.Fatal("duration reordered EXIF checkpoints")
	}
	syncConfirm(t, &phone, delta[1])
	next := syncLines(t, &phone, assets, syncBoth, "AssetV2", "AssetExifV1")
	if next[0].Ack != delta[0].Ack || next[1].Ack != first[3].Ack {
		t.Fatal("independent checkpoints lost")
	}
}
