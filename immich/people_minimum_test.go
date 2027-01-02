package main

import (
	"bytes"
	"testing"
)

// Only the fixture owns a writable connection. The bridge must react to a
// metadata-only update without a changed asset version or a fresh login.
func TestSinglePortraitAcrossSnapshotAndSync(t *testing.T) {
	f := newCatalogFixture(t)
	f.exec(`INSERT INTO files VALUES
        ('a.jpg','photo',5,11,12,'a','a'),
        ('b.jpg','photo',5,11,12,'b','b'),
        ('alias.jpg','photo',5,11,12,'a','a'),
        ('c.jpg','photo',5,11,12,'c','c');
        CREATE TABLE smart_config(id INTEGER PRIMARY KEY,data TEXT);
        INSERT INTO smart_config VALUES(1,'{"faces":true}');
        CREATE TABLE smart_people(id INTEGER PRIMARY KEY, name TEXT, ignored INTEGER);
        INSERT INTO smart_people VALUES(1,'',0),(2,'Ada',0);
        CREATE TABLE smart_faces(thumb TEXT,n INTEGER,person INTEGER);
        INSERT INTO smart_faces VALUES('b',0,1);
        CREATE TABLE smart_boxes(thumb TEXT,n INTEGER,box TEXT);
        INSERT INTO smart_boxes SELECT thumb,n,'[0,0,0.4,0.4]' FROM smart_faces;`)
	reader := f.reader()
	v := testView(t, reader)
	v.photos = &rankingClient{catalog: reader}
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
	people := func() []byte {
		t.Helper()
		return portraitRequest(t, nil, snap, snap.photos, "GET", "people", 200).Body.Bytes()
	}
	initial := refresh("PersonV1", "AssetFaceV3")
	id := initial[0].Data.(map[string]any)["id"].(string)
	checkMobileFields(t, people(), `{"total":1}`)
	if !bytes.Contains(people(), []byte(id)) || len(snap.photos.People) != 1 {
		t.Fatal("missing single-image group")
	}
	refresh()
	// Keep the first face as the cover regardless of the generated asset IDs.
	f.exec(`INSERT INTO smart_faces VALUES('c',0,1);
          INSERT INTO smart_boxes VALUES('c',0,'[0,0,0.2,0.2]');
          INSERT INTO dirty VALUES('c.jpg',0)`)
	refresh()
	f.exec("DELETE FROM dirty")
	refresh("AssetFaceV3")
	f.exec("UPDATE smart_people SET name='Jane' WHERE id=1")
	renamed := refresh("PersonV1")
	if renamed[0].Data.(map[string]any)["id"] != id {
		t.Fatal("renaming a group changed identity")
	}
	hits := portraitRequest(t, nil, snap, snap.photos, "GET", "search/person?name=jane", 200)
	if !bytes.Contains(hits.Body.Bytes(), []byte(id)) {
		t.Fatal("named pair missing from search")
	}
	f.exec("UPDATE smart_people SET name='' WHERE id=1")
	refresh("PersonV1")
	f.exec("UPDATE smart_people SET ignored=1 WHERE id=1")
	refresh("PersonDeleteV1", "AssetFaceDeleteV1", "AssetFaceDeleteV1")
	portraitRequest(t, nil, snap, snap.photos, "GET", "people/"+id, 404)
	refresh()
}
