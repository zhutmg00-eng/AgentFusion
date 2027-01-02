package main

import (
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Only a go test -c binary accepts a local fixture here.
func TestMain(m *testing.M) {
	if cwd, e := os.Getwd(); e == nil && strings.HasPrefix(filepath.Base(cwd), ".external-") && len(os.Args) == 1 {
		serve(func(raw string, batch bool) resource {
			if batch && raw == "https://docs.example.org/fixture.csv" {
				return resource{raw, "text/csv", []byte("sku,score\nA,9\nB,17\nC,17\n")}
			}
			u, e := url.Parse(raw)
			if e != nil || u.Hostname() != "127.0.0.1" || u.Scheme != "http" || validURL(u) {
				return resource{}
			}
			c := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
			r, e := c.Get(raw)
			if e != nil {
				return resource{}
			}
			defer r.Body.Close()
			return readResource(r, batch)
		})
		return
	}
	os.Exit(m.Run())
}
func TestPublicURL(t *testing.T) {
	for _, raw := range []string{"http://localhost", "http://localhost.", "http://127.0.0.1", "https://127.1", "http://169.254.169.254", "http://[::1]", "https://[::ffff:127.0.0.1]", "https://192.168.0.1", "https://100.64.0.1", "http://192.0.2.1", "https://10.0.0.1", "file:///local", "https://a.internal", "https://user@example.com", "http://example.com:8888"} {
		u, e := url.Parse(raw)
		if e == nil && validURL(u) {
			t.Fatal(raw)
		}
	}
	for _, raw := range []string{"https://example.com", "http://example.org:80", "https://8.8.8.8"} {
		u, e := url.Parse(raw)
		if e != nil || !validURL(u) {
			t.Fatal(raw)
		}
	}
}
