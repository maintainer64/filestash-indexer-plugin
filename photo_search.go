package main

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"mime"
	"net"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"
)

// One read-only loopback capability for Immich View. Only return ordered,
// version-bound asset IDs. No paths, names, boxes, vectors or source data.
func (c *catalog) photoSearch(w http.ResponseWriter, r *http.Request, secret string) {
	if secret == "" {
		http.NotFound(w, r)
		return
	}
	ip, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil || !net.ParseIP(ip).IsLoopback() || r.URL.RawQuery != "" ||
		len(r.Header.Values("Origin")) != 0 || len(r.Header.Values("X-Forwarded-For")) != 0 ||
		len(r.Header.Values("Authorization")) != 1 || subtle.ConstantTimeCompare([]byte("Bearer "+secret), []byte(r.Header.Get("Authorization"))) != 1 {
		http.Error(w, "unauthorized", 401)
		return
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		w.WriteHeader(405)
		return
	}
	mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mt != "application/json" {
		w.WriteHeader(415)
		return
	}
	var query struct{ Q, Reference string }
	r.Body = http.MaxBytesReader(w, r.Body, 8192)
	if !strictSmart(r, &query) {
		w.WriteHeader(400)
		return
	}
	text := strings.TrimSpace(query.Q)
	if (text == "") == (query.Reference == "") || len(query.Q) > 1024 || !utf8.ValidString(query.Q) || strings.ContainsRune(query.Q, 0) ||
		query.Reference != "" && !previewKey.MatchString(query.Reference) {
		w.WriteHeader(400)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 12*time.Second)
	defer cancel()
	cfg := c.smartSettings()
	if !cfg.Description {
		w.WriteHeader(409)
		return
	}
	var score string
	var args []any
	cutoff := descriptionCutoff
	if query.Reference == "" {
		score, args = c.queryRank(ctx, text, "", cfg, true)
	} else {
		// The mobile app can also supply an image instead of a text query.
		// The caller resolves its authorized asset UUID to a current thumbnail.
		score = "(SELECT clip_score(vector,(SELECT vector FROM search_vectors WHERE thumb=?)) FROM search_vectors WHERE thumb=files.thumb AND thumb<>?)"
		args = []any{query.Reference, query.Reference}
		cutoff = 0.70
	}
	rows, err := c.db.QueryContext(ctx, "WITH scored AS MATERIALIZED (SELECT path,stamp,created,"+score+
		" AS relevance FROM files WHERE kind IN ('photo','video') AND size>0 AND stamp<>'' AND "+smartNotDirty("files")+
		") SELECT path,stamp FROM scored WHERE relevance>=? ORDER BY relevance DESC,created DESC,path LIMIT 100000", append(args, cutoff)...)
	if err != nil {
		w.WriteHeader(503)
		return
	}
	defer rows.Close()
	ids := []string{}
	for rows.Next() {
		var path, stamp string
		if rows.Scan(&path, &stamp) != nil {
			w.WriteHeader(503)
			return
		}
		// Same domain and UUID layout as immich/catalog.go identify.
		id := sha256.Sum256([]byte("immich-view/id\x00" + c.root.Name() + "\x00" + path + "\x00" + stamp))
		id[6] = id[6]&0xf | 0x40
		id[8] = id[8]&0x3f | 0x80
		ids = append(ids, fmt.Sprintf("%x-%x-%x-%x-%x", id[:4], id[4:6], id[6:8], id[8:10], id[10:16]))
	}
	if rows.Err() != nil {
		w.WriteHeader(503)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-Indexer-Root-SHA256", c.rootID())
	_ = json.NewEncoder(w).Encode(ids)
}
