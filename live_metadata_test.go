package main

import (
	"bytes"
	"encoding/binary"
	"io"
	"strings"
	"testing"
)

const liveTestID = "09DCD9AD-1234-4BAC-A037-B32BCE92E089"

func liveTestBox(kind string, fields ...[]byte) []byte {
	payload := bytes.Join(fields, nil)
	b := binary.BigEndian.AppendUint32(nil, uint32(8+len(payload)))
	return append(append(b, kind...), payload...)
}

func liveTestMOV(id string) []byte {
	keys := liveTestBox("keys", []byte{0, 0, 0, 0, 0, 0, 0, 2},
		liveTestBox("mdta", []byte("com.apple.quicktime.model")),
		liveTestBox("mdta", []byte("com.apple.quicktime.content.identifier")))
	text := func(s string) []byte {
		return liveTestBox("data", []byte{0, 0, 0, 1, 0, 0, 0, 0}, []byte(s))
	}
	items := liveTestBox("ilst",
		liveTestBox("\x00\x00\x00\x01", text("aaaaaaaa-aaaa-aaaa-aaaa-aaaaaaaaaaaa")),
		liveTestBox("\x00\x00\x00\x02", text(id)))
	handler := liveTestBox("hdlr", make([]byte, 8), []byte("mdta"))
	return liveTestBox("moov", liveTestBox("meta", handler, keys, items))
}

func liveTestTIFF(id string, order binary.AppendByteOrder) []byte {
	// TIFF IFD0 -> Exif IFD -> Apple MakerNote. The latter is always
	// big-endian here, regardless of the outer TIFF order.
	note := []byte("Apple iOS\x00\x00\x01MM")
	note = append(note, 0, 1, 0, 17, 0, 2)
	note = binary.BigEndian.AppendUint32(note, uint32(len(id)+1))
	note = append(note, 0, 0, 0, 32, 0, 0, 0, 0)
	note = append(append(note, id...), 0)

	b := []byte("II")
	if order == binary.BigEndian {
		b = []byte("MM")
	}
	b = order.AppendUint16(b, 42)
	b = order.AppendUint32(b, 8)
	ifd := func(tag, typ uint16, n, off uint32) {
		b = order.AppendUint16(b, 1)
		b = order.AppendUint16(b, tag)
		b = order.AppendUint16(b, typ)
		b = order.AppendUint32(b, n)
		b = order.AppendUint32(b, off)
		b = order.AppendUint32(b, 0)
	}
	ifd(0x8769, 4, 1, 26)
	ifd(0x927c, 7, uint32(len(note)), 44)
	return append(b, note...)
}

func liveTestJPEG(id string) []byte {
	exif := append([]byte("Exif\x00\x00"), liveTestTIFF(id, binary.LittleEndian)...)
	b := []byte{0xff, 0xd8, 0xff, 0xe0, 0, 2, 0xff, 0xe1, 0, 5, 'x', 'm', 'p', 0xff, 0xe1}
	b = binary.BigEndian.AppendUint16(b, uint16(len(exif)+2))
	return append(append(b, exif...), 0xff, 0xd9)
}

func liveTestHEIC(id string) []byte {
	exif := append([]byte("\x00\x00\x00\x06Exif\x00\x00"), liveTestTIFF(id, binary.BigEndian)...)
	ftyp := liveTestBox("ftyp", []byte("heic\x00\x00\x00\x00heic"))
	info := liveTestBox("iinf", []byte{0, 0, 0, 0, 0, 2},
		liveTestBox("infe", []byte{2, 0, 0, 0, 0, 1, 0, 0}, []byte("hvc1\x00")),
		liveTestBox("infe", []byte{2, 0, 0, 0, 0, 9, 0, 0}, []byte("Exif\x00")))
	loc := []byte{0, 0, 0, 0, 0x44, 0x40, 0, 2}
	loc = append(loc, 0, 1, 0, 0, 0, 0, 0, 0, 0, 1)
	loc = binary.BigEndian.AppendUint32(loc, uint32(len(ftyp)+8))
	loc = binary.BigEndian.AppendUint32(loc, 4)
	loc = append(loc, 0, 9, 0, 0)
	loc = binary.BigEndian.AppendUint32(loc, uint32(len(ftyp)+8))
	loc = append(loc, 0, 1, 0, 0, 0, 4)
	loc = binary.BigEndian.AppendUint32(loc, uint32(len(exif)))
	return bytes.Join([][]byte{ftyp, liveTestBox("mdat", []byte("tile"), exif),
		liveTestBox("meta", make([]byte, 4), liveTestBox("iloc", loc), info)}, nil)
}

func liveTestInlineHEIF(id string) []byte {
	exif := append(make([]byte, 4), liveTestTIFF(id, binary.LittleEndian)...)
	info := liveTestBox("iinf", []byte{1, 0, 0, 0, 0, 0, 0, 1},
		liveTestBox("infe", []byte{3, 0, 0, 0, 0, 2, 0, 9, 0, 0}, []byte("Exif\x00")))
	// v2 iloc, 32-bit item ID, two extents in idat separated by padding.
	loc := []byte{2, 0, 0, 0, 0x44, 4, 0, 0, 0, 1, 0, 2, 0, 9, 0, 1, 0, 0, 0, 2}
	loc = append(loc, 0, 0, 0, 1, 0, 0, 0, 0, 0, 0, 0, 32)
	loc = append(loc, 0, 0, 0, 2, 0, 0, 0, 35)
	loc = binary.BigEndian.AppendUint32(loc, uint32(len(exif)-32))
	data := liveTestBox("idat", exif[:32], []byte("gap"), exif[32:])
	return liveTestBox("meta", make([]byte, 4), info, liveTestBox("iloc", loc), data)
}

func TestLiveContentID(t *testing.T) {
	mov := liveTestMOV(liveTestID)
	iso := liveTestBox("moov", liveTestBox("udta", liveTestBox("meta", make([]byte, 4), mov[16:])))
	for ext, data := range map[string][]byte{
		".MOV": mov, ".mov": iso, ".HEIC": liveTestHEIC(liveTestID),
		".heif": liveTestInlineHEIF(liveTestID), ".JpG": liveTestJPEG(liveTestID),
		".jpeg": liveTestJPEG(liveTestID), ".jfif": liveTestJPEG(liveTestID),
	} {
		t.Run(ext, func(t *testing.T) {
			got := liveContentID(bytes.NewReader(data), int64(len(data)), ext)
			if got != strings.ToLower(liveTestID) {
				t.Fatalf("got %q", got)
			}
			for n := 0; n < len(data)-2; n++ {
				if got := liveContentID(bytes.NewReader(data), int64(n), ext); got != "" {
					t.Fatalf("truncated at %d, got %q", n, got)
				}
			}
		})
	}
}

func TestLiveContentIDRejectsUnrelatedMetadata(t *testing.T) {
	mov := liveTestMOV(liveTestID)
	jpeg := liveTestJPEG(liveTestID)
	heic := liveTestHEIC(liveTestID)
	corruptLocation := func(offset int, value byte) []byte {
		b := bytes.Clone(heic)
		b[bytes.Index(b, []byte("iloc"))+4+offset] = value
		return b
	}
	for _, tc := range []struct {
		name, ext string
		data      []byte
	}{
		{"unsupported", ".png", jpeg},
		{"wrong container", ".heic", mov},
		{"image unique ID", ".jpg", bytes.Replace(jpeg, []byte{0, 17, 0, 2}, []byte{0, 21, 0, 2}, 1)},
		{"other maker", ".jpg", bytes.Replace(jpeg, []byte("Apple iOS"), []byte("Other OEM"), 1)},
		{"after SOS", ".jpg", append([]byte{0xff, 0xd8, 0xff, 0xda}, jpeg...)},
		{"bad UUID", ".heic", liveTestHEIC("z" + liveTestID[1:])},
		{"null UUID", ".mov", liveTestMOV("00000000-0000-0000-0000-000000000000")},
		{"wrong namespace", ".mov", bytes.ReplaceAll(mov, []byte("mdta"), []byte("abcd"))},
		{"unrelated key", ".mov", bytes.ReplaceAll(mov, []byte("content."), []byte("another."))},
		{"track metadata", ".mov", liveTestBox("moov", liveTestBox("trak", mov[8:]))},
		{"in mdat", ".mov", liveTestBox("mdat", mov)},
		{"non-Exif item", ".heic", bytes.ReplaceAll(heic, []byte("Exif"), []byte("mime"))},
		{"invalid iloc widths", ".heic", corruptLocation(4, 0xff)},
		{"external data reference", ".heic", corruptLocation(29, 1)},
		{"missing extent", ".heic", corruptLocation(35, 2)},
		{"offset past EOF", ".heic", corruptLocation(36, 0xff)},
		{"length past EOF", ".heic", corruptLocation(40, 0xff)},
		{"overflowing TIFF offset", ".jpg", bytes.Replace(jpeg, []byte{42, 0, 8, 0, 0, 0}, []byte{42, 0, 255, 255, 255, 255}, 1)},
		{"overflowing atom", ".mov", append([]byte("\x00\x00\x00\x01free"), bytes.Repeat([]byte{0xff}, 8)...)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := liveContentID(bytes.NewReader(tc.data), int64(len(tc.data)), tc.ext); got != "" {
				t.Fatalf("unexpected identifier %q", got)
			}
		})
	}
}

type liveTestReader struct {
	header, tail []byte
	offset       int64
	bytes, calls int
}

func (r *liveTestReader) ReadAt(p []byte, off int64) (int, error) {
	r.bytes += len(p)
	r.calls++
	if off >= r.offset {
		return bytes.NewReader(r.tail).ReadAt(p, off-r.offset)
	}
	if off+int64(len(p)) > int64(len(r.header)) {
		panic("unexpected media payload read")
	}
	return bytes.NewReader(r.header).ReadAt(p, off)
}

func TestLiveContentIDReadLimits(t *testing.T) {
	const size = 12 << 30
	reader := &liveTestReader{
		header: binary.BigEndian.AppendUint64([]byte("\x00\x00\x00\x01mdat"), size),
		tail:   liveTestMOV(liveTestID), offset: size,
	}
	if got := liveContentID(reader, size+int64(len(reader.tail)), ".mov"); got != strings.ToLower(liveTestID) {
		t.Fatalf("identifier after 12 GiB mdat = %q", got)
	}
	empty := bytes.Repeat(liveTestBox("free"), liveReadCalls*10)
	huge := liveTestBox("moov", liveTestBox("meta", liveTestBox("keys", make([]byte, liveReadLimit+1))))
	for _, data := range [][]byte{empty, huge} {
		reader := &liveTestReader{tail: data}
		if id := liveContentID(reader, int64(len(data)), ".mov"); id != "" || reader.calls > liveReadCalls || reader.bytes > liveReadLimit {
			t.Fatalf("id %q, %d reads, %d bytes", id, reader.calls, reader.bytes)
		}
	}
	// A file may have been truncated since it was statted.
	short := reader.tail[:len(reader.tail)-1]
	if got := liveContentID(bytes.NewReader(short), int64(len(reader.tail)), ".mov"); got != "" {
		t.Fatalf("short read, got %q", got)
	}
}

func FuzzLiveContentID(f *testing.F) {
	f.Add(liveTestMOV(liveTestID))
	f.Add(liveTestJPEG(liveTestID))
	f.Add(liveTestHEIC(liveTestID))
	f.Add(liveTestInlineHEIF(liveTestID))
	f.Fuzz(func(t *testing.T, data []byte) {
		for _, ext := range []string{".mov", ".heic", ".jpeg"} {
			r := io.NewSectionReader(bytes.NewReader(data), 0, int64(len(data)))
			id := liveContentID(r, r.Size(), ext)
			if id != "" && (!liveUUID.MatchString(id) || strings.ToLower(id) != id) {
				t.Fatalf("invalid identifier %q", id)
			}
		}
	})
}
