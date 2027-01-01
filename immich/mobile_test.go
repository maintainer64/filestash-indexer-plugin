package main

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

var mobileTestUser = User{ID: "12345678-1234-4123-8123-123456789abc", Name: "Demo", Email: "demo@example.org"}

func TestMobileDiscovery(t *testing.T) {
	for path, required := range map[string]string{
		"/.well-known/immich":     `{"api":{"endpoint":"` + externalURL + `/api"}}`,
		"/api/.well-known/immich": `{"api":{"endpoint":"` + externalURL + `/api"}}`,
		"/api/server/ping":        `{"res":"pong"}`,
		"/api/server/version":     `{"major":4,"minor":0,"patch":1,"prerelease":null,"featureLevel":1}`,
		"/api/server/features":    `{"oauth":true,"passwordLogin":false,"trash":false,"smartSearch":false}`,
		"/api/server/config":      `{"isInitialized":true,"oauthButtonText":"OpenID Connect","publicUsers":false}`,
		"/api/server/media-types": `{"image":[],"video":[],"sidecar":[]}`,
		"/api/public/config":      `{"passwordLogin":{"enabled":false},"passkey":{"enabled":false}}`,
	} {
		t.Run(path, func(t *testing.T) {
			for _, method := range []string{"HEAD", "GET"} {
				w := httptest.NewRecorder()
				r := httptest.NewRequest(method, externalURL+path, nil)
				if !publicMobile(w, r, externalURL) || w.Code != 200 || w.Header().Get("Content-Type") != "application/json" {
					t.Fatalf("%s %s: %d %s", method, path, w.Code, w.Body)
				}
				if method == "HEAD" {
					if w.Body.Len() != 0 {
						t.Fatal("unexpected body on HEAD")
					}
					continue
				}
				checkMobileFields(t, w.Body.Bytes(), required)
			}
		})
	}
}

func checkMobileFields(t *testing.T, raw []byte, expected string) {
	t.Helper()
	var got, want map[string]json.RawMessage
	if json.Unmarshal(raw, &got) != nil || json.Unmarshal([]byte(expected), &want) != nil {
		t.Fatalf("invalid JSON: %s / %s", raw, expected)
	}
	for k, v := range want {
		if string(got[k]) != string(v) {
			t.Errorf("%s: got %s, want %s", k, got[k], v)
		}
	}
}

func TestMobileSession(t *testing.T) {
	for path, required := range map[string]string{
		"/api/users/me":                         `{"id":"` + mobileTestUser.ID + `","email":"demo@example.org","isAdmin":false,"status":"active","shouldChangePassword":false}`,
		"/api/users/me/preferences":             `{"memories":{"duration":5,"enabled":false,"sidebarWeb":false},"albums":{"defaultAssetOrder":"desc"}}`,
		"/api/auth/status":                      `{"password":false,"pinCode":false,"isElevated":false}`,
		"/api/auth/validateToken":               `{"authStatus":true}`,
		"/api/assets/statistics":                `{"images":1,"videos":1,"total":2}`,
		"/api/assets/statistics?isTrashed=true": `{"total":0}`,
	} {
		method := "GET"
		if path == "/api/auth/validateToken" {
			method = "POST"
		}
		w := httptest.NewRecorder()
		r := httptest.NewRequest(method, path, nil)
		if publicMobile(w, r, externalURL) {
			t.Fatalf("%s exposed before login", path)
		}
		if !privateMobile(w, r, []Asset{{Kind: "IMAGE"}, {Kind: "VIDEO"}}, mobileTestUser) || w.Code != 200 {
			t.Fatalf("%s: %d %s", path, w.Code, w.Body)
		}
		checkMobileFields(t, w.Body.Bytes(), required)
	}
}

func TestMobileRejectsOtherRoutesAndWrites(t *testing.T) {
	for _, spec := range []string{
		"POST /api/assets", "POST /api/albums", "POST /api/users/me/profile-image",
		"POST /api/server/ping", "PUT /api/users/me/preferences", "DELETE /api/assets",
		"GET /api/users/another-user", "GET /api/server/statistics", "GET /api/search/metadata",
	} {
		method, path, _ := strings.Cut(spec, " ")
		r := httptest.NewRequest(method, path, nil)
		w := httptest.NewRecorder()
		if publicMobile(w, r, externalURL) || privateMobile(w, r, nil, mobileTestUser) || w.Body.Len() != 0 {
			t.Errorf("unexpected route %s", spec)
		}
	}
}

func TestMobileMetadataSearch(t *testing.T) {
	date := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	assets := []Asset{
		{ID: "a", Kind: "IMAGE", Name: "Ёлка.JPG", Path: "private/Ёлка.JPG", Created: date, Modified: date},
		{ID: "b", Kind: "VIDEO", Name: "clip.MOV", Created: date.Add(-time.Hour), Modified: date},
		{ID: "c", Kind: "IMAGE", Name: "фото.jpg", Created: date.Add(-time.Hour * 2), Modified: date},
	}
	for _, tc := range []struct{ query, id, next string }{
		{`{"type":"IMAGE","personIds":[],"visibility":"timeline","page":1,"size":1}`, "a", "2"},
		{`{"type":"IMAGE","page":2,"size":1}`, "c", ""},
		{`{"originalFileName":"ёлКа","size":1000}`, "a", ""},
		{`{"type":"VIDEO","isNotInAlbum":true}`, "b", ""},
		{`{"takenAfter":"2026-12-28T11:30:00Z"}`, "a", ""},
		{`{"order":"asc","size":1}`, "c", "2"},
		{`{"isFavorite":true}`, "", ""},
		{`{"visibility":"archive"}`, "", ""},
		{`{"page":9007199254740991,"size":1000}`, "", ""},
	} {
		r := httptest.NewRequest("POST", "/api/search/metadata", strings.NewReader(tc.query))
		w := httptest.NewRecorder()
		if publicMobile(w, r, externalURL) || !privateMobile(w, r, assets, mobileTestUser) || w.Code != 200 || strings.Contains(w.Body.String(), "private/") {
			t.Fatalf("%s: %d %s", tc.query, w.Code, w.Body)
		}
		var result struct {
			Assets struct {
				Items    []struct{ ID string }
				Count    int
				NextPage string
			}
		}
		if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		page := result.Assets
		if page.Items == nil || page.Count != len(page.Items) || page.NextPage != tc.next ||
			(tc.id == "" && page.Count != 0) || (tc.id != "" && (page.Count != 1 || page.Items[0].ID != tc.id)) {
			t.Errorf("%s: got %+v", tc.query, page)
		}
	}
}

func TestMobileInvalidSearch(t *testing.T) {
	for _, query := range []string{"", "null", "{}{}", `{"page":-1}`, `{"size":0}`, `{"size":1001}`, `{"takenAfter":"invalid"}`, `{"originalFileName":"` + strings.Repeat("x", 65536) + `"}`} {
		r := httptest.NewRequest("POST", "/api/search/metadata", strings.NewReader(query))
		w := httptest.NewRecorder()
		if !privateMobile(w, r, nil, mobileTestUser) || w.Code != 400 {
			t.Errorf("invalid query accepted: %.50s (%d)", query, w.Code)
		}
	}
}
