package main

import (
	"encoding/binary"
	"errors"
	"math"
	"os"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func TestMultilingualWordPiece(t *testing.T) {
	m := multilingualText{vocab: map[string]int64{
		"[UNK]": 100, "[CLS]": 101, "[SEP]": 102, "[MASK]": 103,
		"Дом": 1, "до": 2, "##мик": 3, "##м": 4, "!": 5, "海": 6, "边": 7, "$": 8,
		"café": 9, "П": 10, "##ёс": 11, "dog": 12, "а": 13, "##а": 14,
	}}
	for text, want := range map[string][]int64{
		"Дом домик!":             {101, 1, 2, 3, 5, 102},
		"дом домиx":              {101, 2, 4, 100, 102}, // discard an earlier partial match
		"Пёс\t海边$café":           {101, 10, 11, 6, 7, 8, 9, 102},
		"d\x00o\u200dg[MASK]DOG": {101, 12, 103, 100, 102},
		strings.Repeat("а", 101): {101, 100, 102},
	} {
		if got := m.tokens(text); !slices.Equal(got, want) {
			t.Errorf("%q: %v, expected %v", text, got, want)
		}
	}
	ids := m.tokens(strings.Repeat("dog ", 160))
	if len(ids) != 128 || ids[0] != 101 || ids[126] != 12 || ids[127] != 102 {
		t.Fatal(ids)
	}
	e := newSmartEngine(t.TempDir())
	defer e.close()
	for _, text := range []string{"", "  \n", "\xff"} {
		if _, err := e.encodeSearchText(text); !errors.Is(err, badQuery) {
			t.Errorf("%q: %v", text, err)
		}
	}
}

func TestMultilingualProjection(t *testing.T) {
	header := `{"linear.weight":{"dtype":"F32","shape":[512,768],"data_offsets":[0,1572864]}}  `
	b := make([]byte, 8+len(header)+512*768*4)
	binary.LittleEndian.PutUint64(b, uint64(len(header)))
	copy(b[8:], header)
	data := b[8+len(header):]
	binary.LittleEndian.PutUint32(data, math.Float32bits(3))
	binary.LittleEndian.PutUint32(data[4*(768+1):], math.Float32bits(2))
	weights, err := textProjectionWeights(b)
	must(t, err)
	m := multilingualText{weights: weights}
	hidden := make([]float32, 3*768)
	hidden[0], hidden[768+1], hidden[1536+1] = 1, 1, 1
	v, err := m.project(hidden, 3)
	must(t, err)
	if len(v) != 512 || math.Abs(float64(v[0])-.6) > 1e-6 || math.Abs(float64(v[1])-.8) > 1e-6 {
		t.Fatal("unexpected embedding")
	}
	if _, err := m.project(hidden, 4); err == nil {
		t.Fatal("accepted truncated output")
	}
	if _, err := m.project(make([]float32, len(hidden)), 3); err == nil {
		t.Fatal("accepted zero vector")
	}
	b[8+strings.Index(header, "512")] = '4'
	for _, bad := range [][]byte{nil, b[:len(b)-1], b} {
		if _, err := textProjectionWeights(bad); err == nil {
			t.Fatal("accepted invalid projection")
		}
	}
}

// IDs from the pinned Hugging Face tokenizer. No model downloads in CI.
func TestMultilingualTextAssets(t *testing.T) {
	dir := os.Getenv("INDEXER_TEXT_TEST_DIR")
	if dir == "" {
		t.Skip("set INDEXER_TEXT_TEST_DIR to the verified multilingual assets")
	}
	model, err := loadMultilingualText(dir)
	must(t, err)
	for text, want := range map[string][]int64{
		"закат у моря": {101, 10234, 47024, 560, 22363, 102},
		"Пёс под дождём, девочка в чёрном пальто!": {101, 524, 102840, 11429, 10344, 12025, 10746, 23009, 117, 109910, 99628, 543, 564, 24799, 12391, 12634, 12118, 10752, 106, 102},
		"A red bicycle on the beach.": {101, 138, 10680, 11342, 49274, 10135, 10105, 45405, 119, 102},
		"海边日落":                        {101, 5005, 7682, 4348, 6824, 102},
	} {
		if got := model.tokens(text); !slices.Equal(got, want) {
			t.Errorf("%q: got %v, expected %v", text, got, want)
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
	if len(ru) != 512 || len(en) != 512 || dotVector(ru, en) < 0.85 || math.Abs(dotVector(ru, ru)-1) > 1e-5 {
		t.Fatal("unexpected multilingual embedding")
	}
}
