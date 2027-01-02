package main

import (
	"bytes"
	"encoding/binary"
	"math"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Shared with the Filestash thumbnail producer. The private API receives
// a handful of normalized fields, never the source buffer or MakerNote.
const exifVersion = 1

type exifPhoto struct {
	Thumb    string   `json:"thumb"`
	Version  int      `json:"version"`
	Taken    string   `json:"taken,omitempty"`
	Camera   string   `json:"camera,omitempty"`
	Lat      *float64 `json:"lat,omitempty"`
	Lon      *float64 `json:"lon,omitempty"`
	Altitude *float64 `json:"altitude,omitempty"`
}

func readPhotoMetadata(data []byte, mime, key string, places bool) exifPhoto {
	p := exifPhoto{Thumb: key, Version: exifVersion}
	r := &liveReader{bytes.NewReader(data), liveReadLimit, liveReadCalls}
	file := liveBox{end: int64(len(data))}
	var tiff []byte
	switch mime {
	case "image/jpeg":
		tiff = r.jpegTIFF(file.end)
	case "image/heic", "image/heif":
		for box := range r.boxes(file) {
			if box.kind == "meta" {
				tiff = r.heifTIFF(box, file)
				break
			}
		}
	case "image/tiff":
		tiff = data[:min(len(data), liveReadLimit)]
	}
	if len(tiff) < 8 {
		return p
	}
	order := liveByteOrder(tiff[:2])
	if order == nil || order.Uint16(tiff[2:]) != 42 {
		return p
	}
	base := order.Uint32(tiff[4:])
	ascii := func(dir uint32, tag uint16) string {
		n, v := liveTag(tiff, order, dir, tag, 2)
		if n == 0 || n > 128 {
			return ""
		}
		var val []byte
		if n <= 4 {
			var buf [4]byte
			order.PutUint32(buf[:], v)
			val = buf[:n]
		} else if uint64(v)+uint64(n) <= uint64(len(tiff)) {
			val = tiff[v : v+n]
		}
		s := strings.TrimSpace(strings.TrimRight(string(val), "\x00"))
		if !exifText(s) {
			return ""
		}
		return s
	}
	makeName, model := ascii(base, 0x010f), ascii(base, 0x0110)
	p.Camera = model
	if !strings.HasPrefix(strings.ToLower(model), strings.ToLower(makeName)) {
		p.Camera = strings.TrimSpace(makeName + " " + model)
	}
	if n, dir := liveTag(tiff, order, base, 0x8769, 4); n == 1 && dir >= 8 {
		s := ascii(dir, 0x9003)
		if t, err := time.Parse("2006:01:02 15:04:05", s); err == nil && t.Year() > 0 {
			// Camera clocks without a recorded zone keep their local time.
			p.Taken = t.Format("2006-01-02T15:04:05")
			if z := ascii(dir, 0x9011); exifZone(z) {
				p.Taken += z
			}
		}
	}
	if !places {
		return p
	}
	n, dir := liveTag(tiff, order, base, 0x8825, 4)
	if n != 1 || dir < 8 {
		return p
	}
	rationals := func(tag uint16, count uint32) []float64 {
		n, v := liveTag(tiff, order, dir, tag, 5)
		if n != count || uint64(v)+uint64(n)*8 > uint64(len(tiff)) {
			return nil
		}
		values := make([]float64, n)
		for i := range values {
			num, den := order.Uint32(tiff[v:]), order.Uint32(tiff[v+4:])
			if den == 0 {
				return nil
			}
			values[i] = float64(num) / float64(den)
			v += 8
		}
		return values
	}
	coord := func(tag uint16, positive, negative string, max float64) *float64 {
		ref := ascii(dir, tag)
		dms := rationals(tag+1, 3)
		if dms == nil || (ref != positive && ref != negative) || dms[1] >= 60 || dms[2] >= 60 {
			return nil
		}
		value := dms[0] + dms[1]/60 + dms[2]/3600
		if value > max {
			return nil
		}
		if ref == negative {
			value = -value
		}
		return &value
	}
	x, y := coord(1, "N", "S", 90), coord(3, "E", "W", 180)
	if x == nil || y == nil {
		return p
	}
	p.Lat, p.Lon = x, y
	if alt := rationals(6, 1); alt != nil && alt[0] <= 100000 {
		if n, ref := liveTag(tiff, order, dir, 5, 1); n == 1 {
			if order == binary.BigEndian {
				ref >>= 24
			}
			switch byte(ref) {
			case 0:
				p.Altitude = &alt[0]
			case 1:
				alt[0] = -alt[0]
				p.Altitude = &alt[0]
			}
		}
	}
	return p
}

func exifText(s string) bool {
	if !utf8.ValidString(s) {
		return false
	}
	for _, r := range s {
		if !unicode.IsPrint(r) {
			return false
		}
	}
	return true
}

func exifZone(s string) bool {
	if len(s) != 6 || (s[0] != '+' && s[0] != '-') || s[3] != ':' {
		return false
	}
	for _, i := range []int{1, 2, 4, 5} {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return s[4:6] < "60" && (s[1:3] < "14" || (s[1:3] == "14" && s[4:6] == "00"))
}

func (p exifPhoto) valid() bool {
	if p.Version != exifVersion || len(p.Camera) > 257 || !exifText(p.Camera) {
		return false
	}
	if p.Taken != "" {
		if len(p.Taken) != 19 && (len(p.Taken) != 25 || !exifZone(p.Taken[19:])) {
			return false
		}
		t, err := time.Parse("2006-01-02T15:04:05", p.Taken[:19])
		if err != nil || t.Year() == 0 {
			return false
		}
	}
	if p.Lat == nil || p.Lon == nil {
		return p.Lat == nil && p.Lon == nil && p.Altitude == nil
	}
	return math.Abs(*p.Lat) <= 90 && math.Abs(*p.Lon) <= 180 && (p.Altitude == nil || math.Abs(*p.Altitude) <= 100000)
}
