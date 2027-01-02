package main

import (
	"encoding/json"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

const (
	syncPersonA        = "00000000-0000-4000-8000-000000000001"
	syncPersonB        = "00000000-0000-4000-8000-000000000002"
	syncPhotoA         = "00000000-0000-4000-8000-000000000011"
	syncPhotoB         = "00000000-0000-4000-8000-000000000012"
	syncPeopleAndFaces = `{"types":["PeopleV1","AssetFacesV3"]}`
)

// Exercise the actual JSON-lines transport and checkpoint handling. The
// mobile application acknowledges each run of events of a given type.
func photoStream(t *testing.T, state *syncState, assets []Asset, idx photoIndex, request string, expected ...string) []syncEvent {
	t.Helper()
	res := httptest.NewRecorder()
	req := httptest.NewRequest("POST", "/api/sync/stream", strings.NewReader(request))
	state.handle(res, req, assets, syncViewer, idx)
	raw := res.Body.String()
	if res.Code != 200 || !strings.HasSuffix(raw, "\n") || strings.Contains(raw, "secret-folder") {
		t.Fatalf("bad sync response %d: %q", res.Code, raw)
	}
	var result []syncEvent
	var kinds []string
	for _, line := range strings.Split(strings.TrimSuffix(raw, "\n"), "\n") {
		var event syncEvent
		if err := json.Unmarshal([]byte(line), &event); err != nil || !strings.HasPrefix(event.Ack, event.Type+"|") {
			t.Fatalf("bad event: %q", line)
		}
		result = append(result, event)
		kinds = append(kinds, event.Type)
	}
	if !slices.Equal(kinds, append(expected, "SyncCompleteV1")) {
		t.Fatalf("events %v, want %v followed by completion", kinds, expected)
	}
	return result[:len(result)-1]
}

func TestSyncPeopleTransportAndResume(t *testing.T) {
	var state syncState
	a, b := syncFixture(syncPhotoA), syncFixture(syncPhotoB)
	small := photoFace{ID: syncPersonA, Name: "Viewer", Box: []float64{.1, .2, .2, .2}}
	large := photoFace{ID: syncPersonA, Name: "Viewer", Box: []float64{.2, .1, .4, .3}}
	idx := photoIndex{Faces: true, People: map[string][]photoFace{a.ID: {small, small}, b.ID: {large}}}
	assets := []Asset{a, b}
	photoStream(t, &state, assets, idx, `{"types":[]}`)
	if state.accept([]string{"PersonV1|1"}) {
		t.Fatal("acknowledged an unrequested entity")
	}
	first := photoStream(t, &state, assets, idx, syncPeopleAndFaces, "PersonV1", "AssetFaceV3", "AssetFaceV3")
	person := first[0].Data.(map[string]any)
	if person["id"] != syncPersonA || person["ownerId"] != syncViewer.ID || person["name"] != "Viewer" || person["isHidden"] != false || person["isFavorite"] != false {
		t.Fatal(person)
	}
	for _, k := range []string{"color", "birthDate"} {
		if v, ok := person[k]; !ok || v != nil {
			t.Fatalf("missing nullable %s", k)
		}
	}
	for _, k := range []string{"createdAt", "updatedAt"} {
		if _, err := time.Parse(time.RFC3339Nano, person[k].(string)); err != nil {
			t.Fatal(err)
		}
	}
	face := first[2].Data.(map[string]any)
	if id := face["id"].(string); !livePhotoID.MatchString(id) || id[14] != '4' || !strings.ContainsRune("89ab", rune(id[19])) || person["faceAssetId"] != id || id == b.ID || id == syncPersonA {
		t.Fatal("faceAssetId must point to a stable face row", person, face)
	}
	for k, want := range map[string]any{"assetId": b.ID, "personId": syncPersonA, "sourceType": "machine-learning", "deletedAt": nil, "isVisible": true,
		"imageWidth": 10000.0, "imageHeight": 10000.0, "boundingBoxX1": 2000.0, "boundingBoxY1": 1000.0, "boundingBoxX2": 6000.0, "boundingBoxY2": 4000.0} {
		if got, ok := face[k]; !ok || got != want {
			t.Errorf("%s = %v (present=%v), want %v", k, got, ok, want)
		}
	}
	slices.Reverse(assets)
	retry := photoStream(t, &state, assets, idx, syncPeopleAndFaces, "PersonV1", "AssetFaceV3", "AssetFaceV3")
	if !reflect.DeepEqual(first, retry) {
		t.Fatal("reordered retry changed unconfirmed records")
	}
	syncConfirm(t, &state, first[0], first[1])
	retry = photoStream(t, &state, assets, idx, syncPeopleAndFaces, "AssetFaceV3")
	if !reflect.DeepEqual(first[2], retry[0]) {
		t.Fatal("unstable face cursor")
	}
	syncConfirm(t, &state, retry...)
	photoStream(t, &state, assets, idx, syncPeopleAndFaces)
	// The same payload shape is used for V2 on older servers, with its own ack.
	v2 := photoStream(t, &state, assets, idx, `{"types":["AssetFacesV2"]}`, "AssetFaceV2", "AssetFaceV2")
	if !reflect.DeepEqual(v2[1].Data, face) {
		t.Fatal("V2 and V3 references must agree")
	}
	syncCall(t, &state, nil, "DELETE", "ack", `{"types":["PersonV1"]}`, 204)
	photoStream(t, &state, assets, idx, syncPeopleAndFaces, "PersonV1")
	photoStream(t, &state, assets, idx, `{"reset":true,"types":["PeopleV1","AssetFacesV3"]}`, "PersonV1", "AssetFaceV3", "AssetFaceV3")
}

func TestSyncPeopleChangeAndDelete(t *testing.T) {
	var state syncState
	a := syncFixture(syncPhotoA)
	assets := []Asset{a}
	idx := photoIndex{Faces: true, People: map[string][]photoFace{a.ID: {{ID: syncPersonA, Box: []float64{.1, .2, .4, .4}}}}}
	initial := photoStream(t, &state, assets, idx, syncPeopleAndFaces, "PersonV1", "AssetFaceV3")
	syncConfirm(t, &state, initial...)
	previous := initial[0].Data.(map[string]any)
	id := initial[1].Data.(map[string]any)["id"]
	idx.People[a.ID][0].Name = "Updated"
	change := photoStream(t, &state, assets, idx, syncPeopleAndFaces, "PersonV1")
	renamed := change[0].Data.(map[string]any)
	if renamed["name"] != "Updated" || renamed["updatedAt"] == previous["updatedAt"] || renamed["faceAssetId"] != id {
		t.Fatal(renamed)
	}
	syncConfirm(t, &state, change...)
	idx.People[a.ID][0].Box[0] = .2
	change = photoStream(t, &state, assets, idx, syncPeopleAndFaces, "PersonV1", "AssetFaceV3")
	if change[0].Data.(map[string]any)["updatedAt"] == renamed["updatedAt"] || change[1].Data.(map[string]any)["id"] != id {
		t.Fatal("portrait cache or stable link failed")
	}
	syncConfirm(t, &state, change...)
	// The face disappears from the index, without changing the asset itself.
	hidden := photoIndex{Faces: true}
	del := photoStream(t, &state, assets, hidden, `{"types":["PeopleV1"]}`, "PersonDeleteV1")
	if del[0].Data.(map[string]any)["personId"] != syncPersonA {
		t.Fatal(del)
	}
	replay := photoStream(t, &state, assets, hidden, syncPeopleAndFaces, "PersonDeleteV1", "AssetFaceDeleteV1")
	if replay[0].Ack != del[0].Ack || replay[1].Data.(map[string]any)["assetFaceId"] != id {
		t.Fatal(replay)
	}
	syncConfirm(t, &state, replay[0])
	photoStream(t, &state, assets, hidden, syncPeopleAndFaces, "AssetFaceDeleteV1")
	// Reappearing before an old deletion is acknowledged must cancel it.
	again := photoStream(t, &state, assets, idx, syncPeopleAndFaces, "PersonV1", "AssetFaceV3")
	syncConfirm(t, &state, replay[1])
	syncConfirm(t, &state, again...)
	photoStream(t, &state, assets, idx, syncPeopleAndFaces)
	idx.Faces = false
	removed := photoStream(t, &state, assets, idx, syncPeopleAndFaces, "PersonDeleteV1", "AssetFaceDeleteV1")
	syncConfirm(t, &state, removed...)
	photoStream(t, &state, assets, idx, syncPeopleAndFaces)
}

func TestSyncPeopleOnlyVisiblePhotos(t *testing.T) {
	var state syncState
	a, b := syncFixture(syncPhotoA), syncFixture(syncPhotoB)
	b.Upload.Hidden = true
	stale := photoFace{ID: syncPersonB, Name: "Hidden", Box: []float64{0, 0, .3, .4}}
	idx := photoIndex{Faces: true, People: map[string][]photoFace{a.ID: {{ID: syncPersonA, Box: []float64{.1, .2, .4, .4}}}, b.ID: {stale}, "missing": {stale}}}
	ev := photoStream(t, &state, []Asset{a, b}, idx, syncPeopleAndFaces, "PersonV1", "AssetFaceV3")
	if ev[0].Data.(map[string]any)["id"] != syncPersonA || ev[1].Data.(map[string]any)["assetId"] != a.ID {
		t.Fatal(ev)
	}
	syncConfirm(t, &state, ev...)
	b.Upload.Hidden = false
	b.Kind = "VIDEO"
	photoStream(t, &state, []Asset{b}, idx, syncPeopleAndFaces, "PersonDeleteV1", "AssetFaceDeleteV1")
}

func TestSyncPeoplePreferences(t *testing.T) {
	var state syncState
	idx := photoIndex{Faces: true, People: map[string][]photoFace{syncPhotoA: {{ID: syncPersonA, Box: []float64{.2, .2, .2, .2}}}}}
	assets := []Asset{syncFixture(syncPhotoA)}
	const request = `{"types":["UserMetadataV1","PeopleV1","AssetFacesV3"]}`
	for _, enabled := range []bool{true, false} {
		idx.Faces = enabled
		kinds := []string{"PersonV1", "AssetFaceV3", "UserMetadataV1"}
		if !enabled {
			kinds = []string{"PersonDeleteV1", "AssetFaceDeleteV1", "UserMetadataV1"}
		}
		events := photoStream(t, &state, assets, idx, request, kinds...)
		prefs := events[2].Data.(map[string]any)
		flags := prefs["value"].(map[string]any)["people"].(map[string]any)
		if prefs["userId"] != syncViewer.ID || prefs["key"] != "preferences" || flags["enabled"] != enabled || flags["minimumFaces"] != 1.0 {
			t.Fatal("wrong mobile preferences", prefs)
		}
		syncConfirm(t, &state, events[:2]...)
		photoStream(t, &state, assets, idx, syncPeopleAndFaces)
		retry := photoStream(t, &state, assets, idx, request, "UserMetadataV1")
		if !reflect.DeepEqual(events[2], retry[0]) {
			t.Fatal("lost unacknowledged preferences")
		}
		syncConfirm(t, &state, retry...)
		photoStream(t, &state, assets, idx, request)
	}
}
