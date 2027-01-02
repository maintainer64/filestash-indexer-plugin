package main

import (
	"bytes"
	"encoding/binary"
	"io"
	"iter"
	"regexp"
	"strings"
)

// Bound both bytes and random reads per original, even for corrupt atom
// sizes or a file containing thousands of empty metadata containers.
const (
	liveReadLimit = 512 << 10
	liveReadCalls = 256
)

type liveReader struct {
	io.ReaderAt
	left, calls int64
}

func (r *liveReader) read(off, n int64) []byte {
	if off < 0 || n <= 0 || n > r.left || r.calls == 0 {
		return nil
	}
	r.calls--
	r.left -= n
	b := make([]byte, n)
	if got, err := r.ReadAt(b, off); got != len(b) || (err != nil && err != io.EOF) {
		r.calls = 0
		return nil
	}
	return b
}

var liveUUID = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

func liveIdentifier(b []byte) string {
	b = bytes.TrimSuffix(b, []byte{0})
	if !liveUUID.Match(b) || string(b) == "00000000-0000-0000-0000-000000000000" {
		return ""
	}
	return strings.ToLower(string(b))
}

// liveContentID reads only the movie-level QuickTime identifier or the
// still's Apple MakerNote. Other UUIDs (e.g. burst IDs) do not identify pairs.
func liveContentID(r io.ReaderAt, size int64, ext string) string {
	if r == nil || size <= 0 {
		return ""
	}
	src := &liveReader{r, liveReadLimit, liveReadCalls}
	file := liveBox{end: size}
	switch strings.ToLower(ext) {
	case ".mov":
		for box := range src.boxes(file) {
			if box.kind == "moov" {
				return src.movieID(box)
			}
		}
	case ".heic", ".heif":
		for box := range src.boxes(file) {
			if box.kind == "meta" {
				return liveTIFF(src.heifTIFF(box, file))
			}
		}
	case ".jpeg", ".jpg", ".jfif":
		return liveTIFF(src.jpegTIFF(size))
	}
	return ""
}

// A box spans its payload only. Movie data is skipped by its declared size,
// including when a 64-bit mdat precedes moov.
type liveBox struct {
	kind     string
	off, end int64
}

func (r *liveReader) boxes(parent liveBox) iter.Seq[liveBox] {
	return func(yield func(liveBox) bool) {
		for off := parent.off; parent.end-off >= 8; {
			h := r.read(off, 8)
			if h == nil {
				return
			}
			size, header := int64(binary.BigEndian.Uint32(h)), int64(8)
			switch size {
			case 0:
				size = parent.end - off
			case 1:
				if parent.end-off < 16 {
					return
				}
				large := r.read(off+8, 8)
				if large == nil {
					return
				}
				size, header = int64(binary.BigEndian.Uint64(large)), 16
			}
			if size < header || size > parent.end-off || !yield(liveBox{string(h[4:]), off + header, off + size}) {
				return
			}
			off += size
		}
	}
}

func (r *liveReader) movieID(parent liveBox) string {
	for box := range r.boxes(parent) {
		var id string
		switch box.kind {
		case "udta":
			if parent.kind == "moov" {
				id = r.movieID(box)
			}
		case "meta":
			// ISO meta has version/flags, QuickTime starts with a child atom.
			if box.end-box.off >= 4 && string(r.read(box.off, 4)) == "\x00\x00\x00\x00" {
				box.off += 4
			}
			id = r.quickTimeID(box)
		}
		if id != "" {
			return id
		}
	}
	return ""
}

func (r *liveReader) quickTimeID(meta liveBox) string {
	var keys, list liveBox
	for b := range r.boxes(meta) {
		switch b.kind {
		case "keys":
			keys = b
		case "ilst":
			list = b
		}
	}
	// Each ilst item's type is a one-based index into keys.
	data := liveData(r.read(keys.off, keys.end-keys.off))
	data.take(4)
	count := data.number(4)
	for i := int64(1); i <= count; i++ {
		n := data.number(4)
		if n < 8 || n-4 > int64(len(data)) {
			return ""
		}
		key := data.take(int(n) - 4)
		if string(key[:4]) != "mdta" || string(key[4:]) != "com.apple.quicktime.content.identifier" {
			continue
		}
		for item := range r.boxes(list) {
			if int64(binary.BigEndian.Uint32([]byte(item.kind))) != i {
				continue
			}
			for value := range r.boxes(item) {
				// data contains a type indicator, locale, then UTF-8 text.
				if value.kind == "data" && (value.end-value.off == 44 || value.end-value.off == 45) {
					v := r.read(value.off, value.end-value.off)
					if v != nil && binary.BigEndian.Uint32(v) == 1 {
						return liveIdentifier(v[8:])
					}
				}
			}
		}
		return ""
	}
	return ""
}

// Cursor over a bounded metadata table. A failed read exhausts the table.
type liveData []byte

func (b *liveData) take(n int) []byte {
	if n < 0 || n > len(*b) {
		*b = nil
		return nil
	}
	v := (*b)[:n]
	*b = (*b)[n:]
	return v
}

func (b *liveData) number(n int) int64 {
	if n < 0 || n > 8 || n > len(*b) {
		*b = nil
		return -1
	}
	var v int64
	for _, c := range b.take(n) {
		v = v<<8 | int64(c)
	}
	return v
}

func (r *liveReader) heifTIFF(meta, file liveBox) []byte {
	if meta.end-meta.off < 4 {
		return nil
	}
	meta.off += 4 // version and flags
	var info, loc, inline liveBox
	for b := range r.boxes(meta) {
		switch b.kind {
		case "iinf":
			info = b
		case "iloc":
			loc = b
		case "idat":
			inline = b
		}
	}
	id := liveExifItem(r.read(info.off, info.end-info.off))
	if id <= 0 {
		return nil
	}
	return r.heifLocation(r.read(loc.off, loc.end-loc.off), id, file, inline)
}

// Resolve the Exif item by type, never by looking for a byte pattern in
// compressed image data. Item IDs grew from 16 to 32 bits in infe v3.
func liveExifItem(data liveData) int64 {
	header := data.take(4)
	if header == nil {
		return -1
	}
	width := 2
	if header[0] != 0 {
		width = 4
	}
	for count := data.number(width); count > 0; count-- {
		size := data.number(4)
		if size < 8 || size-4 > int64(len(data)) {
			return -1
		}
		item := liveData(data.take(int(size) - 4))
		if string(item.take(4)) != "infe" {
			continue
		}
		flags := item.take(4)
		if flags == nil || (flags[0] != 2 && flags[0] != 3) {
			continue
		}
		id := item.number(2 * int(flags[0]-1))
		if item.number(2) == 0 && string(item.take(4)) == "Exif" {
			return id
		}
	}
	return -1
}

func (r *liveReader) heifLocation(data liveData, id int64, file, inline liveBox) []byte {
	h := data.take(6)
	if h == nil || h[0] > 2 {
		return nil
	}
	offset, length, base, index := int(h[4]>>4), int(h[4]&15), int(h[5]>>4), int(h[5]&15)
	if offset > 8 || length > 8 || base > 8 || index > 8 || length == 0 || (h[0] == 0 && index != 0) {
		return nil
	}
	width := 2
	if h[0] == 2 {
		width = 4
	}
	for count := data.number(width); count > 0; count-- {
		item := data.number(width)
		method := int64(0)
		if h[0] > 0 {
			method = data.number(2)
		}
		ref, start, extents := data.number(2), data.number(base), data.number(2)
		if extents < 0 || extents > int64(len(data)/(index+offset+length)) {
			return nil
		}
		if item != id {
			data.take(int(extents) * (index + offset + length))
			continue
		}
		if ref != 0 || method < 0 || method > 1 || start < 0 {
			return nil
		}
		if method == 1 {
			file = inline
		}
		if start > file.end-file.off {
			return nil
		}
		var exif []byte
		for range extents {
			data.take(index)
			off, n := data.number(offset), data.number(length)
			if off < 0 || n <= 0 || off > file.end-file.off-start || n > file.end-file.off-start-off {
				return nil
			}
			part := r.read(file.off+start+off, n)
			if part == nil {
				return nil
			}
			if exif == nil {
				exif = part
			} else {
				exif = append(exif, part...)
			}
		}
		// The first four bytes locate the TIFF header relative to their end.
		if len(exif) >= 4 {
			skip := binary.BigEndian.Uint32(exif)
			if int64(skip) <= int64(len(exif)-4) {
				return exif[4+skip:]
			}
		}
		return nil
	}
	return nil
}

func (r *liveReader) jpegTIFF(size int64) []byte {
	if size < 2 || string(r.read(0, 2)) != "\xff\xd8" {
		return nil
	}
	for off := int64(2); size-off >= 4; {
		h := r.read(off, 4)
		if h == nil || h[0] != 0xff || h[1] == 0xda || h[1] == 0xd9 {
			break
		}
		if h[1] == 0xff { // marker fill byte
			off++
			continue
		}
		n := int64(binary.BigEndian.Uint16(h[2:]))
		if n < 2 || n > size-off-2 {
			break
		}
		if h[1] == 0xe1 && n >= 8 && string(r.read(off+4, 6)) == "Exif\x00\x00" {
			return r.read(off+10, n-8)
		}
		off += n + 2
	}
	return nil
}

func liveByteOrder(marker []byte) binary.ByteOrder {
	switch string(marker) {
	case "II":
		return binary.LittleEndian
	case "MM":
		return binary.BigEndian
	}
	return nil
}

// Follow just the required IFD entries. Offsets are relative to the start
// of TIFF until entering Apple MakerNote, which has its own base and order.
func liveTag(b []byte, order binary.ByteOrder, off uint32, tag, typ uint16) (n, value uint32) {
	if order == nil || uint64(off)+2 > uint64(len(b)) {
		return 0, 0
	}
	dir := b[off:]
	count := int(order.Uint16(dir))
	if count > (len(dir)-2)/12 {
		return 0, 0
	}
	for dir = dir[2:]; count > 0; count-- {
		if order.Uint16(dir) == tag && order.Uint16(dir[2:]) == typ {
			return order.Uint32(dir[4:]), order.Uint32(dir[8:])
		}
		dir = dir[12:]
	}
	return 0, 0
}

func liveTIFF(b []byte) string {
	if len(b) < 8 {
		return ""
	}
	order := liveByteOrder(b[:2])
	if order == nil || order.Uint16(b[2:]) != 42 {
		return ""
	}
	n, dir := liveTag(b, order, order.Uint32(b[4:]), 0x8769, 4) // ExifIFDPointer
	if n != 1 {
		return ""
	}
	n, off := liveTag(b, order, dir, 0x927c, 7) // MakerNote
	if n < 14 || uint64(off)+uint64(n) > uint64(len(b)) {
		return ""
	}
	note := b[off : off+n]
	if string(note[:10]) != "Apple iOS\x00" {
		return ""
	}
	n, off = liveTag(note, liveByteOrder(note[12:14]), 14, 0x0011, 2)
	if (n != 36 && n != 37) || uint64(off)+uint64(n) > uint64(len(note)) {
		return ""
	}
	return liveIdentifier(note[off : off+n])
}
