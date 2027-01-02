package main

import (
	"crypto/sha256"
	"fmt"
	"math"
	"os"
	"slices"
	"testing"
)

func searchImagePattern(w, h int) *smartImage {
	p := &smartImage{w: w, h: h, rgb: make([][3]float32, w*h)}
	for y := range h {
		for x := range w {
			p.rgb[y*w+x] = [3]float32{float32(byte(17*x + 5*y)), float32(byte(3*x + 7*y)), float32(byte(x * y))}
		}
	}
	return p
}

func TestSearchImageTensor(t *testing.T) {
	// Reference: RGB8 pattern, Pillow BICUBIC shortest edge 224,
	// central 224x224 crop, CLIP rescale and normalization in float32.
	// Compare the entire little-endian CHW tensor, including edge pixels.
	for _, tt := range []struct {
		w, h   int
		digest string
	}{
		{339, 250, "0f88e0150427d22ddd54de8778a8268bd9f02d4b2a2428e8d4896118c92af4ba"},
		{119, 195, "16947e8bf4195b90d3e722300090c0ef2c6b46f42677d903dd2db24a43c5e021"},
		{1, 400, "a33341846001d4461a08f0549cc20250e18ee02aae7ec1877f545d109538d412"},
		{224, 224, "b717cce0eac5c86ab289b8d57c96dcec90a3a627ac01764a0cae84ab0c097ca0"},
	} {
		in, err := searchImageTensor(searchImagePattern(tt.w, tt.h))
		if err != nil || in.name != "pixel_values" || !slices.Equal(in.shape, []int64{1, 3, 224, 224}) {
			t.Fatalf("input %q %v: %v", in.name, in.shape, err)
		}
		if got := fmt.Sprintf("%x", sha256.Sum256(packVector(in.pixels))); got != tt.digest {
			t.Errorf("%dx%d: unexpected tensor %s", tt.w, tt.h, got)
		}
	}
	for _, bad := range []*smartImage{nil, {}, {w: 1, h: 2}, searchImagePattern(frameEdge+1, 1)} {
		if _, err := searchImageTensor(bad); err == nil {
			t.Fatal("accepted invalid thumbnail")
		}
	}
}

func TestSearchImageRuntime(t *testing.T) {
	dir := os.Getenv("INDEXER_SMART_TEST_DIR")
	if dir == "" {
		t.Skip("set INDEXER_SMART_TEST_DIR to verified Windows x64 assets")
	}
	engine := newSmartEngine(dir)
	defer engine.close()
	v, err := engine.encodeSearchImage(searchImagePattern(339, 250))
	if err != nil || len(v) != 512 || !(math.Abs(dotVector(v, v)-1) < 1e-5) {
		t.Fatalf("invalid image embedding: length %d, %v", len(v), err)
	}
}
