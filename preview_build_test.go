package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func previewFixture(t *testing.T, format string, width, height int) string {
	t.Helper()
	frame := image.NewPaletted(image.Rect(0, 0, width, height), color.Palette{color.RGBA{R: 230, A: 255}, color.RGBA{B: 240, A: 255}})
	var b bytes.Buffer
	switch format {
	case "jpeg":
		must(t, jpeg.Encode(&b, frame, nil))
	case "png":
		must(t, png.Encode(&b, frame))
	case "gif":
		second := image.NewPaletted(frame.Bounds(), frame.Palette)
		for i := range second.Pix {
			second.Pix[i] = 1
		}
		must(t, gif.EncodeAll(&b, &gif.GIF{Image: []*image.Paletted{frame, second}, Delay: []int{1, 1}}))
	default:
		t.Fatal("unexpected test format")
	}
	return b.String()
}

func TestBuildPreviewsAndReadWithMCP(t *testing.T) {
	c, root, state := fixture(t)
	cache := filepath.Join(t.TempDir(), "cache")
	ctx := t.Context()
	expect := map[string]image.Point{
		"Тест/wide.JPG":   {400, 200},
		"Тест/tall.png":   {120, 400},
		"Тест/slides.gif": {12, 8},
	}
	put(t, root, "Тест/wide.JPG", previewFixture(t, "jpeg", 800, 400))
	put(t, root, "Тест/tall.png", previewFixture(t, "png", 180, 600))
	put(t, root, "Тест/slides.gif", previewFixture(t, "gif", 12, 8))
	put(t, root, "bad.png", "broken")
	put(t, root, "wrong.jpg", previewFixture(t, "png", 32, 16))
	put(t, root, "unsupported.heic", "unsupported")
	put(t, root, "clip.mp4", "video")
	put(t, root, "text.txt", "private")
	_, err := c.scan(ctx)
	must(t, err)
	must(t, c.saveSettings(ctx, indexOptions{[]string{"."}, 3}))
	origJobs, err := c.tasks(ctx, false)
	must(t, err)
	c.close()
	generate := func() previewReport {
		t.Helper()
		var result previewReport
		var b bytes.Buffer
		must(t, runPreviews(ctx, []string{"--root", root, "--state", state, "--cache", cache}, &b))
		if strings.Contains(b.String(), "Тест") {
			t.Fatal("printed original paths")
		}
		must(t, json.Unmarshal(b.Bytes(), &result))
		return result
	}
	result := generate()
	if result.Created != 3 || result.Skipped != 3 || result.Existing != 0 || result.CacheBytes <= 0 || result.LimitBytes != 3<<30 || result.LimitReached {
		t.Fatal(result)
	}
	next := generate()
	if next.Created != 0 || next.Existing != 3 || next.CacheBytes != result.CacheBytes {
		t.Fatal("regenerated previews", next)
	}
	c, err = openCatalog(root, state)
	must(t, err)
	defer c.close()
	jobs, err := c.tasks(ctx, false)
	must(t, err)
	if len(jobs.Tasks) != len(origJobs.Tasks) {
		t.Fatal("mutated worker queue")
	}
	dir, err := os.OpenRoot(cache)
	must(t, err)
	defer dir.Close()
	reader := mcpReader{catalog: c, cache: dir}
	grant := mcpGrant{Folder: "Тест", Previews: true, Expires: time.Now().Unix() + 1000}
	authorized := context.WithValue(ctx, grantContextKey{}, grant)
	for p, size := range expect {
		// The reader must work entirely from the sealed cache.
		must(t, os.Rename(filepath.Join(root, p), filepath.Join(root, p+".moved")))
		res, _, err := reader.preview(authorized, nil, previewInput{Path: strings.TrimPrefix(p, "Тест/")})
		must(t, err)
		img, err := jpeg.Decode(bytes.NewReader(res.Content[0].(*mcp.ImageContent).Data))
		must(t, err)
		if img.Bounds().Size() != size {
			t.Fatal("unexpected dimensions", img.Bounds())
		}
		r, _, b, _ := img.At(1, 1).RGBA()
		if r <= b {
			t.Fatal("wrong GIF frame or source color")
		}
	}
}

func TestPreviewSkipsChangedAndUntrustedFiles(t *testing.T) {
	c, root, _ := fixture(t)
	ctx := t.Context()
	data := previewFixture(t, "jpeg", 18, 4)
	for _, name := range []string{"changed.jpg", "dirty.jpg", "gone.jpg", "badkey.jpg", "via/link.jpg", "linked.jpg", "wrongcase.jpg", "tooWide.png"} {
		if name == "tooWide.png" {
			put(t, root, name, previewFixture(t, "png", 16385, 1))
			continue
		}
		put(t, root, name, data)
	}
	_, err := c.scan(ctx)
	must(t, err)
	put(t, root, "changed.jpg", "different")
	must(t, os.Remove(filepath.Join(root, "gone.jpg")))
	must(t, os.Link(filepath.Join(root, "linked.jpg"), filepath.Join(root, "alias.jpg")))
	must(t, c.enqueue(ctx, []notification{{"dirty.jpg", false}}, time.Now()))
	_, err = c.db.Exec("UPDATE files SET thumb=? WHERE path='badkey.jpg'", strings.Repeat("a", 64)+".thumb")
	must(t, err)
	_, err = c.db.Exec("UPDATE files SET path='WRONGCASE.jpg' WHERE path='wrongcase.jpg'")
	must(t, err)
	must(t, os.Rename(filepath.Join(root, "via"), filepath.Join(root, "moved")))
	_ = os.Symlink(filepath.Join(root, "moved"), filepath.Join(root, "via"))
	dir, err := os.OpenRoot(t.TempDir())
	must(t, err)
	defer dir.Close()
	report, err := c.buildPreviews(ctx, dir, 1<<30)
	must(t, err)
	if report.Created != 0 || report.Skipped != 8 || report.CacheBytes != 0 {
		t.Fatal(report)
	}
}

func TestPreviewCacheIsolationAndLimit(t *testing.T) {
	c, root, state := fixture(t)
	ctx := t.Context()
	data := previewFixture(t, "jpeg", 24, 14)
	put(t, root, "one.jpg", data)
	cache := filepath.Join(t.TempDir(), "private")
	invoke := func(src, cache string) error {
		return runPreviews(ctx, []string{"--root", src, "--state", state, "--cache", cache}, io.Discard)
	}
	if invoke(root, cache) == nil {
		t.Fatal("accepted unscanned catalog")
	}
	_, err := c.scan(ctx)
	must(t, err)
	if invoke(t.TempDir(), cache) == nil {
		t.Fatal("accepted mismatched catalog")
	}
	for _, p := range []string{root, state, filepath.Dir(root), filepath.Join(root, "thumbnails"), filepath.Join(state, "thumbnails"), "relative"} {
		if invoke(root, p) == nil {
			t.Fatal("accepted unsafe cache", p)
		}
	}
	dir, err := openPreviewCache(cache, root, state)
	must(t, err)
	defer dir.Close()
	report, err := c.buildPreviews(ctx, dir, 10)
	must(t, err)
	if !report.LimitReached || report.Created != 0 || report.CacheBytes != 0 {
		t.Fatal(report)
	}
	report, err = c.buildPreviews(ctx, dir, 1<<30)
	must(t, err)
	if report.Created != 1 {
		t.Fatal(report)
	}
	var key string
	must(t, c.db.QueryRow("SELECT thumb FROM files WHERE path='one.jpg'").Scan(&key))
	existing := put(t, cache, key, "already here")
	report, err = c.buildPreviews(ctx, dir, 1<<30)
	must(t, err)
	if report.Existing != 1 || report.CacheBytes != 12 {
		t.Fatal(report)
	}
	kept, err := os.ReadFile(existing)
	must(t, err)
	if string(kept) != "already here" {
		t.Fatal("overwrote existing entry")
	}
	report, err = c.buildPreviews(ctx, dir, 12)
	must(t, err)
	if !report.LimitReached || report.Created != 0 {
		t.Fatal(report)
	}
	put(t, cache, "unrelated.txt", "keep")
	if invoke(root, cache) == nil {
		t.Fatal("accepted mixed-use cache")
	}
}

func TestPreviewEncodedBounds(t *testing.T) {
	for _, input := range [][]byte{nil, []byte("bad"), []byte(previewFixture(t, "png", 1, 16385))} {
		if encodePreview(input, "image/png", "key") != nil {
			t.Fatal("accepted invalid preview input")
		}
	}
}

type interruptedPreview struct {
	t   *testing.T
	dir *os.Root
	key string
}

func (r interruptedPreview) Read([]byte) (int, error) {
	if _, err := r.dir.Lstat(r.key); !os.IsNotExist(err) {
		r.t.Fatal("unfinished preview was visible")
	}
	return 0, io.ErrUnexpectedEOF
}

func TestPreviewAtomicPublication(t *testing.T) {
	base := t.TempDir()
	dir, err := os.OpenRoot(base)
	must(t, err)
	defer dir.Close()
	ctx := t.Context()
	key := strings.Repeat("b", 64) + ".thumb"
	data := encodePreview([]byte(previewFixture(t, "jpeg", 20, 30)), "image/jpeg", key)
	partial := io.MultiReader(bytes.NewReader(data[:8]), interruptedPreview{t, dir, key})
	if err := publishPreview(ctx, dir, key, partial); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatal(err)
	}
	stopped, cancel := context.WithCancel(ctx)
	cancel()
	if err := publishPreview(stopped, dir, key, bytes.NewReader(data)); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	files, err := os.ReadDir(base)
	must(t, err)
	if len(files) != 0 {
		t.Fatal("failed writes left files", files)
	}
	must(t, publishPreview(ctx, dir, key, bytes.NewReader(data)))
	if err := publishPreview(ctx, dir, key, strings.NewReader("replacement")); err == nil {
		t.Fatal("overwrote existing file")
	}
	got, err := dir.ReadFile(key)
	must(t, err)
	if !bytes.Equal(got, data) {
		t.Fatal("original preview changed")
	}
	files, err = os.ReadDir(base)
	must(t, err)
	if len(files) != 1 || files[0].Name() != key {
		t.Fatal(files)
	}
}

func TestPreviewAfterInterruptedProcess(t *testing.T) {
	c, root, _ := fixture(t)
	put(t, root, "photo.jpg", previewFixture(t, "jpeg", 16, 8))
	_, err := c.scan(t.Context())
	must(t, err)
	cache := t.TempDir()
	stale := put(t, cache, ".filestash-indexer-"+strings.Repeat("a", 32)+".part", "partial")
	dir, err := os.OpenRoot(cache)
	must(t, err)
	defer dir.Close()
	report, err := c.buildPreviews(t.Context(), dir, 1<<30)
	must(t, err)
	if report.Created != 1 || report.Existing != 0 {
		t.Fatal(report)
	}
	old, err := os.ReadFile(stale)
	must(t, err)
	if string(old) != "partial" {
		t.Fatal("modified a previous run's file")
	}
	keys, used, err := inspectPreviewCache(t.Context(), dir)
	must(t, err)
	if len(keys) != 1 || used != report.CacheBytes {
		t.Fatal(keys, used)
	}
	put(t, cache, ".filestash-indexer-unrelated.part", "unrelated")
	if _, _, err = inspectPreviewCache(t.Context(), dir); err == nil {
		t.Fatal("ignored unfamiliar cache entry")
	}
}
