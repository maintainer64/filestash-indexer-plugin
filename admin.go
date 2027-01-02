package main

import (
	"bytes"
	"context"
	"crypto/subtle"
	"errors"
	"io"
	"mime"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"
)

func serviceSecret(source, path string) (string, error) {
	secret, err := canonical(path)
	if err != nil || within(source, secret) {
		return "", errors.New("provide a private token file outside the library")
	}
	b, err := os.ReadFile(secret)
	if err != nil {
		return "", err
	}
	token := strings.TrimSpace(string(b))
	if strings.HasPrefix(token, mcpPrefix) && len(token) == mcpTokenSize {
		return "", errors.New("MCP grants cannot be used as service tokens")
	}
	if len(token) < 32 || len(token) > 256 || strings.ContainsAny(token, " \r\n\t") {
		return "", errors.New("expect a random token of 32 to 256 characters")
	}
	return token, nil
}

// These routes have their own opt-in credential. Neither the ordinary
// feed/worker credential nor a scoped MCP grant can issue grants.
type adminAPI struct {
	photoToken string
	token      string
	mcpPort    int
	previews   bool
}

func (a adminAPI) handle(c *catalog, w http.ResponseWriter, r *http.Request) {
	if a.token == "" {
		http.NotFound(w, r)
		return
	}
	if len(r.Header.Values("Authorization")) != 1 ||
		subtle.ConstantTimeCompare([]byte("Bearer "+a.token), []byte(r.Header.Get("Authorization"))) != 1 ||
		len(r.Header.Values("Origin")) != 0 ||
		(r.URL.RawQuery != "" && (r.Method != http.MethodGet || r.URL.Path != "/v1/admin/people")) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	switch r.Method {
	case http.MethodGet:
	case http.MethodPost:
		ct, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if err != nil || ct != "application/json" {
			http.Error(w, "JSON required", http.StatusUnsupportedMediaType)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 32<<10)
	default:
		w.Header().Set("Allow", "GET, POST")
		http.Error(w, "unsupported method", http.StatusMethodNotAllowed)
		return
	}
	r.Header.Del("Authorization")
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	w.Header().Set("X-Indexer-Root-SHA256", c.rootID())
	if r.Method == http.MethodPost && r.Header.Get("X-Indexer-Root-SHA256") != "" && r.Header.Get("X-Indexer-Root-SHA256") != c.rootID() {
		http.Error(w, "catalogue mismatch", 409)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	switch r.URL.Path {
	case "/v1/admin/video-durations":
		c.durationAdmin(w, r.WithContext(ctx))
	case "/v1/admin/smart":
		c.smartAdmin(w, r.WithContext(ctx))
	case "/v1/admin/places":
		c.placesAdmin(w, r.WithContext(ctx))
	case "/v1/admin/people":
		c.peopleAdmin(w, r.WithContext(ctx))
	case "/v1/admin/mcp":
		w.Header().Set("X-MCP-Port", strconv.Itoa(a.mcpPort))
		w.Header().Set("X-MCP-Previews", strconv.FormatBool(a.previews))
		c.clientAdmin(w, r.WithContext(ctx))
	case "/v1/admin/reconcile":
		c.reconcileAdmin(w, r.WithContext(ctx))
	case "/v1/admin/rebuild":
		c.rebuildAdmin(w, r.WithContext(ctx))
	case "/v1/admin/cache":
		// External workers clear their own storage after this acknowledgement.
		// Drop jobs and receipts together to prevent an automatic refill.
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", "POST")
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		body, err := io.ReadAll(r.Body)
		if err != nil || !bytes.Equal(bytes.TrimSpace(body), []byte(`{"confirm":true}`)) {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if _, err = c.db.ExecContext(ctx, "DELETE FROM previews"); err != nil {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		wake(c.notice)
		// Existing workers compare the complete response, including whitespace.
		_, _ = io.WriteString(w, `{"clear":true}`)
	case "/v1/admin/settings":
		c.settingsAdmin(w, r.WithContext(ctx))
	default:
		http.NotFound(w, r)
	}
}
