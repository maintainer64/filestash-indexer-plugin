package main

import (
	"database/sql"
	"fmt"
	"math"
	"strings"
	"testing"
)

// Orthogonal vectors stand in for different views that the model could
// not group without an explicit merge.
func profileAxis(i int) []float32 {
	v := make([]float32, faceDimensions)
	v[i] = 1
	return v
}

func TestFaceProfilesMergeMany(t *testing.T) {
	c, root, state := fixture(t)
	ctx := t.Context()
	cfg := c.smartSettings()
	cfg.Faces = true
	must(t, c.setSmartSettings(cfg))
	for _, path := range []string{"main.jpg", "left.jpg", "right.jpg", "together.jpg"} {
		put(t, root, path, path)
	}
	_, err := c.scan(ctx)
	must(t, err)
	key := func(path string) string {
		t.Helper()
		var thumb string
		must(t, c.db.QueryRow("SELECT thumb FROM files WHERE path=?", path).Scan(&thumb))
		return thumb
	}
	putPeople(t, c, key("main.jpg"), profileAxis(0))
	for i := range 8 {
		putPeople(t, c, fmt.Sprintf("burst%d", i), profileAxis(0))
	}
	left := key("left.jpg")
	putPeople(t, c, left, profileAxis(1))
	putPeople(t, c, key("right.jpg"), profileAxis(2))
	putPeople(t, c, key("together.jpg"), profileAxis(2), profileAxis(3))
	_, err = c.db.Exec(`INSERT INTO smart_boxes VALUES(?,0,'[0,0,1,1]')`, left)
	must(t, err)
	post := func(body string, status int) {
		t.Helper()
		smartCall(t, c, "/v1/admin/people", "admin", body, status)
	}
	post(`{"action":"rename","id":2,"name":"Анна"}`, 200)
	post(`{"action":"cover","id":2,"path":"left.jpg"}`, 200)
	ids := make([]string, 51)
	for i := range ids {
		ids[i] = fmt.Sprint(i + 2)
	}
	for _, sources := range []string{"[]", "[1]", "[2,2]", "[0]", "[9007199254740992]", "[" + strings.Join(ids, ",") + "]"} {
		post(`{"action":"merge_many","id":1,"sources":`+sources+"}", 400)
	}
	post(`{"action":"merge_many","id":1,"target":2,"sources":[3]}`, 400)
	post(`{"action":"merge","id":1,"target":2,"sources":[3]}`, 400)
	post(`{"action":"merge_many","id":1,"sources":[2,999]}`, 409)
	// Sources 3 and 4 share a photo. Even the first source, which has a
	// different photo and has already transferred its name, must roll back.
	post(`{"action":"merge_many","id":1,"sources":[2,3,4]}`, 409)
	before, err := c.personSummaries(ctx)
	must(t, err)
	if len(before.People) != 4 || before.People[0].ID != 2 || before.People[0].Name != "Анна" || before.People[0].Cover != "left.jpg" {
		t.Fatalf("partial merge after conflict: %+v", before)
	}
	var n int
	must(t, c.db.QueryRow("SELECT count(*) FROM smart_samples WHERE person IN (2,3,4)").Scan(&n))
	if n != 4 {
		t.Fatalf("profile moved during rollback: %d", n)
	}

	post(`{"action":"merge_many","id":1,"sources":[2,3]}`, 200)
	after, err := c.personSummaries(ctx)
	must(t, err)
	if len(after.People) != 2 || after.People[0].ID != 1 || after.People[0].Name != "Анна" || after.People[0].Cover != "left.jpg" || after.People[0].Count != 4 {
		t.Fatal(after)
	}
	c.close()
	c, err = openCatalog(root, state)
	must(t, err)
	defer c.close()
	must(t, c.db.QueryRow("SELECT count(*) FROM smart_samples WHERE person=1 AND selected=1 AND role=?", seedView).Scan(&n))
	if n != 3 {
		t.Fatalf("need all three distinct views, got %d", n)
	}
	if got := putPeople(t, c, "right-probe", profileAxis(2))[0]; got != 1 {
		t.Fatal("merged example beyond the initial burst was lost", got)
	}
	post(`{"action":"split","id":1,"path":"left.jpg"}`, 200)
	var split int64
	must(t, c.db.QueryRow("SELECT person FROM smart_faces WHERE thumb=?", left).Scan(&split))
	if got := putPeople(t, c, "left-probe", profileAxis(1))[0]; split == 1 || got != split {
		t.Fatalf("split group %d still competes with its old profile, got %d", split, got)
	}
}

func TestFaceProfilesNoChainAfterRestart(t *testing.T) {
	c, root, state := fixture(t)
	id := putPeople(t, c, "seed", profileAxis(0))[0]
	left, right := personVector(.6, .7), personVector(.6, .7)
	left[2], right[2] = float32(math.Sqrt(.15)), -float32(math.Sqrt(.15))
	putPeople(t, c, "left", left)
	putPeople(t, c, "right", right)
	if got := putPeople(t, c, "probe", personVector(.32, float32(math.Sqrt(1-.32*.32))))[0]; got != id {
		t.Fatal("two independent supports should agree")
	}
	c.close()
	c, err := openCatalog(root, state)
	must(t, err)
	defer c.close()
	// Only left and probe match drift. Probe itself was not a direct match.
	drift := personVector(0, .8)
	drift[2] = .6
	if got := putPeople(t, c, "drift", drift)[0]; got == id {
		t.Fatal("restart promoted an indirect match to a reference")
	}
	for _, thumb := range []string{"left", "right", "seed", "drift"} {
		putPeople(t, c, thumb)
	}
	if got := putPeople(t, c, "new", drift)[0]; got == id {
		t.Fatal("deleting the last reference promoted an indirect match")
	}
}

func TestFaceProfilesBoundAndDelete(t *testing.T) {
	c, _, _ := fixture(t)
	var sources []int64
	id := putPeople(t, c, "first", profileAxis(0))[0]
	for i := 1; i <= 14; i++ {
		sources = append(sources, putPeople(t, c, fmt.Sprint(i), profileAxis(i))[0])
	}
	must(t, c.editPerson(t.Context(), personChange{Action: "merge_many", ID: id, Sources: sources}))
	check := func(want, selected int) {
		t.Helper()
		var n, active int
		must(t, c.db.QueryRow("SELECT count(*),count(*) FILTER (WHERE selected=1) FROM smart_samples").Scan(&n, &active))
		if n != want || active != selected {
			t.Fatalf("total=%d selected=%d, want %d and %d", n, active, want, selected)
		}
	}
	check(15, 12)
	putPeople(t, c, "first")
	if got := putPeople(t, c, "replacement", profileAxis(0))[0]; got == id {
		t.Fatal("deleted portrait continued voting")
	}
	putPeople(t, c, "replacement")
	check(14, 12)
	_, err := c.db.Exec("DELETE FROM smart_faces")
	must(t, err)
	check(0, 0)
	var pending int
	must(t, c.db.QueryRow("SELECT count(*) FROM smart_refresh").Scan(&pending))
	if pending != 0 {
		t.Fatalf("deleted people retained %d pending refreshes", pending)
	}
}

func TestFaceProfilesIncremental(t *testing.T) {
	c, _, _ := fixture(t)
	id := putPeople(t, c, "front", profileAxis(0))[0]
	add := func(key string, v []float32) {
		t.Helper()
		if got := putPeople(t, c, key, v)[0]; got != id {
			t.Fatalf("view %s assigned to %d instead of %d", key, got, id)
		}
		var pending int
		must(t, c.db.QueryRow("SELECT count(*) FROM smart_refresh").Scan(&pending))
		if pending != 0 {
			t.Fatal("a new capture scheduled a full profile rebuild")
		}
	}
	for i := range 20 {
		add(fmt.Sprintf("burst%d", i), profileAxis(0))
	}
	add("redundant", personVector(.8, .6))
	for i := 2; i < 12; i++ {
		v := personVector(.6, 0)
		v[i] = .8
		add(fmt.Sprint(i), v)
	}
	// A new, more distinct view can replace a redundant one even at capacity.
	late := personVector(.5, 0)
	late[12] = float32(math.Sqrt(.75))
	add("late", late)
	var selected, redundant, distinct int
	must(t, c.db.QueryRow(`SELECT count(*),sum(thumb='redundant'),sum(thumb='late')
		FROM smart_samples WHERE selected=1`).Scan(&selected, &redundant, &distinct))
	if selected != 12 || redundant != 0 || distinct != 1 {
		t.Fatal("incremental selection stopped at the first 12 views", selected, redundant, distinct)
	}
}

func TestFaceProfilesUpgrade(t *testing.T) {
	// Pre-profile databases have no merge history. Only the earliest
	// surviving view is a known seed. The rest can corroborate in pairs.
	db, err := sql.Open("sqlite", ":memory:")
	must(t, err)
	defer db.Close()
	db.SetMaxOpenConns(1)
	c := &catalog{db: db}
	_, err = db.Exec("CREATE TABLE dirty(path TEXT,tree INTEGER); CREATE TABLE previews(key TEXT,state TEXT)")
	must(t, err)
	must(t, c.initSmart())
	_, err = db.Exec(`INSERT INTO smart_people(id,name) VALUES(1,'Анна'),(2,'Андрей');
       INSERT INTO smart_faces VALUES('old',0,2,zeroblob(512))`)
	must(t, err)
	left, right := personVector(0, .8), personVector(0, .8)
	left[2], right[2] = .6, -.6
	for i, v := range [][]float32{profileAxis(0), profileAxis(0), profileAxis(0), profileAxis(0), left, right} {
		_, err = db.Exec("INSERT INTO smart_faces VALUES(?,0,1,?)", fmt.Sprint(i), packVector(v))
		must(t, err)
	}
	must(t, c.initPeople())
	must(t, c.initPeople())
	var total, selected, seeds int
	must(t, db.QueryRow("SELECT count(*),sum(selected),count(*) FILTER (WHERE role=?) FROM smart_samples", seedView).Scan(&total, &selected, &seeds))
	if total != 6 || selected != 3 || seeds != 1 {
		t.Fatalf("upgrade: total %d, selected %d, seeds %d", total, selected, seeds)
	}
	if got := putPeople(t, c, "profile", profileAxis(1))[0]; got != 1 {
		t.Fatal("lost two independent legacy views beyond the first four", got)
	}
}
