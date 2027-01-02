package main

import (
	"bytes"
	"testing"
)

// Only the fixture owns a writable connection. The bridge must react to a
// metadata-only update without a changed asset version or a fresh login.
func TestPeopleMinimumAcrossSnapshotAndSync(t *testing.T) {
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
        INSERT INTO smart_faces VALUES('a',0,1),('b',0,1),('b',1,2),('a',2,1);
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
	if initial[0].Data.(map[string]any)["name"] != "Ada" {
		t.Fatal("unnamed pair exposed")
	}
	checkMobileFields(t, people(), `{"total":1}`)
	for _, a := range snap.items {
		for _, face := range snap.photos.People[a.ID] {
			if face.Name != "Ada" {
				t.Fatal("pending group in asset detail")
			}
		}
	}
	f.exec("DELETE FROM files WHERE path='alias.jpg'; DELETE FROM smart_faces WHERE n=2")
	refresh()
	// No authorization to count captures unavailable in this snapshot.
	f.exec(`INSERT INTO smart_faces VALUES('c',0,1);
          INSERT INTO smart_boxes VALUES('c',0,'[0,0,0.4,0.4]');
          INSERT INTO dirty VALUES('c.jpg',0)`)
	refresh()
	f.exec("DELETE FROM dirty")
	appeared := refresh("PersonV1", "AssetFaceV3", "AssetFaceV3", "AssetFaceV3")
	id := appeared[0].Data.(map[string]any)["id"].(string)
	checkMobileFields(t, people(), `{"total":2}`)
	if !bytes.Contains(people(), []byte(id)) {
		t.Fatal("missing three-image group")
	}
	refresh()
	f.exec("DELETE FROM smart_faces WHERE thumb='b' AND person=1")
	gone := refresh("PersonDeleteV1", "AssetFaceDeleteV1", "AssetFaceDeleteV1", "AssetFaceDeleteV1")
	if gone[0].Data.(map[string]any)["personId"] != id {
		t.Fatal("wrong person removed")
	}
	portraitRequest(t, nil, snap, snap.photos, "GET", "people/"+id, 404)
	f.exec("UPDATE smart_people SET name='Jane' WHERE id=1")
	named := refresh("PersonV1", "AssetFaceV3", "AssetFaceV3")
	if named[0].Data.(map[string]any)["id"] != id {
		t.Fatal("renaming a pending group changed identity")
	}
	hits := portraitRequest(t, nil, snap, snap.photos, "GET", "search/person?name=jane", 200)
	if !bytes.Contains(hits.Body.Bytes(), []byte(id)) {
		t.Fatal("named pair missing from search")
	}
	f.exec("UPDATE smart_people SET name='' WHERE id=1")
	refresh("PersonDeleteV1", "AssetFaceDeleteV1", "AssetFaceDeleteV1")
	refresh()
}
