// Package client is the typed loopback client for the bundled Node service
// (docs/API.md, docs/DESKTOP_PROTOCOL.md §4).
//
// The transport never uses a proxy, never follows redirects and refuses to dial
// anything but a loopback address. The access token is injected as
// Authorization: Bearer by this package and is never written to URLs, error
// strings or logs.
package client

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Error kinds reported by *Error.
type ErrorKind string

// Error kinds. Each one maps to a sentinel usable with errors.Is.
const (
	KindInvalidBaseURL ErrorKind = "invalid_base_url"
	KindInvalidRequest ErrorKind = "invalid_request"
	KindNetwork        ErrorKind = "network"
	KindUnauthorized   ErrorKind = "unauthorized"
	KindForbidden      ErrorKind = "forbidden"
	KindNotFound       ErrorKind = "not_found"
	KindConflict       ErrorKind = "conflict"
	KindServer         ErrorKind = "server"
	KindStatus         ErrorKind = "status"
	KindDecode         ErrorKind = "decode"
	KindStream         ErrorKind = "stream"
)

// Sentinels for errors.Is.
var (
	ErrInvalidBaseURL = errors.New("client: base url must be an explicit loopback http url")
	ErrInvalidRequest = errors.New("client: invalid request")
	ErrNetwork        = errors.New("client: network error")
	ErrUnauthorized   = errors.New("client: unauthorized")
	ErrForbidden      = errors.New("client: forbidden")
	ErrNotFound       = errors.New("client: not found")
	ErrConflict       = errors.New("client: conflict")
	ErrServer         = errors.New("client: server error")
	ErrStatus         = errors.New("client: unexpected status")
	ErrDecode         = errors.New("client: decode error")
	ErrStream         = errors.New("client: stream error")
	ErrRedirect       = errors.New("client: redirect blocked")
	ErrFrameTooLarge  = errors.New("client: event frame too large")
)

// Error is a typed failure of one request. It carries the status code and a
// short summary of the response body, never the access token.
type Error struct {
	Kind   ErrorKind
	Op     string
	Status int
	// Body is a bounded, whitespace-collapsed summary of the response body.
	Body string
	// RawBody retains up to 64 KiB of token-redacted response body for typed
	// conflict parsing (e.g. VISION_MODEL_REQUIRED, REFERENCE_STALE).
	RawBody []byte
	Err     error
}

// Error implements the error interface.
func (e *Error) Error() string {
	var sb strings.Builder
	sb.WriteString("client: ")
	if e.Op != "" {
		sb.WriteString(e.Op + ": ")
	}
	switch e.Kind {
	case KindUnauthorized:
		sb.WriteString("401 unauthorized")
	case KindForbidden:
		sb.WriteString("403 forbidden")
	case KindNotFound:
		sb.WriteString("404 not found")
	case KindConflict:
		sb.WriteString("409 conflict")
	case KindServer:
		sb.WriteString(fmt.Sprintf("服务端错误 %d", e.Status))
	case KindStatus:
		sb.WriteString(fmt.Sprintf("意外的状态码 %d", e.Status))
	default:
		sb.WriteString(string(e.Kind))
	}
	if e.Body != "" {
		sb.WriteString(": " + e.Body)
	}
	if e.Err != nil {
		sb.WriteString(": " + e.Err.Error())
	}
	return sb.String()
}

// Unwrap exposes the transport or decode cause.
func (e *Error) Unwrap() error { return e.Err }

// Is maps the kind to its sentinel so errors.Is works for every kind.
func (e *Error) Is(target error) bool {
	sentinel := map[ErrorKind]error{
		KindInvalidBaseURL: ErrInvalidBaseURL,
		KindInvalidRequest: ErrInvalidRequest,
		KindNetwork:        ErrNetwork,
		KindUnauthorized:   ErrUnauthorized,
		KindForbidden:      ErrForbidden,
		KindNotFound:       ErrNotFound,
		KindConflict:       ErrConflict,
		KindServer:         ErrServer,
		KindStatus:         ErrStatus,
		KindDecode:         ErrDecode,
		KindStream:         ErrStream,
	}[e.Kind]
	return sentinel != nil && target == sentinel
}

const (
	defaultRequestTimeout = 30 * time.Second
	defaultDialTimeout    = 5 * time.Second
	maxResponseBytes      = 12 << 20
	maxErrorBodyBytes     = 512
	maxErrorRawBytes      = 64 << 10
)

// Client talks to one desktop service instance over loopback.
type Client struct {
	// BaseURL is http://127.0.0.1:<port> (no trailing slash).
	BaseURL string
	// Token is the per-instance access token from the ready frame.
	Token string
	// HTTPClient is shared by every request. New builds a safe default.
	HTTPClient *http.Client
	// RequestTimeout bounds a single non-streaming request. Zero means
	// defaultRequestTimeout; streaming (SSE) requests are never bounded by it.
	RequestTimeout time.Duration
}

// New builds a Client with a transport that ignores proxy settings, blocks
// redirects and only dials loopback.
func New(baseURL, token string) (*Client, error) {
	normalized, err := normalizeBaseURL(baseURL)
	if err != nil {
		return nil, err
	}
	return &Client{
		BaseURL:    normalized,
		Token:      token,
		HTTPClient: NewHTTPClient(),
	}, nil
}

// NewHTTPClient returns the hardened client used for every service request.
func NewHTTPClient() *http.Client {
	return &http.Client{
		Transport:     NewTransport(),
		CheckRedirect: blockRedirect,
		// No global timeout: SSE responses stay open. Each non-streaming
		// request gets its own deadline from Do.
		Timeout: 0,
	}
}

// NewTransport returns a transport that never consults a proxy and refuses to
// dial non-loopback addresses.
func NewTransport() *http.Transport {
	dialer := &net.Dialer{Timeout: defaultDialTimeout, KeepAlive: 30 * time.Second}
	return &http.Transport{
		// DESKTOP_PROTOCOL.md §4 / MYGO_DESKTOP.md §3.5: never proxy loopback.
		Proxy: nil,
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			host, _, err := net.SplitHostPort(addr)
			if err != nil {
				return nil, &Error{Kind: KindNetwork, Op: "dial " + addr, Err: err}
			}
			if !isLoopbackHost(host) {
				return nil, &Error{Kind: KindNetwork, Op: "dial " + addr, Err: errors.New("拒绝连接非回环地址")}
			}
			return dialer.DialContext(ctx, network, addr)
		},
		ForceAttemptHTTP2:     false,
		MaxIdleConns:          8,
		MaxIdleConnsPerHost:   4,
		IdleConnTimeout:       30 * time.Second,
		TLSHandshakeTimeout:   defaultDialTimeout,
		ExpectContinueTimeout: time.Second,
		// Compression would make SSE bytes opaque to the reader for no gain on
		// loopback.
		DisableCompression: true,
	}
}

func blockRedirect(req *http.Request, via []*http.Request) error {
	return &Error{Kind: KindNetwork, Op: req.Method + " " + req.URL.Path, Err: ErrRedirect}
}

func isLoopbackHost(host string) bool {
	h := strings.Trim(host, "[]")
	if strings.EqualFold(h, "localhost") {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}

func normalizeBaseURL(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", &Error{Kind: KindInvalidBaseURL, Err: errors.New("BaseURL 为空")}
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return "", &Error{Kind: KindInvalidBaseURL, Err: err}
	}
	if u.Scheme != "http" {
		return "", &Error{Kind: KindInvalidBaseURL, Err: fmt.Errorf("只允许 http，得到 %q", u.Scheme)}
	}
	if u.User != nil {
		return "", &Error{Kind: KindInvalidBaseURL, Err: errors.New("BaseURL 不能带用户信息")}
	}
	if u.Port() == "" {
		return "", &Error{Kind: KindInvalidBaseURL, Err: errors.New("BaseURL 必须给出端口")}
	}
	if !isLoopbackHost(u.Hostname()) {
		return "", &Error{Kind: KindInvalidBaseURL, Err: fmt.Errorf("只允许回环地址，得到 %q", u.Hostname())}
	}
	if u.Path != "" && u.Path != "/" {
		return "", &Error{Kind: KindInvalidBaseURL, Err: errors.New("BaseURL 不能带路径")}
	}
	if u.RawQuery != "" || u.Fragment != "" {
		return "", &Error{Kind: KindInvalidBaseURL, Err: errors.New("BaseURL 不能带查询串")}
	}
	return "http://" + u.Host, nil
}

func (c *Client) httpClient() *http.Client {
	if c.HTTPClient != nil {
		return c.HTTPClient
	}
	return NewHTTPClient()
}

func (c *Client) baseURL() (string, error) {
	if c.BaseURL == "" {
		return "", &Error{Kind: KindInvalidBaseURL, Err: errors.New("BaseURL 为空")}
	}
	return strings.TrimRight(c.BaseURL, "/"), nil
}

// NewRequest builds a request against the service with the bearer token and
// the JSON content type. path must start with "/".
func (c *Client) NewRequest(ctx context.Context, method, path string, payload any) (*http.Request, error) {
	base, err := c.baseURL()
	if err != nil {
		return nil, err
	}
	if !strings.HasPrefix(path, "/") || strings.HasPrefix(path, "//") {
		return nil, &Error{Kind: KindInvalidRequest, Err: fmt.Errorf("路径必须以单个 / 开头: %q", path)}
	}
	var body io.Reader
	if payload != nil {
		encoded, err := json.Marshal(payload)
		if err != nil {
			return nil, &Error{Kind: KindInvalidRequest, Err: err}
		}
		body = bytes.NewReader(encoded)
	}
	req, err := http.NewRequestWithContext(ctx, method, base+path, body)
	if err != nil {
		return nil, &Error{Kind: KindInvalidRequest, Err: err}
	}
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Accept", "application/json")
	if path == "/api/sessions" || strings.HasSuffix(path, "/messages") {
		if id, _ := ctx.Value(admissionKey{}).(string); method == "POST" && id != "" {
			req.Header.Set("X-AF-Admission", id)
		}
	}
	// DESKTOP_PROTOCOL.md §4: the desktop gate rejects any Origin header, so the
	// loopback client never sends one, and it authenticates every request.
	if c.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.Token)
	}
	return req, nil
}

func opName(req *http.Request) string { return req.Method + " " + req.URL.Path }

// Do performs one request and returns the response body. Non-2xx responses and
// transport failures come back as *Error.
func (c *Client) Do(ctx context.Context, method, path string, payload any) ([]byte, error) {
	req, err := c.NewRequest(ctx, method, path, payload)
	if err != nil {
		return nil, err
	}
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		timeout := c.RequestTimeout
		if timeout <= 0 {
			timeout = defaultRequestTimeout
		}
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
		req = req.WithContext(ctx)
	}
	resp, err := c.httpClient().Do(req)
	if err != nil {
		return nil, transportError(opName(req), req, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if err := errorForResponse(opName(req), resp, c.Token); err != nil {
		return nil, err
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return nil, &Error{Kind: KindNetwork, Op: opName(req), Err: err}
	}
	return body, nil
}

// DoJSON performs a request and decodes the JSON response into out (when out
// is non-nil).
func (c *Client) DoJSON(ctx context.Context, method, path string, payload, out any) error {
	body, err := c.Do(ctx, method, path, payload)
	if err != nil {
		return err
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(body, out); err != nil {
		return &Error{Kind: KindDecode, Op: method + " " + path, Err: err}
	}
	return nil
}

func transportError(op string, req *http.Request, err error) error {
	var cerr *Error
	if errors.As(err, &cerr) {
		if cerr.Op == "" {
			cerr.Op = op
		}
		return cerr
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return &Error{Kind: KindNetwork, Op: op, Err: err}
	}
	// url.Error repeats the URL only (never the headers), which is safe.
	return &Error{Kind: KindNetwork, Op: op, Err: err}
}

func errorForResponse(op string, resp *http.Response, token string) error {
	status := resp.StatusCode
	if status >= 200 && status < 300 {
		return nil
	}
	body, raw := readErrorBody(resp.Body, token)
	kind := KindStatus
	switch {
	case status == http.StatusUnauthorized:
		kind = KindUnauthorized
	case status == http.StatusForbidden:
		kind = KindForbidden
	case status == http.StatusNotFound:
		kind = KindNotFound
	case status == http.StatusConflict:
		kind = KindConflict
	case status >= 500:
		kind = KindServer
	}
	return &Error{Kind: kind, Op: op, Status: status, Body: body, RawBody: raw}
}

// readErrorBody reads a bounded token-redacted error body and its short log summary.
func readErrorBody(r io.Reader, token string) (string, []byte) {
	if r == nil {
		return "", nil
	}
	data, err := io.ReadAll(io.LimitReader(r, maxErrorRawBytes))
	if err != nil {
		return "", nil
	}
	text := string(data)
	if token != "" {
		text = strings.ReplaceAll(text, token, "<token>")
	}
	raw := []byte(text)
	summary := strings.Join(strings.Fields(text), " ")
	if len(summary) > maxErrorBodyBytes {
		summary = strings.ToValidUTF8(summary[:maxErrorBodyBytes], "")
		summary += "…"
	}
	return summary, raw
}

// Redact removes the access token from any string before it is logged.
func (c *Client) Redact(s string) string {
	if c.Token == "" {
		return s
	}
	return strings.ReplaceAll(s, c.Token, "<token>")
}

// String keeps the token out of %v / %+v output.
func (c *Client) String() string {
	token := "<none>"
	if c.Token != "" {
		token = fmt.Sprintf("<%d chars redacted>", len(c.Token))
	}
	return fmt.Sprintf("client.Client{base:%s token:%s}", c.BaseURL, token)
}

// GoString keeps the token out of %#v output.
func (c *Client) GoString() string { return c.String() }
