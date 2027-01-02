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
	smartVisionModel = "clip-vit-b32-vision-uint8.onnx"
	smartTextModel   = "clip-multilingual-text-uint8.onnx"
	smartTextVocab   = "clip-multilingual-vocab.txt"
	smartTextDense   = "clip-multilingual-dense.safetensors"
	smartYunet       = "face_detection_yunet_2023mar.onnx"
	smartAura        = "auraface-v1.onnx"
	smartDLL         = "onnxruntime.dll"
)

var smartAssets = map[string]smartAsset{
	smartVisionModel: {smartVisionModel, "https://huggingface.co/Xenova/clip-vit-base-patch32/resolve/6b7c523703ae26e39be4b03774966f8571c7f523/onnx/vision_model_quantized.onnx", "583fd1110a514667812fee7d684952aaf82a99b959760c8d7dca7e0ab9839299", 89117001},
	smartTextModel:   {smartTextModel, "https://huggingface.co/sentence-transformers/clip-ViT-B-32-multilingual-v1/resolve/58edf8cada9e398793dca955574a48cbb7f18be2/onnx/model_quint8_avx2.onnx", "fbc8fbeaa5237d96bd1bf430057c70d34de8334a463e933a5faa305f6caeed9c", 135377779},
	smartTextVocab:   {smartTextVocab, "https://huggingface.co/sentence-transformers/clip-ViT-B-32-multilingual-v1/resolve/58edf8cada9e398793dca955574a48cbb7f18be2/vocab.txt", "fe0fda7c425b48c516fc8f160d594c8022a0808447475c1a7c6d6479763f310c", 995526},
	smartTextDense:   {smartTextDense, "https://huggingface.co/sentence-transformers/clip-ViT-B-32-multilingual-v1/resolve/58edf8cada9e398793dca955574a48cbb7f18be2/2_Dense/model.safetensors", "d12568dc7300970a4d3dbb49068ad16cd89b99840b74b026f8e48071e9414f74", 1572984},
	smartYunet:       {smartYunet, "https://huggingface.co/opencv/face_detection_yunet/resolve/3cc26e7f1014a5ee5d74a42acee58bafc9d0a310/" + smartYunet, "8f2383e4dd3cfbb4553ea8718107fc0423210dc964f9f4280604804ed2552fa4", 232589},
	smartAura:        {smartAura, "https://huggingface.co/fal/AuraFace-v1/resolve/af6d057c9b0ec4071d4c49c80e3539258798b609/glintr100.onnx", "a7933ea5330113b01c9b60351d8f4c33003f145d8470ac5f0e52ee2effe25c60", 260694151},
	smartDLL:         {smartDLL, "https://github.com/microsoft/onnxruntime/releases/download/v1.22.0/onnxruntime-win-x64-1.22.0.zip", "579b636403983254346a5c1d80bd28f1519cd1e284cd204f8d4ff41f8d711559", 12418080},
}
var smartFiles = map[string][]string{
	"faces":       {smartDLL, smartYunet, smartAura},
	"description": {smartDLL, smartVisionModel, smartTextVocab, smartTextDense, smartTextModel},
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
