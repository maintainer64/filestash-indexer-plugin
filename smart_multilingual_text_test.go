package main

import (
	"errors"
	"math"
	"os"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func TestSiglipTokenizer(t *testing.T) {
	m := multilingualText{vocab: map[string]int{
		"а": 1000, "б": 1001, "в": 1002, "▁": 1003, "é": 1004,
		"аб": 500, "бв": 490, "аа": 485,
	}}
	for text, want := range map[string][]int64{
		" АБВ!   É\tв ": {1000, 490, 1003, 1004, 1003, 1002, 1},
		"Аб ааа":        {500, 1003, 485, 1000, 1},
		"я":             {217 + 0xd1, 217 + 0x8f, 1},
	} {
		got := m.tokens(text)
		if len(got) != 64 || !slices.Equal(got[:len(want)], want) || !slices.Equal(got[len(want):], make([]int64, 64-len(want))) {
			t.Errorf("%q: got %v want %v plus padding", text, got, want)
		}
	}
	ids := m.tokens(strings.Repeat("б", 80))
	if len(ids) != 64 || ids[62] != 1001 || ids[63] != 1 {
		t.Fatal(ids)
	}
	e := newSmartEngine(t.TempDir())
	defer e.close()
	e.textModel = &m
	for _, text := range []string{"", "  \n", "---", "\xff", strings.Repeat("в", 257)} {
		if _, err := e.encodeSearchText(text); !errors.Is(err, badQuery) {
			t.Errorf("%q: %v", text, err)
		}
	}
}

func TestSiglipTokenizerFields(t *testing.T) {
	for _, raw := range [][]byte{nil, {10}, {10, 255}, {10, 2, 255}, {10, 0}, {1, 1, 2}} {
		if _, _, ok := siglipField(raw); ok {
			t.Fatal("accepted malformed field", raw)
		}
	}
	if _, err := parseSiglipVocab([]byte{10, 3, 10, 1, 'a'}); err == nil {
		t.Fatal("accepted missing BPE score")
	}
}

// IDs from Immich's ViT-B-16-SigLIP2__webli tokenizer.json with its
// canonicalization, truncation and right padding. No model downloads in CI.
func TestMultilingualTextAssets(t *testing.T) {
	dir := os.Getenv("INDEXER_TEXT_TEST_DIR")
	if dir == "" {
		t.Skip("set INDEXER_TEXT_TEST_DIR to the verified SigLIP 2 assets")
	}
	model, err := loadMultilingualText(dir)
	must(t, err)
	for text, want := range map[string][]int64{
		"закат у моря": {1571, 68442, 1950, 108128, 1},
		"Пёс под дождём, девочка в чёрном пальто!": {235352, 235874, 235339, 6079, 2879, 117061, 29557, 166823, 975, 97929, 8502, 166387, 1},
		"A red bicycle on the beach.": {235250, 3118, 34334, 611, 573, 8318, 1},
		"海边日落":                        {235878, 236411, 235504, 236362, 1},
		"цветочек 🪻 в чашке":          {235428, 105055, 47461, 235248, 457, 376, 387, 404, 975, 8564, 73869, 1},
		"два - утёса":                 {86576, 139, 22911, 235874, 3686, 1},
	} {
		got := model.tokens(text)
		if len(got) != 64 || !slices.Equal(got[:len(want)], want) || !slices.Equal(got[len(want):], make([]int64, 64-len(want))) {
			t.Errorf("%q: got %v want %v plus padding", text, got, want)
		}
	}
	if runtime.GOOS != "windows" || runtime.GOARCH != "amd64" {
		return
	}
	e := newSmartEngine(dir)
	defer e.close()
	ru, err := e.encodeSearchText("Кот на диване")
	must(t, err)
	en, err := e.encodeSearchText("a cat on a sofa")
	must(t, err)
	if len(ru) != textOutputSize || len(en) != textOutputSize || dotVector(ru, en) < 0.80 || math.Abs(dotVector(ru, ru)-1) > 1e-5 {
		t.Fatal("unexpected multilingual embedding")
	}
}

func TestSiglipRetrievalRuntime(t *testing.T) {
	dir := os.Getenv("INDEXER_SMART_TEST_DIR")
	if dir == "" {
		t.Skip("set INDEXER_SMART_TEST_DIR to verified Windows x64 assets")
	}
	e := newSmartEngine(dir)
	defer e.close()
	red, err := e.encodeSearchText("Красный фон")
	must(t, err)
	blue, err := e.encodeSearchText("Синий фон")
	must(t, err)
	for _, c := range []int{0, 2} {
		img := searchImagePattern(339, 250)
		for i := range img.rgb {
			img.rgb[i] = [3]float32{}
			img.rgb[i][c] = 255
		}
		vec, err := e.encodeSearchImage(img)
		must(t, err)
		match, other := red, blue
		if c == 2 {
			match, other = other, match
		}
		if a, b := dotVector(vec, match), dotVector(vec, other); a <= b || a < descriptionCutoff {
			t.Fatalf("failed retrieval for channel %d, correct %v incorrect %v", c, a, b)
		}
	}
}
