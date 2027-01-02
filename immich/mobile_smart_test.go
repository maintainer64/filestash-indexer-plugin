package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func smartTestLibrary() ([]Asset, photoIndex) {
	date := time.Date(2026, 4, 11, 0, 0, 0, 0, time.UTC)
	assets := []Asset{
		{ID: "a", Name: "Горы.jpg", Kind: "IMAGE", Path: "private/Горы.jpg", Created: date},
		{ID: "b", Name: "Весна.jpg", Kind: "IMAGE", Created: date.Add(-time.Hour)},
		{ID: "c", Name: "Снег.mov", Kind: "VIDEO", Created: date.Add(-2 * time.Hour)},
		{ID: "d", Name: "Горы.mov", Kind: "VIDEO", Upload: uploadInfo{Hidden: true}},
	}
	p := photoFace{ID: "00000000-0000-4000-8000-000000000001", Name: "Ника", Box: []float64{0.2, 0.2, 0.3, 0.3}}
	q := photoFace{ID: "00000000-0000-4000-8000-000000000002", Name: "Роман", Box: []float64{0.5, 0.2, 0.3, 0.3}}
	return assets, photoIndex{Faces: true, People: map[string][]photoFace{
		"a": {p, p}, "b": {p, q}, "c": {q}, "d": {p, q},
	}}
}

func checkMobileSearch(t *testing.T, assets []Asset, idx photoIndex, route, request, ids, nextPage string, people int) {
	t.Helper()
	r := httptest.NewRequest("POST", "/api/search/"+route, strings.NewReader(request))
	w := httptest.NewRecorder()
	mobileSearch(w, r, assets, mobileTestUser, idx)
	var result struct {
		Assets struct {
			Items []struct {
				ID     string
				People []json.RawMessage
			}
			Count    int
			NextPage string
		}
	}
	if w.Code != 200 || strings.Contains(w.Body.String(), "private/") || json.Unmarshal(w.Body.Bytes(), &result) != nil {
		t.Fatalf("%s %s: %d %s", route, request, w.Code, w.Body)
	}
	page := result.Assets
	var got string
	count := 0
	for _, item := range page.Items {
		got += item.ID
		count += len(item.People)
	}
	if page.Items == nil || page.Count != len(page.Items) || got != ids || page.NextPage != nextPage || count != people {
		t.Errorf("%s %s: items %q count %d next %q people %d, want %q next %q people %d", route, request, got, page.Count, page.NextPage, count, ids, nextPage, people)
	}
}

func TestMobileSmartSearchRequiresSession(t *testing.T) {
	phone := newUploadPhone(t)
	phone.indexOriginal()
	const path = "/api/search/smart"
	const body = `{"query":"1.jpg","personIds":[],"visibility":"timeline","page":1,"size":100}`
	phone.send(httptest.NewRequest("POST", path, strings.NewReader(body)), nil, 401)
	raw := phone.send(httptest.NewRequest("POST", path, strings.NewReader(body)), phone.cookie, 200)
	if !strings.Contains(string(raw), `"originalFileName":"1.jpg"`) || strings.Contains(string(raw), "album/") {
		t.Fatalf("unexpected search result: %s", raw)
	}
}

func TestMobilePeopleAndFilenameSearch(t *testing.T) {
	assets, idx := smartTestLibrary()
	checkMobileSearch(t, assets, idx, "metadata", `{"personIds":["00000000-0000-4000-8000-000000000001","00000000-0000-4000-8000-000000000002"],"withPeople":true,"visibility":"timeline","page":1,"size":1000}`, "b", "", 2)
	checkMobileSearch(t, assets, idx, "metadata", `{"personIds":["00000000-0000-4000-8000-000000000001","00000000-0000-4000-8000-000000000001"],"originalFileName":"горЫ"}`, "a", "", 0)
	checkMobileSearch(t, assets, idx, "metadata", `{"personIds":["00000000-0000-4000-8000-000000000001"],"originalFileName":"Снег"}`, "", "", 0)
	checkMobileSearch(t, assets, idx, "smart", `{"personIds":["00000000-0000-4000-8000-000000000001","00000000-0000-4000-8000-000000000002"]}`, "b", "", 0)
	checkMobileSearch(t, assets, idx, "smart", `{"query":"ГОРЫ"}`, "a", "", 0)
	checkMobileSearch(t, assets, idx, "smart", `{"query":"ника","personIds":["00000000-0000-4000-8000-000000000002"]}`, "b", "", 0)
	checkMobileSearch(t, assets, idx, "smart", `{"query":"private"}`, "", "", 0)
	idx.Faces = false
	checkMobileSearch(t, assets, idx, "metadata", `{"personIds":["00000000-0000-4000-8000-000000000001"]}`, "", "", 0)
	checkMobileSearch(t, assets, idx, "smart", `{"query":"Горы","withPeople":true}`, "a", "", 0)
	checkMobileSearch(t, assets, idx, "smart", `{"query":"ника"}`, "", "", 0)
}

func TestMobileRankedSearch(t *testing.T) {
	assets, idx := smartTestLibrary()
	idx.Description = true
	idx.Rank = func(ctx context.Context, query string) (map[string]int, error) {
		if query != "Горный лес" {
			t.Fatalf("unexpected text: %q", query)
		}
		return map[string]int{"d": 0, "stale": 1, "c": 2, "b": 3, "a": 4}, nil
	}
	checkMobileSearch(t, assets, idx, "smart", `{"query":" Горный лес ","language":"ru","personIds":[],"visibility":"timeline","page":1,"size":100}`, "cba", "", 0)
	checkMobileSearch(t, assets, idx, "smart", `{"query":"Горный лес","personIds":["00000000-0000-4000-8000-000000000001"],"page":1,"size":1}`, "b", "2", 0)
	checkMobileSearch(t, assets, idx, "smart", `{"query":"Горный лес","personIds":["00000000-0000-4000-8000-000000000001"],"page":2,"size":1}`, "a", "", 0)
	checkMobileSearch(t, assets, idx, "smart", `{"query":"Горный лес","type":"IMAGE","takenAfter":"2026-04-10T23:30:00Z"}`, "a", "", 0)
	checkMobileSearch(t, assets, idx, "metadata", `{}`, "abc", "", 0)
	idx.Rank = func(context.Context, string) (map[string]int, error) { return nil, nil }
	checkMobileSearch(t, assets, idx, "smart", `{"query":"горы"}`, "", "", 0)
	idx.Rank = nil
	checkMobileSearch(t, assets, idx, "smart", `{"query":"горы"}`, "a", "", 0)
}

func TestMobileReferenceImageSearch(t *testing.T) {
	assets, idx := smartTestLibrary()
	idx.Description = true
	checkMobileSearch(t, assets, idx, "smart", `{"queryAssetId":"a"}`, "", "", 0)
	idx.RankAsset = func(ctx context.Context, id string) (map[string]int, error) {
		if id != "a" {
			t.Fatalf("ranked unavailable reference %q", id)
		}
		return map[string]int{"c": 0, "b": 1, "d": 2}, nil
	}
	checkMobileSearch(t, assets, idx, "smart", `{"queryAssetId":"a","personIds":["00000000-0000-4000-8000-000000000001"]}`, "b", "", 0)
	checkMobileSearch(t, assets, idx, "smart", `{"queryAssetId":"d"}`, "", "", 0)
	checkMobileSearch(t, assets, idx, "smart", `{"queryAssetId":"unknown"}`, "", "", 0)
	idx.Description = false
	checkMobileSearch(t, assets, idx, "smart", `{"queryAssetId":"a"}`, "", "", 0)
}

func TestMobileSearchFailsClosed(t *testing.T) {
	assets, idx := smartTestLibrary()
	idx.Description = true
	idx.Rank = func(context.Context, string) (map[string]int, error) {
		return nil, errors.New("internal/path")
	}
	for _, filter := range []string{`"rating":1`, `"isFavorite":true`, `"isEncoded":true`, `"tagIds":["t"]`, `"country":"x"`, `"visibility":"archive"`, `"albumIds":["a"]`, `"ocr":"x"`} {
		checkMobileSearch(t, assets, idx, "smart", `{"query":"горы",`+filter+`}`, "", "", 0)
	}
	for query, status := range map[string]int{
		`{"query":"горы"}`:                    503,
		`{"query":"bad\u0000query"}`:          400,
		`{"query":" "}`:                       400,
		`{"query":"горы","queryAssetId":"a"}`: 400,
		`{"query":"горы","unknown":true}`:     400,
		`{"query":"горы","filter":{"personIds":{"all":["00000000-0000-4000-8000-000000000001"]}}}`: 400,
	} {
		r := httptest.NewRequest("POST", "/api/search/smart", strings.NewReader(query))
		w := httptest.NewRecorder()
		mobileSearch(w, r, assets, mobileTestUser, idx)
		if w.Code != status || strings.Contains(w.Body.String(), "internal/path") {
			t.Errorf("%s: status=%d, body=%s", query, w.Code, w.Body)
		}
	}
}
