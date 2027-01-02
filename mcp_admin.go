package main

import (
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"time"
)

// This handler belongs exclusively to the authenticated administration API.
// It is never registered as an MCP tool.
func (c *catalog) clientAdmin(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	fail := func(status int, reason string) {
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": reason})
	}
	if r.URL.RawQuery != "" {
		fail(http.StatusBadRequest, "unexpected query")
		return
	}
	ctx := r.Context()
	var out any
	var err error
	switch r.Method {
	case http.MethodGet:
		var grants []mcpGrant
		grants, err = listMCP(ctx, c.db)
		out = map[string][]mcpGrant{"clients": grants}
	case http.MethodPost:
		content, _, e := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if e != nil || content != "application/json" {
			fail(http.StatusBadRequest, "expected application/json")
			return
		}
		action, g, e := decodeClientAdmin(http.MaxBytesReader(w, r.Body, 16<<10))
		if e != nil {
			fail(http.StatusBadRequest, "invalid client settings")
			return
		}
		if action == "issue" {
			var token string
			token, err = issueMCP(ctx, c.db, g, "")
			out = map[string]string{"token": token}
		} else {
			err = revokeMCP(ctx, c.db, g.Name, "")
			out = map[string]bool{"revoked": true}
		}
	default:
		w.Header().Set("Allow", "GET, POST")
		fail(http.StatusMethodNotAllowed, "unsupported method")
		return
	}
	switch {
	case errors.Is(err, errMCPDuplicate):
		fail(http.StatusConflict, errMCPDuplicate.Error())
	case errors.Is(err, errMCPUnknown):
		fail(http.StatusNotFound, errMCPUnknown.Error())
	case err != nil:
		fail(http.StatusServiceUnavailable, "catalog unavailable")
	default:
		_ = json.NewEncoder(w).Encode(out)
	}
}

// Reject duplicate keys, case variants and nulls. A permission bit must be
// requested with an explicit JSON boolean and never inherited on rotation.
func decodeClientAdmin(body io.Reader) (string, mcpGrant, error) {
	var action string
	var g mcpGrant
	hours := 720
	fields := map[string]any{
		"action": &action, "name": &g.Name, "folder": &g.Folder, "ttl_hours": &hours,
		"previews": &g.Previews, "originals": &g.Originals,
		"faces": &g.Faces, "locations": &g.Locations, "semantic": &g.Semantic,
	}
	totalFields := len(fields)
	d := json.NewDecoder(body)
	if tok, err := d.Token(); err != nil || tok != json.Delim('{') {
		return "", g, badQuery
	}
	for d.More() {
		key, err := d.Token()
		name, ok := key.(string)
		var raw json.RawMessage
		if err != nil || !ok || fields[name] == nil || d.Decode(&raw) != nil || string(raw) == "null" || json.Unmarshal(raw, fields[name]) != nil {
			return "", g, badQuery
		}
		delete(fields, name)
	}
	if tok, err := d.Token(); err != nil || tok != json.Delim('}') || d.Decode(&struct{}{}) != io.EOF || !mcpName.MatchString(g.Name) {
		return "", g, badQuery
	}
	if action == "revoke" && len(fields) == totalFields-2 {
		return action, g, nil
	}
	if action != "issue" || hours < 1 || hours > 8760 || (g.Folder != "." && !validRelative(g.Folder)) {
		return "", g, badQuery
	}
	g.Expires = time.Now().Add(time.Duration(hours) * time.Hour).Unix()
	return action, g, nil
}
