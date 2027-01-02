package main

import (
	"cmp"
	"errors"
	"math"
	"slices"
)

type faceCandidate struct {
	x, y, w, h, score float64
	align             smartWarp
}

func (a faceCandidate) overlap(b faceCandidate) float64 {
	w := max(0, min(a.x+a.w, b.x+b.w)-max(a.x, b.x))
	h := max(0, min(a.y+a.h, b.y+b.h)-max(a.y, b.y))
	return w * h / (a.w*a.h + b.w*b.h - w*h)
}

// Fit SCRFD's five landmarks to the ArcFace 112-pixel template, then
// invert that similarity for our destination-to-source sampler. Fitting
// directly in reverse would shrink the crop when landmarks are noisy.
func alignSmartFace(points []float64) (smartWarp, bool) {
	if len(points) != 10 {
		return smartWarp{}, false
	}
	ref := [10]float64{38.2946, 51.6963, 73.5318, 51.5014, 56.0252, 71.7366, 41.5493, 92.3655, 70.7299, 92.2041}
	var u, v, x, y float64
	for j := 0; j < 10; j += 2 {
		u += ref[j] / 5
		v += ref[j+1] / 5
		x += points[j] / 5
		y += points[j+1] / 5
	}
	var a, b, den float64
	for j := 0; j < 10; j += 2 {
		du, dv := ref[j]-u, ref[j+1]-v
		dx, dy := points[j]-x, points[j+1]-y
		a += dx*du + dy*dv
		b += dy*du - dx*dv
		den += dx*dx + dy*dy
	}
	norm := a*a + b*b
	if !(norm > 0) {
		return smartWarp{}, false
	}
	a, b = a*den/norm, b*den/norm
	scale := math.Hypot(a, b)
	if !(scale >= .32) {
		return smartWarp{}, false
	}
	w := smartWarp{a, b, x - a*u + b*v, y - b*u - a*v}
	var residual float64
	for j := 0; j < 10; j += 2 {
		residual += math.Hypot(w.x+a*ref[j]-b*ref[j+1]-points[j], w.y+b*ref[j]+a*ref[j+1]-points[j+1])
	}
	return w, residual <= scale*32
}

// The detector returns coordinates in source pixels after undoing its
// letterbox. Keep the minimum detail requirements in pixels, but let a
// close-up occupy the same fraction of a larger frame as of a 400px preview.
func (p *smartImage) fitFace(w, h float64, points []float64) (smartWarp, bool) {
	factor := max(1, float64(max(p.w, p.h))/400)
	if !(min(w, h) >= 36 && max(w, h) <= 600*factor) {
		return smartWarp{}, false
	}
	align, ok := alignSmartFace(points)
	return align, ok && math.Hypot(align.a, align.b) < 6*factor
}

// SCRFD coordinates have already been mapped back through the letterbox.
// Normalized coordinates also fit the thumbnail of the same oriented frame.
func (f faceCandidate) bounds(p *smartImage) ([4]float64, bool) {
	w, h := float64(p.w), float64(p.h)
	left, top := max(0, f.x/w), max(0, f.y/h)
	right, bottom := min(1, (f.x+f.w)/w), min(1, (f.y+f.h)/h)
	return [4]float64{left, top, right - left, bottom - top}, right > left && bottom > top
}

const faceDimensions = 512

// The pinned Immich Buffalo L recognition model takes aligned RGB, not BGR.
func buffaloFaceInput(p *smartImage, align smartWarp) smartTensor {
	const scale = 1 / 127.5
	return p.tensor("input.1", 112, align, false, [3]float32{127.5, 127.5, 127.5}, [3]float32{scale, scale, scale})
}

func (e *smartEngine) encodeFace(p *smartImage, align smartWarp) ([]float32, error) {
	out, err := e.ort.infer(e.dir, smartRecognize, []smartTensor{buffaloFaceInput(p, align)}, []string{"683"})
	if err != nil {
		return nil, err
	}
	if len(out) != 1 {
		return nil, errors.New("unexpected Buffalo L output count")
	}
	return unitVector(out[0], faceDimensions)
}

const detectorSize = 640

// SCRFD anchors use the top left of a padded canvas as their origin.
// Crops for recognition always refer back to the full analysis frame.
func detectorInput(p *smartImage) (smartTensor, float64) {
	scale := float64(max(p.w, p.h)) / detectorSize
	warp := smartWarp{a: scale, x: (scale - 1) / 2, y: (scale - 1) / 2}
	const k = 1.0 / 128
	return p.tensor("input.1", detectorSize, warp, false, [3]float32{127.5, 127.5, 127.5}, [3]float32{k, k, k}), scale
}

// Two anchors per cell, with separate score, box and landmark heads for
// strides 8, 16 and 32. Distances and keypoint offsets are in stride units.
func decodeSCRFD(p *smartImage, scale float64, heads [][]float32) ([]faceCandidate, error) {
	if len(heads) != 9 || !(scale > 0) {
		return nil, errors.New("unexpected SCRFD heads")
	}
	var all []faceCandidate
	for level, stride := range []int{8, 16, 32} {
		dim := detectorSize / stride
		scores, box, kps := heads[level], heads[3+level], heads[6+level]
		if len(scores) != 2*dim*dim || len(box) != 4*len(scores) || len(kps) != 10*len(scores) {
			return nil, errors.New("unexpected SCRFD tensor shape")
		}
		step := float64(stride) * scale
		for i, score := range scores {
			if !(score >= .7 && score <= 1) {
				continue
			}
			x, y := float64(i/2%dim)*step, float64(i/2/dim)*step
			left, top := x-float64(box[4*i])*step, y-float64(box[4*i+1])*step
			w, h := x+float64(box[4*i+2])*step-left, y+float64(box[4*i+3])*step-top
			var points [10]float64
			for j := 0; j < 10; j += 2 {
				points[j] = x + float64(kps[10*i+j])*step
				points[j+1] = y + float64(kps[10*i+j+1])*step
			}
			align, ok := p.fitFace(w, h, points[:])
			if !ok {
				continue
			}
			f := faceCandidate{left, top, w, h, float64(score), align}
			if _, visible := f.bounds(p); visible {
				all = append(all, f)
			}
		}
	}
	slices.SortStableFunc(all, func(a, b faceCandidate) int { return cmp.Compare(b.score, a.score) })
	kept := all[:0]
	for _, f := range all {
		if slices.ContainsFunc(kept, func(other faceCandidate) bool { return f.overlap(other) > .4 }) {
			continue
		}
		kept = append(kept, f)
		// Bound work on adversarial images without discarding ordinary groups.
		if len(kept) == 128 {
			break
		}
	}
	return kept, nil
}

func (e *smartEngine) faces(p *smartImage) ([][]float32, [][4]float64, error) {
	input, scale := detectorInput(p)
	out, err := e.ort.infer(e.dir, smartDetect, []smartTensor{input}, []string{"448", "471", "494", "451", "474", "497", "454", "477", "500"})
	if err != nil {
		return nil, nil, err
	}
	kept, err := decodeSCRFD(p, scale, out)
	if err != nil {
		return nil, nil, err
	}
	var vectors [][]float32
	var boxes [][4]float64
	for _, f := range kept {
		bounds, _ := f.bounds(p)
		v, err := e.encodeFace(p, f.align)
		if err != nil {
			return nil, nil, err
		}
		vectors = append(vectors, v)
		boxes = append(boxes, bounds)
	}
	return vectors, boxes, nil
}
