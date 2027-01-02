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
	smartYunet = "face_detection_yunet_2023mar.onnx"
	smartSface = "face_recognition_sface_2021dec_int8.onnx"
	smartNano  = "object_detection_nanodet_2022nov.onnx"
	smartClip  = "model_uint8.onnx"
	smartDLL   = "onnxruntime.dll"
)

var smartAssets = map[string]smartAsset{
	smartYunet: {smartYunet, "https://huggingface.co/opencv/face_detection_yunet/resolve/3cc26e7f1014a5ee5d74a42acee58bafc9d0a310/" + smartYunet, "8f2383e4dd3cfbb4553ea8718107fc0423210dc964f9f4280604804ed2552fa4", 232589},
	smartSface: {smartSface, "https://huggingface.co/opencv/face_recognition_sface/resolve/3d7082438a6e4551e840c9b2bb60b71e8da4b524/" + smartSface, "2b0e941e6f16cc048c20aee0c8e31f569118f65d702914540f7bfdc14048d78a", 9896933},
	smartNano:  {smartNano, "https://huggingface.co/opencv/object_detection_nanodet/resolve/5bfd47077350a726ad440dd7bd1e1e35e8ebcfb2/" + smartNano, "4b82da9944b88577175ee23a459dce2e26e6e4be573def65b1055dc2d9720186", 3800954},
	smartClip:  {smartClip, "https://huggingface.co/onnx-community/TinyCLIP-ViT-8M-16-Text-3M-YFCC15M-ONNX/resolve/9463a9c508a344c837ffefe9d724f3827bf2dc79/onnx/" + smartClip, "10921310ddef06557ec1598d1260470a0a4db53f70ffe0deb60b946dcad6d27a", 24281512},
	smartDLL:   {smartDLL, "https://github.com/microsoft/onnxruntime/releases/download/v1.22.0/onnxruntime-win-x64-1.22.0.zip", "579b636403983254346a5c1d80bd28f1519cd1e284cd204f8d4ff41f8d711559", 12418080},
}
var smartFiles = map[string][]string{"faces": {smartDLL, smartYunet, smartSface}, "objects": {smartDLL, smartNano}, "semantic": {smartDLL, smartClip}}

func privateSmartDir(dir string) bool {
	if !filepath.IsAbs(dir) {
		return false
	}
	st, err := os.Lstat(dir)
	return err == nil && st.IsDir() && !isLink(st)
}
func smartReady(dir string) map[string]bool {
	out := map[string]bool{"similar": true, "faces": false, "objects": false, "semantic": false, "places": false}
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
