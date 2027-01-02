package main

import (
	"encoding/binary"
	"errors"
	"image"
	"math"
	"slices"
)

type smartImage struct {
	w, h int
	rgb  [][3]float32
}

func smartPixels(src image.Image) *smartImage {
	b := src.Bounds()
	p := &smartImage{w: b.Dx(), h: b.Dy(), rgb: make([][3]float32, b.Dx()*b.Dy())}
	for y := 0; y < p.h; y++ {
		for x := 0; x < p.w; x++ {
			r, g, b, _ := src.At(b.Min.X+x, b.Min.Y+y).RGBA()
			p.rgb[y*p.w+x] = [3]float32{float32(r >> 8), float32(g >> 8), float32(b >> 8)}
		}
	}
	return p
}
func (p *smartImage) sample(x, y float64) [3]float32 {
	if !(x >= -0.5 && y >= -0.5 && x < float64(p.w)-0.5 && y < float64(p.h)-0.5) {
		return [3]float32{}
	}
	x = max(0, x)
	y = max(0, y)
	x0, y0 := int(x), int(y)
	x1, y1 := min(p.w-1, x0+1), min(p.h-1, y0+1)
	a, b := float32(x-float64(x0)), float32(y-float64(y0))
	var out [3]float32
	for i := range out {
		top := p.rgb[y0*p.w+x0][i]*(1-a) + p.rgb[y0*p.w+x1][i]*a
		bot := p.rgb[y1*p.w+x0][i]*(1-a) + p.rgb[y1*p.w+x1][i]*a
		out[i] = top*(1-b) + bot*b
	}
	return out
}

// Output pixel to source coordinate mapping. Letterbox for detections,
// center crop for CLIP, similarity warp for the aligned face crop.
type smartWarp struct{ a, b, x, y float64 }

func (p *smartImage) resize(n int, crop bool) smartWarp {
	edge := max(p.w, p.h)
	if crop {
		edge = min(p.w, p.h)
	}
	scale := float64(edge) / float64(n)
	return smartWarp{scale, 0, (float64(p.w-edge) + scale - 1) / 2, (float64(p.h-edge) + scale - 1) / 2}
}
func (p *smartImage) tensor(name string, n int, t smartWarp, bgr bool, mean, scale [3]float32) smartTensor {
	data := make([]float32, n*n*3)
	for y := range n {
		for x := range n {
			rgb := p.sample(t.x+t.a*float64(x)-t.b*float64(y), t.y+t.b*float64(x)+t.a*float64(y))
			if bgr {
				rgb[0], rgb[2] = rgb[2], rgb[0]
			}
			for k := range 3 {
				data[k*n*n+y*n+x] = (rgb[k] - mean[k]) * scale[k]
			}
		}
	}
	return smartTensor{name: name, shape: []int64{1, 3, int64(n), int64(n)}, pixels: data}
}

// Low frequency DCT-II, omitting the constant brightness coefficient.
func (p *smartImage) phash() int64 {
	var signal, tmp [32][32]float64
	var cos [8][32]float64
	for u := range 8 {
		for x := range 32 {
			cos[u][x] = math.Cos(math.Pi * float64(2*x+1) * float64(u) / 64)
		}
	}
	for y := range 32 {
		for x := range 32 {
			rgb := p.sample((float64(x)+.5)*float64(p.w)/32-.5, (float64(y)+.5)*float64(p.h)/32-.5)
			signal[y][x] = float64(.299*rgb[0] + .587*rgb[1] + .114*rgb[2])
		}
	}
	for y := range 32 {
		for u := range 8 {
			for x := range 32 {
				tmp[y][u] += signal[y][x] * cos[u][x]
			}
		}
	}
	var coef [64]float64
	for v := range 8 {
		for u := range 8 {
			for y := range 32 {
				coef[v*8+u] += tmp[y][u] * cos[v][y]
			}
		}
	}
	ordered := coef
	slices.Sort(ordered[1:])
	var hash int64
	for i, v := range coef {
		if i != 0 && v > ordered[32] {
			hash |= 1 << i
		}
	}
	return hash
}
func dotVector(a, b []float32) float64 {
	if len(a) != len(b) {
		return 0
	}
	sum := 0.0
	for i, x := range a {
		sum += float64(x) * float64(b[i])
	}
	return sum
}
func unitVector(v []float32, n int) ([]float32, error) {
	norm := math.Sqrt(dotVector(v, v))
	if len(v) != n || !(norm > 1e-8 && norm < 1e10) {
		return nil, errors.New("invalid embedding")
	}
	for i := range v {
		v[i] /= float32(norm)
	}
	return v, nil
}
func packVector(v []float32) []byte {
	b := make([]byte, 4*len(v))
	for i, f := range v {
		binary.LittleEndian.PutUint32(b[4*i:], math.Float32bits(f))
	}
	return b
}
func unpackVector(b []byte) []float32 {
	if len(b)%4 != 0 {
		return nil
	}
	v := make([]float32, len(b)/4)
	for i := range v {
		v[i] = math.Float32frombits(binary.LittleEndian.Uint32(b[4*i:]))
	}
	return v
}

type smartTensor struct {
	name   string
	shape  []int64
	pixels []float32
	ints   []int64
}
type smartEngine struct {
	dir   string
	ort   ortRuntime
	cpu   cpuTimes
	texts [][]float32
}

func newSmartEngine(dir string) *smartEngine { return &smartEngine{dir: dir} }
func (e *smartEngine) close()                { e.ort.close(); e.texts = nil }

type smartResult struct {
	tags   map[string]float64
	faces  [][]float32
	vector []float32
	hash   int64
}

func (e *smartEngine) analyze(p *smartImage, m string) (r smartResult, err error) {
	switch m {
	case "similar":
		r.hash = p.phash()
	case "objects":
		r.tags, err = e.objects(p)
	case "semantic":
		r.vector, r.tags, err = e.semantic(p)
	case "faces":
		r.faces, err = e.faces(p)
	default:
		err = badQuery
	}
	return
}

// NanoDet outputs class probabilities per anchor. Retain one maximum
// per class. Overlapping detections never increase the tag weight.
func (e *smartEngine) objects(p *smartImage) (map[string]float64, error) {
	t := p.tensor("input.1", 416, p.resize(416, false), true, [3]float32{103.53, 116.28, 123.675}, [3]float32{1 / 57.375, 1 / 57.12, 1 / 58.395})
	out, err := e.ort.infer(e.dir, smartNano, []smartTensor{t}, []string{"792", "814", "836"})
	if err != nil {
		return nil, err
	}
	tags := map[string]float64{}
	for _, row := range out {
		if len(row)%80 != 0 {
			return nil, errors.New("invalid detector output")
		}
		for i, x := range row {
			if x >= .42 && x <= 1 {
				tag := smartCOCO[i%80]
				tags[tag] = max(tags[tag], float64(x))
			}
		}
	}
	return tags, nil
}

// The prompt list is fixed, so compute its embeddings once per session.
// A placeholder image/text satisfies the combined graph's required inputs.
func (e *smartEngine) semantic(p *smartImage) ([]float32, map[string]float64, error) {
	img := p.tensor("pixel_values", 224, p.resize(224, true), false,
		[3]float32{255 * .48145466, 255 * .4578275, 255 * .40821073},
		[3]float32{1 / (255 * .26862954), 1 / (255 * .26130258), 1 / (255 * .27577711)})
	if e.texts == nil {
		var prompts [][]float32
		for start := 0; start < len(smartPrompts); start += 16 {
			batch := smartPrompts[start:min(start+16, len(smartPrompts))]
			ids, mask := make([]int64, len(batch)*16), make([]int64, len(batch)*16)
			for i, row := range batch {
				copy(ids[i*16:], row.ids)
				for j := range row.ids {
					mask[i*16+j] = 1
				}
			}
			shape := []int64{int64(len(batch)), 16}
			out, err := e.ort.infer(e.dir, smartClip, []smartTensor{img, {name: "input_ids", ints: ids, shape: shape}, {name: "attention_mask", ints: mask, shape: shape}}, []string{"text_embeds"})
			if err != nil {
				return nil, nil, err
			}
			if len(out[0]) != 512*len(batch) {
				return nil, nil, errors.New("unexpected text vector size")
			}
			for i := range batch {
				v, err := unitVector(out[0][512*i:512*(i+1)], 512)
				if err != nil {
					return nil, nil, err
				}
				prompts = append(prompts, v)
			}
		}
		e.texts = prompts
	}
	out, err := e.ort.infer(e.dir, smartClip, []smartTensor{img, {name: "input_ids", shape: []int64{1, 2}, ints: []int64{49406, 49407}}, {name: "attention_mask", shape: []int64{1, 2}, ints: []int64{1, 1}}}, []string{"image_embeds"})
	if err != nil {
		return nil, nil, err
	}
	v, err := unitVector(out[0], 512)
	if err != nil {
		return nil, nil, err
	}
	scores := make([]float64, len(e.texts))
	for i, t := range e.texts {
		scores[i] = dotVector(t, v)
	}
	// Leave uncertain images unlabelled. These cosine scores are rankings,
	// not probabilities or verified facts.
	sorted := slices.Clone(scores)
	slices.Sort(sorted)
	cutoff := max(.18, sorted[len(scores)-1]-.032, sorted[len(scores)/2]+.025, sorted[len(scores)-3])
	tags := map[string]float64{}
	for i, score := range scores {
		if score >= cutoff && smartPrompts[i].label != "" {
			tags[smartPrompts[i].label] = score
		}
	}
	return v, tags, nil
}
