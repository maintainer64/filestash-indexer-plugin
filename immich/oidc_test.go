package main

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"
)

const (
	testHost    = "photos.example.org"
	externalURL = "https://" + testHost
	aliasURL    = "https://media.example.org"
	issuer      = "https://id.example.org/realms/photos"
	clientID    = "mobile-demo"
)

func testConfig() viewConfig {
	return viewConfig{externalURL: externalURL, aliases: []string{aliasURL}, issuer: issuer, clientID: clientID}
}

func testDiscovery() oidc.ProviderConfig {
	return oidc.ProviderConfig{
		IssuerURL: issuer, AuthURL: "https://id.example.org/auth",
		TokenURL: issuer + "/token", UserInfoURL: issuer + "/userinfo", JWKSURL: issuer + "/keys",
	}
}

func testView(t *testing.T, db Library) *viewServer {
	t.Helper()
	v, err := newView(t.Context(), db, testConfig(), oidcTransport(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.String() != issuer+"/.well-known/openid-configuration" {
			t.Fatalf("unexpected OIDC request to %s", r.URL)
		}
		respond(w, 200, testDiscovery())
	}))
	if err != nil {
		t.Fatal(err)
	}
	return v
}

type oidcTransport http.HandlerFunc

func (serve oidcTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Body != nil {
		defer r.Body.Close()
	}
	w := httptest.NewRecorder()
	serve(w, r)
	return w.Result(), nil
}

func TestExchangeCode(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	encode := base64.RawURLEncoding.EncodeToString
	accessHash := sha256.Sum256([]byte("access"))
	claims, err := json.Marshal(map[string]any{
		"iss": issuer, "aud": clientID, "sub": "viewer", "nonce": "expected",
		"exp": time.Now().Add(time.Minute).Unix(), "at_hash": encode(accessHash[:16]),
	})
	if err != nil {
		t.Fatal(err)
	}
	payload := encode([]byte(`{"alg":"RS256"}`)) + "." + encode(claims)
	digest := sha256.Sum256([]byte(payload))
	sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, digest[:])
	if err != nil {
		t.Fatal(err)
	}

	pkce := oauth2.GenerateVerifier()
	subject, lookups := "viewer", 0
	v, err := newView(t.Context(), nil, testConfig(), oidcTransport(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.String() {
		case issuer + "/.well-known/openid-configuration":
			respond(w, 200, testDiscovery())
		case issuer + "/keys":
			respond(w, 200, map[string]any{"keys": []map[string]string{{
				"kty": "RSA", "alg": "RS256", "use": "sig",
				"n": encode(key.N.Bytes()), "e": "AQAB",
			}}})
		case issuer + "/token":
			if r.Method != "POST" || r.PostFormValue("client_id") != clientID || r.PostFormValue("redirect_uri") != redirect ||
				r.PostFormValue("code") != "code" || r.PostFormValue("code_verifier") != pkce {
				t.Fatal("unexpected authorization code exchange")
			}
			json.NewEncoder(w).Encode(map[string]string{"access_token": "access", "token_type": "Bearer", "id_token": payload + "." + encode(sig)})
		case issuer + "/userinfo":
			lookups++
			if r.Method != "GET" || r.Header.Get("Authorization") != "Bearer access" {
				t.Fatal("missing bearer token on userinfo")
			}
			json.NewEncoder(w).Encode(map[string]string{"sub": subject, "name": "Demo", "email": "demo@example.org"})
		default:
			t.Fatalf("unexpected OIDC endpoint %s", r.URL)
		}
	}))
	if err != nil {
		t.Fatal(err)
	}

	u, err := v.auth.exchangeCode(t.Context(), "code", pkce, "expected")
	if err != nil || u.ID == "" || u.Name != "Demo" || u.Email != "demo@example.org" || lookups != 1 {
		t.Fatalf("valid exchange returned %+v, %v", u, err)
	}
	if _, err := v.auth.exchangeCode(t.Context(), "code", pkce, "different"); err != denied || lookups != 1 {
		t.Fatal("nonce mismatch must stop before userinfo")
	}
	subject = "someone-else"
	if _, err := v.auth.exchangeCode(t.Context(), "code", pkce, "expected"); err != denied || lookups != 2 {
		t.Fatal("userinfo subject must match the ID token")
	}
}
