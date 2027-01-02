package main

import (
	"math"
	"testing"
)

func frameLandmarks(scale float64) []float64 {
	points := []float64{38.2946, 51.6963, 73.5318, 51.5014, 56.0252, 71.7366, 41.5493, 92.3655, 70.7299, 92.2041}
	for i := range points {
		points[i] *= scale
	}
	return points
}

func TestFrameFaceGeometry(t *testing.T) {
	// Same close-up in the preview and the frame. Its aligned 112px crop
	// should sample the larger image without rescaling the landmarks twice.
	thumb := &smartImage{w: 400, h: 300}
	frame := &smartImage{w: 1600, h: 1200}
	small, ok := thumb.fitFace(200, 250, frameLandmarks(2.5))
	if !ok {
		t.Fatal("missing thumbnail face")
	}
	large, ok := frame.fitFace(800, 1000, frameLandmarks(10))
	if !ok || math.Abs(large.a-4*small.a) > 1e-7 || math.Abs(large.b) > 1e-7 || math.Abs(large.x) > 1e-7 || math.Abs(large.y) > 1e-7 {
		t.Fatal("wrong frame crop", large, ok)
	}
	frame.rgb = make([][3]float32, frame.w*frame.h)
	frame.rgb[560*frame.w+560] = [3]float32{255, 0, 0}
	input := buffaloFaceInput(frame, large)
	if input.pixels[56*112+56] < .99 {
		t.Fatal("lost the source pixel at the center of the aligned crop")
	}
	box, ok := (faceCandidate{x: 160, y: 240, w: 800, h: 1000}).bounds(frame)
	expected, _ := (faceCandidate{x: 40, y: 60, w: 200, h: 250}).bounds(thumb)
	if !ok || box != expected {
		t.Fatal("frame box does not match thumbnail", box, expected)
	}
	portrait := &smartImage{w: 900, h: 1600}
	if _, ok := portrait.fitFace(800, 1000, frameLandmarks(10)); !ok {
		t.Fatal("portrait orientation used the shorter edge")
	}
	if _, ok := frame.fitFace(50, 55, frameLandmarks(.5)); !ok {
		t.Fatal("a small face with sufficient detail was rejected")
	}
}

func TestFrameFaceGuards(t *testing.T) {
	thumb := &smartImage{w: 400, h: 300}
	frame := &smartImage{w: 1600, h: 1200}
	outlier := frameLandmarks(10)
	outlier[4] += 500
	for _, c := range []struct {
		p             *smartImage
		width, height float64
		points        []float64
	}{
		{thumb, 300, 601, frameLandmarks(2)},
		{thumb, 300, 400, frameLandmarks(7)},
		{frame, 35, 50, frameLandmarks(.5)},
		{frame, 50, 55, frameLandmarks(.3)},
		{frame, 800, 1000, outlier},
		{frame, 800, 1000, frameLandmarks(25)},
		{frame, 800, 2401, frameLandmarks(10)},
	} {
		if _, ok := c.p.fitFace(c.width, c.height, c.points); ok {
			t.Errorf("accepted implausible face %gx%g in %dx%d", c.width, c.height, c.p.w, c.p.h)
		}
	}
}
