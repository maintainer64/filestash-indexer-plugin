package main

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"time"
)

type smartAsset struct {
	name, url, digest string
	size              int64
}

const (
	smartVisionModel = "siglip2-b16-224-vision-u8.onnx"
	smartTextModel   = "siglip2-b16-224-text-i8.onnx"
	smartTextVocab   = "siglip2-tokenizer.model"
	smartDetect      = "buffalo-l-det.onnx"
	smartRecognize   = "buffalo-l-rec.onnx"
	smartDLL         = "onnxruntime.dll"
)

var smartAssets = map[string]smartAsset{
	smartVisionModel: {smartVisionModel, "https://huggingface.co/onnx-community/siglip2-base-patch16-224-ONNX/resolve/dedd1e35000301332db9d8d769b3c0f9d5af72ad/onnx/vision_model_uint8.onnx", "5f2b401c1a4fc095702a5d45348e17ad46c4f87064085365b43c6e8eaa5c0070", 94553333},
	smartTextModel:   {smartTextModel, "https://huggingface.co/onnx-community/siglip2-base-patch16-224-ONNX/resolve/dedd1e35000301332db9d8d769b3c0f9d5af72ad/onnx/text_model_int8.onnx", "3a0603d3a00c05a80a6ded4743c16aaac7b1e62cdcc7e362e7ce418659b96400", 283438275},
	smartTextVocab:   {smartTextVocab, "https://huggingface.co/onnx-community/siglip2-base-patch16-224-ONNX/resolve/dedd1e35000301332db9d8d769b3c0f9d5af72ad/tokenizer.model", "61a7b147390c64585d6c3543dd6fc636906c9af3865a5548f27f31aee1d4c8e2", 4241003},
	smartDetect:      {smartDetect, "https://huggingface.co/immich-app/buffalo_l/resolve/d09715916a0778919a770c343533641e250b8699/detection/model.onnx", "5838f7fe053675b1c7a08b633df49e7af5495cee0493c7dcf6697200b85b5b91", 16923827},
	smartRecognize:   {smartRecognize, "https://huggingface.co/immich-app/buffalo_l/resolve/d09715916a0778919a770c343533641e250b8699/recognition/model.onnx", "4c06341c33c2ca1f86781dab0e829f88ad5b64be9fba56e56bc9ebdefc619e43", 174383860},
	smartDLL:         {smartDLL, "https://github.com/microsoft/onnxruntime/releases/download/v1.22.0/onnxruntime-win-x64-1.22.0.zip", "579b636403983254346a5c1d80bd28f1519cd1e284cd204f8d4ff41f8d711559", 12418080},
}
var smartFiles = map[string][]string{
	"faces":       {smartDLL, smartDetect, smartRecognize},
	"description": {smartDLL, smartVisionModel, smartTextVocab, smartTextModel},
}

func privateSmartDir(dir string) bool {
	if !filepath.IsAbs(dir) {
		return false
	}
	st, err := os.Lstat(dir)
	return err == nil && st.IsDir() && !isLink(st)
}
func smartReady(dir string) map[string]bool {
	out := map[string]bool{"similar": true, "faces": false, "description": false, "places": false}
	if !privateSmartDir(dir) {
		return out
	}
	if st, err := os.Lstat(filepath.Join(dir, citiesName)); err == nil && st.Mode().IsRegular() && !isLink(st) {
		out["places"] = true
	}
	if runtime.GOOS != "windows" || runtime.GOARCH != "amd64" {
		return out
	}
	for m, files := range smartFiles {
		good := true
		for _, name := range files {
			st, err := os.Lstat(filepath.Join(dir, name))
			if err != nil || isLink(st) || !st.Mode().IsRegular() || st.Size() != smartAssets[name].size {
				good = false
				break
			}
		}
		out[m] = good
	}
	return out
}

func (a smartAsset) check(r io.Reader) error {
	hash := sha256.New()
	n, err := io.Copy(hash, io.LimitReader(r, a.size+1))
	if err != nil || n != a.size || hex.EncodeToString(hash.Sum(nil)) != a.digest {
		return fmt.Errorf("invalid %s checksum", a.name)
	}
	return nil
}
func (a smartAsset) verify(dir string) error {
	if !privateSmartDir(dir) {
		return errors.New("invalid model directory")
	}
	p := filepath.Join(dir, a.name)
	s, err := os.Lstat(p)
	if err != nil {
		return err
	}
	if isLink(s) || !s.Mode().IsRegular() {
		return errors.New("unsafe model")
	}
	f, err := os.Open(p)
	if err != nil {
		return err
	}
	defer f.Close()
	return a.check(f)
}

// All sources and filenames are compiled in. Never replace an existing binary,
// extract arbitrary archive members, or trust a digest supplied over HTTP.
func (a smartAsset) install(ctx context.Context, dir string) error {
	if err := a.verify(dir); !errors.Is(err, os.ErrNotExist) {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, a.url, nil)
	if err != nil {
		return err
	}
	client := http.Client{Timeout: 4 * time.Minute, CheckRedirect: func(r *http.Request, via []*http.Request) error {
		if r.URL.Scheme != "https" || len(via) > 6 {
			return errors.New("download redirect refused")
		}
		return nil
	}}
	res, err := client.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return fmt.Errorf("download HTTP %d", res.StatusCode)
	}
	var source io.Reader = res.Body
	if a.name == smartDLL {
		z, err := os.CreateTemp(dir, ".ort-*")
		if err != nil {
			return err
		}
		defer os.Remove(z.Name())
		defer z.Close()
		const limit = 80 << 20
		n, err := io.Copy(z, io.LimitReader(source, limit+1))
		if err != nil || n > limit {
			return errors.New("invalid runtime archive")
		}
		zr, err := zip.NewReader(z, n)
		if err != nil {
			return err
		}
		src, err := zr.Open("onnxruntime-win-x64-1.22.0/lib/onnxruntime.dll")
		if err != nil {
			return err
		}
		defer src.Close()
		source = src
	}
	tmp, err := os.CreateTemp(dir, ".smart-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	err = a.check(io.TeeReader(source, tmp))
	if e := tmp.Close(); err == nil {
		err = e
	}
	if err != nil {
		return err
	}
	return os.Link(tmp.Name(), filepath.Join(dir, a.name))
}

func (c *catalog) installSmart(m string) error {
	files, ok := smartFiles[m]
	if m != "places" && (!ok || runtime.GOOS != "windows" || runtime.GOARCH != "amd64") {
		return badQuery
	}
	s := &c.smart
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ctx == nil || s.installing != "" {
		return errors.New("busy")
	}
	if err := os.Mkdir(c.smartDir, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	if !privateSmartDir(c.smartDir) {
		return badQuery
	}
	s.installing = m
	s.failure = ""
	ctx := s.ctx
	s.wg.Go(func() {
		var err error
		if m == "places" {
			err = installCities(ctx, c.smartDir)
			if err == nil {
				c.fillExifCities(ctx)
			}
		} else {
			for _, name := range files {
				if err = smartAssets[name].install(ctx, c.smartDir); err != nil {
					break
				}
			}
		}
		s.mu.Lock()
		s.installing = ""
		if err != nil {
			s.failure = m + ": download or validation failed"
		}
		s.mu.Unlock()
		wake(s.wake)
	})
	return nil
}
