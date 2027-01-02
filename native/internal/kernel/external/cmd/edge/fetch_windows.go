package main

import (
	"agentfusion/native/internal/kernel/external/pagepolicy"
	"context"
	"errors"
	"io"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"
)

// Select only routable IPv4 destinations. No automatic proxy, IPv6 transition
// address, DNS re-resolution or follow-up request to a different origin.
var blocked = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"), netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("192.0.0.0/24"), netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("192.88.99.0/24"), netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("198.51.100.0/24"), netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("240.0.0.0/4"), netip.MustParsePrefix("168.63.129.16/32"),
}

func public(ip netip.Addr) bool {
	if !ip.Is4() || !ip.IsGlobalUnicast() || ip.IsPrivate() {
		return false
	}
	for _, p := range blocked {
		if p.Contains(ip) {
			return false
		}
	}
	return true
}

func validURL(u *url.URL) bool {
	if u == nil || u.User != nil || u.Opaque != "" || (u.Scheme != "http" && u.Scheme != "https") {
		return false
	}
	if p := u.Port(); p != "" && !(u.Scheme == "http" && p == "80" || u.Scheme == "https" && p == "443") {
		return false
	}
	host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	if ip, e := netip.ParseAddr(host); e == nil {
		return public(ip)
	}
	end := host[strings.LastIndex(host, ".")+1:]
	if !strings.Contains(host, ".") || end == "" || strings.Trim(end, "0123456789") == "" {
		return false
	}
	switch end {
	case "localhost", "local", "internal", "arpa", "lan", "home", "corp", "test", "invalid", "onion":
		return false
	}
	return true
}

func publicDial(ctx context.Context, _, addr string) (net.Conn, error) {
	host, port, e := net.SplitHostPort(addr)
	if e != nil {
		return nil, e
	}
	ips, e := net.DefaultResolver.LookupNetIP(ctx, "ip4", host)
	if e != nil || len(ips) == 0 {
		return nil, errors.New("no public endpoint")
	}
	for i, ip := range ips {
		ips[i] = ip.Unmap()
		if !public(ips[i]) {
			return nil, errors.New("private address denied")
		}
	}
	d := net.Dialer{}
	return d.DialContext(ctx, "tcp4", net.JoinHostPort(ips[0].String(), port))
}

type resource struct {
	url, media string
	data       []byte
}

func fetchResource(raw string, batch bool) resource {
	tr := &http.Transport{DialContext: publicDial, DisableKeepAlives: true, MaxResponseHeaderBytes: 65536}
	return fetchUsing(raw, batch, tr)
}
func fetchUsing(raw string, batch bool, transport *http.Transport) resource {
	if batch && !pagepolicy.PublicDocument(raw) {
		return resource{}
	}
	u, e := url.Parse(raw)
	if e != nil || !validURL(u) {
		return resource{}
	}
	client := http.Client{Timeout: 10 * time.Second, Transport: transport, CheckRedirect: func(next *http.Request, via []*http.Request) error {
		if batch || len(via) > 3 || !validURL(next.URL) || !strings.EqualFold(next.Host, u.Host) || next.URL.Scheme != u.Scheme {
			return errors.New("redirect outside approved origin")
		}
		return nil
	}}
	req, e := http.NewRequest(http.MethodGet, u.String(), nil)
	if e != nil {
		return resource{}
	}
	req.Header.Set("Accept-Encoding", "identity")
	resp, e := client.Do(req)
	if e != nil {
		return resource{}
	}
	defer resp.Body.Close()
	return readResource(resp, batch)
}

func htmlBody(resp *http.Response) []byte { return readResource(resp, false).data }
func readResource(resp *http.Response, batch bool) resource {
	mt, params, e := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if e != nil || resp.StatusCode != 200 || resp.ContentLength > 2<<20 || resp.Header.Get("Content-Encoding") != "" && resp.Header.Get("Content-Encoding") != "identity" || params["charset"] != "" && !strings.EqualFold(params["charset"], "utf-8") {
		return resource{}
	}
	switch mt {
	case "text/html":
	case "application/json", "text/csv", "text/plain":
		if !batch {
			return resource{}
		}
	default:
		return resource{}
	}
	data, e := io.ReadAll(io.LimitReader(resp.Body, (2<<20)+1))
	if e != nil || len(data) > 2<<20 || !utf8.Valid(data) {
		return resource{}
	}
	return resource{resp.Request.URL.String(), mt, data}
}
