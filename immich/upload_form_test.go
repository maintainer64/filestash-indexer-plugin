package main

import (
	"bytes"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"image"
	"image/jpeg"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

const phoneCaptureTime = "2026-09-01T00:05:10.001234+02:00"
const testLiveID = "12345678-1234-4321-abcd-0123456789ab"

func formRequest(t *testing.T, name string, data []byte, extra ...string) *http.Request {
	t.Helper()
	var buf bytes.Buffer
	m := multipart.NewWriter(&buf)
	must := func(err error) {
		if err != nil {
			t.Fatal(err)
		}
	}
	part := func() {
		dst, err := m.CreateFormFile("assetData", name)
		must(err)
		_, err = dst.Write(data)
		must(err)
	}
	must(m.WriteField("fileCreatedAt", phoneCaptureTime))
	must(m.WriteField("fileModifiedAt", "2026-09-05T10:30:48Z"))
	if name != "" {
		part()
	}
	for i := 0; i < len(extra); i += 2 {
		if extra[i] == "assetData" {
			part()
		} else {
			must(m.WriteField(extra[i], extra[i+1]))
		}
	}
	must(m.Close())
	r := httptest.NewRequest("POST", "/api/assets", &buf)
	r.Header.Set("Content-Type", m.FormDataContentType())
	return r
}

func formTemp(t *testing.T) *os.File {
	t.Helper()
	f, err := os.CreateTemp(t.TempDir(), "asset-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.Close() })
	return f
}

func TestParseUploadPhone(t *testing.T) {
	var b bytes.Buffer
	if err := jpeg.Encode(&b, image.NewGray(image.Rect(0, 0, 1024, 1024)), nil); err != nil {
		t.Fatal(err)
	}
	data := b.Bytes()
	s1, s256 := sha1.Sum(data), sha256.Sum256(data)
	want := uploadForm{
		Created:  time.Date(2026, 8, 31, 22, 5, 10, 1234000, time.UTC),
		Modified: time.Date(2026, 9, 5, 10, 30, 48, 0, time.UTC),
		Ext:      ".jpg", SHA1: base64.StdEncoding.EncodeToString(s1[:]), SHA256: hex.EncodeToString(s256[:]),
		LiveID: testLiveID, Size: int64(len(data)),
	}
	for _, checksum := range []string{"", want.SHA1, strings.ToUpper(hex.EncodeToString(s1[:]))} {
		r := formRequest(t, "День 1.JPG", data, "isFavorite", "false", "duration", "0",
			"livePhotoVideoId", testLiveID, "metadata", `[{"key":"mobile-app","value":{}}]`)
		if checksum != "" {
			r.Header.Set("x-immich-checksum", checksum)
		}
		dst := formTemp(t)
		form, status := parseUpload(r, dst, want.Size)
		if status != 0 || form != want {
			t.Fatalf("status %d, %+v, want %+v", status, form, want)
		}
		got := make([]byte, len(data)+1)
		n, err := dst.ReadAt(got, 0)
		if err != io.EOF || !bytes.Equal(got[:n], data) {
			t.Fatal("original bytes changed")
		}
	}
}

func TestParseUploadMediaTypes(t *testing.T) {
	signatures := map[string]string{
		".jpeg": "\xff\xd8\xff", ".jpg": "\xff\xd8\xff", ".png": "\x89PNG\r\n\x1a\n",
		".gif": "GIF89a", ".webp": "RIFF\x0e\x00\x00\x00WEBPVP8X",
		".heic": "\x00\x00\x00\x10ftypheic", ".heif": "\x00\x00\x00\x10ftypmif1",
		".mov": "\x00\x00\x00\x10ftypqt  ", ".mp4": "\x00\x00\x00\x10ftypisom", ".m4v": "\x00\x00\x00\x10ftypM4V ",
	}
	for _, ext := range append(append([]string{}, uploadImages...), uploadVideos...) {
		t.Run(ext, func(t *testing.T) {
			visibility := "timeline"
			if ext == ".mov" {
				visibility = "hidden"
			}
			data := []byte(signatures[ext] + strings.Repeat("\x00", 80))
			r := formRequest(t, "cache.tmp", data, "filename", "IMG_001"+ext, "visibility", visibility)
			form, status := parseUpload(r, formTemp(t), 1024)
			if status != 0 || form.Ext != ext || form.Hidden != (visibility == "hidden") {
				t.Fatalf("status %d, %+v", status, form)
			}
		})
	}
}

func TestParseUploadRejects(t *testing.T) {
	jpg := []byte("\xff\xd8\xff" + strings.Repeat("a", 4096))
	check := func(r *http.Request, status int) {
		t.Helper()
		got, code := parseUpload(r, formTemp(t), int64(len(jpg)))
		if code != status || got != (uploadForm{}) {
			t.Fatalf("got %d, %+v, want %d", code, got, status)
		}
	}
	for _, n := range []string{"../img.jpg", "dir/img.jpg", `C:\IMG.jpg`, "dir:ads.jpg", "CON.jpg", "LPT2.jpg", ".jpg", "file.jpg "} {
		check(formRequest(t, n, jpg), 400)
		check(formRequest(t, "good.jpg", jpg, "filename", n), 400)
	}
	check(formRequest(t, "", nil), 400)
	check(formRequest(t, "empty.jpg", nil), 400)
	check(formRequest(t, "img.jpg", jpg, "assetData", "again"), 400)
	check(formRequest(t, "img.jpg", jpg, "fileCreatedAt", "again"), 400)
	check(formRequest(t, "img.jpg", jpg, "visibility", "hidden"), 400)
	check(formRequest(t, "img.jpg", jpg, "visibility", "locked"), 400)
	check(formRequest(t, "img.jpg", jpg, "livePhotoVideoId", "wrong"), 400)
	check(formRequest(t, "img.mov", []byte("\x00\x00\x00\x10ftypqt  \x00\x00\x00\x00"), "livePhotoVideoId", testLiveID), 400)
	check(formRequest(t, "img.jpg", jpg, "unknown", "xx"), 400)
	check(formRequest(t, "img.jpg", jpg, "metadata", strings.Repeat("a", 16385)), 413)
	check(formRequest(t, "img.jpg", append(jpg, 1)), 413)
	check(formRequest(t, "img.heic", jpg), 415)
	check(formRequest(t, "img.heic", []byte("\x00\x00\x00\x10ftypisom\x00\x00\x00\x00")), 415)
	check(formRequest(t, "img.jpg", []byte("<svg/>")), 415)
	check(formRequest(t, "img.exe", jpg), 415)
	r := formRequest(t, "img.jpg", jpg)
	r.Header.Set("X-Immich-Checksum", strings.Repeat("0", 40))
	check(r, 400)
	r = formRequest(t, "img.jpg", jpg)
	r.Body = http.MaxBytesReader(httptest.NewRecorder(), r.Body, 900)
	check(r, 413)
	r = formRequest(t, "img.jpg", jpg)
	r.Body = io.NopCloser(io.LimitReader(r.Body, r.ContentLength-20))
	check(r, 400)
	r = formRequest(t, "img.jpg", jpg)
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		t.Fatal(err)
	}
	r.Body = io.NopCloser(bytes.NewReader(bytes.Replace(raw, []byte("2026-09-01"), []byte("2026-99-01"), 1)))
	check(r, 400)
	r = formRequest(t, "img.jpg", jpg)
	r.Header.Set("Content-Type", "application/octet-stream")
	check(r, 415)
	dst := formTemp(t)
	dst.Close()
	if _, code := parseUpload(formRequest(t, "img.jpg", jpg), dst, 8192); code != 500 {
		t.Fatalf("write failure status %d", code)
	}
}
