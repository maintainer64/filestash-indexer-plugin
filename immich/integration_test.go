package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"image"
	"image/jpeg"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/oauth2"
)

func TestMobileCatalogReadOnly(t *testing.T) {
	f := newCatalogFixture(t)
	f.indexOriginal()
	key := strings.Repeat("a", 64) + ".thumb"
	var preview bytes.Buffer
	catalogMust(t, jpeg.Encode(&preview, image.NewGray(image.Rect(0, 0, 4, 4)), nil))
	sum := sha256.Sum256(append([]byte(key), preview.Bytes()...))
	catalogMust(t, os.WriteFile(filepath.Join(f.thumbs, key), append(sum[:], preview.Bytes()...), 0600))
	f.exec("UPDATE files SET thumb=? WHERE path='album/1.jpg'", key)

	v := testView(t, f.reader())
	var login struct{ AccessToken, UserID string }
	var authCookie *http.Cookie
	call := func(method, path, body string, status int, byteRange ...string) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, externalURL+"/api/"+path, strings.NewReader(body))
		r.Header.Set("X-Forwarded-Proto", "https")
		if authCookie != nil {
			r.AddCookie(authCookie)
		}
		if len(byteRange) > 0 {
			r.Header.Set("Range", byteRange[0])
		}
		w := httptest.NewRecorder()
		v.ServeHTTP(w, r)
		if w.Code != status {
			t.Fatalf("%s %s returned %d, want %d", method, path, w.Code, status)
		}
		return w
	}

	state, verifier := strings.Repeat("S", 32), oauth2.GenerateVerifier()
	challenge := oauth2.S256ChallengeFromVerifier(verifier)
	start := `{"state":"` + state + `","redirectUri":"` + redirect + `","codeChallenge":"` + challenge + `"}`
	var auth struct{ URL string }
	catalogMust(t, json.Unmarshal(call("POST", "oauth/authorize", start, 201).Body.Bytes(), &auth))
	dest, err := url.Parse(auth.URL)
	catalogMust(t, err)
	v.auth.exchange = func(_ context.Context, code, ver, nonce string) (User, error) {
		if code != "test" || ver != verifier || nonce == "" || nonce != dest.Query().Get("nonce") {
			t.Fatal("exchange did not match authorization")
		}
		return mobileTestUser, nil
	}
	callback := `{"url":"` + redirect + `?code=test&state=` + state + `","state":"` + state + `","codeVerifier":"` + verifier + `"}`
	res := call("POST", "oauth/callback", callback, 201)
	catalogMust(t, json.Unmarshal(res.Body.Bytes(), &login))
	for _, c := range res.Result().Cookies() {
		if c.Name == accessCookie {
			authCookie = c
		}
	}
	if authCookie == nil || authCookie.Value != login.AccessToken || !authCookie.HttpOnly || !authCookie.Secure {
		t.Fatal("missing session cookie")
	}
	call("GET", "users/me", "", 200)
	call("GET", "users/me/preferences", "", 200)
	if login.UserID != mobileTestUser.ID || login.AccessToken == "" {
		t.Fatal("missing mobile session")
	}

	// Follow the ID delivered to the phone, without consulting the catalog directly.
	stream := call("POST", "sync/stream", `{"types":["AssetsV2"]}`, 200)
	var event struct {
		Type, Ack string
		Data      struct{ ID, OwnerID, OriginalFileName, Visibility string }
	}
	catalogMust(t, json.NewDecoder(stream.Body).Decode(&event))
	a := event.Data
	if event.Type != "AssetV2" || a.ID == "" || a.OwnerID != login.UserID || a.OriginalFileName != "1.jpg" || a.Visibility != "timeline" {
		t.Fatalf("unexpected timeline entry %+v", event)
	}
	call("POST", "sync/ack", `{"acks":["`+event.Ack+`"]}`, 204)
	path := "assets/" + a.ID
	detail := call("GET", path, "", 200)
	checkMobileFields(t, detail.Body.Bytes(), `{"id":"`+a.ID+`","originalPath":"1.jpg","originalMimeType":"image/jpeg"}`)
	thumb := call("GET", path+"/thumbnail?size=preview", "", 200)
	if thumb.Header().Get("Content-Type") != "image/jpeg" || !bytes.Equal(thumb.Body.Bytes(), preview.Bytes()) {
		t.Fatal("preview differs from cached JPEG")
	}
	if h := call("HEAD", path+"/thumbnail", "", 200); h.Body.Len() != 0 || h.Header().Get("Content-Length") == "" {
		t.Fatal("thumbnail HEAD must not stream content")
	}
	call("POST", "assets", "upload", 405)
	call("DELETE", "assets", `{"ids":["`+a.ID+`"],"force":true}`, 405)
	meta := call("HEAD", path+"/original", "", 200)
	if meta.Body.Len() != 0 || meta.Header().Get("Content-Length") != "5" || meta.Header().Get("Accept-Ranges") != "bytes" {
		t.Fatal("HEAD should provide length and ranges without streaming a body")
	}
	part := call("GET", path+"/original", "", 206, "bytes=1-3")
	if part.Header().Get("Content-Range") != "bytes 1-3/5" || part.Body.String() != "hot" {
		t.Fatalf("unexpected original range %v %q", part.Header(), part.Body)
	}

	// The ID is still cached, but a pending folder change revokes both reads.
	f.exec("INSERT INTO dirty VALUES ('album',1)")
	call("GET", path+"/thumbnail?size=preview", "", 404)
	call("GET", path+"/original", "", 404)
}
