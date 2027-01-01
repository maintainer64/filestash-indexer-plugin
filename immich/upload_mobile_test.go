package main

import (
	"bytes"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/jpeg"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

type uploadPhone struct {
	catalogFixture
	v      *viewServer
	cookie *http.Cookie
}

func newUploadPhone(t *testing.T) uploadPhone {
	t.Helper()
	f := newCatalogFixture(t)
	c := f.reader()
	base := filepath.Dir(f.root)
	stage, state := filepath.Join(base, "incoming"), filepath.Join(base, "receipts")
	for _, dir := range []string{filepath.Join(f.root, uploadDir), stage, state} {
		catalogMust(t, os.Mkdir(dir, 0700))
	}
	v := testView(t, c)
	var err error
	v.uploads, err = openUploads(c, stage, state)
	catalogMust(t, err)
	cfg := *v.uploads.settings.Load()
	cfg.Uploads = true
	if _, code := v.uploads.saveSettings(cfg); code != 200 {
		t.Fatal(code)
	}
	// CI runners may have less disk space than the gateway's safety reserve.
	v.uploads.available = func(*os.File) (uint64, error) { return 100 << 30, nil }
	t.Cleanup(func() {
		v.uploads.Close()
		entries, err := os.ReadDir(stage)
		catalogMust(t, err)
		if len(entries) != 0 {
			t.Errorf("temporary files left in staging: %v", entries)
		}
	})
	p := uploadPhone{catalogFixture: f, v: v}
	p.cookie = p.login(mobileTestUser)
	return p
}

func (p uploadPhone) login(u User) *http.Cookie {
	token := randomValue()
	p.v.auth.active[sha256.Sum256([]byte(token))] = &session{u: u, expires: time.Now().Add(time.Hour)}
	return &http.Cookie{Name: accessCookie, Value: token}
}

func (p uploadPhone) send(r *http.Request, cookie *http.Cookie, status int) []byte {
	p.t.Helper()
	r.Host = testHost
	r.Header.Set("X-Forwarded-Proto", "https")
	if cookie != nil {
		r.AddCookie(cookie)
	}
	w := httptest.NewRecorder()
	p.v.ServeHTTP(w, r)
	if w.Code != status {
		p.t.Fatalf("%s %s returned %d, want %d: %s", r.Method, r.URL, w.Code, status, w.Body)
	}
	return w.Body.Bytes()
}

func (p uploadPhone) upload(name string, data []byte, status int, fields ...string) Asset {
	p.t.Helper()
	res := p.send(formRequest(p.t, name, data, fields...), p.cookie, status)
	var dto struct{ ID, Status string }
	catalogMust(p.t, json.Unmarshal(res, &dto))
	want := "created"
	if status == 200 {
		want = "duplicate"
	}
	if !livePhotoID.MatchString(dto.ID) || dto.Status != want {
		p.t.Fatalf("unexpected upload response: %s", res)
	}
	a, err := p.v.uploads.receipt(mobileTestUser.ID, dto.ID, "")
	catalogMust(p.t, err)
	if a.Upload.Owner != mobileTestUser.ID || a.Upload.Checksum != phoneDigest(data) {
		p.t.Fatalf("incorrect receipt %+v", a)
	}
	return a
}

func phoneDigest(data []byte) string {
	sum := sha1.Sum(data)
	return base64.StdEncoding.EncodeToString(sum[:])
}

func phoneJPEG(t *testing.T, gray byte) []byte {
	t.Helper()
	img := image.NewGray(image.Rect(0, 0, 8, 8))
	for i := range img.Pix {
		img.Pix[i] = gray
	}
	var b bytes.Buffer
	catalogMust(t, jpeg.Encode(&b, img, nil))
	return b.Bytes()
}

// Simulate the indexer's asynchronous notification without going through the
// gateway's read-only SQLite connection.
func (p uploadPhone) index(assets ...Asset) {
	p.t.Helper()
	for _, a := range assets {
		kind := "photo"
		if a.Kind == "VIDEO" {
			kind = "video"
		}
		p.exec("INSERT INTO files VALUES(?,?,?,?,?,?,'')", a.Path, kind, a.Size, a.Created.UnixMilli(), a.Modified.UnixMilli(), a.Stamp)
	}
	p.v.loaded = time.Time{}
}

func TestMobileUploadAndRetry(t *testing.T) {
	p := newUploadPhone(t)
	types := p.send(httptest.NewRequest("GET", "/api/server/media-types", nil), p.cookie, 200)
	var supported struct{ Image, Video []string }
	catalogMust(t, json.Unmarshal(types, &supported))
	if !slices.Contains(supported.Image, ".heic") || !slices.Contains(supported.Video, ".mov") {
		t.Fatalf("iPhone upload disabled: %s", types)
	}
	first, second := phoneJPEG(t, 20), phoneJPEG(t, 190)
	a := p.upload("IMG_001.JPG", first, 201)
	if !strings.HasPrefix(a.Path, uploadDir+"/") || !strings.Contains(a.Path, "/2026/Q3/") || !strings.HasSuffix(a.Path, ".jpg") {
		t.Fatalf("unexpected destination: %s", a.Path)
	}
	// The iPhone asks for the checksum immediately after a manual upload.
	url := "/api/assets/" + a.ID
	detail := p.send(httptest.NewRequest("GET", url, nil), p.cookie, 200)
	checkMobileFields(t, detail, `{"id":"`+a.ID+`","checksum":"`+phoneDigest(first)+`","visibility":"timeline","originalPath":"`+a.Name+`"}`)
	p.send(httptest.NewRequest("GET", url, nil), p.login(syncViewer), 404)
	p.send(httptest.NewRequest("GET", url+"/original", nil), p.cookie, 404)
	if retry := p.upload("renamed.jpeg", first, 200); retry != a {
		t.Fatalf("retry changed the asset: %+v", retry)
	}
	b := p.upload("IMG_001.JPG", second, 201)
	if a.ID == b.ID || a.Path == b.Path || filepath.Dir(a.Path) != filepath.Dir(b.Path) {
		t.Fatalf("same timestamp collision: %s / %s", a.Path, b.Path)
	}
	files, err := os.ReadDir(filepath.Join(p.root, filepath.FromSlash(filepath.Dir(a.Path))))
	catalogMust(t, err)
	if len(files) != 2 {
		t.Fatalf("expected exactly two distinct files, got %v", files)
	}
	p.index(a, b)
	for id, original := range map[string][]byte{a.ID: first, b.ID: second} {
		raw := p.send(httptest.NewRequest("GET", "/api/assets/"+id+"/original", nil), p.cookie, 200)
		if !bytes.Equal(raw, original) {
			t.Fatalf("changed original %s", id)
		}
	}
	p.send(httptest.NewRequest("DELETE", url, nil), p.cookie, 405)
	p.exec(`UPDATE index_settings SET folders='["other"]'`)
	p.send(httptest.NewRequest("GET", url+"/original", nil), p.cookie, 404)
	p.send(formRequest(t, "IMG_001.JPG", first), p.cookie, 503)
}

func TestMobileUploadAccess(t *testing.T) {
	p := newUploadPhone(t)
	photo := phoneJPEG(t, 10)
	p.send(formRequest(t, "img.jpg", photo), nil, 401)
	r := formRequest(t, "img.jpg", photo)
	r.Header.Set("Origin", "https://other.example.org")
	p.send(r, p.cookie, 403)
	r = formRequest(t, "img.jpg", photo)
	r.Header.Set("Sec-Fetch-Site", "cross-site")
	p.send(r, p.cookie, 403)
	r = formRequest(t, "img.jpg", photo)
	r.ContentLength = maxEnvelope + 1
	p.send(r, p.cookie, 413)
	for range cap(p.v.uploads.slots) {
		p.v.uploads.slots <- struct{}{}
	}
	p.send(formRequest(t, "img.jpg", photo), p.cookie, 429)
	for range cap(p.v.uploads.slots) {
		<-p.v.uploads.slots
	}
	available := p.v.uploads.available
	p.v.uploads.available = func(*os.File) (uint64, error) { return 1 << 30, nil }
	p.send(formRequest(t, "img.jpg", photo), p.cookie, 507)
	p.v.uploads.available = available
	p.send(httptest.NewRequest("DELETE", "/api/assets", nil), p.cookie, 405)
	p.exec(`UPDATE index_settings SET folders='["Immich-extra"]'`)
	p.send(formRequest(t, "img.jpg", photo), p.cookie, 503)
	entries, err := os.ReadDir(filepath.Join(p.root, uploadDir))
	catalogMust(t, err)
	if len(entries) > 0 {
		t.Fatalf("unauthorized upload created entries: %v", entries)
	}
}

func TestMobileUploadLivePhoto(t *testing.T) {
	p := newUploadPhone(t)
	still := phoneJPEG(t, 132)
	motion := []byte("\x00\x00\x00\x10ftypqt  \x00\x00\x00\x00")
	video := p.upload("IMG_002.MOV", motion, 201, "visibility", "hidden")
	if !video.Upload.Hidden || video.Kind != "VIDEO" {
		t.Fatalf("motion receipt: %+v", video)
	}
	request := func(id string) *http.Request {
		return formRequest(t, "IMG_002.jpg", still, "livePhotoVideoId", id)
	}
	p.send(request(video.ID), p.login(syncViewer), 400)
	p.send(request(testLiveID), p.cookie, 400)
	photo := p.upload("IMG_002.jpg", still, 201, "livePhotoVideoId", video.ID)
	if photo.Upload.LiveID != video.ID || photo.Upload.Hidden {
		t.Fatalf("still receipt: %+v", photo)
	}
	p.send(request(photo.ID), p.cookie, 400)
	p.index(video, photo)
	stream := p.send(httptest.NewRequest("POST", "/api/sync/stream", strings.NewReader(`{"types":["AssetsV2"]}`)), p.cookie, 200)
	data := map[string]json.RawMessage{}
	dec := json.NewDecoder(bytes.NewReader(stream))
	for dec.More() {
		var ev struct {
			Type string
			Data json.RawMessage
		}
		catalogMust(t, dec.Decode(&ev))
		if ev.Type == "AssetV2" {
			var row struct{ ID string }
			catalogMust(t, json.Unmarshal(ev.Data, &row))
			data[row.ID] = ev.Data
		}
	}
	checkMobileFields(t, data[photo.ID], `{"visibility":"timeline","livePhotoVideoId":"`+video.ID+`","checksum":"`+phoneDigest(still)+`"}`)
	checkMobileFields(t, data[video.ID], `{"visibility":"hidden","checksum":"`+phoneDigest(motion)+`"}`)
	if raw := p.send(httptest.NewRequest("GET", "/api/assets/"+video.ID+"/video/playback", nil), p.cookie, 200); !bytes.Equal(raw, motion) {
		t.Fatal("motion playback does not match the uploaded bytes")
	}
}

func TestMobileUploadQuarterBoundary(t *testing.T) {
	p := newUploadPhone(t)
	boundary := time.Date(2026, 4, 1, 0, 0, 0, 0, time.Local)
	for i, quarter := range []string{"Q1", "Q2"} {
		// The phone sends UTC. The folder uses the host's local capture date,
		// regardless of when the file was edited or transferred.
		created := boundary.Add(time.Duration(i-1) * time.Second)
		r := formRequest(t, "IMG.JPG", phoneJPEG(t, byte(120*i)))
		raw, err := io.ReadAll(r.Body)
		catalogMust(t, err)
		raw = bytes.Replace(raw, []byte("2026-09-01T00:05:10.001234+02:00"), []byte(created.UTC().Format(time.RFC3339Nano)), 1)
		r.ContentLength = int64(len(raw))
		r.Body = io.NopCloser(bytes.NewReader(raw))
		var dto struct{ ID string }
		catalogMust(t, json.Unmarshal(p.send(r, p.cookie, 201), &dto))
		a, err := p.v.uploads.receipt(mobileTestUser.ID, dto.ID, "")
		catalogMust(t, err)
		if !strings.Contains(a.Path, "/2026/"+quarter+"/"+created.Format("2006-01-02_15-04-05.")) {
			t.Fatalf("capture %s placed in %s", created, a.Path)
		}
	}
}
