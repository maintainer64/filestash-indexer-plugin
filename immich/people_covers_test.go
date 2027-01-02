package main

import (
	"bytes"
	"crypto/sha256"
	"image"
	"image/jpeg"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Only the fixture writes. The view uses its normal read-only WAL connection
// and real cache reader. No originals exist in this test.
func TestFilestashCoverAndMobileSync(t *testing.T) {
	f := newCatalogFixture(t)
	f.exec(`CREATE TABLE smart_config(id INTEGER PRIMARY KEY,data TEXT);
      INSERT INTO smart_config VALUES(1,'{"faces":true}');
      CREATE TABLE smart_people(id INTEGER PRIMARY KEY,name TEXT,ignored INTEGER);
      INSERT INTO smart_people VALUES(1,'Аня',0),(2,'Другая',0);
      CREATE TABLE smart_faces(thumb TEXT,n INTEGER,person INTEGER);
      CREATE TABLE smart_boxes(thumb TEXT,n INTEGER,box TEXT);`)
	add := func(letter string, person int, box string, gray byte) string {
		t.Helper()
		key := strings.Repeat(letter, 64) + ".thumb"
		f.exec("INSERT INTO files VALUES(?,'photo',10,11,12,?,?)", letter+".jpg", letter, key)
		f.exec("INSERT INTO smart_faces VALUES(?,0,?)", key, person)
		f.exec("INSERT INTO smart_boxes VALUES(?,0,?)", key, box)
		img := image.NewGray(image.Rect(0, 0, 100, 100))
		for i := range img.Pix {
			img.Pix[i] = gray
		}
		var b bytes.Buffer
		catalogMust(t, jpeg.Encode(&b, img, nil))
		sum := sha256.Sum256(append([]byte(key), b.Bytes()...))
		catalogMust(t, os.WriteFile(filepath.Join(f.thumbs, key), append(sum[:], b.Bytes()...), 0600))
		return key
	}
	add("a", 1, "[0,0,0.6,0.6]", 0)
	chosen := add("b", 1, "[0,0,0.2,0.2]", 255)
	other := add("c", 2, "[0,0,0.8,0.8]", 128)
	db := f.reader()
	v := testView(t, db)
	v.photos = &rankingClient{catalog: db}
	var state syncState
	var snap viewSnapshot
	refresh := func(types ...string) []syncEvent {
		t.Helper()
		var err error
		snap, err = v.snapshot(t.Context(), "")
		catalogMust(t, err)
		events := photoStream(t, &state, snap.items, snap.photos, syncPeopleAndFaces, types...)
		if len(events) > 0 {
			syncConfirm(t, &state, events...)
		}
		return events
	}
	assetID := func(file string) string {
		t.Helper()
		for _, a := range snap.items {
			if a.Name == file {
				return a.ID
			}
		}
		t.Fatal("missing asset", file)
		return ""
	}
	// Without smart_covers, choose the largest available face.
	first := refresh("PersonV1", "PersonV1", "AssetFaceV3", "AssetFaceV3", "AssetFaceV3")
	id := snap.photos.People[assetID("a.jpg")][0].ID
	removed := snap.photos.People[assetID("c.jpg")][0].ID
	var last int64
	check := func(events []syncEvent, file, name string, light bool) {
		t.Helper()
		for _, event := range events {
			row := event.Data.(map[string]any)
			if event.Type != "PersonV1" || row["id"] != id {
				continue
			}
			if row["name"] != name || row["faceAssetId"] != photoFaceID(assetID(file), id) {
				t.Fatal("incorrect selected person", row)
			}
			updated, err := time.Parse(time.RFC3339Nano, row["updatedAt"].(string))
			catalogMust(t, err)
			if updated.UnixMilli() <= last {
				t.Fatal("stale mobile portrait cache key")
			}
			last = updated.UnixMilli()
			w := httptest.NewRecorder()
			req := httptest.NewRequest("GET", "/api/people/"+id+"/thumbnail?c="+strconv.FormatInt(last, 10), nil)
			if !v.servePeople(w, req, snap, syncViewer, snap.photos) || w.Code != 200 {
				t.Fatal("portrait unavailable", w.Code)
			}
			img, err := jpeg.Decode(w.Body)
			catalogMust(t, err)
			gray, _, _, _ := img.At(0, 0).RGBA()
			if (light && gray < 60000) || (!light && gray > 5000) {
				t.Fatal("REST portrait differs from sync", gray)
			}
			return
		}
		t.Fatal("missing person update")
	}
	check(first, "a.jpg", "Аня", false)
	f.exec("CREATE TABLE smart_covers(person INTEGER PRIMARY KEY REFERENCES smart_people(id) ON DELETE CASCADE,thumb TEXT NOT NULL)")
	// An unrelated face is never eligible as a portrait, even if referenced.
	f.exec("INSERT INTO smart_covers VALUES(1,?)", other)
	refresh()
	f.exec("UPDATE smart_covers SET thumb=? WHERE person=1", chosen)
	check(refresh("PersonV1"), "b.jpg", "Аня", true)
	refresh()
	f.exec("UPDATE smart_people SET name='Анна' WHERE id=1")
	check(refresh("PersonV1"), "b.jpg", "Анна", true)
	f.exec("UPDATE files SET path='moved.jpg' WHERE path='b.jpg'")
	check(refresh("PersonV1", "AssetFaceDeleteV1", "AssetFaceV3"), "moved.jpg", "Анна", true)
	// Merging a group with a larger face keeps the explicit choice.
	f.exec("UPDATE smart_faces SET person=1 WHERE person=2; DELETE FROM smart_people WHERE id=2")
	merged := refresh("PersonDeleteV1", "AssetFaceDeleteV1", "AssetFaceV3")
	if merged[0].Data.(map[string]any)["personId"] != removed || merged[2].Data.(map[string]any)["personId"] != id {
		t.Fatal("incorrect merge", merged)
	}
	// A dirty folder or file loses visibility immediately.
	f.exec("INSERT INTO dirty VALUES('moved.jpg',0),('c.jpg',0)")
	check(refresh("PersonV1", "AssetFaceDeleteV1", "AssetFaceDeleteV1"), "a.jpg", "Анна", false)
	refresh()
}
