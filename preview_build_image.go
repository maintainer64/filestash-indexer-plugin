package main

import (
	"bytes"
	"crypto/sha256"
	"image"
	"image/draw"
	_ "image/gif"
	"image/jpeg"
	_ "image/png"
)

// Probe dimensions before decoding. Decode reads only the first GIF frame.
// Never forward source metadata or compressed bytes to MCP clients.
func encodePreview(data []byte, mime, key string) []byte {
	if len(data) == 0 || len(data) > previewInputLimit {
		return nil
	}
	cfg, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil || "image/"+format != mime || cfg.Width < 1 || cfg.Height < 1 ||
		cfg.Width > 16384 || cfg.Height > 16384 || cfg.Width*cfg.Height > 16_000_000 {
		return nil
	}
	src, decoded, err := image.Decode(bytes.NewReader(data))
	if err != nil || decoded != format || src.Bounds().Empty() || !src.Bounds().In(image.Rect(0, 0, cfg.Width, cfg.Height)) {
		return nil
	}
	// Composite transparency on white, retaining the GIF canvas and offsets.
	canvas := image.NewRGBA(image.Rect(0, 0, cfg.Width, cfg.Height))
	draw.Draw(canvas, canvas.Bounds(), image.White, image.Point{}, draw.Src)
	draw.Draw(canvas, src.Bounds(), src, src.Bounds().Min, draw.Over)
	var buf bytes.Buffer
	if jpeg.Encode(&buf, shrinkPreview(canvas), &jpeg.Options{Quality: 85}) != nil || buf.Len() > 1<<20 {
		return nil
	}
	hash := sha256.New()
	hash.Write([]byte(key))
	hash.Write(buf.Bytes())
	return append(hash.Sum(nil), buf.Bytes()...)
}

// Average each source rectangle once. Small images keep their native size.
func shrinkPreview(src *image.RGBA) *image.RGBA {
	w, h := src.Bounds().Dx(), src.Bounds().Dy()
	long := max(w, h)
	if long <= 400 {
		return src
	}
	width, height := max(1, (w*400+long/2)/long), max(1, (h*400+long/2)/long)
	dst := image.NewRGBA(image.Rect(0, 0, width, height))
	for y := 0; y < height; y++ {
		top, bottom := y*h/height, (y+1)*h/height
		for x := 0; x < width; x++ {
			left, right := x*w/width, (x+1)*w/width
			var r, g, b int
			for row := top; row < bottom; row++ {
				pixels := src.Pix[row*src.Stride+left*4 : row*src.Stride+right*4]
				for len(pixels) > 0 {
					r += int(pixels[0])
					g += int(pixels[1])
					b += int(pixels[2])
					pixels = pixels[4:]
				}
			}
			n := (right - left) * (bottom - top)
			p := dst.Pix[y*dst.Stride+x*4:]
			p[0], p[1], p[2], p[3] = byte(r/n), byte(g/n), byte(b/n), 255
		}
	}
	return dst
}
