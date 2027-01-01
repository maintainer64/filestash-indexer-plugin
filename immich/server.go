package main

import (
	"bytes"
	"context"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

type viewServer struct {
	db           Library
	uploads      *uploadStore
	recentUpload time.Time
	auth         *authStore
	origins      map[string]string
	mu           sync.Mutex
	loaded       time.Time
	items        []Asset
	lookup       map[string]int
}

func reject(w http.ResponseWriter, code int) {
	respond(w, code, map[string]any{"statusCode": code, "message": http.StatusText(code), "error": http.StatusText(code)})
}
func (v *viewServer) snapshot(ctx context.Context, id string) ([]Asset, Asset, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	// No background scan. The cache is only an ID-to-path lookup. The library
	// independently revalidates each file's scope and stamp before opening it.
	if time.Since(v.loaded) > time.Minute || (time.Since(v.recentUpload) < time.Minute && time.Since(v.loaded) > 5*time.Second) {
		items, err := v.db.List(ctx)
		if err != nil {
			return nil, Asset{}, err
		}
		ids := make(map[string]int, len(items))
		for i := range items {
			ids[items[i].ID] = i
		}
		if v.uploads != nil {
			if err := v.uploads.decorate(ctx, items, ids); err != nil {
				return nil, Asset{}, err
			}
		}
		v.lookup = ids
		v.items = items
		v.loaded = time.Now()
	}
	if i, ok := v.lookup[id]; ok {
		return v.items, v.items[i], nil
	}
	return v.items, Asset{}, nil
}
func allowed(method, path string) bool {
	switch method {
	case "GET", "HEAD":
		return true
	case "POST":
		switch path {
		case "/api/oauth/authorize", "/api/oauth/callback", "/api/auth/validateToken", "/api/auth/logout", "/api/sync/ack", "/api/sync/stream", "/api/search/metadata":
			return true
		}
	case "DELETE":
		return path == "/api/sync/ack"
	}
	return false
}
func (v *viewServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'")
	// Use only configured origins, even when a proxy sends an arbitrary Host.
	origin := v.origins[strings.ToLower(r.Host)]
	if origin == "" || len(r.Header.Values("X-Forwarded-Proto")) != 1 || r.Header.Get("X-Forwarded-Proto") != "https" {
		reject(w, 403)
		return
	}
	path := r.URL.Path
	var cfg pluginSettings
	if v.uploads != nil {
		cfg = *v.uploads.settings.Load()
		if !cfg.Enabled {
			reject(w, 503)
			return
		}
	}
	upload := r.Method == http.MethodPost && path == "/api/assets" && cfg.Uploads
	if !upload && !allowed(r.Method, path) {
		reject(w, 405)
		return
	}
	if !upload {
		r.Body = http.MaxBytesReader(w, r.Body, 1024*1024)
	}
	if path == "/" {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		if r.Method == http.MethodHead {
			return
		}
		w.Write([]byte("Open " + origin + " in the Immich app and sign in with OpenID Connect.\n"))
		return
	}
	if cfg.Uploads && path == "/api/server/media-types" && (r.Method == "GET" || r.Method == "HEAD") {
		mobileResponse(w, r, map[string][]string{"image": uploadImages, "video": uploadVideos, "sidecar": {}})
		return
	}
	if publicMobile(w, r, origin) {
		return
	}
	if r.Method == "POST" {
		switch path {
		case "/api/oauth/authorize":
			v.auth.start(w, r)
			return
		case "/api/oauth/callback":
			v.auth.finish(w, r)
			return
		}
	}
	logout := path == "/api/auth/logout" && r.Method == "POST"
	s := v.auth.lookup(r, logout)
	if s == nil {
		reject(w, 401)
		return
	}
	if upload {
		v.upload(w, r, s, cfg.Revision, origin)
		return
	}
	if logout {
		cookies(w, "", -1)
		respond(w, 200, map[string]any{"successful": true, "redirectUri": origin})
		return
	}
	if path == "/api/sync/ack" {
		s.sync.handle(w, r, nil, s.u)
		return
	}
	var items []Asset
	if r.Method == http.MethodPost && (path == "/api/sync/stream" || path == "/api/search/metadata") || path == "/api/assets/statistics" {
		var err error
		items, _, err = v.snapshot(r.Context(), "")
		if err != nil {
			reject(w, 503)
			return
		}
		if path == "/api/sync/stream" {
			s.sync.handle(w, r, items, s.u)
			return
		}
	}
	if privateMobile(w, r, items, s.u) {
		return
	}
	// Preserve HEAD through ServeContent. Treating a metadata probe as
	// GET would read the entire video even if the transport drops the body.
	if (r.Method == http.MethodGet || r.Method == http.MethodHead) && strings.HasPrefix(path, "/api/assets/") {
		id, op, _ := strings.Cut(strings.TrimPrefix(path, "/api/assets/"), "/")
		if len(id) != 36 {
			reject(w, 404)
			return
		}
		_, a, err := v.snapshot(r.Context(), id)
		if err != nil {
			reject(w, 503)
			return
		}
		if a.ID == "" && op == "" && v.uploads != nil && livePhotoID.MatchString(id) && v.uploads.inScope(r.Context()) == nil {
			a, _ = v.uploads.receipt(s.u.ID, id, "")
		}
		if a.ID == "" {
			reject(w, 404)
			return
		}
		switch op {
		case "":
			mobileResponse(w, r, assetDTO(a, s.u))
			return
		case "thumbnail":
			b, err := v.db.Thumbnail(r.Context(), a)
			if err != nil {
				reject(w, 404)
				return
			}
			w.Header().Set("Content-Type", "image/jpeg")
			http.ServeContent(w, r, "thumbnail.jpg", a.Modified, bytes.NewReader(b))
			return
		case "original", "video/playback":
			if op == "video/playback" && a.Kind != "VIDEO" {
				reject(w, 404)
				return
			}
			f, err := v.db.Original(r.Context(), a)
			if err != nil {
				reject(w, 404)
				return
			}
			defer f.Close()
			w.Header().Set("Content-Type", mediaType(a))
			http.ServeContent(w, r, a.Name, a.Modified, f)
			return
		}
	}
	reject(w, 404)
}
func mediaType(a Asset) string {
	switch strings.ToLower(filepath.Ext(a.Name)) {
	case ".jpeg", ".jpg", ".jpe":
		return "image/jpeg"
	case ".heic":
		return "image/heic"
	case ".heif":
		return "image/heif"
	case ".png":
		return "image/png"
	case ".webp":
		return "image/webp"
	case ".gif":
		return "image/gif"
	case ".tif", ".tiff":
		return "image/tiff"
	case ".avif":
		return "image/avif"
	case ".mov", ".qt":
		return "video/quicktime"
	case ".mp4", ".m4v":
		return "video/mp4"
	case ".webm":
		return "video/webm"
	case ".mkv":
		return "video/x-matroska"
	case ".avi":
		return "video/x-msvideo"
	case ".3gp":
		return "video/3gpp"
	}
	return "application/octet-stream"
}
