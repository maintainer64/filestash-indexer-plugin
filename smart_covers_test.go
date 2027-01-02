package main

import (
	"database/sql"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func coverFixture(t *testing.T) *catalog {
	t.Helper()
	c, _ := smartSearchFixture(t)
	_, err := c.db.Exec(`INSERT INTO smart_boxes
        SELECT thumb,0,CASE path
         WHEN 'Shared/a.jpg' THEN '[0.1,0.2,0.2,0.1]'
         WHEN 'Shared/b.jpg' THEN '[0.2,0.3,0.5,0.6]'
         ELSE '[0.3,0.2,0.4,0.5]' END FROM files`)
	must(t, err)
	return c
}

func TestPersonCoverHTTP(t *testing.T) {
	c := coverFixture(t)
	api := c.api("feed", adminAPI{token: "admin"})
	send := func(body string, status int) []personSummary {
		t.Helper()
		method := "GET"
		if body != "" {
			method = "POST"
		}
		w := httptest.NewRecorder()
		r := httptest.NewRequest(method, "/v1/admin/people", strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer admin")
		r.Header.Set("Content-Type", "application/json")
		api.ServeHTTP(w, r)
		if w.Code != status {
			t.Fatalf("%s got %d, want %d", body, w.Code, status)
		}
		if status != 200 {
			return nil
		}
		var out peopleResponse
		must(t, json.Unmarshal(w.Body.Bytes(), &out))
		return out.People
	}
	got := send("", 200)
	if len(got) != 2 || got[0].Count != 3 || got[0].Cover != "Shared/b.jpg" || got[0].Box == nil || *got[0].Box != [4]float64{.2, .3, .5, .6} {
		t.Fatalf("fallback: %+v", got)
	}
	const choose = `{"action":"cover","id":1,"path":"Shared/a.jpg"}`
	got = send(choose, 200)
	if got[0].Cover != "Shared/a.jpg" || got[0].Box == nil || *got[0].Box != [4]float64{.1, .2, .2, .1} {
		t.Fatalf("selection: %+v", got)
	}
	send(`{"action":"cover","id":1,"path":"../a.jpg"}`, 400)
	send(`{"action":"cover","id":1}`, 400)
	send(`{"action":"cover","id":1,"path":"Shared2/hidden.jpg"}`, 409)
	send(`{"action":"cover","id":2,"path":"Shared/a.jpg"}`, 409)
	send(`{"action":"cover","id":1,"path":"Shared/a.jpg","target":3}`, 400)
	_, err := c.db.Exec("UPDATE files SET path='moved/a.jpg' WHERE path='Shared/a.jpg'")
	must(t, err)
	send(choose, 409)
	if got = send("", 200); got[0].Cover != "moved/a.jpg" {
		t.Fatalf("lost choice after rename: %+v", got)
	}
	must(t, c.enqueue(t.Context(), []notification{{"moved", true}}, time.Now()))
	send(`{"action":"cover","id":1,"path":"moved/a.jpg"}`, 409)
	if got = send("", 200); got[0].Cover != "Shared/b.jpg" || got[0].Count != 2 {
		t.Fatalf("dirty choice leaked: %+v", got)
	}
	_, err = c.db.Exec("DELETE FROM dirty")
	must(t, err)
	if got = send("", 200); got[0].Cover != "moved/a.jpg" {
		t.Fatalf("choice not restored: %+v", got)
	}
}

func TestPersonCoverSplitMergeIgnore(t *testing.T) {
	c := coverFixture(t)
	ctx := t.Context()
	edit := func(change personChange) { t.Helper(); must(t, c.editPerson(ctx, change)) }
	check := func(id int64, name, cover string) {
		t.Helper()
		out, err := c.personSummaries(ctx)
		must(t, err)
		for _, p := range out.People {
			if p.ID == id && p.Name == name && p.Cover == cover {
				return
			}
		}
		t.Fatalf("want %d %s %s, got %+v", id, name, cover, out)
	}
	edit(personChange{Action: "cover", ID: 1, Path: "Shared/a.jpg"})
	edit(personChange{Action: "split", ID: 1, Path: "Shared/a.jpg"})
	check(1, "Anna", "Shared/b.jpg")
	check(4, "", "Shared/a.jpg")
	edit(personChange{Action: "merge", ID: 4, Target: 1})
	check(1, "Anna", "Shared/a.jpg")
	edit(personChange{Action: "split", ID: 1, Path: "Shared/b.jpg"})
	edit(personChange{Action: "merge", ID: 1, Target: 5})
	check(5, "Anna", "Shared/a.jpg")
	edit(personChange{Action: "cover", ID: 3, Path: "Shared2/hidden.jpg"})
	edit(personChange{Action: "merge", ID: 5, Target: 3})
	check(3, "Outside", "Shared2/hidden.jpg")
	edit(personChange{Action: "ignore", ID: 3})
	var n int
	must(t, c.db.QueryRow("SELECT count(*) FROM smart_covers").Scan(&n))
	if n != 0 {
		t.Fatalf("orphan choices: %d", n)
	}
}

func TestPersonCoverRequiresCurrentFace(t *testing.T) {
	c := coverFixture(t)
	ctx := t.Context()
	edit := func() error { return c.editPerson(ctx, personChange{Action: "cover", ID: 1, Path: "Shared/a.jpg"}) }
	must(t, edit())
	for _, change := range []string{
		"UPDATE files SET kind='video' WHERE path='Shared/a.jpg'",
		"UPDATE files SET kind='photo',stamp='' WHERE path='Shared/a.jpg'",
		"UPDATE files SET stamp='test' WHERE path='Shared/a.jpg';UPDATE smart_boxes SET box='[0,0,2,1]' WHERE thumb=(SELECT thumb FROM files WHERE path='Shared/a.jpg')",
		"DELETE FROM smart_boxes WHERE thumb=(SELECT thumb FROM files WHERE path='Shared/a.jpg')",
		"DELETE FROM smart_faces WHERE thumb=(SELECT thumb FROM files WHERE path='Shared/a.jpg')",
	} {
		_, err := c.db.Exec(change)
		must(t, err)
		if err = edit(); err != sql.ErrNoRows {
			t.Fatalf("%s: %v", change, err)
		}
		out, err := c.personSummaries(ctx)
		must(t, err)
		if len(out.People) == 0 || out.People[0].Cover != "Shared/b.jpg" {
			t.Fatalf("no fallback after %s: %+v", change, out)
		}
	}
	var n int
	must(t, c.db.QueryRow("SELECT count(*) FROM smart_covers").Scan(&n))
	if n != 0 {
		t.Fatal("face removal left explicit cover")
	}
	must(t, c.editPerson(ctx, personChange{Action: "cover", ID: 1, Path: "Shared/c.jpg"}))
	_, err := c.db.Exec("DELETE FROM smart_people WHERE id=1")
	must(t, err)
	must(t, c.db.QueryRow("SELECT count(*) FROM smart_covers").Scan(&n))
	if n != 0 {
		t.Fatal("deleted person retained cover")
	}
}

func TestPersonCoverResponseBudget(t *testing.T) {
	c, _, _ := fixture(t)
	_, err := c.db.Exec(`WITH RECURSIVE seq(id) AS (SELECT 1 UNION ALL SELECT id+1 FROM seq WHERE id<2200)
        INSERT INTO smart_people(id) SELECT id FROM seq;`)
	must(t, err)
	_, err = c.db.Exec(`INSERT INTO files(path,folded,kind,size,created,modified,stamp,digest,duplicate,thumb)
        SELECT ? || id || '.jpg','','photo',1,0,0,'v','',0,'t'||id FROM smart_people`, strings.Repeat("&", 180))
	must(t, err)
	_, err = c.db.Exec(`INSERT INTO smart_faces(thumb,n,person,vector) SELECT 't'||id,0,id,x'01' FROM smart_people;
        INSERT INTO smart_boxes SELECT thumb,0,'[0,0,1,1]' FROM files`)
	must(t, err)
	out, err := c.personSummaries(t.Context())
	must(t, err)
	raw, err := json.Marshal(out)
	must(t, err)
	if !out.Truncated || len(raw) >= 2<<20 || len(out.People) == 0 || out.People[0].ID != 1 {
		t.Fatalf("unexpected budget: %d bytes, %d groups, truncated=%t", len(raw), len(out.People), out.Truncated)
	}
}
