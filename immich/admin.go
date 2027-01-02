package main

import (
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"
)

const adminListen = "127.0.0.1:8340"

type pluginSettings struct {
	Enabled  bool   `json:"enabled"`
	Uploads  bool   `json:"uploads"`
	Folder   string `json:"folder"`
	Layout   string `json:"layout"`
	Revision int64  `json:"revision"`
}

func (cfg pluginSettings) valid() bool {
	if cfg.Revision < 1 || cfg.Uploads && !cfg.Enabled || cfg.Layout != "month" && cfg.Layout != "quarter" {
		return false
	}
	if cfg.Folder == uploadDir {
		return true
	}
	extra, ok := strings.CutPrefix(cfg.Folder, uploadDir+"/")
	return ok && uploadNameOK(extra) && utf8.RuneCountInString(extra) <= 48 && catalogPath(extra)
}

func (s *uploadStore) loadSettings() error {
	_, err := s.db.Exec(`CREATE TABLE IF NOT EXISTS plugin_settings(
        id INTEGER PRIMARY KEY CHECK (id=1), enabled INTEGER NOT NULL, uploads INTEGER NOT NULL,
        folder TEXT NOT NULL, layout TEXT NOT NULL, revision INTEGER NOT NULL);
        INSERT OR IGNORE INTO plugin_settings VALUES(1,1,0,'Immich','quarter',1);`)
	if err != nil {
		return err
	}
	var cfg pluginSettings
	err = s.db.QueryRow("SELECT enabled,uploads,folder,layout,revision FROM plugin_settings WHERE id=1").
		Scan(&cfg.Enabled, &cfg.Uploads, &cfg.Folder, &cfg.Layout, &cfg.Revision)
	if err != nil {
		return err
	}
	if !cfg.valid() {
		return errors.New("invalid Immich settings")
	}
	s.settings.Store(&cfg)
	return nil
}

// Configuration updates and final renames are serialized. A transfer started
// under old settings cannot commit after an administrator changes the mode.
func (s *uploadStore) saveSettings(cfg pluginSettings) (pluginSettings, int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !cfg.valid() {
		return pluginSettings{}, 400
	}
	if cfg.Revision != s.settings.Load().Revision {
		return pluginSettings{}, 409
	}
	if cfg.Uploads && cfg.Folder != uploadDir {
		name := filepath.Join(s.catalog.root.Name(), filepath.FromSlash(cfg.Folder))
		if _, err := os.Lstat(name); err == nil {
			d, err := catalogDir(name)
			if err != nil {
				return pluginSettings{}, 400
			}
			d.Close()
		} else if !errors.Is(err, os.ErrNotExist) {
			return pluginSettings{}, 400
		}
	}
	res, err := s.db.Exec(`UPDATE plugin_settings SET enabled=?,uploads=?,folder=?,layout=?,revision=revision+1
                         WHERE id=1 AND revision=?`, cfg.Enabled, cfg.Uploads, cfg.Folder, cfg.Layout, cfg.Revision)
	if err != nil {
		return pluginSettings{}, 503
	}
	if n, e := res.RowsAffected(); e != nil || n != 1 {
		return pluginSettings{}, 409
	}
	cfg.Revision++
	s.settings.Store(&cfg)
	return cfg, 200
}

func readAdminToken(file string) (string, error) {
	st, err := os.Lstat(file)
	if err != nil || !st.Mode().IsRegular() || catalogLink(st) || st.Size() > 256 {
		return "", os.ErrInvalid
	}
	f, err := os.Open(file)
	if err != nil {
		return "", err
	}
	defer f.Close()
	return readTokenContents(f)
}

func readTokenContents(f *os.File) (string, error) {
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() || catalogLink(st) || st.Size() > 256 {
		return "", os.ErrInvalid
	}
	b, err := io.ReadAll(io.LimitReader(f, 257))
	key := strings.TrimSpace(string(b))
	if err != nil || len(b) > 256 || len(key) < 32 || strings.ContainsAny(key, " \r\n\t") {
		return "", os.ErrInvalid
	}
	return key, nil
}

// The web client only talks to Filestash AdminOnly. Keep this second listener
// outside the reverse proxy. It denies all cookies, including Immich sessions.
func (v *viewServer) adminHandler(key string) http.Handler {
	s := v.uploads
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		ip, _, err := net.SplitHostPort(r.RemoteAddr)
		pairs := r.URL.Path == "/v1/admin/live-pairs"
		if err != nil || !net.ParseIP(ip).IsLoopback() || r.Host != adminListen ||
			(!pairs && r.URL.Path != "/v1/admin/immich") || r.URL.RawQuery != "" || r.Header.Get("Origin") != "" ||
			r.Header.Get("Cookie") != "" || r.Header.Get("X-Forwarded-For") != "" ||
			len(r.Header.Values("Authorization")) != 1 || len(key) < 32 ||
			subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+key)) != 1 {
			reject(w, 403)
			return
		}
		if pairs {
			if r.Method != http.MethodGet {
				reject(w, 405)
				return
			}
			snapshot, err := v.snapshot(r.Context(), "")
			if err != nil {
				reject(w, 503)
				return
			}
			respond(w, 200, snapshot.receiptPairs)
			return
		}
		switch r.Method {
		case http.MethodGet:
			respond(w, 200, s.settings.Load())
		case http.MethodPost:
			if mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || mt != "application/json" {
				reject(w, 415)
				return
			}
			dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 2048))
			dec.DisallowUnknownFields()
			var req struct {
				Enabled  *bool  `json:"enabled"`
				Uploads  *bool  `json:"uploads"`
				Folder   string `json:"folder"`
				Layout   string `json:"layout"`
				Revision int64  `json:"revision"`
			}
			if dec.Decode(&req) != nil || dec.Decode(new(any)) != io.EOF || req.Enabled == nil || req.Uploads == nil {
				reject(w, 400)
				return
			}
			cfg, status := s.saveSettings(pluginSettings{*req.Enabled, *req.Uploads, req.Folder, req.Layout, req.Revision})
			if status != 200 {
				reject(w, status)
				return
			}
			respond(w, 200, cfg)
		default:
			reject(w, 405)
		}
	})
}
