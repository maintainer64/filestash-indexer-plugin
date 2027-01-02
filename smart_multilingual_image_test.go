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
	// Reference: RGB8 pattern, Pillow BICUBIC resize to 224x224,
	// SigLIP 2 normalization in float32: (rgb/255 - 0.5) / 0.5.
	// Compare the entire little-endian CHW tensor, including edge pixels.
	for _, tt := range []struct {
		w, h   int
		digest string
	}{
		{339, 250, "077b551d1d3a96874f79760ae165fc62418bf1c0b56a58e0fb55fefe9789f79d"},
		{119, 195, "ecd13afa18ddc9d3e712ccba06cccc684a521258203a4aa3b4700a85a3325ba5"},
		{1, 400, "cb1a66206d920f5d4d3d2f3204fbe2d8f229e403fd53b4ba85b2abb7517b5a9c"},
		{224, 224, "0072fe5ecf52a14a3ccab1b4f29cac36049320516ed6caf96f9e5624773fa9e9"},
		{1600, 100, "168a75610dacd5fab207cd428d8e4620a7d286f18e113f12d7c49ac9f5f5f500"},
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
	if err != nil || len(v) != textOutputSize || !(math.Abs(dotVector(v, v)-1) < 1e-5) {
		t.Fatalf("invalid image embedding: length %d, %v", len(v), err)
	}
}
