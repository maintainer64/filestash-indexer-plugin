package main

import (
	"errors"
	"math"
)

const searchImageSize = 224

// Xenova/clip-vit-base-patch32 uses Pillow bicubic resampling (a = -0.5).
// Widen the kernel when shrinking, crop at integer coordinates and compute
// only the central 224 samples even for very long panoramas.
type searchImageFilter struct {
	first   int
	weights []int32
}

const searchImagePrecision = 1 << 22 // Pillow's fixed-point RGB coefficients

func searchImageFilters(size, shortest int) [searchImageSize]searchImageFilter {
	scaled := size * searchImageSize / shortest
	offset := (scaled - searchImageSize) / 2
	step := float64(size) / float64(scaled)
	width := max(1.0, step)
	var filters [searchImageSize]searchImageFilter
	stride := int(math.Ceil(4*width)) + 1
	weights := make([]int32, len(filters)*stride)
	raw := make([]float64, stride)
	for i := range filters {
		center := (float64(offset+i) + .5) * step
		first := max(0, int(center-2*width+.5))
		end := min(size, int(center+2*width+.5))
		total := 0.0
		for j := first; j < end; j++ {
			x := math.Abs((float64(j) + .5 - center) / width)
			var w float64
			if x < 1 {
				w = (1.5*x-2.5)*x*x + 1
			} else if x < 2 {
				w = ((-.5*x+2.5)*x-4)*x + 2
			}
			raw[j-first] = w
			total += w
		}
		f := searchImageFilter{first, weights[i*stride : i*stride+end-first]}
		for j := range f.weights {
			f.weights[j] = int32(math.Round(raw[j] / total * searchImagePrecision))
		}
		filters[i] = f
	}
	return filters
}

// Quantize each pass to RGB8, including clamping at high-contrast edges.
func (f searchImageFilter) sample(src [][3]float32, stride int) [3]float32 {
	var sums [3]int32
	for j, weight := range f.weights {
		pixel := src[(f.first+j)*stride]
		for c, v := range pixel {
			sums[c] += int32(v) * weight
		}
	}
	var out [3]float32
	for c, v := range sums {
		out[c] = float32(min(255, max(0, (v+searchImagePrecision/2)/searchImagePrecision)))
	}
	return out
}

func searchImageTensor(p *smartImage) (smartTensor, error) {
	if p == nil || p.w < 1 || p.h < 1 || p.w > frameEdge || p.h > frameEdge || len(p.rgb) != p.w*p.h {
		return smartTensor{}, errors.New("invalid search image")
	}
	const n = searchImageSize
	horizontal := searchImageFilters(p.w, min(p.w, p.h))
	vertical := searchImageFilters(p.h, min(p.w, p.h))
	rows := make([][3]float32, n*p.h)
	for y := range p.h {
		for x, f := range horizontal {
			rows[y*n+x] = f.sample(p.rgb[y*p.w:], 1)
		}
	}
	mean := [3]float32{.48145466, .4578275, .40821073}
	std := [3]float32{.26862954, .26130258, .27577711}
	pixels := make([]float32, 3*n*n)
	for y, f := range vertical {
		for x := range n {
			rgb := f.sample(rows[x:], n)
			for c, v := range rgb {
				pixels[(c*n+y)*n+x] = (v/255 - mean[c]) / std[c]
			}
		}
	}
	return smartTensor{name: "pixel_values", shape: []int64{1, 3, n, n}, pixels: pixels}, nil
}

// The multilingual text encoder projects into the ViT-B/32 space. TinyCLIP
// embeddings have the same length but cannot be compared with these vectors.
func (e *smartEngine) encodeSearchImage(p *smartImage) ([]float32, error) {
	input, err := searchImageTensor(p)
	if err != nil {
		return nil, err
	}
	out, err := e.ort.infer(e.dir, smartVisionModel, []smartTensor{input}, []string{"image_embeds"})
	if err != nil {
		return nil, err
	}
	if len(out) != 1 {
		return nil, errors.New("missing image embedding")
	}
	return unitVector(out[0], 512)
}
