package main

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	"math"
	"net/http/httptest"
	"net/url"
	"os"
	"slices"
	"testing"
)

// Any access to originals or catalog listing would panic. The portraits can
// use only the explicit synthetic thumbnail cache.
type portraitCache struct {
	Library
	calls []string
	jpeg  map[string][]byte
}

func (c *portraitCache) Thumbnail(_ context.Context, a Asset) ([]byte, error) {
	c.calls = append(c.calls, a.ID)
	if b, ok := c.jpeg[a.ID]; ok {
		return b, nil
	}
	return nil, os.ErrNotExist
}

const (
	personAda     = "ae1c59c9-cc47-4051-bb10-1dc677e23879"
	personUnnamed = "5b9e37df-3d9d-4919-93bc-908dc3089941"
	personMissing = "ee51a3ff-f1b5-48e4-9649-bd983f16d647"
)

func portraitFixture() (viewSnapshot, photoIndex) {
	snap := viewSnapshot{lookup: map[string]int{}}
	for _, id := range []string{"a", "b", "hidden"} {
		snap.lookup[id] = len(snap.items)
		a := Asset{ID: id, Path: "private/folder/photo.jpg", Kind: "IMAGE"}
		a.Upload.Hidden = id == "hidden"
		snap.items = append(snap.items, a)
	}
	return snap, photoIndex{Faces: true, People: map[string][]photoFace{
		"a": {
			{ID: personAda, Name: "Ада", Box: []float64{0, 0, .3, .6}},
			{ID: personAda, Name: "Ада", Box: []float64{0, 0, .2, .55}},
			{ID: personUnnamed},
		},
		"b":      {{ID: personAda, Name: "Ада", Box: []float64{.75, .5, .2, .4}}},
		"hidden": {{ID: personMissing, Name: "private", Box: []float64{0, 0, .8, .8}}},
		"stale":  {{ID: personMissing, Name: "private", Box: []float64{0, 0, .8, .8}}},
	}}
}

func portraitRequest(t *testing.T, cache *portraitCache, snap viewSnapshot, idx photoIndex, method, path string, want int) *httptest.ResponseRecorder {
	t.Helper()
	v := viewServer{db: cache}
	w := httptest.NewRecorder()
	r := httptest.NewRequest(method, "/api/"+path, nil)
	u := User{ID: "private", Name: "private", Email: "private@example.org"}
	handled := v.servePeople(w, r, snap, u, idx)
	if !handled || w.Code != want || (method == "HEAD" && w.Body.Len() != 0) {
		t.Fatalf("%s %s: handled=%v, code=%d, bytes=%d", method, path, handled, w.Code, w.Body.Len())
	}
	return w
}

func TestPersonMobileDTO(t *testing.T) {
	snap, idx := portraitFixture()
	cache := &portraitCache{}
	get := func(path string) []byte {
		t.Helper()
		body := portraitRequest(t, cache, snap, idx, "GET", path, 200).Body.Bytes()
		for _, private := range []string{"private", personMissing, "box", "vector", "ownerId"} {
			if bytes.Contains(body, []byte(private)) {
				t.Fatalf("%s leaked %s: %s", path, private, body)
			}
		}
		return body
	}
	first := get("people?size=1")
	checkMobileFields(t, first, `{"total":2,"hidden":0,"hasNextPage":true}`)
	var page struct{ People []json.RawMessage }
	catalogMust(t, json.Unmarshal(first, &page))
	if len(page.People) != 1 {
		t.Fatal("wrong page size")
	}
	fields := `{"id":"` + personAda + `","name":"Ада","birthDate":null,"thumbnailPath":"/api/people/` + personAda + `/thumbnail","isHidden":false,"isFavorite":false,"otherPeople":[],"sharedBy":[],"sharedWith":[]}`
	checkMobileFields(t, page.People[0], fields)
	checkMobileFields(t, get("people/"+personAda), fields)
	checkMobileFields(t, get("people/"+personAda+"/statistics"), `{"assets":2}`)
	checkMobileFields(t, get("people/"+personUnnamed), `{"name":null,"thumbnailPath":null}`)
	checkMobileFields(t, get("people?page=2&size=1"), `{"total":2,"hasNextPage":false}`)
	checkMobileFields(t, get("people?page=9007199254740991"), `{"people":[],"total":2,"hasNextPage":false}`)
	checkMobileFields(t, get("people?isHidden=true"), `{"people":[],"total":0}`)
	checkMobileFields(t, get("people?isFavorite=true"), `{"people":[],"total":0}`)
	var found []json.RawMessage
	catalogMust(t, json.Unmarshal(get("search/person?name="+url.QueryEscape("ДА")), &found))
	if len(found) != 1 {
		t.Fatal("expected one search result")
	}
	checkMobileFields(t, found[0], fields)
	if got := assetPeopleDTO(snap.items[0], idx); len(got) != 2 {
		t.Fatal("duplicate or missing asset people", got)
	}
	if got := assetPeopleDTO(snap.items[2], idx); len(got) != 0 {
		t.Fatal("hidden asset people", got)
	}
	portraitRequest(t, cache, snap, idx, "HEAD", "people/"+personAda, 200)
	for _, path := range []string{"people?page=0", "people?size=1001", "people?page=1&page=2", "people?size=bad", "search/person", "people?isHidden=bad"} {
		portraitRequest(t, cache, snap, idx, "GET", path, 400)
	}
	for _, path := range []string{"people/" + personMissing, "people/" + personMissing + "/thumbnail", "people/" + personUnnamed + "/thumbnail", "people/" + personAda + "/thumbnail/more", "people/not-a-uuid"} {
		portraitRequest(t, cache, snap, idx, "GET", path, 404)
	}
	idx.Faces = false
	checkMobileFields(t, get("people"), `{"people":[],"total":0}`)
	if len(assetPeopleDTO(snap.items[0], idx)) != 0 {
		t.Fatal("disabled people")
	}
	portraitRequest(t, cache, snap, idx, "GET", "people/"+personAda+"/thumbnail", 404)
	if len(cache.calls) != 0 {
		t.Fatal("unexpected reads", cache.calls)
	}
}

func TestPersonCachedThumbnail(t *testing.T) {
	snap, idx := portraitFixture()
	img := image.NewGray(image.Rect(0, 0, 200, 100))
	draw.Draw(img, image.Rect(100, 0, 200, 100), image.NewUniform(color.White), image.Point{}, draw.Src)
	var preview bytes.Buffer
	catalogMust(t, jpeg.Encode(&preview, img, nil))
	cache := &portraitCache{jpeg: map[string][]byte{"a": []byte("broken"), "b": preview.Bytes()}}
	path := "people/" + personAda + "/thumbnail?c=1234"
	w := portraitRequest(t, cache, snap, idx, "GET", path, 200)
	if w.Header().Get("Content-Type") != "image/jpeg" || !slices.Equal(cache.calls, []string{"a", "b"}) {
		t.Fatal("unexpected cache reads or response", cache.calls, w.Header())
	}
	decoded, err := jpeg.Decode(w.Body)
	catalogMust(t, err)
	rect := decoded.Bounds()
	r, _, _, _ := decoded.At(rect.Dx()/2, rect.Dy()/2).RGBA()
	if rect.Dx() != rect.Dy() || rect.Dx() >= 100 || r < 60000 {
		t.Fatal("wrong face crop", rect, r)
	}
	portraitRequest(t, cache, snap, idx, "HEAD", path, 200)
	cache.jpeg = nil
	portraitRequest(t, cache, snap, idx, "GET", path, 404)
	for _, bad := range [][]float64{nil, {0, 0, 1}, {.5, 0, .51, .6}, {0, 0, 0, 0}, {0, -1, .1, .1}, {math.NaN(), 0, .5, .1}, {0, 0, math.Inf(1), .1}} {
		if validFaceBox(bad) || cropPortrait(preview.Bytes(), bad) != nil {
			t.Fatal("invalid box accepted", bad)
		}
	}
}
