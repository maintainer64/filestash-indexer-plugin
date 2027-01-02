package main

import (
	"encoding/json"
	"fmt"
	"math"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

func personVector(x, y float32) []float32 {
	v := make([]float32, 128)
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
