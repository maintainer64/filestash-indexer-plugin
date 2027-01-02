package main

import (
	"bytes"
	"encoding/binary"
	"math"
	"testing"
)

func durationTestMovie(v byte, scale uint32, ticks uint64) []byte {
	h := make([]byte, 12)
	if v == 1 {
		h = make([]byte, 20)
	}
	h[0] = v
	h = binary.BigEndian.AppendUint32(h, scale)
	if v == 1 {
		h = binary.BigEndian.AppendUint64(h, ticks)
	} else {
		h = binary.BigEndian.AppendUint32(h, uint32(ticks))
	}
	return liveTestBox("moov", liveTestBox("free"), liveTestBox("mvhd", h))
}

func TestVideoDurationMovie(t *testing.T) {
	for _, tt := range []struct {
		ext  string
		data []byte
		ms   int64
	}{
		{".MOV", durationTestMovie(0, 600, 1000), 1667},
		{".mp4", durationTestMovie(1, 1000000, 6_000_000_000), 6_000_000},
		{".3gp", durationTestMovie(1, 90000, 270000), 3000},
		{".m4v", durationTestMovie(0, 1000, math.MaxInt32), math.MaxInt32},
		{".avi", durationTestMovie(0, 1000, 1000), 0},
		{".mov", durationTestMovie(0, 0, 1000), 0},
		{".mov", durationTestMovie(0, 1000000, math.MaxUint32), 0},
		{".mov", durationTestMovie(1, 1000000, math.MaxUint64), 0},
		{".mov", durationTestMovie(1, 1000, math.MaxInt32+1), 0},
		{".mov", durationTestMovie(2, 1000, 1000), 0},
		{".mov", liveTestBox("mdat", durationTestMovie(0, 1000, 1000)), 0},
		{".mov", liveTestBox("moov", liveTestBox("mvhd", make([]byte, 19))), 0},
		{".mov", liveTestBox("moov", liveTestBox("mvhd", append([]byte{1}, make([]byte, 30)...))), 0},
	} {
		if ms := videoDurationMS(bytes.NewReader(tt.data), int64(len(tt.data)), tt.ext); ms != tt.ms {
			t.Errorf("%s %x: got %d ms, want %d", tt.ext, tt.data, ms, tt.ms)
		}
	}
}

func durationTestInfo(fields ...[]byte) []byte {
	b := bytes.Join(fields, nil)
	return append([]byte{0x15, 0x49, 0xa9, 0x66, 0x80 | byte(len(b))}, b...)
}

func durationTestEBML(fields ...[]byte) []byte {
	b := durationTestInfo(fields...)
	// EBML header, Segment with a two-byte size, SeekHead and Info.
	return append([]byte{0x1a, 0x45, 0xdf, 0xa3, 0x80, 0x18, 0x53, 0x80, 0x67, 0x40, byte(5 + len(b)), 0x11, 0x4d, 0x9b, 0x74, 0x80}, b...)
}

func TestVideoDurationEBML(t *testing.T) {
	dur := func(v float64) []byte {
		return binary.BigEndian.AppendUint64([]byte{0x44, 0x89, 0x88}, math.Float64bits(v))
	}
	narrow := binary.BigEndian.AppendUint32([]byte{0x44, 0x89, 0x84}, math.Float32bits(1234.5))
	scale := []byte{0x2a, 0xd7, 0xb1, 0x83, 0x1e, 0x84, 0x80} // 2,000,000 ns/tick
	for _, tt := range []struct {
		fields [][]byte
		ms     int64
	}{
		{[][]byte{narrow}, 1235},
		{[][]byte{narrow, scale}, 2469},
		{[][]byte{scale, dur(4.25)}, 9},
		{[][]byte{dur(math.MaxInt32)}, math.MaxInt32},
		{[][]byte{dur(math.MaxInt32 + 1)}, 0},
		{[][]byte{dur(-5)}, 0},
		{[][]byte{dur(math.Inf(1))}, 0},
		{[][]byte{dur(math.NaN())}, 0},
		{[][]byte{dur(100), dur(200)}, 0},
		{[][]byte{scale, narrow, scale}, 0},
		{[][]byte{narrow, {0x2a, 0xd7, 0xb1, 0x81, 0}}, 0},
		{[][]byte{narrow, {0xec, 0xff}}, 0},
		{[][]byte{narrow, {0xec, 0x82, 1}}, 0},
		{[][]byte{{0x44, 0x89, 0x82, 1, 2}}, 0},
		{[][]byte{{0x44, 0x89, 0x88, 1, 2}}, 0},
		{[][]byte{scale}, 0},
	} {
		b := durationTestEBML(tt.fields...)
		for _, ext := range []string{".MKV", ".webm"} {
			if got := videoDurationMS(bytes.NewReader(b), int64(len(b)), ext); got != tt.ms {
				t.Errorf("%s %x: got %d ms, want %d", ext, b, got, tt.ms)
			}
		}
	}
}

func TestVideoDurationBounds(t *testing.T) {
	const size = 12 << 30
	// A sparse test reader panics if the parser reads a single byte of
	// media. Check both 64-bit mdat and unknown-size Segment + large Cluster.
	movie := &liveTestReader{header: binary.BigEndian.AppendUint64([]byte("\x00\x00\x00\x01mdat"), size), tail: durationTestMovie(1, 1000, 2000), offset: size}
	head := []byte{0x18, 0x53, 0x80, 0x67, 0x01, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0x1f, 0x43, 0xb6, 0x75}
	head = binary.BigEndian.AppendUint64(head, (1<<56)|(size-24))
	mkv := &liveTestReader{header: head, tail: durationTestInfo(binary.BigEndian.AppendUint32([]byte{0x44, 0x89, 0x84}, math.Float32bits(2000))), offset: size}
	for ext, r := range map[string]*liveTestReader{".mov": movie, ".webm": mkv} {
		total := size + int64(len(r.tail))
		if got := videoDurationMS(r, total, ext); got != 2000 || r.bytes > 100 || r.calls > 20 {
			t.Fatalf("%s: got %d ms, %d bytes in %d reads", ext, got, r.bytes, r.calls)
		}
		r.tail = r.tail[:len(r.tail)-1]
		if got := videoDurationMS(r, total, ext); got != 0 {
			t.Fatalf("%s truncated: %d", ext, got)
		}
	}
	for ext, b := range map[string][]byte{".mov": liveTestBox("free"), ".mkv": {0xec, 0x80}} {
		r := &liveTestReader{tail: bytes.Repeat(b, liveReadCalls*4)}
		if got := videoDurationMS(r, int64(len(r.tail)), ext); got != 0 || r.calls > liveReadCalls || r.bytes > liveReadLimit {
			t.Fatalf("%s unbounded reader: %d bytes in %d calls", ext, r.bytes, r.calls)
		}
	}
}

func FuzzVideoDuration(f *testing.F) {
	f.Add(durationTestMovie(1, 1000, 4321))
	f.Add(durationTestEBML([]byte{0x44, 0x89, 0x84, 0x40, 0, 0, 0}))
	f.Fuzz(func(t *testing.T, data []byte) {
		for _, ext := range []string{".mp4", ".mkv"} {
			r := &liveTestReader{tail: data}
			if got := videoDurationMS(r, int64(len(data)), ext); got < 0 || got > math.MaxInt32 || r.calls > liveReadCalls || r.bytes > liveReadLimit {
				t.Fatalf("%s: %d ms, %d bytes in %d calls", ext, got, r.bytes, r.calls)
			}
		}
	})
}
