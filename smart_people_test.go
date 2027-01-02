package main

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"math"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

func personVector(x, y float32) []float32 {
	v := make([]float32, faceDimensions)
	v[0], v[1] = x, y
	return v
}

func putPeople(t *testing.T, c *catalog, key string, faces ...[]float32) []int64 {
	t.Helper()
	ctx := t.Context()
	tx, err := c.db.BeginTx(ctx, nil)
	must(t, err)
	defer tx.Rollback()
	must(t, storeFaces(ctx, tx, key, faces))
	must(t, tx.Commit())
	rows, err := c.db.Query("SELECT person FROM smart_faces WHERE thumb=? ORDER BY n", key)
	must(t, err)
	defer rows.Close()
	var result []int64
	for rows.Next() {
		var id int64
		must(t, rows.Scan(&id))
		result = append(result, id)
	}
	must(t, rows.Err())
	if len(result) != len(faces) {
		t.Fatalf("stored %d/%d faces", len(result), len(faces))
	}
	return result
}

func TestSmartPeopleMatching(t *testing.T) {
	c, _, _ := fixture(t)
	a, b, near := personVector(1, 0), personVector(0, 1), personVector(.8, .6)
	original := putPeople(t, c, "one", a, b)
	if original[0] == original[1] {
		t.Fatal("group shared by two people on the same photo")
	}
	if got := putPeople(t, c, "two", near)[0]; got != original[0] {
		t.Fatal("clear match missed")
	}
	got := putPeople(t, c, "three", near, a)
	if got[1] != original[0] || got[0] == original[0] || got[0] == original[1] {
		t.Fatal("conflict not assigned to strongest match")
	}
	if got := putPeople(t, c, "one", b, a); got[0] != original[1] || got[1] != original[0] {
		t.Fatal("reordering changed a group")
	}
	tx, err := c.db.Begin()
	must(t, err)
	for _, invalid := range [][]float32{{1}, personVector(0, 0), personVector(float32(math.NaN()), 0)} {
		if storeFaces(t.Context(), tx, "one", [][]float32{invalid}) == nil {
			t.Fatal("accepted invalid face")
		}
	}
	must(t, tx.Rollback())
	for _, key := range []string{"one", "two", "three"} {
		putPeople(t, c, key)
	}
	var count int
	must(t, c.db.QueryRow("SELECT count(*) FROM smart_people").Scan(&count))
	if count != 0 {
		t.Fatal("orphaned identities", count)
	}
	ids := putPeople(t, c, "base", a, b)
	ambiguous := putPeople(t, c, "ambiguous", personVector(.70710677, .70710677))[0]
	if ambiguous == ids[0] || ambiguous == ids[1] {
		t.Fatal("ambiguous match silently merged")
	}
}

func TestSmartPeopleAdmin(t *testing.T) {
	c, root, _ := fixture(t)
	a, b := personVector(1, 0), personVector(0, 1)
	path := put(t, root, "a.jpg", "a")
	second := put(t, root, "b.jpg", "b")
	_, err := c.scan(t.Context())
	must(t, err)
	var ka, kb string
	must(t, c.db.QueryRow("SELECT thumb FROM files WHERE path='a.jpg'").Scan(&ka))
	must(t, c.db.QueryRow("SELECT thumb FROM files WHERE path='b.jpg'").Scan(&kb))
	ids := putPeople(t, c, ka, a, b)
	putPeople(t, c, kb, a)
	h := c.api("worker", adminAPI{token: "admin"})
	type summary struct {
		ID    int64
		Name  string
		Count int
	}
	send := func(token, body string, want int) []summary {
		t.Helper()
		method := "GET"
		if body != "" {
			method = "POST"
		}
		req := httptest.NewRequest(method, "/v1/admin/people", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		resp := httptest.NewRecorder()
		h.ServeHTTP(resp, req)
		if resp.Code != want {
			t.Fatalf("%s got %d, want %d", body, resp.Code, want)
		}
		if want != 200 {
			return nil
		}
		var out struct{ People []summary }
		must(t, json.Unmarshal(resp.Body.Bytes(), &out))
		return out.People
	}
	send("worker", "", 401)
	if len(send("admin", "", 200)) != 0 {
		t.Fatal("groups visible while disabled")
	}
	send("admin", `{"id":1,"action":"ignore"}`, 409)
	cfg := c.smartSettings()
	cfg.Faces = true
	must(t, c.setSmartSettings(cfg))
	initial := send("admin", "", 200)
	if len(initial) != 2 || initial[0].Count != 2 || initial[0].ID != ids[0] {
		t.Fatal(initial)
	}
	send("admin", `{"id":1,"action":"rename","name":null}`, 400)
	send("admin", `{"id":1,"action":"rename","name":"a\nb"}`, 400)
	send("admin", `{"id":1,"action":"split","path":"../b.jpg"}`, 400)
	send("admin", `{"id":1,"action":"merge","target":2}`, 409)
	send("admin", `{"id":2,"action":"split","path":"a.jpg"}`, 409)
	send("admin", `{"id":1,"action":"rename","name":"Анна"}`, 200)
	people := send("admin", `{"id":1,"action":"split","path":"b.jpg"}`, 200)
	if len(people) != 3 || people[0].Name != "Анна" || people[0].Count != 1 {
		t.Fatal(people)
	}
	splitID := people[2].ID
	if after := putPeople(t, c, kb, a); after[0] != splitID {
		t.Fatal("manual split overwritten on re-analysis")
	}
	people = send("admin", fmt.Sprintf(`{"id":%d,"action":"merge","target":1}`, splitID), 200)
	if len(people) != 2 || people[0].Name != "Анна" || people[0].Count != 2 {
		t.Fatal(people)
	}
	if len(send("admin", `{"id":2,"action":"ignore"}`, 200)) != 1 {
		t.Fatal("ignored group still visible")
	}
	if got := putPeople(t, c, kb, a, b); got[1] != ids[1] {
		t.Fatal("ignored group reappeared under a different ID")
	}
	must(t, os.Remove(path))
	flush(t, c, "a.jpg")
	if len(send("admin", "", 200)) != 1 {
		t.Fatal("removed group still referenced elsewhere")
	}
	must(t, os.Remove(second))
	flush(t, c, "b.jpg")
	var remaining int
	must(t, c.db.QueryRow("SELECT count(*) FROM smart_people").Scan(&remaining))
	if remaining != 0 {
		t.Fatal("orphaned identities after last unlink", remaining)
	}
}

// Old signatures and boxes stay visible on their original capture. They
// cannot enroll a new image or move to a different detection on reanalysis.
func TestAuraFaceLegacyIsolation(t *testing.T) {
	c, _, _ := fixture(t)
	ctx := t.Context()
	const key = "legacy"
	legacy := make([]float32, 128)
	legacy[0] = 1
	_, err := c.db.Exec(`INSERT INTO smart_people(id,name,ignored) VALUES(1,'Ира',0),(2,'',1);
         INSERT INTO smart_boxes(thumb,n,box) VALUES('legacy',0,'[0.1,0.2,0.3,0.4]')`)
	must(t, err)
	_, err = c.db.Exec(`INSERT INTO smart_faces(thumb,n,person,vector) VALUES(?,0,1,?),(?,1,2,?)`, key, packVector(legacy), key, packVector(legacy))
	must(t, err)
	next := putPeople(t, c, "new", personVector(1, 0))[0]
	if next <= 2 {
		t.Fatal("AuraFace was assigned a legacy identity")
	}
	if err = c.editPerson(ctx, personChange{Action: "merge", ID: next, Target: 1}); err != sql.ErrNoRows {
		t.Fatal("cross-model merge was not rejected", err)
	}
	for _, faces := range [][][]float32{nil, {personVector(1, 0)}} {
		tx, err := c.db.BeginTx(ctx, nil)
		must(t, err)
		must(t, storeFaces(ctx, tx, key, faces))
		var boxes [][4]float64
		if len(faces) > 0 {
			boxes = append(boxes, [4]float64{.5, .5, .5, .5})
		}
		must(t, storeFaceBoxes(ctx, tx, key, boxes))
		must(t, tx.Commit())
	}
	var kept int
	must(t, c.db.QueryRow(`SELECT count(*) FROM smart_faces f JOIN smart_people p ON p.id=f.person
        LEFT JOIN smart_boxes b ON b.thumb=f.thumb AND b.n=f.n
        WHERE f.thumb=? AND f.vector=? AND (
           (f.n=0 AND p.id=1 AND p.name='Ира' AND b.box='[0.1,0.2,0.3,0.4]') OR
           (f.n=1 AND p.id=2 AND p.ignored=1 AND b.box IS NULL))`, key, packVector(legacy)).Scan(&kept))
	if kept != 2 {
		t.Fatal("lost legacy group, identity, hidden state or box")
	}
	tx, err := c.db.BeginTx(ctx, nil)
	must(t, err)
	defer tx.Rollback()
	if storeFaces(ctx, tx, "new", [][]float32{legacy}) == nil {
		t.Fatal("accepted obsolete SFace vector")
	}
}

func TestAuraFaceInput(t *testing.T) {
	p := searchImagePattern(112, 112)
	p.rgb[0] = [3]float32{0, 127.5, 255}
	in := auraFaceInput(p, smartWarp{a: 1})
	if in.name != "data" || fmt.Sprint(in.shape) != "[1 3 112 112]" || len(in.pixels) != 112*112*3 {
		t.Fatal("unexpected AuraFace input", in.name, in.shape)
	}
	for c, expected := range []float32{-1, 0, 1} {
		if got := in.pixels[c*112*112]; math.Abs(float64(got-expected)) > 1e-6 {
			t.Fatalf("channel %d = %f", c, got)
		}
	}
}

func TestAuraFaceRuntime(t *testing.T) {
	dir := os.Getenv("INDEXER_SMART_TEST_DIR")
	if dir == "" {
		t.Skip("set INDEXER_SMART_TEST_DIR to verified Windows x64 assets")
	}
	e := newSmartEngine(dir)
	defer e.close()
	v, err := e.encodeFace(searchImagePattern(112, 112), smartWarp{a: 1})
	must(t, err)
	if len(v) != 512 || !(math.Abs(dotVector(v, v)-1) < 1e-5) {
		t.Fatal("invalid AuraFace vector")
	}
	// Reference from the pinned ONNX model with ORT 1.22 CPU, synthetic
	// RGB pattern, per-channel (value - 127.5) / 127.5, then L2 norm.
	for i, want := range []float64{.01885176, .02197148, -.01203380, -.00195262, -.05671234, -.09402021} {
		if math.Abs(float64(v[i])-want) > 1e-3 {
			t.Fatalf("unexpected AuraFace value at %d", i)
		}
	}
}
