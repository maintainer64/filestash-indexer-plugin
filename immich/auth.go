package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"
)

const (
	redirect     = "app.immich:///oauth-callback"
	accessCookie = "immich_access_token"
	lifetime     = 7 * 24 * time.Hour
)

var (
	stateRE     = regexp.MustCompile("^[a-zA-Z0-9]{32}$")
	challengeRE = regexp.MustCompile("^[a-zA-Z0-9_-]{43}$")
	verifierRE  = regexp.MustCompile("^[a-zA-Z0-9._~-]{43,128}$")
	denied      = errors.New("authentication failed")
)

type flow struct {
	challenge, nonce string
	expires          time.Time
}
type session struct {
	u       User
	expires time.Time
	sync    syncState
}
type authStore struct {
	issuer   string
	userInfo string
	client   *http.Client
	oauth    oauth2.Config
	verifier *oidc.IDTokenVerifier
	mu       sync.Mutex
	pending  map[string]flow
	active   map[[32]byte]*session
	exchange func(context.Context, string, string, string) (User, error)
}

func newView(ctx context.Context, db Library, cfg viewConfig, transport http.RoundTripper) (*viewServer, error) {
	origins, err := cfg.origins()
	if err != nil {
		return nil, err
	}
	client := &http.Client{
		Transport:     transport,
		Timeout:       12 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	provider, err := oidc.NewProvider(oidc.ClientContext(ctx, client), cfg.issuer)
	if err != nil {
		return nil, errors.New("OIDC discovery failed: check issuer, HTTPS and discovery document")
	}
	var endpoints oidc.ProviderConfig
	if err := provider.Claims(&endpoints); err != nil {
		return nil, errors.New("invalid OIDC discovery document")
	}
	for _, raw := range []string{endpoints.AuthURL, endpoints.TokenURL, endpoints.UserInfoURL, endpoints.JWKSURL} {
		if _, ok := httpsURL(raw); !ok {
			return nil, errors.New("OIDC discovery requires HTTPS authorization, token, userinfo and JWKS endpoints")
		}
	}
	endpoint := provider.Endpoint()
	endpoint.AuthStyle = oauth2.AuthStyleInParams
	a := &authStore{
		issuer: cfg.issuer, userInfo: endpoints.UserInfoURL, client: client,
		oauth: oauth2.Config{
			ClientID: cfg.clientID, RedirectURL: redirect,
			Scopes: []string{"openid", "profile", "email"}, Endpoint: endpoint,
		},
		verifier: provider.Verifier(&oidc.Config{
			ClientID: cfg.clientID, SupportedSigningAlgs: []string{oidc.RS256},
		}),
		pending: make(map[string]flow), active: make(map[[32]byte]*session),
	}
	a.exchange = a.exchangeCode
	return &viewServer{db: db, auth: a, origins: origins}, nil
}

func randomValue() string {
	b := make([]byte, 32)
	rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}
func (a *authStore) purge() {
	now := time.Now()
	for k, v := range a.pending {
		if !now.Before(v.expires) {
			delete(a.pending, k)
		}
	}
	for k, v := range a.active {
		if !now.Before(v.expires) {
			delete(a.active, k)
		}
	}
}
func (a *authStore) exchangeCode(ctx context.Context, code, verifier, nonce string) (User, error) {
	ctx = oidc.ClientContext(ctx, a.client)
	tk, err := a.oauth.Exchange(ctx, code, oauth2.VerifierOption(verifier))
	if err != nil || !tk.Valid() {
		return User{}, denied
	}
	raw, _ := tk.Extra("id_token").(string)
	id, err := a.verifier.Verify(ctx, raw)
	if err != nil || id.Nonce != nonce || id.Subject == "" || len(id.Audience) != 1 {
		return User{}, denied
	}
	if id.AccessTokenHash != "" && id.VerifyAccessToken(tk.AccessToken) != nil {
		return User{}, denied
	}
	req, err := http.NewRequestWithContext(ctx, "GET", a.userInfo, nil)
	if err != nil {
		return User{}, denied
	}
	tk.SetAuthHeader(req)
	r, err := a.client.Do(req)
	if err != nil {
		return User{}, denied
	}
	defer r.Body.Close()
	var info struct{ Sub, Name, Email string }
	if r.StatusCode != 200 || json.NewDecoder(io.LimitReader(r.Body, 65536)).Decode(&info) != nil || info.Sub != id.Subject || info.Email == "" {
		return User{}, denied
	}
	h := sha256.Sum256([]byte(a.issuer + "\x00" + info.Sub))
	h[6] = h[6]&15 | 64
	h[8] = h[8]&63 | 128
	uid := fmt.Sprintf("%x-%x-%x-%x-%x", h[:4], h[4:6], h[6:8], h[8:10], h[10:16])
	return User{ID: uid, Name: info.Name, Email: info.Email}, nil
}
func (a *authStore) start(w http.ResponseWriter, r *http.Request) {
	var in struct{ State, RedirectURI, CodeChallenge string }
	if json.NewDecoder(r.Body).Decode(&in) != nil || in.RedirectURI != redirect || !stateRE.MatchString(in.State) || !challengeRE.MatchString(in.CodeChallenge) {
		reject(w, 400)
		return
	}
	f := flow{in.CodeChallenge, randomValue(), time.Now().Add(10 * time.Minute)}
	a.mu.Lock()
	a.purge()
	_, used := a.pending[in.State]
	if used || len(a.pending) >= 256 {
		a.mu.Unlock()
		reject(w, 429)
		return
	}
	a.pending[in.State] = f
	a.mu.Unlock()
	dest := a.oauth.AuthCodeURL(in.State, oidc.Nonce(f.nonce), oauth2.SetAuthURLParam("code_challenge_method", "S256"), oauth2.SetAuthURLParam("code_challenge", f.challenge))
	respond(w, 201, map[string]string{"url": dest})
}
func (a *authStore) finish(w http.ResponseWriter, r *http.Request) {
	var in struct{ URL, State, CodeVerifier string }
	if json.NewDecoder(r.Body).Decode(&in) != nil || !strings.HasPrefix(in.URL, redirect+"?") || !stateRE.MatchString(in.State) || !verifierRE.MatchString(in.CodeVerifier) {
		reject(w, 400)
		return
	}
	uri, err := url.Parse(in.URL)
	if err != nil || strings.Contains(in.URL, "#") {
		reject(w, 400)
		return
	}
	q, err := url.ParseQuery(uri.RawQuery)
	if err != nil || len(q["state"]) != 1 || q.Get("state") != in.State ||
		len(q["code"]) != 1 || q.Get("code") == "" || q.Has("error") ||
		q.Has("iss") && (len(q["iss"]) != 1 || q.Get("iss") != a.issuer) {
		reject(w, 400)
		return
	}
	a.mu.Lock()
	a.purge()
	f, ok := a.pending[in.State]
	if !ok || oauth2.S256ChallengeFromVerifier(in.CodeVerifier) != f.challenge {
		a.mu.Unlock()
		reject(w, 401)
		return
	}
	delete(a.pending, in.State)
	a.mu.Unlock()
	u, err := a.exchange(r.Context(), q.Get("code"), in.CodeVerifier, f.nonce)
	if err != nil {
		reject(w, 401)
		return
	}
	token := randomValue()
	a.mu.Lock()
	if len(a.active) >= 24 {
		a.mu.Unlock()
		reject(w, 429)
		return
	}
	a.active[sha256.Sum256([]byte(token))] = &session{u: u, expires: time.Now().Add(lifetime)}
	a.mu.Unlock()
	cookies(w, token, int(lifetime/time.Second))
	respond(w, 201, map[string]any{"accessToken": token, "userId": u.ID, "name": u.Name, "userEmail": u.Email, "isAdmin": false, "isOnboarded": true, "profileImagePath": "", "shouldChangePassword": false})
}
func cookies(w http.ResponseWriter, token string, age int) {
	expires := time.Now().UTC().Add(time.Duration(age) * time.Second)
	for k, v := range map[string]string{accessCookie: token, "immich_auth_type": "oauth", "immich_is_authenticated": "true"} {
		http.SetCookie(w, &http.Cookie{Name: k, Value: v, Path: "/", Secure: true, HttpOnly: true, MaxAge: age, Expires: expires, SameSite: http.SameSiteLaxMode})
	}
}
func (a *authStore) lookup(r *http.Request, logout bool) *session {
	token := r.Header.Get("x-immich-user-token")
	if token == "" {
		token = r.Header.Get("x-immich-session-token")
	}
	if token == "" {
		token = strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	}
	if token == "" {
		if c, e := r.Cookie(accessCookie); e == nil {
			token = c.Value
		}
	}
	if len(token) != 43 {
		return nil
	}
	hash := sha256.Sum256([]byte(token))
	a.mu.Lock()
	defer a.mu.Unlock()
	a.purge()
	s := a.active[hash]
	if logout {
		delete(a.active, hash)
	}
	return s
}
