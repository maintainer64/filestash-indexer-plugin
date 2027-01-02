package main

import (
	"cmp"
	"errors"
	"math"
	"slices"
	"strconv"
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

// Fit YuNet's five landmarks to the ArcFace 112-pixel template, then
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

// YuNet coordinates have already been mapped back through the letterbox.
// Normalized coordinates also fit the thumbnail of the same oriented frame.
func (f faceCandidate) bounds(p *smartImage) ([4]float64, bool) {
	w, h := float64(p.w), float64(p.h)
	left, top := max(0, f.x/w), max(0, f.y/h)
	right, bottom := min(1, (f.x+f.w)/w), min(1, (f.y+f.h)/h)
	return [4]float64{left, top, right - left, bottom - top}, right > left && bottom > top
}

const faceDimensions = 512

// AuraFace v1 glintr100.onnx begins directly with a convolution. Match
// InsightFace's ArcFace input: aligned RGB, NCHW, normalized to [-1,1].
func auraFaceInput(p *smartImage, align smartWarp) smartTensor {
	const scale = 1 / 127.5
	return p.tensor("data", 112, align, false, [3]float32{127.5, 127.5, 127.5}, [3]float32{scale, scale, scale})
}

func (e *smartEngine) encodeFace(p *smartImage, align smartWarp) ([]float32, error) {
	out, err := e.ort.infer(e.dir, smartAura, []smartTensor{auraFaceInput(p, align)}, []string{"1333"})
	if err != nil {
		return nil, err
	}
	if len(out) != 1 {
		return nil, errors.New("unexpected AuraFace output count")
	}
	return unitVector(out[0], faceDimensions)
}

func (e *smartEngine) faces(p *smartImage) ([][]float32, [][4]float64, error) {
	warp := p.resize(640, false)
	unit := [3]float32{1, 1, 1}
	input := p.tensor("input", 640, warp, true, [3]float32{}, unit)
	var names []string
	for _, stride := range []int{8, 16, 32} {
		for _, prefix := range []string{"cls_", "obj_", "bbox_", "kps_"} {
			names = append(names, prefix+strconv.Itoa(stride))
		}
	}
	out, err := e.ort.infer(e.dir, smartYunet, []smartTensor{input}, names)
	if err != nil {
		return nil, nil, err
	}
	if len(out) != len(names) {
		return nil, nil, errors.New("unexpected YuNet output count")
	}
	var all []faceCandidate
	for level, stride := range []int{8, 16, 32} {
		dim := 640 / stride
		cls, obj, box, kps := out[level*4], out[level*4+1], out[level*4+2], out[level*4+3]
		if len(cls) != dim*dim || len(obj) != len(cls) || len(box) != 4*len(cls) || len(kps) != 10*len(cls) {
			return nil, nil, errors.New("unexpected YuNet output")
		}
		for i, pred := range cls {
			score := math.Sqrt(float64(max(0, min(1, pred)) * max(0, min(1, obj[i]))))
			if score < .83 {
				continue
			}
			step := float64(stride) * warp.a
			x, y := float64(i%dim)*step+warp.x, float64(i/dim)*step+warp.y
			w, h := math.Exp(float64(box[4*i+2]))*step, math.Exp(float64(box[4*i+3]))*step
			var points [10]float64
			for j := 0; j < 10; j += 2 {
				points[j] = x + float64(kps[10*i+j])*step
				points[j+1] = y + float64(kps[10*i+j+1])*step
			}
			align, ok := p.fitFace(w, h, points[:])
			if !ok {
				continue
			}
			all = append(all, faceCandidate{x + float64(box[4*i])*step - w/2, y + float64(box[4*i+1])*step - h/2, w, h, score, align})
		}
	}
	slices.SortFunc(all, func(a, b faceCandidate) int { return cmp.Compare(b.score, a.score) })
	var kept []faceCandidate
	var vectors [][]float32
	var boxes [][4]float64
	for _, f := range all {
		bounds, visible := f.bounds(p)
		if !visible || slices.ContainsFunc(kept, func(x faceCandidate) bool { return f.overlap(x) > .3 }) {
			continue
		}
		kept = append(kept, f)
		v, err := e.encodeFace(p, f.align)
		if err != nil {
			return nil, nil, err
		}
		vectors = append(vectors, v)
		boxes = append(boxes, bounds)
		if len(kept) == 12 {
			break
		}
	}
	return vectors, boxes, nil
}
