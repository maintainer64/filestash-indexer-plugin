package main

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// The pinned multilingual DistilBERT checkpoint is cased. Use the original
// prompt, not the lowercased or accent-folded representation used in SQL.
const (
	textSequenceLimit = 128 // sentence_bert_config.json, including CLS and SEP
	textHiddenSize    = 768
	textOutputSize    = 512
)

type multilingualText struct {
	vocab   map[string]int64
	weights []float32
}

func loadMultilingualText(dir string) (*multilingualText, error) {
	read := func(name string) ([]byte, error) {
		if err := smartAssets[name].verify(dir); err != nil {
			return nil, err
		}
		return os.ReadFile(filepath.Join(dir, name))
	}
	raw, err := read(smartTextVocab)
	if err != nil {
		return nil, err
	}
	vocab := make(map[string]int64, 119547)
	var id int64
	for line := range strings.SplitSeq(strings.TrimSuffix(string(raw), "\n"), "\n") {
		vocab[strings.TrimSuffix(line, "\r")] = id
		id++
	}
	if len(vocab) != 119547 || vocab["[UNK]"] != 100 || vocab["[CLS]"] != 101 || vocab["[SEP]"] != 102 {
		return nil, errors.New("unexpected multilingual vocabulary")
	}
	dense, err := read(smartTextDense)
	if err != nil {
		return nil, err
	}
	weights, err := textProjectionWeights(dense)
	if err != nil {
		return nil, err
	}
	return &multilingualText{vocab: vocab, weights: weights}, nil
}

// Accept only this model's single bias-free linear projection. Offsets in
// safetensors are relative to the end of the length-prefixed JSON header.
func textProjectionWeights(data []byte) ([]float32, error) {
	const size = textHiddenSize * textOutputSize * 4
	n := len(data) - 8 - size
	if n < 2 || n > 4096 || binary.LittleEndian.Uint64(data) != uint64(n) {
		return nil, errors.New("invalid multilingual projection size")
	}
	var header struct {
		Weight struct {
			Type    string `json:"dtype"`
			Shape   []int  `json:"shape"`
			Offsets []int  `json:"data_offsets"`
		} `json:"linear.weight"`
	}
	if json.Unmarshal(data[8:8+n], &header) != nil || header.Weight.Type != "F32" ||
		!slices.Equal(header.Weight.Shape, []int{textOutputSize, textHiddenSize}) ||
		!slices.Equal(header.Weight.Offsets, []int{0, size}) {
		return nil, errors.New("invalid multilingual projection layout")
	}
	return unpackVector(data[8+n:]), nil
}

// Match BertNormalizer's CJK ranges and BertPreTokenizer's punctuation split.
// In particular, ASCII symbols such as '$' and '+' are separate tokens.
func bertSeparate(r rune) bool {
	if r < 128 {
		return r >= '!' && r <= '/' || r >= ':' && r <= '@' || r >= '[' && r <= '`' || r >= '{' && r <= '~'
	}
	return unicode.IsPunct(r) || r >= 0x3400 && r <= 0x4DBF || r >= 0x4E00 && r <= 0x9FFF ||
		r >= 0xF900 && r <= 0xFAFF || r >= 0x20000 && r <= 0x2A6DF || r >= 0x2A700 && r <= 0x2B73F ||
		r >= 0x2B740 && r <= 0x2B81F || r >= 0x2B820 && r <= 0x2CEAF || r >= 0x2F800 && r <= 0x2FA1F
}

// Greedy longest-match-first WordPiece. If any suffix fails, replace the
// entire word by one [UNK], including any prefix already matched.
func (m *multilingualText) wordPieces(ids []int64, word []rune) []int64 {
	before := len(ids)
	if len(word) > 100 {
		return append(ids, m.vocab["[UNK]"])
	}
	for start := 0; start < len(word); {
		end := len(word)
		for ; end > start; end-- {
			key := string(word[start:end])
			if start != 0 {
				key = "##" + key
			}
			if id, ok := m.vocab[key]; ok {
				ids = append(ids, id)
				break
			}
		}
		if end == start {
			return append(ids[:before], m.vocab["[UNK]"])
		}
		start = end
	}
	return ids
}

func (m *multilingualText) tokens(text string) []int64 {
	ids := []int64{m.vocab["[CLS]"]}
	var word []rune
	flush := func() {
		ids = m.wordPieces(ids, word)
		word = word[:0]
	}
	for len(text) > 0 && len(ids) < textSequenceLimit-1 {
		if text[0] == '[' {
			if last := strings.IndexByte(text[:min(len(text), 6)], ']'); last >= 0 {
				token := text[:last+1]
				switch token {
				case "[PAD]", "[UNK]", "[CLS]", "[SEP]", "[MASK]":
					flush()
					ids = append(ids, m.vocab[token])
					text = text[len(token):]
					continue
				}
			}
		}
		r, n := utf8.DecodeRuneInString(text)
		text = text[n:]
		switch {
		case r == '\t' || r == '\r' || r == '\n':
			flush()
		case r == utf8.RuneError || unicode.Is(unicode.C, r):
			continue
		case unicode.IsSpace(r):
			flush()
		case bertSeparate(r):
			flush()
			ids = m.wordPieces(ids, []rune{r})
		default:
			word = append(word, r)
		}
	}
	flush()
	ids = ids[:min(len(ids), textSequenceLimit-1)]
	return append(ids, m.vocab["[SEP]"])
}

// One unpadded sequence per request. Mean pooling includes both special
// boundary tokens, then 2_Dense projects from 768 to the image's 512 axes.
func (m *multilingualText) project(hidden []float32, n int) ([]float32, error) {
	if n < 2 || n > textSequenceLimit || len(hidden) != n*textHiddenSize || len(m.weights) != textOutputSize*textHiddenSize {
		return nil, errors.New("unexpected multilingual output shape")
	}
	var pooled [textHiddenSize]float32
	for i, x := range hidden {
		pooled[i%textHiddenSize] += x
	}
	for i := range pooled {
		pooled[i] /= float32(n)
	}
	vector := make([]float32, textOutputSize)
	for i := range vector {
		row := m.weights[i*textHiddenSize : (i+1)*textHiddenSize]
		vector[i] = float32(dotVector(row, pooled[:]))
	}
	return unitVector(vector, textOutputSize)
}

func (e *smartEngine) encodeSearchText(text string) ([]float32, error) {
	if !utf8.ValidString(text) || len(text) > 4096 || strings.TrimSpace(text) == "" {
		return nil, badQuery
	}
	if e.textModel == nil {
		model, err := loadMultilingualText(e.dir)
		if err != nil {
			return nil, err
		}
		e.textModel = model
	}
	ids := e.textModel.tokens(text)
	if len(ids) <= 2 {
		return nil, badQuery
	}
	mask := make([]int64, len(ids))
	for i := range mask {
		mask[i] = 1
	}
	shape := []int64{1, int64(len(ids))}
	// ort.infer verifies the pinned ONNX digest before opening its session.
	out, err := e.ort.infer(e.dir, smartTextModel, []smartTensor{
		{name: "input_ids", ints: ids, shape: shape},
		{name: "attention_mask", ints: mask, shape: shape},
	}, []string{"last_hidden_state"})
	if err != nil {
		return nil, err
	}
	return e.textModel.project(out[0], len(ids))
}
