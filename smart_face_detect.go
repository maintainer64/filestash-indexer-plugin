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

// Least squares similarity map from SFace's 112-pixel reference points
// back to the thumbnail, using YuNet's two eyes, nose and mouth corners.
func alignSmartFace(points []float64) (smartWarp, bool) {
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
		den += du*du + dv*dv
	}
	a /= den
	b /= den
	scale := math.Hypot(a, b)
	if !(scale >= .32 && scale < 6) {
		return smartWarp{}, false
	}
	w := smartWarp{a, b, x - a*u + b*v, y - b*u - a*v}
	var residual float64
	for j := 0; j < 10; j += 2 {
		residual += math.Hypot(w.x+a*ref[j]-b*ref[j+1]-points[j], w.y+b*ref[j]+a*ref[j+1]-points[j+1])
	}
	return w, residual <= scale*32
}
func (e *smartEngine) faces(p *smartImage) ([][]float32, error) {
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
		return nil, err
	}
	var all []faceCandidate
	for level, stride := range []int{8, 16, 32} {
		dim := 640 / stride
		cls, obj, box, kps := out[level*4], out[level*4+1], out[level*4+2], out[level*4+3]
		if len(cls) != dim*dim || len(obj) != len(cls) || len(box) != 4*len(cls) || len(kps) != 10*len(cls) {
			return nil, errors.New("unexpected YuNet output")
		}
		for i, pred := range cls {
			score := math.Sqrt(float64(max(0, min(1, pred)) * max(0, min(1, obj[i]))))
			if score < .83 {
				continue
			}
			step := float64(stride) * warp.a
			x, y := float64(i%dim)*step+warp.x, float64(i/dim)*step+warp.y
			w, h := math.Exp(float64(box[4*i+2]))*step, math.Exp(float64(box[4*i+3]))*step
			if !(min(w, h) >= 36 && max(w, h) <= 600) {
				continue
			}
			var points [10]float64
			for j := 0; j < 10; j += 2 {
				points[j] = x + float64(kps[10*i+j])*step
				points[j+1] = y + float64(kps[10*i+j+1])*step
			}
			align, ok := alignSmartFace(points[:])
			if !ok {
				continue
			}
			all = append(all, faceCandidate{x + float64(box[4*i])*step - w/2, y + float64(box[4*i+1])*step - h/2, w, h, score, align})
		}
	}
	slices.SortFunc(all, func(a, b faceCandidate) int { return cmp.Compare(b.score, a.score) })
	var kept []faceCandidate
	var vectors [][]float32
	for _, f := range all {
		if slices.ContainsFunc(kept, func(x faceCandidate) bool { return f.overlap(x) > .3 }) {
			continue
		}
		kept = append(kept, f)
		crop := p.tensor("data", 112, f.align, false, [3]float32{}, unit)
		feat, err := e.ort.infer(e.dir, smartSface, []smartTensor{crop}, []string{"fc1"})
		if err != nil {
			return nil, err
		}
		v, err := unitVector(feat[0], 128)
		if err != nil {
			return nil, err
		}
		vectors = append(vectors, v)
		if len(kept) == 12 {
			break
		}
	}
	return vectors, nil
}
