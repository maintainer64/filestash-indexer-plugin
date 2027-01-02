package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"image"
	"image/jpeg"
	"math"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func smartCall(t *testing.T, c *catalog, uri, token, body string, want int) smartStatus {
	t.Helper()
	method := "POST"
	if body == "" {
		method = "GET"
	}
	req := httptest.NewRequest(method, uri, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	c.api("worker", adminAPI{token: "admin"}).ServeHTTP(rec, req)
	if rec.Code != want {
		t.Fatalf("%s => %d %s", uri, rec.Code, rec.Body.String())
	}
	var s smartStatus
	if want == 200 && uri == "/v1/admin/smart" {
		must(t, json.Unmarshal(rec.Body.Bytes(), &s))
	}
	return s
}
func smartFixture(t *testing.T) (*catalog, string, thumbTask) {
	t.Helper()
	c, root, _ := fixture(t)
	put(t, root, "photo/a.jpg", "not an image")
	_, err := c.scan(t.Context())
	must(t, err)
	batch, err := c.tasks(t.Context(), false)
	must(t, err)
	if len(batch.Tasks) != 1 {
		t.Fatal(batch)
	}
	c.smart.cache, err = os.OpenRoot(t.TempDir())
	must(t, err)
	t.Cleanup(func() { c.smart.cache.Close() })
	return c, root, batch.Tasks[0]
}
func smartAck(t *testing.T, c *catalog, j thumbTask) {
	t.Helper()
	smartCall(t, c, "/v1/thumbnails/ack", "worker", fmt.Sprintf(`[{"id":%d,"state":"ready"}]`, j.ID), 200)
}
func createSample(t *testing.T, c *catalog, key string) {
	t.Helper()
	pic := image.NewGray(image.Rect(0, 0, 100, 64))
	for i := range pic.Pix {
		pic.Pix[i] = byte(i*i + 9*i)
	}
	var b bytes.Buffer
	must(t, jpeg.Encode(&b, pic, nil))
	sum := sha256.Sum256(append([]byte(key), b.Bytes()...))
	must(t, os.WriteFile(filepath.Join(c.smart.cache.Name(), key), append(sum[:], b.Bytes()...), 0600))
}
func TestSmartOnlyFromCache(t *testing.T) {
	c, root, j := smartFixture(t)
	const route = "/v1/admin/smart"
	smartCall(t, c, route, "worker", "", 401)
	smartCall(t, c, route, "admin", `{"action":"install","module":"../../lib"}`, 400)
	smartCall(t, c, route, "admin", `{"config":{"interval_ms":0,"idle_minutes":1}}`, 400)
	if s := smartCall(t, c, route, "admin", "", 200); s.Config.enabled() || !s.Cache || !s.Ready["similar"] {
		t.Fatal(s)
	}
	smartAck(t, c, j)
	cfg := `{"config":{"similar":true,"interval_ms":250,"idle_minutes":1}}`
	if s := smartCall(t, c, route, "admin", cfg, 200); s.Pending != 0 {
		t.Fatal("unrequested backfill", s)
	}
	if s := smartCall(t, c, route, "admin", `{"action":"backfill"}`, 200); s.Pending != 1 {
		t.Fatal(s)
	}
	// The only original goes away. Neither a cache miss nor a retry may open it.
	must(t, os.Remove(filepath.Join(root, "photo", "a.jpg")))
	e := newSmartEngine(c.smartDir)
	work := func(expect bool) {
		t.Helper()
		worked, err := c.nextSmart(t.Context(), e)
		must(t, err)
		if worked != expect {
			t.Fatalf("work=%t want=%t", worked, expect)
		}
	}
	work(true)
	work(false)
	if s := smartCall(t, c, route, "admin", "", 200); s.Missing != 1 || s.Pending != 0 {
		t.Fatal(s)
	}
	createSample(t, c, j.Key)
	smartCall(t, c, route, "admin", `{"action":"retry"}`, 200)
	work(true)
	work(false)
	if s := smartCall(t, c, route, "admin", `{"action":"backfill"}`, 200); s.Processed != 1 || s.Pending != 0 {
		t.Fatal(s)
	}
	must(t, os.Remove(filepath.Join(c.smart.cache.Name(), j.Key)))
	smartAck(t, c, j)
	work(false)
	smartCall(t, c, "/v1/admin/cache", "admin", `{"confirm":true}`, 200)
	var size int
	must(t, c.db.QueryRow("SELECT count(*) FROM smart_hash").Scan(&size))
	if size != 1 {
		t.Fatal("LRU destroyed hash")
	}
	put(t, root, "other/b.txt", "x")
	must(t, c.saveSettings(t.Context(), indexOptions{Folders: []string{"other"}, CacheGiB: 5}))
	must(t, c.db.QueryRow("SELECT count(*) FROM smart_hash").Scan(&size))
	if size != 0 {
		t.Fatal("out-of-scope hash")
	}
}
func TestSmartWorkerResumeAndVersions(t *testing.T) {
	c, root, j := smartFixture(t)
	cfg := c.smartSettings()
	cfg.Paused = true
	cfg.Similar = true
	cfg.PauseBusy = false
	must(t, c.setSmartSettings(cfg))
	createSample(t, c, j.Key)
	stop := c.startSmart(t.Context())
	defer stop()
	smartAck(t, c, j)
	check := func() smartStatus { s, err := c.smartStatus(t.Context()); must(t, err); return s }
	if s := check(); s.Pending != 1 {
		t.Fatal(s)
	}
	cfg.Paused = false
	must(t, c.setSmartSettings(cfg))
	deadline := time.Now().Add(3 * time.Second)
	for check().Processed != 1 {
		if time.Now().After(deadline) {
			t.Fatal("worker did not resume", check())
		}
		time.Sleep(10 * time.Millisecond)
	}
	cfg.Paused = true
	cfg.Faces = true
	must(t, c.setSmartSettings(cfg))
	smartAck(t, c, j)
	if s := check(); s.Pending != 1 {
		t.Fatal("new module", s)
	}
	_, err := c.db.Exec("UPDATE smart_jobs SET version='old',state='done' WHERE module='faces'")
	must(t, err)
	must(t, c.setSmartSettings(cfg))
	var state string
	must(t, c.db.QueryRow("SELECT state FROM smart_jobs WHERE module='similar'").Scan(&state))
	if state != "done" || check().Pending != 1 {
		t.Fatal("recomputed unrelated module")
	}
	put(t, root, "photo/a.jpg", "new version")
	flush(t, c, "photo/a.jpg")
	must(t, c.storeSmart(t.Context(), j.Key, "faces", "done", smartResult{faces: [][]float32{personVector(1, 0)}}))
	var count int
	must(t, c.db.QueryRow("SELECT (SELECT count(*) FROM smart_jobs)+(SELECT count(*) FROM smart_faces)+(SELECT count(*) FROM smart_hash)").Scan(&count))
	if count != 0 {
		t.Fatal("stale job or late result accepted")
	}
}
func TestSmartInputValidation(t *testing.T) {
	c, _, j := smartFixture(t)
	createSample(t, c, j.Key)
	if _, err := readSmartThumb(c.smart.cache, "../"+j.Key); err == nil {
		t.Fatal("escaped cache")
	}
	put(t, c.smart.cache.Name(), j.Key, "forged thumbnail")
	if _, err := readSmartThumb(c.smart.cache, j.Key); err == nil {
		t.Fatal("unverified image")
	}
	if _, err := unitVector([]float32{float32(math.NaN())}, 1); err == nil {
		t.Fatal("non-finite vector")
	}
	if err := smartAssets[smartDLL].check(strings.NewReader("invalid")); err == nil {
		t.Fatal("unchecked DLL")
	}
	pts := []float64{38.2946, 51.6963, 73.5318, 51.5014, 56.0252, 71.7366, 41.5493, 92.3655, 70.7299, 92.2041}
	warp, ok := alignSmartFace(pts)
	if !ok || math.Abs(warp.a-1) > 1e-6 || math.Abs(warp.b) > 1e-6 {
		t.Fatal(warp)
	}
	if _, ok = alignSmartFace(make([]float64, 10)); ok {
		t.Fatal("collapsed landmarks")
	}
}

func TestSmartPlacesAdmin(t *testing.T) {
	c, _, j := smartFixture(t)
	const uri = "/v1/admin/places"
	smartCall(t, c, uri, "admin", "", 403)
	smartCall(t, c, uri, "worker", "", 401)
	cfg := c.smartSettings()
	cfg.EXIF = true
	cfg.Places = true
	must(t, c.setSmartSettings(cfg))
	_, err := c.db.Exec("INSERT INTO smart_exif(thumb,city,country,lat,lon) VALUES(?,?,?,?,?)", j.Key, "Tokyo", "JP", 35, 139)
	must(t, err)
	req := httptest.NewRequest("GET", uri, nil)
	req.Header.Set("Authorization", "Bearer admin")
	w := httptest.NewRecorder()
	c.api("worker", adminAPI{token: "admin"}).ServeHTTP(w, req)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"count":1`) || strings.Contains(w.Body.String(), "lat") {
		t.Fatal(w.Body)
	}
}

// Opt-in smoke test for the same unprivileged Windows process used in
// production. Avoid network access, personal thumbnails and real databases.
func TestSmartRuntime(t *testing.T) {
	dir := os.Getenv("INDEXER_SMART_TEST_DIR")
	if dir == "" {
		t.Skip("set INDEXER_SMART_TEST_DIR to verified Windows x64 assets")
	}
	c, _, job := smartFixture(t)
	c.smartDir = dir
	for name, asset := range smartAssets {
		if err := asset.verify(dir); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}
	cfg := c.smartSettings()
	cfg.Description, cfg.Faces, cfg.Similar = true, true, true
	must(t, c.setSmartSettings(cfg))
	createSample(t, c, job.Key)
	smartAck(t, c, job)
	engine := newSmartEngine(dir)
	defer engine.close()
	worked, err := c.nextSmart(t.Context(), engine)
	must(t, err)
	if !worked {
		t.Fatal("nothing processed")
	}
	status, err := c.smartStatus(t.Context())
	must(t, err)
	if status.Processed != 1 || status.Error != "" {
		t.Fatal(status)
	}
	var length int
	must(t, c.db.QueryRow("SELECT length(vector) FROM search_vectors").Scan(&length))
	if length != textOutputSize*4 {
		t.Fatal(length)
	}
	engine.close()
	// Force the recognition network to execute even when the synthetic
	// pattern contains no detectable face. Exercise unloading and reopening.
	result, err := engine.encodeFace(searchImagePattern(112, 112), smartWarp{a: 1})
	must(t, err)
	if len(result) != faceDimensions || !(math.Abs(dotVector(result, result)-1) < 1e-5) {
		t.Fatal("bad recognition output")
	}
}

func TestSmartForeground(t *testing.T) {
	c, _, j := smartFixture(t)
	cfg := c.smartSettings()
	cfg.Similar = true
	must(t, c.setSmartSettings(cfg))
	const uri = "/v1/thumbnails/ack"
	receipt := fmt.Sprintf(`[{"state":"cached","key":%q}]`, j.Key)
	smartCall(t, c, uri, "worker", `[{"state":"cached","key":"../x"}]`, 400)
	smartCall(t, c, uri, "worker", receipt, 200)
	engine := newSmartEngine(c.smartDir)
	_, err := c.nextSmart(t.Context(), engine)
	must(t, err)
	before, err := c.smartStatus(t.Context())
	must(t, err)
	if before.Missing != 1 {
		t.Fatal(before)
	}
	createSample(t, c, j.Key)
	smartCall(t, c, uri, "worker", receipt, 200)
	ok, err := c.nextSmart(t.Context(), engine)
	must(t, err)
	if !ok {
		t.Fatal("restored thumbnail not consumed")
	}
	smartCall(t, c, uri, "worker", receipt, 200)
	got, err := c.smartStatus(t.Context())
	must(t, err)
	if got.Pending != 0 || got.Processed != 1 {
		t.Fatal(got)
	}
	batch, err := c.tasks(t.Context(), false)
	must(t, err)
	if len(batch.Tasks) != 1 || batch.Tasks[0].ID != j.ID {
		t.Fatal("interactive receipt consumed warmer job")
	}
}

func TestSmartManualPortableCache(t *testing.T) {
	c, _, j := smartFixture(t)
	createSample(t, c, j.Key)
	createSample(t, c, strings.Repeat("0", 64)+".thumb")
	cfg := c.smartSettings()
	cfg.Similar = true
	must(t, c.setSmartSettings(cfg))
	must(t, c.smartBackfill(t.Context()))
	s, err := c.smartStatus(t.Context())
	must(t, err)
	if s.Pending != 1 {
		t.Fatal("unrelated cache file or missing preview", s)
	}
}

func TestManualSample(t *testing.T) {
	c, _, j := smartFixture(t)
	const route = "/v1/admin/smart"
	cfg := c.smartSettings()
	cfg.ManualOnly, cfg.Faces, cfg.Similar = true, true, true
	must(t, c.setSmartSettings(cfg))
	smartAck(t, c, j)
	cached := fmt.Sprintf(`[{"key":%q,"state":"cached"}]`, j.Key)
	smartCall(t, c, "/v1/thumbnails/ack", "worker", cached, 200)
	if s := smartCall(t, c, route, "admin", "", 200); s.Pending != 0 || !s.Config.ManualOnly {
		t.Fatal(s)
	}
	// More than 500 photos, with an earlier non-photo and an unready key.
	_, err := c.db.Exec(`WITH RECURSIVE n(i) AS (VALUES(0) UNION ALL SELECT i+1 FROM n WHERE i<506)
 INSERT INTO files(path,folded,kind,size,created,modified,stamp,digest,duplicate,thumb)
 SELECT 'k'||i,'k'||i,iif(i=0,'video','photo'),0,0,0,'','',0,printf('%064x',i) FROM n;
 INSERT INTO previews(key,state) SELECT thumb,iif(path='k1','new','ready') FROM files WHERE path LIKE 'k%';`)
	must(t, err)
	smartCall(t, c, route, "worker", `{"action":"sample"}`, 401)
	for i := 0; i < 2; i++ {
		s := smartCall(t, c, route, "admin", `{"action":"sample"}`, 200)
		if s.Pending != 500 {
			t.Fatal(s)
		}
	}
	var count int
	must(t, c.db.QueryRow(`SELECT count(*) FROM smart_jobs WHERE thumb BETWEEN printf('%064x',2) AND printf('%064x',501)`).Scan(&count))
	if count != 1000 {
		t.Fatal(count)
	}
	cfg.ManualOnly = false
	must(t, c.setSmartSettings(cfg))
	smartCall(t, c, "/v1/thumbnails/ack", "worker", cached, 200)
	if s := smartCall(t, c, route, "admin", "", 200); s.Pending != 501 {
		t.Fatal(s)
	}
}

func TestManualUpgradeWithoutTags(t *testing.T) {
	c, _, _ := smartFixture(t)
	_, err := c.db.Exec(`
 UPDATE smart_config SET data='{"interval_ms":2000,"idle_minutes":5,"objects":true,"semantic":true,"manual_only":true,"faces":true}';
 INSERT INTO smart_modules VALUES('objects','old',1),('semantic','old',1);
 INSERT INTO smart_jobs VALUES('first','faces','old','done'),('second','faces','old','pending'),('third','objects','old','pending');
 `)
	must(t, err)
	must(t, c.initSmart())
	cfg := c.smartSettings()
	if !cfg.Faces || !cfg.ManualOnly || cfg.Description {
		t.Fatal("unexpected opt-in", cfg)
	}
	var n int
	must(t, c.db.QueryRow(`SELECT count(*) FROM smart_modules WHERE active=1 AND module IN ('objects','semantic')`).Scan(&n))
	if n != 0 {
		t.Fatal("legacy tag generator active")
	}
	must(t, c.db.QueryRow(`SELECT count(*) FROM smart_jobs WHERE (thumb='first' AND state='done' AND version='old') OR (thumb='second' AND state='pending' AND version=?)`, smartVersions["faces"]).Scan(&n))
	if n != 2 {
		t.Fatal("manual queue changed")
	}
	for _, module := range []string{"objects", "semantic"} {
		if _, ok := smartFiles[module]; ok {
			t.Fatal("retired download", module)
		}
		if _, err := newSmartEngine(c.smartDir).analyze(nil, module); err != badQuery {
			t.Fatal("retired model", module)
		}
	}
}
