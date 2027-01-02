package main

import (
	"encoding/json"
	"math"
	"testing"
)

func TestFaceReferences(t *testing.T) {
	seed := personVector(1, 0)
	left, right := personVector(.6, .7), personVector(.6, .7)
	left[2], right[2] = float32(math.Sqrt(.15)), -float32(math.Sqrt(.15))
	// Weak against the seed, strong against two independent views.
	probe := personVector(.32, float32(math.Sqrt(1-.32*.32)))
	t.Run("agreement and no chaining", func(t *testing.T) {
		c, _, _ := fixture(t)
		id := putPeople(t, c, "seed", seed)[0]
		for i, v := range [][]float32{left, right, probe} {
			if got := putPeople(t, c, []string{"left", "right", "probe"}[i], v)[0]; got != id {
				t.Fatalf("view %d missed the group", i)
			}
		}
		// Strong against left and probe. Probe cannot become an anchor
		// itself because it didn't directly match the original reference.
		drift := personVector(0, .8)
		drift[2] = .6
		if putPeople(t, c, "drift", drift)[0] == id {
			t.Fatal("a secondary match propagated to another face")
		}
	})
	t.Run("duplicate votes", func(t *testing.T) {
		c, _, _ := fixture(t)
		id := putPeople(t, c, "seed", seed)[0]
		putPeople(t, c, "left", left)
		putPeople(t, c, "left-copy", left)
		if putPeople(t, c, "probe", probe)[0] == id {
			t.Fatal("two copies of a single view counted as independent")
		}
	})
	t.Run("other group remains a competitor", func(t *testing.T) {
		c, _, _ := fixture(t)
		id := putPeople(t, c, "seed", seed)[0]
		putPeople(t, c, "left", left)
		putPeople(t, c, "right", right)
		// These two faces occur together, so they must be separate groups.
		// The probe scores about .855 against its group and .851 against
		// the other person. The difference is below the required margin.
		competitor := personVector(.32, .79)
		competitor[3] = float32(math.Sqrt(1 - .32*.32 - .79*.79))
		ids := putPeople(t, c, "both", probe, competitor)
		if ids[0] != id || ids[1] == id {
			t.Fatal("unexpected fixture overlap")
		}
		if got := putPeople(t, c, "probe", probe)[0]; got == ids[0] || got == ids[1] {
			t.Fatal("ambiguous match assigned to an existing group")
		}
	})
}

func TestFaceBoundsAndAlignment(t *testing.T) {
	p := &smartImage{w: 400, h: 200}
	test := faceCandidate{x: -20, y: 100, w: 120, h: 130}
	if got, ok := test.bounds(p); !ok || got != [4]float64{0, .5, .25, .5} {
		t.Fatal(got, ok)
	}
	test.y = 200
	if _, ok := test.bounds(p); ok {
		t.Fatal("box in letterbox padding")
	}
	// Rotated and translated ArcFace reference landmarks on a thumbnail.
	points := []float64{38.2946, 51.6963, 73.5318, 51.5014, 56.0252, 71.7366, 41.5493, 92.3655, 70.7299, 92.2041}
	for j := 0; j < len(points); j += 2 {
		x, y := points[j], points[j+1]
		points[j], points[j+1] = 120+.8*x-.2*y, 20+.2*x+.8*y
	}
	warp, ok := alignSmartFace(points)
	if !ok || math.Abs(warp.a-.8) > 1e-8 || math.Abs(warp.b-.2) > 1e-8 || math.Abs(warp.x-120) > 1e-8 || math.Abs(warp.y-20) > 1e-8 {
		t.Fatal("incorrect crop alignment", warp)
	}
	// Inverse of the forward similarity fitted by the reference SVD
	// algorithm to deliberately imperfect landmarks.
	warp, ok = alignSmartFace([]float64{37, 50, 75, 55, 57, 74, 38, 90, 69, 95})
	if !ok || math.Abs(warp.a-1.02300428) > 1e-7 || math.Abs(warp.b-.10365358) > 1e-7 || math.Abs(warp.x-5.33777219) > 1e-7 || math.Abs(warp.y+6.56211791) > 1e-7 {
		t.Fatal("unexpected ArcFace alignment", warp)
	}
}

func TestFaceBoxesAndReanalysis(t *testing.T) {
	c, _, _ := fixture(t)
	ctx := t.Context()
	const key = "together"
	a, b := personVector(1, 0), personVector(.98, float32(math.Sqrt(1-.98*.98)))
	ids := putPeople(t, c, key, a, b)
	name := "Ира"
	must(t, c.editPerson(ctx, personChange{ID: ids[0], Action: "rename", Name: &name}))
	must(t, c.editPerson(ctx, personChange{ID: ids[1], Action: "ignore"}))
	var first int64
	must(t, c.db.QueryRow("SELECT rowid FROM smart_faces WHERE thumb=? AND n=0", key).Scan(&first))

	left, right := [4]float64{0, .1, .4, .5}, [4]float64{.5, .2, .35, .5}
	write := func(faces [][]float32, boxes [][4]float64, valid bool) {
		t.Helper()
		tx, err := c.db.BeginTx(ctx, nil)
		must(t, err)
		defer tx.Rollback()
		must(t, storeFaces(ctx, tx, key, faces))
		err = storeFaceBoxes(ctx, tx, key, boxes)
		if valid {
			must(t, err)
			must(t, tx.Commit())
		} else if err == nil {
			t.Fatal("accepted malformed face boxes")
		}
	}
	check := func(n int) {
		t.Helper()
		var rowID int64
		var raw, stored string
		var ignored bool
		must(t, c.db.QueryRow(`SELECT f.rowid,p.name,b.box FROM smart_faces f JOIN smart_people p ON p.id=f.person
                JOIN smart_boxes b USING(thumb,n) WHERE f.thumb=? AND f.n=? AND p.id=?`, key, n, ids[0]).Scan(&rowID, &stored, &raw))
		var box [4]float64
		must(t, json.Unmarshal([]byte(raw), &box))
		must(t, c.db.QueryRow(`SELECT ignored FROM smart_people p JOIN smart_faces f ON f.person=p.id
                WHERE f.thumb=? AND f.n=? AND p.id=?`, key, 1-n, ids[1]).Scan(&ignored))
		if rowID != first || box != left || stored != name || !ignored {
			t.Fatal("identity, box or hidden state lost during reanalysis")
		}
	}
	write([][]float32{a, b}, [][4]float64{left, right}, true)
	check(0)
	write([][]float32{b, a}, [][4]float64{right, left}, true)
	check(1)
	write([][]float32{a, b}, [][4]float64{left}, false)
	write([][]float32{a, b}, [][4]float64{left, {.9, .1, .2, .5}}, false)
	check(1)
	write([][]float32{a}, [][4]float64{left}, true)
	putPeople(t, c, key)
	var n int
	must(t, c.db.QueryRow("SELECT count(*) FROM smart_boxes").Scan(&n))
	if n != 0 {
		t.Fatal("stale boxes retained")
	}
}
