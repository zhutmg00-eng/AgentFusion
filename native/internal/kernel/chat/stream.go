package chat

import (
	"agentfusion/native/internal/kernel/chatresp"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Stream sends one POST, with no redirect or hidden retry; callers own cancellation.
func Stream(ctx context.Context, model, request map[string]any, apiKey string, client *http.Client, emit func(map[string]any) error) error {
	if ctx == nil || emit == nil {
		return errors.New("missing context or event receiver")
	}
	aborted := func() error {
		return emit(obj{"type": "error", "code": "aborted", "message": "aborted", "retryable": false})
	}
	fail := func(msg string, retry bool) error {
		return emit(obj{"type": "error", "message": msg, "retryable": retry})
	}
	if ctx.Err() != nil {
		return aborted()
	}
	base := strings.TrimRight(strings.TrimSpace(s(model["baseUrl"])), "/")
	u, e := url.Parse(base)
	if e != nil || u.Host == "" || u.User != nil || (u.Scheme != "http" && u.Scheme != "https") || strings.ContainsAny(base, "?#\\") {
		return fail("模型地址无效", false)
	}
	ip := net.ParseIP(u.Hostname())
	if u.Scheme == "http" && !(strings.EqualFold(u.Hostname(), "localhost") || ip != nil && ip.IsLoopback()) {
		return fail("模型地址需要 HTTPS", false)
	}
	body, e := BuildBody(model, request)
	if e != nil {
		return fail("模型请求体无效", false)
	}
	js, e := asJSON(body)
	if e != nil {
		return fail("模型请求体无效", false)
	}
	req, e := http.NewRequestWithContext(ctx, http.MethodPost, base+"/chat/completions", strings.NewReader(js))
	if e != nil {
		return fail("模型请求无效", false)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")
	if apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+apiKey)
	}
	hc := &http.Client{Timeout: 3 * time.Minute}
	if client != nil {
		hc.Transport = client.Transport
		if client.Timeout > 0 {
			hc.Timeout = client.Timeout
		}
	}
	redirected := errors.New("redirect rejected")
	hc.CheckRedirect = func(*http.Request, []*http.Request) error { return redirected }
	resp, e := hc.Do(req)
	if e != nil {
		if ctx.Err() != nil {
			return aborted()
		}
		if errors.Is(e, redirected) {
			return fail("模型网关拒绝重定向", true)
		}
		return fail("模型请求失败", true)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		var detail string
		raw, er := io.ReadAll(io.LimitReader(resp.Body, 32769))
		if ctx.Err() != nil {
			return aborted()
		}
		if er == nil && len(raw) <= 32768 {
			detail = string(raw)
			if apiKey != "" {
				detail = strings.ReplaceAll(detail, apiKey, "***")
			}
			detail = strings.Join(strings.Fields(detail), " ")
			run := []rune(detail)
			if len(run) > 300 {
				detail = string(run[:300]) + "…"
			}
		}
		msg := "模型请求失败（HTTP " + str(resp.StatusCode) + "）"
		if detail != "" {
			msg += "：" + detail
		}
		return emit(obj{"type": "error", "message": msg, "code": resp.StatusCode, "retryable": resp.StatusCode == 408 || resp.StatusCode == 429 || resp.StatusCode >= 500})
	}
	return chatresp.Decode(ctx, s(model["id"]), resp.Header.Get("Content-Type"), resp.Body, apiKey, emit)
}
