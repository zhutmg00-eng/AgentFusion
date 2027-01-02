// Package pagepolicy validates the complete batch before asking permission or making a request.
// Runtime DNS pinning, TLS, redirect and body limits are separate transport checks.
package pagepolicy

import (
	"net/netip"
	"net/url"
	"strings"
	"unicode"
)

func PublicDocument(raw string) bool {
	if len(raw) == 0 || len(raw) > 1024 || !strings.HasPrefix(raw, "https://") || strings.ContainsAny(raw, "#\\") || strings.IndexFunc(raw, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) >= 0 {
		return false
	}
	u, e := url.Parse(raw)
	if e != nil || u.User != nil || u.Opaque != "" || u.Host == "" || strings.ContainsAny(u.Host, ":%[]") {
		return false
	}
	name := strings.ToLower(u.Hostname())
	if _, e := netip.ParseAddr(name); e == nil {
		return false
	}
	labels := strings.Split(name, ".")
	if len(labels) < 2 || len(name) > 253 {
		return false
	}
	for _, l := range labels {
		if len(l) < 1 || len(l) > 63 || l[0] == '-' || l[len(l)-1] == '-' {
			return false
		}
		for _, c := range l {
			if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-') {
				return false
			}
		}
	}
	last := labels[len(labels)-1]
	if last[len(last)-1] < 'a' || last[len(last)-1] > 'z' {
		return false
	}
	switch last {
	case "localhost", "local", "internal", "arpa", "lan", "home", "corp", "test", "invalid", "onion":
		return false
	}
	for _, component := range []string{u.EscapedPath(), u.RawQuery} {
		x, e := url.QueryUnescape(component)
		if e != nil || strings.Contains(x, "\\") || strings.IndexFunc(x, unicode.IsControl) >= 0 {
			return false
		}
		x = strings.ToLower(x)
		for _, key := range []string{"token=", "secret=", "password=", "api_key=", "api-key=", "apikey=", "authorization=", "signature="} {
			if strings.Contains(x, key) {
				return false
			}
		}
	}
	return true
}
func Batch(urls []string) bool {
	if len(urls) == 0 || len(urls) > 6 {
		return false
	}
	seen := map[string]bool{}
	for _, u := range urls {
		if !PublicDocument(u) || seen[u] {
			return false
		}
		seen[u] = true
	}
	return true
}
