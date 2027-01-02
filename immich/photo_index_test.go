package main

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSharedPhotoCatalog(t *testing.T) {
	f := newCatalogFixture(t)
	f.exec(`INSERT INTO files VALUES ('Private/one.jpg','photo',5,11,12,'a','thumb');
 CREATE TABLE smart_config(id INTEGER PRIMARY KEY,data TEXT);
 INSERT INTO smart_config VALUES(1,'{"description":true,"faces":true}');
 CREATE TABLE smart_faces(thumb TEXT,n INTEGER,person INTEGER);
 INSERT INTO smart_faces VALUES ('thumb',0,1),('thumb',1,2);
 CREATE TABLE smart_boxes(thumb TEXT,n INTEGER,box TEXT);
 INSERT INTO smart_boxes VALUES('thumb',0,'[0.1,0.2,0.4,0.3]'),('thumb',1,'[0,0,1,1]');
 CREATE TABLE smart_people(id INTEGER,name TEXT,ignored INTEGER);
 INSERT INTO smart_people VALUES(1,'Anna',0),(2,'Hidden',1);`)
	c := f.reader()
	v := testView(t, c)
	token := strings.Repeat("s", 42)
	key := filepath.Join(filepath.Dir(f.file), "rank.token")
	catalogMust(t, os.WriteFile(key, []byte(token), 0600))
	client, err := newRankingClient(c, key, 8335)
	catalogMust(t, err)
	v.photos = client
	var id string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+token || r.URL.Path != "/v1/photo-search" || r.Method != "POST" || r.URL.RawQuery != "" {
			t.Error("ranking credential or protocol")
		}
		w.Header().Set("X-Indexer-Root-SHA256", fmt.Sprintf("%x", sha256.Sum256([]byte(c.root.Name()))))
		_ = json.NewEncoder(w).Encode([]string{"stale", id})
	}))
	defer server.Close()
	client.endpoint = server.URL + "/v1/photo-search"
	features := requestTo(v, "GET", "/api/server/features", "", nil)
	checkMobileFields(t, features.Body.Bytes(), `{"smartSearch":true,"facialRecognition":true}`)
	for _, p := range []string{"/api/people", "/api/search/person", "/api/search/smart", "/api/people/fake/thumbnail"} {
		method := "GET"
		if p == "/api/search/smart" {
			method = "POST"
		}
		if w := requestTo(v, method, p, "{}", nil); w.Code != 401 {
			t.Fatalf("public %s: %d", p, w.Code)
		}
	}
	snap, err := v.snapshot(t.Context(), "")
	catalogMust(t, err)
	id = snap.items[0].ID
	faces := snap.photos.People[id]
	if !snap.photos.Faces || len(faces) != 1 || faces[0].Name != "Anna" || len(faces[0].Box) != 4 || !livePhotoID.MatchString(faces[0].ID) {
		t.Fatal("missing or hidden face")
	}
	result, err := snap.photos.Rank(t.Context(), "закат над морем")
	catalogMust(t, err)
	if len(result) != 1 || result[id] != 1 {
		t.Fatal("wrong visible order")
	}
	f.exec("UPDATE smart_people SET ignored=1")
	updated, err := v.snapshot(t.Context(), "")
	catalogMust(t, err)
	if len(updated.photos.People) != 0 {
		t.Fatal("stale people")
	}
	f.exec("UPDATE smart_people SET ignored=0;INSERT INTO dirty VALUES('Private',1)")
	dirty, err := v.snapshot(t.Context(), "")
	catalogMust(t, err)
	if len(dirty.photos.People) != 0 || len(dirty.items) != 0 {
		t.Fatal("pending directory move")
	}
}

func TestRankingKeyIsPrivateAndRegular(t *testing.T) {
	f := newCatalogFixture(t)
	c := f.reader()
	key := []byte(strings.Repeat("a", 64))
	for _, root := range []string{f.root, f.thumbs} {
		file := filepath.Join(root, "rank.token")
		catalogMust(t, os.WriteFile(file, key, 0600))
		if _, err := newRankingClient(c, file, 8335); err == nil {
			t.Fatal("accepted a key in a public directory")
		}
	}
	file := filepath.Join(filepath.Dir(f.file), "rank.token")
	catalogMust(t, os.WriteFile(file, key, 0600))
	catalogMust(t, os.Link(file, file+".copy"))
	if _, err := newRankingClient(c, file, 8335); err == nil {
		t.Fatal("accepted a key with a second hard link")
	}
	catalogMust(t, os.Remove(file+".copy"))
	for _, bad := range []string{"short", strings.Repeat("k", 257), string(key) + " " + string(key)} {
		catalogMust(t, os.WriteFile(file, []byte(bad), 0600))
		if _, err := newRankingClient(c, file, 8335); err == nil {
			t.Fatal("accepted invalid key")
		}
	}
}
