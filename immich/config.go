package main

import (
	"errors"
	"net/netip"
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

type viewConfig struct {
	externalURL string
	aliases     []string
	issuer      string
	clientID    string
}

var (
	dnsLabel        = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?$`)
	clientIDPattern = regexp.MustCompile(`^[!-~]{1,255}$`)
)

// Require an unambiguous HTTPS authority for both public and provider URLs.
// Reject userinfo, wildcards, zone IDs, fragments and invalid ports.
func httpsURL(raw string) (*url.URL, bool) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Hostname() == "" ||
		strings.ContainsAny(raw, "#\\ \t\r\n") || strings.HasSuffix(u.Host, ":") {
		return nil, false
	}
	if port := u.Port(); port != "" {
		if _, err := strconv.ParseUint(port, 10, 16); err != nil || port[0] == '0' {
			return nil, false
		}
	}
	host := u.Hostname()
	if strings.HasPrefix(u.Host, "[") {
		ip, err := netip.ParseAddr(host)
		return u, err == nil && ip.Is6() && ip.Zone() == ""
	}
	if len(host) > 253 {
		return nil, false
	}
	for label := range strings.SplitSeq(host, ".") {
		if !dnsLabel.MatchString(label) {
			return nil, false
		}
	}
	return u, true
}

func (c viewConfig) origins() (map[string]string, error) {
	origins := make(map[string]string)
	for _, raw := range append([]string{c.externalURL}, c.aliases...) {
		u, ok := httpsURL(raw)
		if !ok || u.ForceQuery || u.RawQuery != "" || (u.EscapedPath() != "" && u.EscapedPath() != "/") {
			return nil, errors.New("--external-url and each --alias must be an HTTPS origin without a path, query or fragment")
		}
		host := strings.TrimSuffix(strings.ToLower(u.Host), ":443")
		origins[host] = "https://" + host
		if u.Port() == "" || u.Port() == "443" {
			origins[host+":443"] = origins[host]
		}
	}
	// Preserve the exact issuer including any path or trailing slash. It
	// identifies the provider in ID tokens and in existing upload receipts.
	u, ok := httpsURL(c.issuer)
	if !ok || u.ForceQuery || u.RawQuery != "" {
		return nil, errors.New("--oidc-issuer must be an HTTPS issuer URL without query or fragment")
	}
	if !clientIDPattern.MatchString(c.clientID) {
		return nil, errors.New("--oidc-client-id must contain 1 to 255 printable ASCII characters without spaces")
	}
	return origins, nil
}
