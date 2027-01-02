package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"image"
	"image/jpeg"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func frameJPEG(t *testing.T, edge int) []byte {
	t.Helper()
	pic := image.NewGray(image.Rect(0, 0, edge, 200))
	for i := range pic.Pix {
		pic.Pix[i] = byte(i*i + 3*i)
	}
	var b bytes.Buffer
	must(t, jpeg.Encode(&b, pic, nil))
	return b.Bytes()
}

func sendFrame(t *testing.T, c *catalog, query string, b []byte, want int) {
	t.Helper()
	req := httptest.NewRequest("POST", "/v1/thumbnails/frame?"+query, bytes.NewReader(b))
	req.Header.Set("Content-Type", "image/jpeg")
	req.Header.Set("Authorization", "Bearer worker")
	w := httptest.NewRecorder()
	c.api("worker", adminAPI{}).ServeHTTP(w, req)
	if w.Code != want || w.Body.Len() != 0 {
		t.Fatalf("frame %q status %d, wanted %d", query, w.Code, want)
	}
}

func TestOriginalFrameInputs(t *testing.T) {
	c, root, j := smartFixture(t)
	ctx := t.Context()
	cfg := c.smartSettings()
	cfg.Faces, cfg.Description, cfg.Similar = true, true, true
	must(t, c.setSmartSettings(cfg))
	query := "key=" + j.Key
	b := frameJPEG(t, frameEdge)
	sendFrame(t, c, query, b, 409)
	cfg.HighResolution = true
	must(t, c.setSmartSettings(cfg))
	smartCall(t, c, "/v1/thumbnails/frame?"+query, "admin", "{}", 401)
	smartCall(t, c, "/v1/thumbnails/frame?"+query, "worker", "", 405)
	smartCall(t, c, "/v1/thumbnails/frame?"+query, "worker", "{}", 400)
	for _, invalid := range []string{"key=../photo.jpg", query + "&" + query, query + "&job=0", query + "&path=photo.jpg"} {
		sendFrame(t, c, invalid, b, 400)
	}
	for _, invalid := range [][]byte{[]byte("not a JPEG"), make([]byte, maxFrameBytes+1), frameJPEG(t, frameEdge+1)} {
		sendFrame(t, c, query, invalid, 400)
	}
	sendFrame(t, c, "key="+strings.Repeat("a", 64)+".thumb", b, 409)
	createSample(t, c, j.Key)
	// No original exists anymore. Neither the API nor the analysis worker
	// should touch the library to consume the in-memory frame.
	must(t, os.Remove(filepath.Join(root, "photo", "a.jpg")))
	sendFrame(t, c, query, b, 204)
	sendFrame(t, c, query, b, 204)
	smartAck(t, c, j)
	frame := c.popFrame()
	if frame.key != j.Key || len(c.popFrame().data) != 0 {
		t.Fatal("frame not deduplicated")
	}
	pic, thumb := c.analysisInputs(j.Key, frame.data, []string{"faces", "similar", "description"})
	if pic == nil || thumb == nil || pic.w != frameEdge || thumb.w != 100 {
		t.Fatal("incorrect model input dimensions")
	}
	if _, err := searchImageTensor(pic); err != nil {
		t.Fatal(err)
	}
	for _, data := range [][]byte{nil, []byte("truncated")} {
		cached, _ := c.analysisInputs(j.Key, data, []string{"faces"})
		if cached != nil {
			t.Fatal("SSD preview used for an original-only job")
		}
	}
	worked, err := c.nextSmart(ctx, newSmartEngine(c.smartDir))
	must(t, err)
	if !worked {
		t.Fatal("hash job missing after frame loss")
	}
	var hash int64
	must(t, c.db.QueryRow("SELECT hash FROM smart_hash WHERE thumb=?", j.Key).Scan(&hash))
	if hash != thumb.phash() {
		t.Fatal("changed hash source")
	}
	must(t, c.enqueue(ctx, []notification{{path: "photo", tree: true}}, time.Now()))
	sendFrame(t, c, query, b, 409)
}

func TestManualOriginalJobAndAck(t *testing.T) {
	c, root, j := smartFixture(t)
	ctx := t.Context()
	cfg := c.smartSettings()
	cfg.Faces, cfg.ManualOnly, cfg.HighResolution = true, true, true
	must(t, c.setSmartSettings(cfg))
	smartAck(t, c, j)
	must(t, c.selectOriginals(ctx, true))
	if err := c.selectOriginals(ctx, true); err == nil {
		t.Fatal("overlapping batches")
	}
	tasks, err := c.originalTasks(ctx, 1)
	must(t, err)
	if len(tasks) != 1 || !tasks[0].FrameOnly || tasks[0].Key != j.Key || tasks[0].Path != "photo/a.jpg" {
		t.Fatal(tasks)
	}
	// A pre-upgrade warmer must never mistake an original job for a preview.
	raw, err := c.thumbs(ctx, httptest.NewRequest("GET", "/v1/thumbnails", nil))
	must(t, err)
	if len(raw.(thumbBatch).Tasks) != 0 {
		t.Fatal("legacy client received original")
	}
	query := "key=" + j.Key
	send := func(q string, status int) { sendFrame(t, c, q, frameJPEG(t, 900), status) }
	send(query, 409)
	send(query+"&job=99999", 409)
	q := fmt.Sprintf("%s&job=%d", query, tasks[0].ID)
	cfg.Paused = true
	must(t, c.setSmartSettings(cfg))
	send(q, 409)
	cfg.Paused = false
	must(t, c.setSmartSettings(cfg))
	send(q, 204)
	smartCall(t, c, "/v1/thumbnails/ack", "worker", fmt.Sprintf(`[{"id":%d,"state":"frame_sent"}]`, tasks[0].ID), 200)
	s, err := c.smartStatus(ctx)
	must(t, err)
	if s.Originals.Received != 1 || s.Originals.Waiting != 0 || s.Pending != 1 {
		t.Fatal(s)
	}
	f := c.popFrame()
	img, _ := c.analysisInputs(f.key, f.data, []string{"faces"})
	if img == nil || img.w != 900 {
		t.Fatal("manual frame dropped")
	}
	must(t, c.storeSmart(ctx, j.Key, "faces", "done", smartResult{}))
	send(q, 409)
	must(t, c.selectOriginals(ctx, false))
	s, err = c.smartStatus(ctx)
	must(t, err)
	if s.Originals.Total != 0 {
		t.Fatal("completed requeued", s)
	}
	put(t, root, "photo/a.jpg", "changed")
	flush(t, c, "photo/a.jpg")
	must(t, c.selectOriginals(ctx, false))
	tasks, err = c.originalTasks(ctx, 4)
	must(t, err)
	if len(tasks) != 1 || tasks[0].Key == j.Key {
		t.Fatal(tasks)
	}
	id := tasks[0].ID
	smartCall(t, c, "/v1/thumbnails/ack", "worker", fmt.Sprintf(`[{"id":%d,"state":"frame_failed"}]`, id), 200)
	s, err = c.smartStatus(ctx)
	must(t, err)
	if s.Originals.Fallback != 1 || s.Pending != 0 || s.Failed != 1 {
		t.Fatal(s)
	}
	put(t, root, "new.jpg", "new")
	flush(t, c, "new.jpg")
	must(t, c.selectOriginals(ctx, true))
	tasks, err = c.originalTasks(ctx, 1)
	must(t, err)
	if len(tasks) != 1 {
		t.Fatal(tasks)
	}
	s = smartCall(t, c, "/v1/admin/smart", "admin", `{"action":"cancel_originals"}`, 200)
	if s.Originals.Waiting != 0 {
		t.Fatal(s)
	}
	send(fmt.Sprintf("key=%s&job=%d", tasks[0].Key, tasks[0].ID), 409)
}

func TestOriginalPauseDuringUpload(t *testing.T) {
	c, _, j := smartFixture(t)
	ctx := t.Context()
	cfg := c.smartSettings()
	cfg.Faces, cfg.HighResolution = true, true
	must(t, c.setSmartSettings(cfg))
	must(t, c.selectOriginals(ctx, false))
	tasks, err := c.originalTasks(ctx, 4)
	must(t, err)
	if len(tasks) != 1 {
		t.Fatal(tasks)
	}
	id := tasks[0].ID
	query := fmt.Sprintf("key=%s&job=%d", j.Key, id)
	data := frameJPEG(t, 500)
	cfg.Paused = true
	must(t, c.setSmartSettings(cfg))
	sendFrame(t, c, query, data, 409)
	smartCall(t, c, "/v1/thumbnails/ack", "worker", fmt.Sprintf(`[{"id":%d,"state":"frame_failed"}]`, id), 200)
	cfg.Paused = false
	must(t, c.setSmartSettings(cfg))
	tasks, err = c.originalTasks(ctx, 4)
	must(t, err)
	if len(tasks) != 1 || tasks[0].ID != id {
		t.Fatal("paused upload did not resume", tasks)
	}
	sendFrame(t, c, query, data, 204)
}

func TestOriginalBatchSelection(t *testing.T) {
	c, _, _ := smartFixture(t)
	cfg := c.smartSettings()
	cfg.Faces, cfg.HighResolution = true, true
	must(t, c.setSmartSettings(cfg))
	_, err := c.db.Exec(`WITH RECURSIVE seq(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM seq WHERE i<800)
 INSERT INTO files(path,folded,kind,size,created,modified,stamp,digest,duplicate,thumb)
 SELECT 'pics/'||i||'.jpg','','photo',100,0,1,'version','',0,printf('%064x.thumb',i) FROM seq;
 INSERT INTO files(path,folded,kind,size,created,modified,stamp,digest,duplicate,thumb)
 SELECT 'more/'||path,'',kind,size,created,modified,stamp,digest,duplicate,thumb FROM files WHERE path LIKE 'pics/%';
 INSERT INTO smart_jobs SELECT thumb,module,version,'done' FROM files CROSS JOIN smart_modules WHERE active=1 AND path LIKE 'pics/%' AND thumb<=printf('%064x.thumb',200);
 INSERT INTO dirty(path,due,tree) VALUES('photo',0,1);`)
	must(t, err)
	must(t, c.selectOriginals(t.Context(), true))
	var count, distinct int
	must(t, c.db.QueryRow("SELECT count(*),count(DISTINCT thumb) FROM smart_originals WHERE thumb>printf('%064x.thumb',200)").Scan(&count, &distinct))
	if count != 500 || distinct != 500 {
		t.Fatal(count, distinct)
	}
	tasks, err := c.originalTasks(t.Context(), 2)
	must(t, err)
	if len(tasks) != 2 {
		t.Fatal(tasks)
	}
	b, err := json.Marshal(tasks[0])
	must(t, err)
	if !bytes.Contains(b, []byte(`"frame_only":true`)) {
		t.Fatal("missing capability marker")
	}
}

func TestFrameQueueBoundAndConfig(t *testing.T) {
	c, _, j := smartFixture(t)
	cfg := c.smartSettings()
	cfg.HighResolution, cfg.Faces = true, true
	must(t, c.setSmartSettings(cfg))
	b := frameJPEG(t, 500)
	c.smart.frames = make([]analysisFrame, maxFrames)
	sendFrame(t, c, "key="+j.Key, b, 409)
	cfg.Paused = true
	must(t, c.setSmartSettings(cfg))
	if len(c.smart.frames) != 0 {
		t.Fatal("frames retained on pause")
	}
	s, err := c.smartStatus(t.Context())
	must(t, err)
	if s.Pending != 0 {
		t.Fatal("rejected frame submitted")
	}
}

func TestStrictOriginalOnlyAndPublication(t *testing.T) {
	c, root, old := smartFixture(t)
	ctx := t.Context()
	cfg := c.smartSettings()
	cfg.Faces, cfg.HighResolution = true, true
	must(t, c.setSmartSettings(cfg))
	// Neither enabling the mode nor a cache-only request should wake up the
	// existing archive. The preview is genuinely available on the SSD.
	createSample(t, c, old.Key)
	smartAck(t, c, old)
	must(t, c.smartSample(ctx))
	must(t, c.smartBackfill(ctx))
	s, err := c.smartStatus(ctx)
	must(t, err)
	if s.Originals.Total != 0 || s.Pending != 0 {
		t.Fatal("unrequested read", s)
	}
	put(t, root, "fresh.jpg", "first publication")
	flush(t, c, "fresh.jpg")
	list, err := c.originalTasks(ctx, 2)
	must(t, err)
	if len(list) != 1 || list[0].Path != "fresh.jpg" {
		t.Fatal("missing automatic original job", list)
	}
	// A combined warm-up decodes this original once and immediately
	// satisfies the pending job. Even an original smaller than 400px works.
	fresh := list[0]
	sendFrame(t, c, "key="+fresh.Key, frameJPEG(t, 320), 204)
	pic := c.popFrame()
	if pic.key != fresh.Key {
		t.Fatal("small original dropped")
	}
	must(t, c.storeSmart(ctx, fresh.Key, "faces", "done", smartResult{}))
	list, err = c.originalTasks(ctx, 2)
	must(t, err)
	if len(list) != 0 {
		t.Fatal("original requested twice", list)
	}
	put(t, root, "fresh.jpg", "changed the file")
	flush(t, c, "fresh.jpg")
	// Join an ongoing publication without queuing any duplicate key.
	must(t, c.selectOriginals(ctx, false))
	must(t, c.selectOriginals(ctx, false))
	list, err = c.originalTasks(ctx, 4)
	must(t, err)
	if len(list) != 2 || list[0].Key == fresh.Key || list[1].Key == fresh.Key || list[0].Key == list[1].Key {
		t.Fatal("duplicate or stale jobs", list)
	}
}

func TestOriginalInterruptedRetry(t *testing.T) {
	c, _, j := smartFixture(t)
	ctx := t.Context()
	cfg := c.smartSettings()
	cfg.Faces, cfg.HighResolution, cfg.ManualOnly = true, true, true
	must(t, c.setSmartSettings(cfg))
	must(t, c.selectOriginals(ctx, false))
	pending := func() thumbTask {
		t.Helper()
		tasks, err := c.originalTasks(ctx, 1)
		must(t, err)
		if len(tasks) != 1 || tasks[0].Key != j.Key {
			t.Fatal("missing interrupted receipt", tasks)
		}
		return tasks[0]
	}
	send := func() {
		t.Helper()
		sendFrame(t, c, fmt.Sprintf("key=%s&job=%d", j.Key, pending().ID), frameJPEG(t, 500), 204)
	}
	send()
	cfg.Paused = true
	must(t, c.setSmartSettings(cfg))
	cfg.Paused = false
	must(t, c.setSmartSettings(cfg))
	send()
	// Simulate losing all transient data between POST and worker commit.
	c.smart.frames = nil
	_, err := c.db.Exec(originalSchema)
	must(t, err)
	task := pending()
	fail := fmt.Sprintf(`[{"id":%d,"state":"frame_failed"}]`, task.ID)
	smartCall(t, c, "/v1/thumbnails/ack", "worker", fail, 200)
	s, err := c.smartStatus(ctx)
	must(t, err)
	if s.Failed != 1 || s.Pending != 0 || s.Originals.Fallback != 1 || s.Originals.Waiting != 0 {
		t.Fatal("failed original automatically retried", s)
	}
	must(t, c.retryAnalysis(ctx))
	if pending().ID == task.ID {
		t.Fatal("retry reused a stale receipt")
	}
	smartCall(t, c, "/v1/thumbnails/ack", "worker", fail, 200)
	send()
	c.popFrame()
	c.recoverOriginal(ctx, j.Key, fmt.Errorf("store failed"))
	s, err = c.smartStatus(ctx)
	must(t, err)
	if s.Failed != 1 || s.Originals.Waiting != 0 || s.Error == "" {
		t.Fatal("persistent failure would re-read the original", s)
	}
	must(t, c.retryAnalysis(ctx))
	pending()
	must(t, c.cancelOriginals(ctx))
	s, err = c.smartStatus(ctx)
	must(t, err)
	if s.Pending != 0 || s.Originals.Waiting != 0 || s.Missing != 1 {
		t.Fatal("cancelled receipt left unreachable work", s)
	}
}
