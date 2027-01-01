package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"golang.org/x/oauth2"
)

func requestTo(v *viewServer, m, path, body string, c *http.Cookie) *httptest.ResponseRecorder {
	r := httptest.NewRequest(m, externalURL+path, strings.NewReader(body))
	r.Header.Set("X-Forwarded-Proto", "https")
	if c != nil {
		r.AddCookie(c)
	}
	w := httptest.NewRecorder()
	v.ServeHTTP(w, r)
	return w
}
func TestPhoneLogin(t *testing.T) {
	v := testView(t, nil)
	state := strings.Repeat("S", 32)
	verifier := oauth2.GenerateVerifier()
	challenge := oauth2.S256ChallengeFromVerifier(verifier)
	begin := func(dest string) *httptest.ResponseRecorder {
		b, _ := json.Marshal(map[string]string{"redirectUri": dest, "state": state, "codeChallenge": challenge})
		return requestTo(v, "POST", "/api/oauth/authorize", string(b), nil)
	}
	if begin("https://example.com/callback").Code != 400 {
		t.Fatal("unexpected redirect allowed")
	}
	w := begin(redirect)
	var dest struct{ URL string }
	if w.Code != 201 || json.Unmarshal(w.Body.Bytes(), &dest) != nil {
		t.Fatal("cannot start")
	}
	uri, err := url.Parse(dest.URL)
	if err != nil {
		t.Fatal(err)
	}
	q := uri.Query()
	if uri.Scheme != "https" || uri.Host != "id.example.org" || uri.Path != "/auth" ||
		q.Get("client_id") != clientID || q.Get("redirect_uri") != redirect ||
		q.Get("code_challenge_method") != "S256" || q.Get("code_challenge") != challenge ||
		q.Get("nonce") == "" || q.Get("state") != state {
		t.Fatal("bad OIDC parameters")
	}
	calls := 0
	v.auth.exchange = func(ctx context.Context, code, ver, nonce string) (User, error) {
		calls++
		if code != "code" || ver != verifier || nonce != uri.Query().Get("nonce") {
			t.Fatal("not bound to mobile login")
		}
		return User{ID: "test", Email: "test@example.com", Name: "test"}, nil
	}
	finish := func(dest, ver string, issuers ...string) *httptest.ResponseRecorder {
		params := url.Values{"state": {state}, "code": {"code"}}
		for _, iss := range issuers {
			params.Add("iss", iss)
		}
		b, _ := json.Marshal(map[string]string{"url": dest + "?" + params.Encode(), "state": state, "codeVerifier": ver})
		return requestTo(v, "POST", "/api/oauth/callback", string(b), nil)
	}
	if finish("app.immich:///other", verifier).Code != 400 || finish(redirect, oauth2.GenerateVerifier()).Code != 401 || calls != 0 {
		t.Fatal("login mismatch")
	}
	if finish(redirect, verifier, issuer+"/").Code != 400 || finish(redirect, verifier, issuer, issuer).Code != 400 || calls != 0 {
		t.Fatal("unexpected or ambiguous issuer accepted")
	}
	w = finish(redirect, verifier, issuer)
	if w.Code != 201 || finish(redirect, verifier).Code != 401 || calls != 1 {
		t.Fatal("login/replay")
	}
	var c *http.Cookie
	for _, x := range w.Result().Cookies() {
		if x.Name == accessCookie {
			c = x
		}
	}
	if c == nil || !c.HttpOnly || !c.Secure || c.Domain != "" || c.SameSite != http.SameSiteLaxMode || c.Expires.IsZero() || c.MaxAge != int(lifetime.Seconds()) {
		t.Fatal("no secure cookie")
	}
	for _, test := range []struct {
		method, path string
		status       int
	}{
		{"GET", "/api/users/me", 200}, {"DELETE", "/api/sync/ack", 204},
		{"DELETE", "/api/assets", 405}, {"POST", "/api/assets", 405}, {"POST", "/api/trash/empty", 405},
		{"PATCH", "/api/users/me", 405}, {"PUT", "/api/assets/1", 405},
		{"POST", "/api/auth/logout", 200}, {"GET", "/api/users/me", 401},
	} {
		if requestTo(v, test.method, test.path, "", c).Code != test.status {
			t.Fatal(test.path)
		}
	}
}
func TestAccessBoundary(t *testing.T) {
	v := testView(t, nil)
	for _, path := range []string{"/api/assets/statistics", "/api/assets/id/original", "/api/assets/id/thumbnail", "/api/users/me", "/api/sync/ack"} {
		if requestTo(v, "GET", path, "", nil).Code != 401 {
			t.Fatal(path)
		}
	}
	for _, path := range []string{"/api/sync/stream", "/api/search/metadata"} {
		if requestTo(v, "POST", path, "", nil).Code != 401 {
			t.Fatal(path)
		}
	}
	r := httptest.NewRequest("GET", externalURL+"/api/server/ping", nil)
	w := httptest.NewRecorder()
	v.ServeHTTP(w, r)
	if w.Code != 403 {
		t.Fatal("scheme")
	}
	r.Host = "files.example.org"
	r.Header.Set("X-Forwarded-Proto", "https")
	w = httptest.NewRecorder()
	v.ServeHTTP(w, r)
	if w.Code != 403 {
		t.Fatal("host")
	}
}

func TestConfiguredOrigins(t *testing.T) {
	for _, domain := range []string{aliasURL, externalURL} {
		for _, path := range []string{"/.well-known/immich", "/api/.well-known/immich", "/api/server/config", "/"} {
			r := httptest.NewRequest("GET", domain+path, nil)
			r.Header.Set("X-Forwarded-Proto", "https")
			w := httptest.NewRecorder()
			testView(t, nil).ServeHTTP(w, r)
			if w.Code != 200 || !strings.Contains(w.Body.String(), domain) {
				t.Fatalf("%s: %s", path, w.Body.String())
			}
		}
	}
}
