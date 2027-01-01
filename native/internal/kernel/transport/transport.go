// Package transport holds the HTTP pieces the three model adapters (chat,
// responses, messages) must share: one endpoint rule and one timeout model.
//
// Timeout model: no total deadline. A stream may legitimately run for many
// minutes, so the caller's context owns the overall lifetime. What is bounded
// is waiting for response headers or a body read, excluding consumer work.
package transport

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

const (
	DefaultHeaderTimeout = 3 * time.Minute
	DefaultIdleTimeout   = 2 * time.Minute
)

var (
	ErrHeaderTimeout = errors.New("模型响应头超时")
	ErrIdleTimeout   = errors.New("模型流空闲超时")
	ErrEndpoint      = errors.New("模型地址无效")
	ErrNeedsHTTPS    = errors.New("模型地址需要 HTTPS")
)

// Endpoint validates a model base URL and returns it trimmed of surrounding
// space and trailing slashes. Rules: absolute http(s) URL with a host, no
// userinfo, query, fragment or backslash; plain http only to a loopback host.
func Endpoint(raw string) (string, error) {
	base := strings.TrimRight(strings.TrimSpace(raw), "/")
	u, e := url.Parse(base)
	if e != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Scheme != "http" && u.Scheme != "https") || strings.ContainsAny(base, "?#\\") {
		return "", ErrEndpoint
	}
	if u.Scheme == "http" && !Loopback(u.Hostname()) {
		return "", ErrNeedsHTTPS
	}
	return base, nil
}

// Loopback reports whether host is localhost or a loopback IP literal.
func Loopback(host string) bool {
	ip := net.ParseIP(host)
	return strings.EqualFold(host, "localhost") || ip != nil && ip.IsLoopback()
}

// Guard bounds header wait and body inactivity for one request. Its context
// is derived from the caller's; the caller's own cancellation stays visible
// through the parent, so an adapter can tell "user stopped" from "timed out".
type Guard struct {
	ctx     context.Context
	cancel  context.CancelCauseFunc
	header  time.Duration
	idle    time.Duration
	mu      sync.Mutex
	timer   *time.Timer
	expired error
}

// NewGuard derives a guarded context. A client's Timeout, when set, is honoured
// as the per-wait bound (header and idle), never as a total duration.
func NewGuard(parent context.Context, client *http.Client) *Guard {
	g := &Guard{header: DefaultHeaderTimeout, idle: DefaultIdleTimeout}
	if client != nil && client.Timeout > 0 {
		g.header, g.idle = client.Timeout, client.Timeout
	}
	g.ctx, g.cancel = context.WithCancelCause(parent)
	return g
}

// WithLimits overrides the header and idle bounds (zero keeps the current one).
func (g *Guard) WithLimits(header, idle time.Duration) *Guard {
	if header > 0 {
		g.header = header
	}
	if idle > 0 {
		g.idle = idle
	}
	return g
}

func (g *Guard) Context() context.Context { return g.ctx }

// Expired returns ErrHeaderTimeout or ErrIdleTimeout once a bound fired.
func (g *Guard) Expired() error { g.mu.Lock(); defer g.mu.Unlock(); return g.expired }

// Close releases the timer and the derived context.
func (g *Guard) Close() {
	g.disarm()
	g.cancel(nil)
}

func (g *Guard) arm(d time.Duration, cause error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.timer != nil {
		g.timer.Stop()
	}
	if g.expired != nil {
		return
	}
	var timer *time.Timer
	timer = time.AfterFunc(d, func() {
		g.mu.Lock()
		// Stop cannot retract a callback already waiting for the mutex.
		if timer != g.timer {
			g.mu.Unlock()
			return
		}
		g.expired = cause
		g.mu.Unlock()
		g.cancel(cause)
	})
	g.timer = timer
}

func (g *Guard) disarm() {
	g.mu.Lock()
	if g.timer != nil {
		g.timer.Stop()
		g.timer = nil
	}
	g.mu.Unlock()
}

// Client returns a copy of client with no total Timeout and redirects refused
// (the POST is never replayed to a new location).
func Client(client *http.Client) *http.Client {
	var c http.Client
	if client != nil {
		c = *client
	}
	c.Timeout = 0
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &c
}

// Do sends req (which must carry g.Context()) with the header bound armed, and
// on success wraps the body so each read re-arms the idle bound.
func (g *Guard) Do(client *http.Client, req *http.Request) (*http.Response, error) {
	g.arm(g.header, ErrHeaderTimeout)
	resp, e := Client(client).Do(req)
	g.disarm()
	if e != nil {
		if x := g.Expired(); x != nil {
			return nil, x
		}
		return nil, e
	}
	resp.Body = &idleBody{ReadCloser: resp.Body, g: g}
	return resp, nil
}

type idleBody struct {
	io.ReadCloser
	g *Guard
}

func (b *idleBody) Read(p []byte) (int, error) {
	b.g.arm(b.g.idle, ErrIdleTimeout)
	n, e := b.ReadCloser.Read(p)
	b.g.disarm()
	if x := b.g.Expired(); x != nil && e != nil && !errors.Is(e, io.EOF) {
		return n, x
	}
	return n, e
}

func (b *idleBody) Close() error { b.g.disarm(); return b.ReadCloser.Close() }
