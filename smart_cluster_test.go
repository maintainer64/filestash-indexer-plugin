package main

import (
	"math"
	"testing"
)

// A and B were taken under very different conditions and were initially
// unrelated. Two later observations favor A while also resembling B.
func densityViews() (a, b, x, y []float32) {
	a, b = profileAxis(0), profileAxis(1)
	x, y = personVector(.70, .58), personVector(.70, .58)
	x[2] = float32(math.Sqrt(1 - .70*.70 - .58*.58))
	y[2] = -x[2]
	return
}

func groupFor(t *testing.T, c *catalog, key string) int64 {
	t.Helper()
	var id int64
	must(t, c.db.QueryRow("SELECT person FROM smart_faces WHERE thumb=? AND n=0", key).Scan(&id))
	return id
}

func TestFaceDensityRevisitsOutliers(t *testing.T) {
	c, root, state := fixture(t)
	a, b, x, y := densityViews()
	first := putPeople(t, c, "a", a)[0]
	other := putPeople(t, c, "b", b)[0]
	if first == other {
		t.Fatal("initially unrelated views collapsed")
	}
	putPeople(t, c, "x", x)
	putPeople(t, c, "burst", x)
	if groupFor(t, c, "b") != other {
		t.Fatal("one bridge or a burst was enough")
	}
	c.close()
	c, err := openCatalog(root, state)
	must(t, err)
	defer c.close()
	putPeople(t, c, "y", y)
	if groupFor(t, c, "b") != first || groupFor(t, c, "x") != first || groupFor(t, c, "y") != first {
		t.Fatal("later independent observations failed to bring the outlier back")
	}
	var count, seeds int
	must(t, c.db.QueryRow("SELECT count(*) FROM smart_people").Scan(&count))
	must(t, c.db.QueryRow("SELECT count(*) FROM smart_samples WHERE role=?", seedView).Scan(&seeds))
	if count != 1 || seeds != 1 {
		t.Fatalf("people=%d seeds=%d", count, seeds)
	}
}

func TestFaceDensityPreservesDecisions(t *testing.T) {
	for _, tc := range []string{"same-photo", "incoming-pair", "named", "hidden", "cleared-name", "split", "manual-merge"} {
		t.Run(tc, func(t *testing.T) {
			c, root, _ := fixture(t)
			a, b, x, y := densityViews()
			key := "b"
			if tc == "split" {
				put(t, root, "b.jpg", "b")
				_, err := c.scan(t.Context())
				must(t, err)
				must(t, c.db.QueryRow("SELECT thumb FROM files WHERE path='b.jpg'").Scan(&key))
			}
			var id, other int64
			if tc == "same-photo" {
				ids := putPeople(t, c, "a", a, b)
				id, other = ids[0], ids[1]
			} else {
				id = putPeople(t, c, "a", a)[0]
				other = putPeople(t, c, key, b)[0]
			}
			name := "Anna"
			switch tc {
			case "named", "cleared-name":
				must(t, c.editPerson(t.Context(), personChange{Action: "rename", ID: other, Name: &name}))
				if tc == "cleared-name" {
					empty := ""
					must(t, c.editPerson(t.Context(), personChange{Action: "rename", ID: other, Name: &empty}))
				}
			case "hidden":
				must(t, c.editPerson(t.Context(), personChange{Action: "ignore", ID: other}))
			case "manual-merge":
				extra := putPeople(t, c, "extra", profileAxis(3))[0]
				must(t, c.editPerson(t.Context(), personChange{Action: "merge", ID: extra, Target: other}))
			case "split":
				must(t, c.editPerson(t.Context(), personChange{Action: "merge", ID: other, Target: id}))
				must(t, c.editPerson(t.Context(), personChange{Action: "split", ID: id, Path: "b.jpg"}))
				other = groupFor(t, c, key)
			}
			putPeople(t, c, "x", x)
			if tc == "incoming-pair" {
				ids := putPeople(t, c, "y", y, b)
				if ids[0] == ids[1] {
					t.Fatal("same-photo conflict")
				}
			} else {
				putPeople(t, c, "y", y)
			}
			var n int
			must(t, c.db.QueryRow("SELECT count(*) FROM smart_people WHERE id IN (?,?)", id, other).Scan(&n))
			if n != 2 {
				t.Fatal("automatic merge lost an explicit decision or shared capture")
			}
		})
	}
}

func TestFaceIndexTracksTransactionalChanges(t *testing.T) {
	c, _, _ := fixture(t)
	ctx := t.Context()
	index := new(faceIndex)
	store := func(key string, v []float32) int64 {
		t.Helper()
		tx, err := c.db.BeginTx(ctx, nil)
		must(t, err)
		defer tx.Rollback()
		must(t, index.store(ctx, tx, key, [][]float32{v}))
		must(t, tx.Commit())
		return groupFor(t, c, key)
	}
	a, b, x, y := densityViews()
	id := store("a", a)
	other := store("b", b)
	store("x", x)
	store("y", y)
	if groupFor(t, c, "b") != id {
		t.Fatal("cached matcher did not revisit the previous assignment")
	}
	if store("foreign", profileAxis(6)) == other || len(index.groups[other]) != 0 {
		t.Fatal("stale outlier in cache")
	}
	// Read an uncommitted edit, then roll back. The cached stamp no longer
	// matches; a later transaction must not use the speculative assignment.
	tx, err := c.db.BeginTx(ctx, nil)
	must(t, err)
	_, err = tx.ExecContext(ctx, "DELETE FROM smart_faces WHERE person=?", id)
	must(t, err)
	must(t, index.store(ctx, tx, "transient", [][]float32{a}))
	if len(index.groups[id]) != 0 {
		t.Fatal("deleted group still used")
	}
	must(t, tx.Rollback())
	if got := store("a2", a); got != id {
		t.Fatalf("lost group after rollback: got %d want %d", got, id)
	}

	tid := store("new", profileAxis(7))
	must(t, c.editPerson(ctx, personChange{Action: "merge", ID: tid, Target: id}))
	if got := store("new2", profileAxis(7)); got != id {
		t.Fatalf("cached manual edit missed: %d", got)
	}
	_, err = c.db.Exec("DELETE FROM smart_faces")
	must(t, err)
	if next := store("after-reset", a); next == id || index.size != 0 {
		t.Fatalf("stale group after reset: %d (%d refs)", next, index.size)
	}
}

func TestFaceDensityTwoDistinctLinks(t *testing.T) {
	for _, secondEdge := range []bool{false, true} {
		c, _, _ := fixture(t)
		a, b, x, _ := densityViews()
		first := putPeople(t, c, "a", a)[0]
		other := putPeople(t, c, "b", b)[0]
		second := personVector(0, .8)
		second[3] = .6
		if putPeople(t, c, "second", second)[0] != other {
			t.Fatal("missed second angle")
		}
		putPeople(t, c, "x", x)
		// With only one cross-group edge to b, both captures in the
		// second group must stay put. An edge to its *other* view allows
		// joining the two established groups.
		y := personVector(.72, .58)
		if secondEdge {
			y[1] = .42
			y[3] = .35
		}
		y[4] = float32(math.Sqrt(1 - dotVector(y, y)))
		putPeople(t, c, "y", y)
		want := other
		if secondEdge {
			want = first
		}
		if got := groupFor(t, c, "second"); got != want {
			t.Fatalf("secondEdge=%t, group=%d want=%d", secondEdge, got, want)
		}
	}
}

func TestTaggedAuraFaceIsolation(t *testing.T) {
	c, _, _ := fixture(t)
	ctx := t.Context()
	v := profileAxis(0)
	old := putPeople(t, c, "archive", v)[0]
	name := "Anna"
	must(t, c.editPerson(ctx, personChange{Action: "rename", ID: old, Name: &name}))
	_, err := c.db.Exec(`INSERT INTO smart_boxes VALUES('archive',0,'[0,0,1,1]');
        UPDATE smart_faces SET vector=? WHERE thumb='archive'`, append([]byte("aura"), packVector(v)...))
	must(t, err)
	next := putPeople(t, c, "new", v)[0]
	if next == old {
		t.Fatal("copied old identity between incompatible models")
	}
	for _, faces := range [][][]float32{nil, {v}} {
		tx, err := c.db.BeginTx(ctx, nil)
		must(t, err)
		must(t, storeFaces(ctx, tx, "archive", faces))
		must(t, storeFaceBoxes(ctx, tx, "archive", nil))
		must(t, tx.Commit())
	}
	var n int
	must(t, c.db.QueryRow(`SELECT count(*) FROM smart_faces f JOIN smart_people p ON f.person=p.id
        JOIN smart_boxes b ON f.thumb=b.thumb AND f.n=b.n WHERE f.thumb='archive' AND p.id=? AND p.name=?
        AND length(f.vector)=? AND b.box='[0,0,1,1]'`, old, name, legacyAuraBytes).Scan(&n))
	if n != 1 {
		t.Fatal("tagged portrait was replaced or unlinked")
	}
}
