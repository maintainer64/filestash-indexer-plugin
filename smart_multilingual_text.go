package main

import (
	"encoding/binary"
	"errors"
	"math"
	"os"
	"path/filepath"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	textSequenceLimit = 64 // SigLIP 2 uses EOS followed by right padding, no BOS.
	textOutputSize    = 768
	siglipVocabSize   = 256000
	siglipFirstByte   = 217
	siglipFirstPiece  = 473
)

type multilingualText struct {
	vocab map[string]int
}

func loadMultilingualText(dir string) (*multilingualText, error) {
	if err := smartAssets[smartTextVocab].verify(dir); err != nil {
		return nil, err
	}
	raw, err := os.ReadFile(filepath.Join(dir, smartTextVocab))
	if err != nil {
		return nil, err
	}
	return parseSiglipVocab(raw)
}

// Read the length-delimited field #1 from this exact, digest-checked
// SentencePiece ModelProto and its nested SentencePiece messages.
func siglipField(data []byte) (value, rest []byte, ok bool) {
	if len(data) < 2 || data[0] != 0x0a {
		return nil, nil, false
	}
	n, used := binary.Uvarint(data[1:])
	if used < 1 || n == 0 || n > uint64(len(data)-used-1) {
		return nil, nil, false
	}
	data = data[1+used:]
	return data[:n], data[n:], true
}

func parseSiglipVocab(raw []byte) (*multilingualText, error) {
	invalid := errors.New("unexpected SigLIP 2 tokenizer")
	vocab := make(map[string]int, siglipVocabSize)
	for id := 0; id < siglipVocabSize; id++ {
		piece, next, ok := siglipField(raw)
		if !ok {
			return nil, invalid
		}
		raw = next
		name, tail, ok := siglipField(piece)
		if !ok || !utf8.Valid(name) || len(tail) < 5 || tail[0] != 0x15 {
			return nil, invalid
		}
		// All normal pieces in Gemma's tokenizer.model are sorted by
		// descending BPE score. A lower ID wins, then the leftmost pair.
		if len(tail) == 5 {
			score := math.Float32frombits(binary.LittleEndian.Uint32(tail[1:]))
			if score != float32(siglipFirstPiece-id) {
				return nil, invalid
			}
		} else if len(tail) != 7 || tail[5] != 0x18 {
			return nil, invalid
		}
		vocab[string(name)] = id
	}
	if len(vocab) != siglipVocabSize || vocab["<eos>"] != 1 || vocab["<0x00>"] != siglipFirstByte ||
		vocab["<0xFF>"] != siglipFirstByte+255 || vocab["in"] != siglipFirstPiece {
		return nil, invalid
	}
	return &multilingualText{vocab: vocab}, nil
}

// Match the SigLIP 2 "canonicalize" option used by Immich. Collapse
// whitespace, remove ASCII punctuation and lowercase before Gemma BPE.
// There is no leading dummy space or additional Unicode normalization.
func siglipClean(text string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r == ' ':
			return '▁'
		case r >= '!' && r <= '/' || r >= ':' && r <= '@' || r >= '[' && r <= '`' || r >= '{' && r <= '~':
			return -1
		}
		return unicode.ToLower(r)
	}, strings.Join(strings.Fields(text), " "))
}

func (m *multilingualText) tokens(text string) []int64 {
	text = siglipClean(text)
	if text == "" {
		return nil
	}
	// Search phrases are bounded to 256 code points. Keep only byte offsets
	// into the original string so merging never allocates substrings.
	bounds := make([]int, 0, len(text)+1)
	for i := range text {
		bounds = append(bounds, i)
	}
	bounds = append(bounds, len(text))
	for {
		best, rank := -1, siglipVocabSize
		for i := 0; i+2 < len(bounds); i++ {
			if id, ok := m.vocab[text[bounds[i]:bounds[i+2]]]; ok && id < rank {
				best, rank = i, id
			}
		}
		if best < 0 {
			break
		}
		bounds = append(bounds[:best+1], bounds[best+2:]...)
	}
	ids := make([]int64, textSequenceLimit)
	n := 0
	for i := 0; i+1 < len(bounds) && n < textSequenceLimit-1; i++ {
		piece := text[bounds[i]:bounds[i+1]]
		if id, ok := m.vocab[piece]; ok {
			ids[n] = int64(id)
			n++
		} else {
			for j := 0; j < len(piece) && n < textSequenceLimit-1; j++ {
				ids[n] = int64(siglipFirstByte) + int64(piece[j])
				n++
			}
		}
	}
	ids[n] = 1
	return ids
}

func (e *smartEngine) encodeSearchText(text string) ([]float32, error) {
	if !utf8.ValidString(text) || utf8.RuneCountInString(text) > 256 || strings.TrimSpace(text) == "" {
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
	if len(ids) == 0 {
		return nil, badQuery
	}
	// The projected, final token's representation is trained with all 64
	// positions present. The exported model accepts no attention mask.
	out, err := e.ort.infer(e.dir, smartTextModel, []smartTensor{
		{name: "input_ids", ints: ids, shape: []int64{1, textSequenceLimit}},
	}, []string{"pooler_output"})
	if err != nil {
		return nil, err
	}
	if len(out) != 1 {
		return nil, errors.New("missing SigLIP 2 text embedding")
	}
	return unitVector(out[0], textOutputSize)
}
