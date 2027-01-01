package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/coreos/go-oidc/v3/oidc"
)

func TestHTTPSConfig(t *testing.T) {
	for _, raw := range []string{
		"", "http://example.org", "https:", "//example.org", "https://user@example.org",
		"https://*.example.org", "https://bad..domain", "https://bad-.domain", "https://[example.org]",
		"https://:443", externalURL + ":", externalURL + ":0", externalURL + ":65536",
		externalURL + "?", externalURL + "?x=1", externalURL + "#", externalURL + "#section",
	} {
		for _, option := range []string{"external-url", "alias", "oidc-issuer"} {
			cfg := testConfig()
			switch option {
			case "external-url":
				cfg.externalURL = raw
			case "alias":
				cfg.aliases = append(cfg.aliases, raw)
			case "oidc-issuer":
				cfg.issuer = raw
			}
			if _, err := cfg.origins(); err == nil {
				t.Errorf("accepted --%s %q", option, raw)
			}
		}
	}
	for _, suffix := range []string{"/api", "//", "/%2f"} {
		cfg := testConfig()
		cfg.aliases = []string{aliasURL + suffix}
		if _, err := cfg.origins(); err == nil {
			t.Errorf("accepted origin with suffix %q", suffix)
		}
	}
	for _, bad := range []string{"", "a b", "a\nb", strings.Repeat("a", 256)} {
		cfg := testConfig()
		cfg.clientID = bad
		if _, err := cfg.origins(); err == nil {
			t.Errorf("accepted client ID %q", bad)
		}
	}
}

func TestOriginPortsAndAliases(t *testing.T) {
	cfg := testConfig()
	cfg.externalURL = "https://PHOTOS.example.org:443/"
	cfg.aliases = append(cfg.aliases, "https://media.example.org:8443", "https://[2001:db8::1]")
	m, err := cfg.origins()
	if err != nil {
		t.Fatal(err)
	}
	for host, origin := range map[string]string{
		testHost: externalURL, testHost + ":443": externalURL,
		"media.example.org": aliasURL, "media.example.org:443": aliasURL,
		"media.example.org:8443": aliasURL + ":8443", "[2001:db8::1]:443": "https://[2001:db8::1]",
		testHost + ":8443": "", "unconfigured.example.org": "",
	} {
		if m[host] != origin {
			t.Errorf("Host %q maps to %q, want %q", host, m[host], origin)
		}
	}
	v := testView(t, nil)
	r := httptest.NewRequest("GET", externalURL+"/api/server/ping", nil)
	r.Header.Add("X-Forwarded-Proto", "https")
	r.Header.Add("X-Forwarded-Proto", "http")
	w := httptest.NewRecorder()
	v.ServeHTTP(w, r)
	if w.Code != 403 {
		t.Error("accepted ambiguous forwarding headers")
	}
}

func TestDiscoveryRejectsUnsafeProvider(t *testing.T) {
	for name, change := range map[string]func(*oidc.ProviderConfig){
		"issuer mismatch":        func(p *oidc.ProviderConfig) { p.IssuerURL += "/" },
		"insecure authorization": func(p *oidc.ProviderConfig) { p.AuthURL = "http://id.example.org/authorize" },
		"insecure exchange":      func(p *oidc.ProviderConfig) { p.TokenURL = "http://id.example.org/token" },
		"missing userinfo":       func(p *oidc.ProviderConfig) { p.UserInfoURL = "" },
		"relative JWKS":          func(p *oidc.ProviderConfig) { p.JWKSURL = "/keys" },
	} {
		t.Run(name, func(t *testing.T) {
			doc := testDiscovery()
			change(&doc)
			_, err := newView(t.Context(), nil, testConfig(), oidcTransport(func(w http.ResponseWriter, r *http.Request) {
				respond(w, 200, doc)
			}))
			if err == nil {
				t.Error("invalid provider accepted")
			}
		})
	}
}
