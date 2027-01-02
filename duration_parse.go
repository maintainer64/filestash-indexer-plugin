package main

import (
	"encoding/binary"
	"io"
	"math"
	"math/bits"
	"strings"
)

// Read only container headers, never decode media or search for signatures
// inside its payload. Zero means unknown, malformed or outside the range of
// the client's signed millisecond field.
func videoDurationMS(r io.ReaderAt, size int64, ext string) int64 {
	if r == nil || size <= 0 {
		return 0
	}
	src := &liveReader{r, liveReadLimit, liveReadCalls}
	switch strings.ToLower(ext) {
	case ".mov", ".mp4", ".3gp", ".m4v":
		for b := range src.boxes(liveBox{end: size}) {
			if b.kind == "moov" {
				for h := range src.boxes(b) {
					if h.kind == "mvhd" {
						return src.movieDurationMS(h)
					}
				}
				return 0
			}
		}
	case ".webm", ".mkv":
		// Segment / Info. Skip other elements, including SeekHead and large
		// known-size clusters, by their declared lengths.
		start, end := int64(0), size
		for _, want := range []uint32{ebmlSegment, ebmlInfo} {
			for {
				id, off, next, ok := src.ebmlElement(start, end)
				if !ok {
					return 0
				}
				if id == want {
					start, end = off, next
					break
				}
				start = next
			}
		}
		return src.infoDurationMS(start, end)
	}
	return 0
}

func (r *liveReader) movieDurationMS(b liveBox) int64 {
	// FullBox version and flags, creation/modification times, timescale and
	// duration. Version 1 widens the timestamps and duration to 64 bits.
	h := r.read(b.off, min(b.end-b.off, 32))
	if len(h) < 20 {
		return 0
	}
	var scale, ticks uint64
	switch h[0] {
	case 0:
		scale = uint64(binary.BigEndian.Uint32(h[12:]))
		ticks = uint64(binary.BigEndian.Uint32(h[16:]))
		if ticks == math.MaxUint32 { // all ones means unknown
			return 0
		}
	case 1:
		if len(h) < 32 {
			return 0
		}
		scale = uint64(binary.BigEndian.Uint32(h[20:]))
		ticks = binary.BigEndian.Uint64(h[24:])
	default:
		return 0
	}
	// Check before multiplying a possible 64-bit duration by 1000. This also
	// rejects the version 1 all-ones sentinel.
	if scale == 0 || ticks > math.MaxInt32*scale/1000 {
		return 0
	}
	return int64((ticks*1000 + scale/2) / scale)
}

const (
	ebmlSegment  = 0x18538067
	ebmlInfo     = 0x1549a966
	ebmlScale    = 0x2ad7b1
	ebmlDuration = 0x4489
)

// RFC 8794: IDs retain their VINT marker, lengths strip it. Only read
// the actual header bytes. The caller skips the payload at [start,next).
func (r *liveReader) ebmlElement(off, end int64) (id uint32, start, next int64, ok bool) {
	if end-off < 2 {
		return
	}
	head := r.read(off, 2)
	if head == nil {
		return
	}
	width := bits.LeadingZeros8(head[0]) + 1
	if width > 4 || int64(width) >= end-off {
		return
	}
	if width > 1 {
		rest := r.read(off+2, int64(width-1))
		if rest == nil {
			return
		}
		head = append(head, rest...)
	}
	for _, v := range head[:width] {
		id = id<<8 | uint32(v)
	}
	marker := head[width]
	off += int64(width)
	width = bits.LeadingZeros8(marker) + 1
	if width > 8 || int64(width) > end-off {
		return
	}
	n := int64(marker & (0xff >> width))
	if width > 1 {
		rest := r.read(off+1, int64(width-1))
		if rest == nil {
			return
		}
		for _, v := range rest {
			n = n<<8 | int64(v)
		}
	}
	start = off + int64(width)
	if n == (1<<(7*width))-1 {
		// Streaming files often leave the Segment size unknown. Do not guess
		// where a nested unknown-sized element (e.g. a Cluster) ends.
		if id != ebmlSegment {
			return
		}
		n = end - start
	}
	if n > end-start {
		return
	}
	return id, start, start + n, true
}

func (r *liveReader) infoDurationMS(off, end int64) int64 {
	// RFC 9559 §5.1.2.9–10. Duration is a floating point number of segment
	// ticks. TimestampScale (formerly TimecodeScale) defaults to 1 ms/tick
	// and may occur after Duration.
	scale := uint64(1000000)
	var ticks float64
	var seenScale, seenDuration bool
	for off < end {
		id, begin, next, ok := r.ebmlElement(off, end)
		if !ok {
			return 0
		}
		off = next
		n := next - begin
		switch id {
		case ebmlScale:
			if seenScale || n < 1 || n > 8 {
				return 0
			}
			seenScale = true
			scale = 0
			for _, v := range r.read(begin, n) {
				scale = scale<<8 | uint64(v)
			}
			if scale == 0 {
				return 0
			}
		case ebmlDuration:
			if seenDuration || (n != 4 && n != 8) {
				return 0
			}
			seenDuration = true
			data := r.read(begin, n)
			if data == nil {
				return 0
			}
			if n == 4 {
				ticks = float64(math.Float32frombits(binary.BigEndian.Uint32(data)))
			} else {
				ticks = math.Float64frombits(binary.BigEndian.Uint64(data))
			}
		}
	}
	ms := ticks * float64(scale) / 1000000
	if !(ms > 0 && ms <= math.MaxInt32) {
		return 0
	}
	return int64(math.Round(ms))
}
