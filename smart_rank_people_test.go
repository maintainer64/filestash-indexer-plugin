package main

import (
	"encoding/json"
	"math"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestPeopleSuggestionOrder(t *testing.T) {
	c, root, _ := fixture(t)
	ctx := t.Context()
	cfg := c.smartSettings()
	cfg.Faces = true
	must(t, c.setSmartSettings(cfg))
	for _, n := range []string{"one.jpg", "two.jpg", "three.jpg"} {
		put(t, root, n, n)
	}
	_, e := c.scan(ctx)
	must(t, e)
	for i, name := range []string{"one.jpg", "two.jpg", "three.jpg"} {
		var key string
		must(t, c.db.QueryRow("SELECT thumb FROM files WHERE path=?", name).Scan(&key))
		v := profileAxis(i)
		if i == 2 {
			v[0] = .4
			v[2] = float32(math.Sqrt(.84))
		}
		putPeople(t, c, key, v)
	}
	h := c.api("worker", adminAPI{token: "admin"})
	get := func(raw, token string, code int) []personSummary {
		r := httptest.NewRequest("GET", "/v1/admin/people"+raw, nil)
		r.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != code {
			t.Fatalf("%q got %d want %d", raw, w.Code, code)
		}
		if code != 200 {
			return nil
		}
		var out peopleResponse
		must(t, json.Unmarshal(w.Body.Bytes(), &out))
		if strings.Contains(w.Body.String(), "vector") || strings.Contains(w.Body.String(), "score") {
			t.Fatal("exposed private evidence")
		}
		return out.People
	}
	get("?similar_to=1", "worker", 401)
	get("?similar_to=4", "admin", 404)
	for _, q := range []string{"?similar_to=0", "?similar_to=01", "?similar_to=1&x=2", "?similar_to=1&similar_to=2", "?id=1"} {
		get(q, "admin", 400)
	}
	if p := get("?similar_to=1", "admin", 200); len(p) != 3 || p[0].ID != 1 || p[1].ID != 3 {
		t.Fatal("related face not prioritized", p)
	}
	if p := get("", "admin", 200); len(p) != 3 || p[1].ID != 2 {
		t.Fatal("changed default order", p)
	}
	must(t, c.editPerson(ctx, personChange{Action: "ignore", ID: 3}))
	get("?similar_to=3", "admin", 404)
	if p := get("?similar_to=1", "admin", 200); len(p) != 2 {
		t.Fatal("ignored identity leaked")
	}
}

func TestCorroboratedPhotoJoinsWithoutChaining(t *testing.T) {
	c, _, _ := fixture(t)
	seed := profileAxis(0)
	support := personVector(.6, .8)
	id := putPeople(t, c, "one", seed)[0]
	if putPeople(t, c, "two", support)[0] != id {
		t.Fatal("missed second")
	}
	probe := personVector(.43, .45)
	probe[2] = float32(math.Sqrt(1 - .43*.43 - .45*.45))
	if putPeople(t, c, "three", probe)[0] != id {
		t.Fatal("missed third through corroboration")
	}
	var role, sel int
	must(t, c.db.QueryRow("SELECT role,selected FROM smart_samples WHERE thumb='three'").Scan(&role, &sel))
	if role != indirectView || sel != 0 {
		t.Fatal("weak match became a reference")
	}
	if putPeople(t, c, "four", profileAxis(2))[0] == id {
		t.Fatal("transitive assignment")
	}
	if putPeople(t, c, "five", profileAxis(1))[0] == id {
		t.Fatal("one non-seed vote sufficient")
	}
}

func TestRepresentativesIncludeCentralAndRareAngles(t *testing.T) {
	refs := faceReferences{{key: "first", v: profileAxis(0), role: seedView}}
	for i := 1; i <= 20; i++ {
		v := profileAxis(i)
		if i > 12 {
			v[i] = .6
			v[25] = .8
		}
		refs = append(refs, faceView{key: "portrait", v: v, role: seedView})
	}
	chosen := refs.representatives()
	if len(chosen) != faceViews || chosen[0].key != "first" {
		t.Fatal("first view or profile bound lost")
	}
	center := 0
	for _, r := range chosen {
		if r.v[25] > .5 {
			center++
		}
	}
	if center < 5 || center >= faceViews-1 {
		t.Fatalf("unbalanced profile %d", center)
	}
}
