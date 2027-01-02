package main

import (
	"archive/zip"
	"bytes"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func photoFixture(o binary.ByteOrder) []byte {
	b := make([]byte, 170)
	copy(b, "II")
	if o == binary.BigEndian {
		copy(b, "MM")
	}
	o.PutUint16(b[2:], 42)
	o.PutUint32(b[4:], 8)
	u32 := func(x uint32) []byte { v := make([]byte, 4); o.PutUint32(v, x); return v }
	tag := func(dir int, k, kind uint16, n uint32, v []byte) {
		count := int(o.Uint16(b[dir:]))
		i := dir + 2 + count*12
		o.PutUint16(b[dir:], uint16(count+1))
		o.PutUint16(b[i:], k)
		o.PutUint16(b[i+2:], kind)
		o.PutUint32(b[i+4:], n)
		if len(v) > 4 {
			o.PutUint32(b[i+8:], uint32(len(b)))
			b = append(b, v...)
		} else {
			copy(b[i+8:], v)
		}
	}
	text := func(dir int, k uint16, v string) { tag(dir, k, 2, uint32(len(v)+1), []byte(v+"\x00")) }
	rat := func(x, y uint32) []byte { return append(u32(x), u32(y)...) }
	text(8, 0x010f, "ACME")
	text(8, 0x0110, "Phone")
	tag(8, 0x8769, 4, 1, u32(62))
	tag(8, 0x8825, 4, 1, u32(92))
	text(62, 0x9003, "2026:06:25 10:11:12")
	text(62, 0x9011, "+05:00")
	text(92, 1, "S")
	tag(92, 2, 5, 3, bytes.Join([][]byte{rat(41, 1), rat(30, 1), rat(0, 1)}, nil))
	text(92, 3, "W")
	tag(92, 4, 5, 3, bytes.Join([][]byte{rat(29, 1), rat(0, 1), rat(9, 2)}, nil))
	tag(92, 5, 1, 1, []byte{1})
	tag(92, 6, 5, 1, rat(29, 2))
	return b
}

func photoHEIF(tiff []byte) []byte {
	exif := append([]byte("\x00\x00\x00\x06Exif\x00\x00"), tiff...)
	info := liveTestBox("iinf", []byte{0, 0, 0, 0, 0, 1}, liveTestBox("infe", []byte{2, 0, 0, 0, 0, 9, 0, 0}, []byte("Exif\x00")))
	loc := []byte{1, 0, 0, 0, 0x44, 0, 0, 1, 0, 9, 0, 1, 0, 0, 0, 1, 0, 0, 0, 0}
	loc = binary.BigEndian.AppendUint32(loc, uint32(len(exif)))
	return liveTestBox("meta", make([]byte, 4), liveTestBox("iloc", loc), info, liveTestBox("idat", exif))
}

func TestExifContainers(t *testing.T) {
	for _, order := range []binary.ByteOrder{binary.LittleEndian, binary.BigEndian} {
		tiff := photoFixture(order)
		h := binary.BigEndian.AppendUint16([]byte{255, 216, 255, 225}, uint16(len(tiff)+8))
		jpeg := append(append(h, "Exif\x00\x00"...), tiff...)
		for mime, data := range map[string][]byte{"image/jpeg": jpeg, "image/tiff": tiff, "image/heic": photoHEIF(tiff)} {
			v := readPhotoMetadata(data, mime, "k", true)
			if !v.valid() || v.Camera != "ACME Phone" || v.Taken != "2026-06-25T10:11:12+05:00" || v.Lat == nil || *v.Lat != -41.5 || math.Abs(*v.Lon+29.00125) > 1e-7 || v.Altitude == nil || *v.Altitude != -14.5 {
				t.Fatalf("%s %s: %+v", mime, order, v)
			}
			for i := 0; i <= len(data); i++ {
				p := readPhotoMetadata(data[:i], mime, "k", false)
				if !p.valid() || p.Lat != nil || p.Lon != nil || p.Altitude != nil {
					t.Fatal("unexpected coordinates or invalid metadata", mime, i)
				}
			}
		}
		tiff = bytes.Replace(tiff, []byte("+05:00"), []byte("+15:00"), 1)
		order.PutUint32(tiff[94+12+8:], 0xffffffff)
		v := readPhotoMetadata(tiff, "image/tiff", "k", true)
		if v.Taken != "2026-06-25T10:11:12" || v.Lat != nil || v.Lon != nil || v.Altitude != nil {
			t.Fatal("corrupt GPS pointer or time zone")
		}
	}
}

func FuzzPhotoMetadata(f *testing.F) {
	f.Add(photoFixture(binary.LittleEndian))
	f.Add(liveTestJPEG(liveTestID))
	f.Add(photoHEIF(photoFixture(binary.BigEndian)))
	f.Fuzz(func(t *testing.T, b []byte) {
		for _, mime := range []string{"image/heic", "image/tiff", "image/jpeg"} {
			if !readPhotoMetadata(b, mime, "key", true).valid() {
				t.Fatal("invalid extracted metadata")
			}
		}
	})
}

const testCities = "1\tİstanbul\tIstanbul\tСтамбул,Istanbul\t41.0\t29.0\tP\tPPLA\tTR\t\n2\tAcross\tAcross\t\t1.1\t179.99\tP\tPPL\tNZ\t\n"

func TestExifCities(t *testing.T) {
	grid, err := readCities(t.Context(), strings.NewReader(testCities))
	must(t, err)
	city := grid.nearest(41.01, 29.01)
	if city.name != "İstanbul" || city.country != "TR" || !strings.Contains(city.aliases, "Стамбул") || !strings.Contains(city.aliases, "Istanbul") || grid.nearest(1.1, -179.99).name != "Across" || grid.nearest(1.1, 0).name != "" {
		t.Fatal(city)
	}
	for _, bad := range []string{"", strings.Replace(testCities, "41.0", "NaN", 1), strings.Replace(testCities, "41.0", "-91", 1)} {
		if _, err := readCities(t.Context(), strings.NewReader(bad)); err == nil {
			t.Fatal("accepted bad data")
		}
	}
	dir := t.TempDir()
	extract := func(name, body string) error {
		var b bytes.Buffer
		w := zip.NewWriter(&b)
		e, err := w.Create(name)
		must(t, err)
		_, err = e.Write([]byte(body))
		must(t, err)
		must(t, w.Close())
		return unpackCities(t.Context(), dir, bytes.NewReader(b.Bytes()), int64(b.Len()))
	}
	if extract("../"+citiesName, testCities) == nil || extract(citiesName, "invalid") == nil {
		t.Fatal("accepted unsafe dump")
	}
	must(t, extract(citiesName, testCities))
	if extract(citiesName, testCities) == nil {
		t.Fatal("overwrote existing dataset")
	}
	must(t, installCities(t.Context(), dir)) // local dataset never contacts the network
	entries, err := os.ReadDir(dir)
	must(t, err)
	if len(entries) != 1 || entries[0].Name() != citiesName {
		t.Fatal("leftover extraction files")
	}
}

func TestExifReceiptAndCleanup(t *testing.T) {
	c, root, _ := fixture(t)
	ctx := t.Context()
	p := put(t, root, "a.jpg", "test")
	_, err := c.scan(ctx)
	must(t, err)
	var key string
	must(t, c.db.QueryRow("SELECT thumb FROM files").Scan(&key))
	lat, lon := 41.01, 29.01
	v := exifPhoto{Thumb: key, Version: exifVersion, Camera: "ACME", Lat: &lat, Lon: &lon}
	send := func(token string, d exifPhoto) int {
		body, err := json.Marshal(d)
		must(t, err)
		req := httptest.NewRequest("POST", "/v1/thumbnails/exif", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		c.handler("service").ServeHTTP(w, req)
		return w.Code
	}
	count := func(q string, n int) {
		t.Helper()
		var v int
		must(t, c.db.QueryRow("SELECT count(*) FROM smart_exif WHERE "+q).Scan(&v))
		if v != n {
			t.Fatalf("%s: expected %d, got %d", q, n, v)
		}
	}
	if send("wrong", v) != 401 || send("service", v) != 200 {
		t.Fatal("wrong auth behavior")
	}
	count("1", 0)
	cfg := c.smartSettings()
	cfg.EXIF = true
	must(t, c.setSmartSettings(cfg))
	if send("service", v) != 200 {
		t.Fatal("cannot store camera")
	}
	count("camera='ACME' AND lat IS NULL", 1)
	cfg.Places = true
	must(t, c.setSmartSettings(cfg))
	if send("service", v) != 200 {
		t.Fatal("cannot store coordinates")
	}
	count("lat IS NOT NULL AND located=0", 1)
	bad := v
	bad.Thumb = "../unsafe"
	if send("service", bad) != 400 {
		t.Fatal("bad key accepted")
	}
	bad = v
	bad.Lon = nil
	if send("service", bad) != 400 {
		t.Fatal("partial GPS accepted")
	}
	// A later install fills existing rows without touching originals.
	must(t, os.Remove(p))
	put(t, c.smartDir, citiesName, testCities)
	if c.exifGrid(ctx, false) != nil {
		t.Fatal("retried unavailable dictionary on the hot path")
	}
	c.fillExifCities(ctx)
	count("city='İstanbul' AND country='TR' AND located=1", 1)
	cfg.Places = false
	must(t, c.setSmartSettings(cfg))
	if c.geo.grid != nil || c.geo.loaded || c.exifGrid(ctx, true) != nil {
		t.Fatal("retained city dictionary with places disabled")
	}
	_, err = c.db.Exec("DELETE FROM previews")
	must(t, err)
	count("1", 1)
	_, err = c.scan(ctx)
	must(t, err)
	count("1", 0)
	if send("service", v) != 409 {
		t.Fatal("stale receipt accepted")
	}
	count("1", 0)
	if _, err := os.Stat(filepath.Join(root, "a.jpg")); !os.IsNotExist(err) {
		t.Fatal("missing file changed")
	}
}

func TestExifDistrictAliases(t *testing.T) {
	const data = "1\tSultanahmet\tSultanahmet\t\t41.004\t28.979\tP\tPPLX\tTR\t\t34\t\n" +
		"2\tIstanbul\tIstanbul\tСтамбул\t41.014\t28.95\tP\tPPLA\tTR\t\t34\t\n" +
		"3\tElsewhere\tElsewhere\t\t41.007\t28.98\tP\tPPLA\tTR\t\t35\t\n"
	grid, err := readCities(t.Context(), strings.NewReader(data))
	must(t, err)
	got := grid.nearest(41.004, 28.979)
	if got.name != "Sultanahmet" || !strings.Contains(got.aliases, "Стамбул") || strings.Contains(got.aliases, "Elsewhere") {
		t.Fatal(got)
	}
}

type cityTransport func(*http.Request) (*http.Response, error)

func (f cityTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestExifDownloadResumption(t *testing.T) {
	const size = 104337
	var body [size]byte
	for j := range body {
		body[j] = byte((j * 7) % 251)
	}
	for _, test := range []string{"normal", "partial", "etag", "offset", "length", "total", "status", "missingETag"} {
		t.Run(test, func(t *testing.T) {
			file, err := os.CreateTemp(t.TempDir(), ".download-")
			must(t, err)
			defer file.Close()
			const tag = `"snapshot"`
			client := &http.Client{Transport: cityTransport(func(r *http.Request) (*http.Response, error) {
				if r.URL.String() != citiesURL || r.Method != "GET" || r.Header.Get("Accept-Encoding") != "identity" {
					return nil, badCities
				}
				resp := &http.Response{Header: make(http.Header), StatusCode: 200, ContentLength: size}
				resp.Header.Set("ETag", tag)
				resp.Header.Set("Accept-Ranges", "bytes")
				if s := r.Header.Get("Range"); s != "" {
					var start, end int
					if _, err := fmt.Sscanf(s, "bytes=%d-%d", &start, &end); err != nil || r.Header.Get("If-Range") != tag || start < 16384 || end >= size || end < start || end-start >= 16384 {
						return nil, badCities
					}
					resp.StatusCode = 206
					resp.ContentLength = int64(end - start + 1)
					resp.Header.Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, size))
					resp.Body = io.NopCloser(bytes.NewReader(body[start : end+1]))
					switch test {
					case "etag":
						resp.Header.Set("ETag", `"next"`)
					case "offset":
						resp.Header.Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start+1, end, size))
					case "total":
						resp.Header.Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, size+1))
					case "status":
						resp.StatusCode = 200
					case "length":
						resp.ContentLength++
					}
				} else {
					if test == "missingETag" {
						resp.Header.Del("ETag")
					}
					limit := 16384
					if test == "normal" {
						limit = size
					}
					resp.Body = io.NopCloser(bytes.NewReader(body[:limit]))
				}
				return resp, nil
			})}
			n, err := fetchCities(t.Context(), client, file)
			if test == "normal" || test == "partial" {
				must(t, err)
				got, err := os.ReadFile(file.Name())
				must(t, err)
				if n != size || !bytes.Equal(body[:], got) {
					t.Fatal("incorrect output")
				}
			} else if err == nil {
				t.Fatal("accepted inconsistent download")
			}
		})
	}
}
