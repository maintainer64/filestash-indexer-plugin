package main

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestPhotoSearchCredentialAndScope(t *testing.T) {
	c, _ := smartSearchFixture(t)
	h := c.api("worker", adminAPI{token: "admin", photoToken: "rank"})
	call := func(p, k, body string, status int, spoof bool) []string {
		t.Helper()
		r := httptest.NewRequest(http.MethodPost, p, strings.NewReader(body))
		r.RemoteAddr = "127.0.0.1:1234"
		r.Header.Set("Authorization", "Bearer "+k)
		r.Header.Set("Content-Type", "application/json")
		if spoof {
			r.Header.Set("X-Forwarded-For", "127.0.0.1")
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != status {
			t.Fatalf("%s: %d, want %d", p, w.Code, status)
		}
		if status != 200 {
			return nil
		}
		var ids []string
		must(t, json.Unmarshal(w.Body.Bytes(), &ids))
		if w.Header().Get("X-Indexer-Root-SHA256") != c.rootID() || strings.Contains(w.Body.String(), "Shared") {
			t.Fatal("wrong catalog or path exposed")
		}
		return ids
	}
	const p = "/v1/photo-search"
	for _, bad := range []string{"", "admin", "worker"} {
		call(p, bad, "{}", 401, false)
	}
	call(p, "rank", "{}", 401, true)
	call("/v1/admin/smart", "rank", "{}", 401, false)
	call("/v1/thumbnails/ack", "rank", "[]", 401, false)
	for _, s := range []string{"{}", `{"q":"Anna","extra":1}`, `{"reference":"../a"}`, `{"q":"a","reference":"a"}`} {
		call(p, "rank", s, 400, false)
	}
	if len(call(p, "rank", `{"q":"Anna"}`, 200, false)) != 3 || len(call(p, "rank", `{"q":"Shared"}`, 200, false)) != 0 {
		t.Fatal("visibility or path leak")
	}
	var thumb, stamp string
	must(t, c.db.QueryRow("SELECT stamp,thumb FROM files WHERE path='Shared/a.jpg'").Scan(&stamp, &thumb))
	id := sha256.Sum256([]byte("immich-view/id\x00" + c.root.Name() + "\x00Shared/a.jpg\x00" + stamp))
	id[6] = id[6]&15 | 0x40
	id[8] = id[8]&63 | 0x80
	want := fmt.Sprintf("%x-%x-%x-%x-%x", id[:4], id[4:6], id[6:8], id[8:10], id[10:16])
	if ids := call(p, "rank", `{"q":"a.jpg"}`, 200, false); len(ids) != 1 || ids[0] != want {
		t.Fatal(ids)
	}
	v := make([]float32, textOutputSize)
	v[0] = 1
	_, err := c.db.Exec("INSERT INTO search_vectors SELECT thumb,? FROM files WHERE path IN ('Shared/a.jpg','Shared/b.jpg')", packVector(v))
	must(t, err)
	if ids := call(p, "rank", `{"reference":"`+thumb+`"}`, 200, false); len(ids) != 1 || ids[0] == want {
		t.Fatal(ids)
	}
	cfg := c.smartSettings()
	cfg.Description = false
	must(t, c.setSmartSettings(cfg))
	call(p, "rank", `{"q":"a.jpg"}`, 409, false)
}
