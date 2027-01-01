package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
)

var syncViewer = User{ID: "abcdef01-2345-4678-9abc-def012345678", Name: "Viewer", Email: "viewer@example.org"}

func syncFixture(id string) Asset {
	ts := time.Date(2026, 12, 31, 23, 15, 0, 0, time.UTC)
	return Asset{ID: id, Path: "secret-folder/" + id + ".jpg", Name: id + ".jpg", Kind: "IMAGE", Checksum: "YWJj", Created: ts, Modified: ts, Size: 123456}
}

func syncCall(t *testing.T, s *syncState, assets []Asset, method, path, body string, status int) string {
	t.Helper()
	w := httptest.NewRecorder()
	r := httptest.NewRequest(method, "/api/sync/"+path, strings.NewReader(body))
	s.handle(w, r, assets, syncViewer)
	if w.Code != status {
		t.Fatalf("%s %s returned %d, expected %d: %s", method, path, w.Code, status, w.Body)
	}
	if path == "stream" && status == 200 && w.Header().Get("Content-Type") != "application/jsonlines+json" {
		t.Fatal(w.Header())
	}
	return w.Body.String()
}

func syncLines(t *testing.T, s *syncState, assets []Asset, body string, want ...string) []syncEvent {
	t.Helper()
	data := syncCall(t, s, assets, "POST", "stream", body, 200)
	if !strings.HasSuffix(data, "\n") || strings.Contains(data, "secret-folder") {
		t.Fatalf("invalid stream %q", data)
	}
	var events []syncEvent
	var got []string
	for _, line := range strings.Split(strings.TrimSuffix(data, "\n"), "\n") {
		var event syncEvent
		if err := json.Unmarshal([]byte(line), &event); err != nil || !strings.HasPrefix(event.Ack, event.Type+"|") {
			t.Fatalf("invalid event %q", line)
		}
		events = append(events, event)
		got = append(got, event.Type)
	}
	if !slices.Equal(got, append(want, "SyncCompleteV1")) {
		t.Fatalf("unexpected events: %v (wanted %v followed by completion)", got, want)
	}
	return events
}

func syncConfirm(t *testing.T, s *syncState, events ...syncEvent) {
	t.Helper()
	var acks []string
	for _, e := range events {
		acks = append(acks, e.Ack)
	}
	body, _ := json.Marshal(syncRequest{Acks: acks})
	syncCall(t, s, nil, "POST", "ack", string(body), 204)
}

const syncBoth = `{"types":["AssetExifsV1","AssetsV2"]}`

func TestSyncBatchResumeAndReset(t *testing.T) {
	var phone, tablet syncState
	a, b, c := syncFixture("a"), syncFixture("b"), syncFixture("c")
	assets := []Asset{a, b}
	if got := syncCall(t, &phone, nil, "GET", "ack", "", 200); strings.TrimSpace(got) != "[]" {
		t.Fatal(got)
	}
	syncCall(t, &phone, nil, "DELETE", "ack", `{"types":["AssetV1","AssetV2","AlbumV1"]}`, 204)
	initial := syncLines(t, &phone, assets, `{"types":["UsersV1","PartnersV1","AssetExifsV1","AuthUsersV2","AssetsV2"]}`,
		"AuthUserV2", "UserV1", "AssetV2", "AssetV2", "AssetExifV1", "AssetExifV1")
	syncConfirm(t, &phone, initial[:3]...)
	// A new item was inserted before the unacknowledged part of the list.
	// The existing cursor must remain valid when result ordering changes.
	assets = []Asset{c, b, a}
	retry := syncLines(t, &phone, assets, syncBoth, "AssetV2", "AssetV2", "AssetExifV1", "AssetExifV1", "AssetExifV1")
	if retry[0].Ack != initial[3].Ack || retry[0].Data.(map[string]any)["id"] != "b" {
		t.Fatalf("cursor changed: %#v", retry[0])
	}
	syncConfirm(t, &phone, retry[1], retry[4], retry[5])
	syncConfirm(t, &phone, initial[2]) // delayed acknowledgement
	syncLines(t, &phone, assets, syncBoth)
	syncLines(t, &tablet, assets, `{"types":["AssetsV2"]}`, "AssetV2", "AssetV2", "AssetV2")
	syncCall(t, &phone, nil, "DELETE", "ack", `{"types":["AssetExifV1"]}`, 204)
	syncLines(t, &phone, assets, syncBoth, "AssetExifV1", "AssetExifV1", "AssetExifV1")
	syncLines(t, &phone, assets, `{"reset":true,"types":["AssetsV2","AuthUsersV1"]}`, "AuthUserV1", "AssetV2", "AssetV2", "AssetV2")
	if got := syncCall(t, &phone, nil, "GET", "ack", "", 200); strings.TrimSpace(got) != "[]" {
		t.Fatal(got)
	}
}

func TestSyncTombstonesUntilAcknowledged(t *testing.T) {
	var s syncState
	a, b, c := syncFixture("a"), syncFixture("b"), syncFixture("c")
	first := syncLines(t, &s, []Asset{a, b}, syncBoth, "AssetV2", "AssetV2", "AssetExifV1", "AssetExifV1")
	syncConfirm(t, &s, first...)
	delta := syncLines(t, &s, []Asset{b, c}, syncBoth, "AssetDeleteV1", "AssetV2", "AssetExifV1")
	if delta[0].Data.(map[string]any)["assetId"] != "a" || delta[1].Data.(map[string]any)["id"] != "c" {
		t.Fatal(delta)
	}
	syncConfirm(t, &s, delta[1:]...)
	retry := syncLines(t, &s, []Asset{b, c}, syncBoth, "AssetDeleteV1")
	if retry[0].Ack != delta[0].Ack {
		t.Fatal("unstable deletion cursor")
	}
	syncConfirm(t, &s, retry[0])
	syncLines(t, &s, []Asset{b, c}, syncBoth)
	syncLines(t, &s, nil, syncBoth, "AssetDeleteV1", "AssetDeleteV1")
	// If a removed file reappears, its old tombstone must not delete the new row.
	again := syncLines(t, &s, []Asset{c}, syncBoth, "AssetDeleteV1", "AssetV2", "AssetExifV1")
	if again[0].Data.(map[string]any)["assetId"] != "b" {
		t.Fatal(again)
	}
}

func TestSyncInvalidRequests(t *testing.T) {
	var s syncState
	initial := syncLines(t, &s, []Asset{syncFixture("a")}, `{"types":["AssetsV2"]}`, "AssetV2")
	syncCall(t, &s, nil, "POST", "ack", `{"acks":["`+initial[0].Ack+`","AssetV2|999999"]}`, 400)
	if got := syncCall(t, &s, nil, "GET", "ack", "", 200); strings.TrimSpace(got) != "[]" {
		t.Fatalf("partial batch committed: %v", got)
	}
	syncCall(t, &s, nil, "POST", "stream", `{}`, 400)
	syncCall(t, &s, nil, "POST", "ack", `{"acks":["not-an-ack"]}`, 400)
	syncCall(t, &s, nil, "POST", "ack", `{"acks":[]}`+strings.Repeat(" ", 128<<10), 400)
	syncCall(t, &s, nil, "PUT", "ack", "", 405)
	syncCall(t, &s, nil, "DELETE", "stream", "", 405)
	syncCall(t, &s, nil, "GET", "other", "", 404)
}

type syncPausedWriter struct {
	*httptest.ResponseRecorder
	first  chan string
	resume chan struct{}
}

func (w *syncPausedWriter) Write(b []byte) (int, error) {
	if w.Body.Len() == 0 {
		w.first <- string(b)
		<-w.resume
	}
	return w.ResponseRecorder.Write(b)
}

func TestSyncCanAcknowledgeWhileStreaming(t *testing.T) {
	var s syncState
	w := &syncPausedWriter{httptest.NewRecorder(), make(chan string, 1), make(chan struct{})}
	r := httptest.NewRequest(http.MethodPost, "/api/sync/stream", strings.NewReader(syncBoth))
	done := make(chan struct{})
	go func() { defer close(done); s.handle(w, r, []Asset{syncFixture("a")}, syncViewer) }()
	defer func() { close(w.resume); <-done }()
	var first syncEvent
	if err := json.Unmarshal([]byte(<-w.first), &first); err != nil {
		t.Fatal(err)
	}
	result := make(chan bool, 1)
	go func() { result <- s.accept([]string{first.Ack}) }()
	select {
	case ok := <-result:
		if !ok {
			t.Fatal("ack rejected during stream")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("stream blocked acknowledgement")
	}
}

func TestSyncAssetDetails(t *testing.T) {
	a := syncFixture("photo")
	info := assetDTO(a, syncViewer)
	raw, err := json.Marshal(info)
	if err != nil || strings.Contains(string(raw), "secret-folder") || info["originalPath"] != a.Name || info["originalMimeType"] != "image/jpeg" || info["visibility"] != "timeline" || info["ownerId"] != syncViewer.ID {
		t.Fatalf("unexpected detail: %s, %v", raw, err)
	}
	if info["exifInfo"].(map[string]any)["fileSizeInByte"] != a.Size {
		t.Fatal("missing file size")
	}
}
