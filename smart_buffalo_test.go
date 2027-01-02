package main

import (
	"math"
	"testing"
)

func TestBuffaloDetectorTensor(t *testing.T) {
	p := &smartImage{w: 640, h: 320, rgb: make([][3]float32, 640*320)}
	p.rgb[0] = [3]float32{255, 127.5, 0}
	in, scale := detectorInput(p)
	if scale != 1 || in.name != "input.1" || len(in.pixels) != 3*640*640 || in.pixels[0] != 127.5/128 || in.pixels[640*640] != 0 || in.pixels[640*640*2] != -127.5/128 || in.pixels[320*640] != -127.5/128 {
		t.Fatal("unexpected SCRFD input")
	}
}

func TestBuffaloDecode(t *testing.T) {
	var heads [9][]float32
	for l, dim := range []int{80, 40, 20} {
		for k, n := range []int{1, 4, 10} {
			heads[l+3*k] = make([]float32, dim*dim*2*n)
		}
	}
	// Two anchors at the same location in the 16px grid. Their boxes
	// overlap. Only the higher-confidence detection should be retained.
	for _, i := range []int{2 * (40*4 + 4), 2*(40*4+4) + 1} {
		heads[1][i] = .88 + float32(i%2)/20
		copy(heads[4][i*4:], []float32{4, 4, 3, 3})
		for j, x := range frameLandmarks(1) {
			heads[7][i*10+j] = float32((x - 64) / 16)
		}
	}
	p := &smartImage{w: 1280, h: 640}
	faces, err := decodeSCRFD(p, 2, heads[:])
	if err != nil || len(faces) != 1 || math.Abs(faces[0].score-.93) > .001 || faces[0].w != 224 || faces[0].x != 0 || math.Abs(faces[0].align.a-2) > 1e-5 {
		t.Fatalf("decoded %+v: %v", faces, err)
	}
	heads[1] = nil
	if _, err = decodeSCRFD(p, 2, heads[:]); err == nil {
		t.Fatal("invalid model heads accepted")
	}
}

func TestMigrateAuraBeforeBuffalo(t *testing.T) {
	c, _, _ := fixture(t)
	id := putPeople(t, c, "one", personVector(1, 0))[0]
	_, err := c.db.Exec("UPDATE smart_modules SET version='yunet23-auraface1-1' WHERE module='faces'; UPDATE smart_people SET name='Test'")
	must(t, err)
	for range 2 {
		must(t, c.initSmart())
		must(t, c.initPeople())
	}
	var size int
	must(t, c.db.QueryRow("SELECT length(f.vector) FROM smart_faces f JOIN smart_people p ON p.id=f.person WHERE p.name='Test'").Scan(&size))
	if size != 2052 || putPeople(t, c, "two", personVector(1, 0))[0] == id {
		t.Fatal("incompatible model vectors mixed")
	}
}
