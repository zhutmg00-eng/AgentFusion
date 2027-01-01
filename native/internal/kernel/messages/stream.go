package messages

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	"agentfusion/native/internal/kernel/sse"
	"agentfusion/native/internal/kernel/transport"
	"agentfusion/native/internal/kernel/usage"
)

const (
	maxJSON    = 32 << 20
	maxContent = 32 << 20
	maxBlocks  = 8192
)

var reachedTerminal = errors.New("messages: terminal")

type block struct {
	typ, id, name    string
	text, sig, input strings.Builder
	ended            bool
}
type state struct {
	id, key, reason string
	us              usage.Usage
	blocks          map[int]*block
	n               int
	send            func(obj) error
}

func errEvent(message string, retry bool, code any) obj {
	e := obj{"type": "error", "message": message, "retryable": retry}
	if code != nil && code != "" {
		e["code"] = code
	}
	return e
}
func aborted() obj { return errEvent("aborted", false, "aborted") }
func clean(s, key string) string {
	if key != "" {
		s = strings.ReplaceAll(s, key, "***")
	}
	s = strings.Join(strings.Fields(s), " ")
	rr := []rune(s)
	if len(rr) > 300 {
		s = string(rr[:300]) + "…"
	}
	return s
}
func rawArgs(raw string) (obj, string) {
	if strings.TrimSpace(raw) == "" {
		return obj{}, ""
	}
	var value any
	if err := json.Unmarshal([]byte(raw), &value); err != nil {
		return obj{}, "工具参数不是合法 JSON：" + err.Error()
	}
	if o := object(value); o != nil {
		return o, ""
	}
	return obj{}, "工具参数不是 JSON 对象"
}
func endBlock(b *block) obj {
	b.ended = true
	args, detail := rawArgs(b.input.String())
	v := obj{"type": "tool_call_end", "id": b.id, "name": b.name, "args": args}
	if detail != "" {
		v["argumentsError"] = detail
	}
	return v
}
func (s *state) sorted() []int {
	keys := make([]int, 0, len(s.blocks))
	for k := range s.blocks {
		keys = append(keys, k)
	}
	sort.Ints(keys)
	return keys
}
func (s *state) finish() error {
	var hasTool bool
	content := make([]any, 0)
	for _, k := range s.sorted() {
		b := s.blocks[k]
		switch b.typ {
		case "text":
			if b.text.Len() > 0 {
				content = append(content, text(b.text.String()))
			}
		case "thinking":
			if b.text.Len() > 0 || b.sig.Len() > 0 {
				x := obj{"type": "thinking", "text": b.text.String()}
				if b.sig.Len() > 0 {
					x["signature"] = b.sig.String()
				}
				content = append(content, x)
			}
		case "tool_use":
			hasTool = true
			if !b.ended {
				if err := s.send(endBlock(b)); err != nil {
					return err
				}
			}
			args, detail := rawArgs(b.input.String())
			x := obj{"type": "tool_call", "id": b.id, "name": b.name, "args": args}
			if detail != "" {
				x["argumentsError"] = detail
			}
			content = append(content, x)
		}
	}
	reason := "stop"
	switch s.reason {
	case "end_turn", "stop_sequence", "refusal":
	case "max_tokens", "model_context_window_exceeded":
		reason = "length"
	case "tool_use":
		reason = "tool_calls"
	default:
		if hasTool {
			reason = "tool_calls"
		}
	}
	msg := obj{"role": "assistant", "content": content, "stopReason": reason, "model": s.id, "timestamp": time.Now().UnixMilli(), "usage": s.us}
	if err := s.send(obj{"type": "usage", "usage": s.us}); err != nil {
		return err
	}
	if err := s.send(obj{"type": "finish", "reason": reason, "message": msg}); err != nil {
		return err
	}
	return reachedTerminal
}
func (s *state) frame(f sse.Frame) error {
	var p obj
	if json.Unmarshal([]byte(f.Data), &p) != nil || p == nil {
		return nil
	}
	typ := str(p["type"])
	if typ == "" {
		typ = f.Event
	}
	if typ == "error" || f.Event == "error" {
		d := object(p["error"])
		t := str(d["type"])
		if t == "" {
			t = f.Event
		}
		detail := str(d["message"])
		if detail == "" {
			detail = str(p["message"])
		}
		detail = clean(detail, s.key)
		if detail == "" {
			detail = "模型流错误"
		}
		retry := t == "overloaded_error" || t == "api_error" || t == "rate_limit_error" || t == "timeout_error"
		if err := s.send(errEvent(detail, retry, t)); err != nil {
			return err
		}
		return reachedTerminal
	}
	idx := 0
	if n, ok := numeric(p["index"]); ok && n == float64(int(n)) {
		idx = int(n)
	} else if typ == "content_block_start" {
		idx = len(s.blocks)
	}
	b := s.blocks[idx]
	update := func(v string, buf *strings.Builder) error {
		s.n += len(v)
		if s.n > maxContent {
			return errors.New("模型内容超过本地接收上限")
		}
		buf.WriteString(v)
		return nil
	}
	switch typ {
	case "message_start":
		s.us = usage.Anthropic(s.us, object(object(p["message"])["usage"]))
	case "message_delta":
		d := object(p["delta"])
		if reason := str(d["stop_reason"]); reason != "" {
			s.reason = reason
		}
		s.us = usage.Anthropic(s.us, object(p["usage"]))
	case "message_stop":
		return s.finish()
	case "content_block_start":
		source := object(p["content_block"])
		t := str(source["type"])
		if t != "text" && t != "thinking" && t != "tool_use" {
			return nil
		}
		if b == nil && len(s.blocks) >= maxBlocks {
			return errors.New("模型内容块超过本地接收上限")
		}
		b = &block{typ: t}
		s.blocks[idx] = b
		if t == "tool_use" {
			b.id = str(source["id"])
			if source["id"] == nil {
				b.id = fmt.Sprintf("tool_%d", idx)
			}
			b.name = str(source["name"])
			if o := object(source["input"]); len(o) > 0 {
				data, err := json.Marshal(o)
				if err != nil {
					return err
				}
				if err = update(string(data), &b.input); err != nil {
					return err
				}
			}
			return s.send(obj{"type": "tool_call_start", "id": b.id, "name": b.name})
		}
		prop := "text"
		if t == "thinking" {
			prop = "thinking"
			if err := update(str(source["signature"]), &b.sig); err != nil {
				return err
			}
		}
		value := str(source[prop])
		if value != "" {
			if err := update(value, &b.text); err != nil {
				return err
			}
			return s.send(obj{"type": t + "_delta", "delta": value})
		}
	case "content_block_delta":
		d := object(p["delta"])
		dt := str(d["type"])
		switch dt {
		case "text_delta", "thinking_delta":
			t := strings.TrimSuffix(dt, "_delta")
			v := str(d[t])
			if v == "" {
				return nil
			}
			if b == nil || b.typ != t {
				if b == nil && len(s.blocks) >= maxBlocks {
					return errors.New("模型内容块超过本地接收上限")
				}
				b = &block{typ: t}
				s.blocks[idx] = b
			}
			if err := update(v, &b.text); err != nil {
				return err
			}
			return s.send(obj{"type": dt, "delta": v})
		case "signature_delta":
			if b != nil && b.typ == "thinking" {
				return update(str(d["signature"]), &b.sig)
			}
		case "input_json_delta":
			if b != nil && b.typ == "tool_use" {
				v := str(d["partial_json"])
				if v != "" {
					if err := update(v, &b.input); err != nil {
						return err
					}
					return s.send(obj{"type": "tool_call_delta", "id": b.id, "delta": v})
				}
			}
		}
	case "content_block_stop":
		if b != nil && b.typ == "tool_use" && !b.ended {
			return s.send(endBlock(b))
		}
	}
	return nil
}
func (s *state) plain(r io.Reader) error {
	data, err := io.ReadAll(io.LimitReader(r, maxJSON+1))
	if err != nil {
		return err
	}
	if len(data) > maxJSON {
		return errors.New("模型 JSON 超过本地接收上限")
	}
	var p obj
	if json.Unmarshal(data, &p) != nil || p == nil || (p["content"] == nil && p["type"] != "message") {
		d := clean(str(object(p["error"])["message"]), s.key)
		if d != "" {
			d = "模型请求失败：" + d
		} else {
			d = "模型响应格式无法解析"
		}
		if err := s.send(errEvent(d, true, nil)); err != nil {
			return err
		}
		return reachedTerminal
	}
	s.us = usage.Anthropic(s.us, object(p["usage"]))
	s.reason = str(p["stop_reason"])
	for i, x := range list(p["content"]) {
		if i >= maxBlocks {
			return errors.New("模型内容块超过本地接收上限")
		}
		v := object(x)
		b := &block{typ: str(v["type"])}
		s.blocks[i] = b
		switch b.typ {
		case "text", "thinking":
			b.text.WriteString(str(v[b.typ]))
			if b.typ == "thinking" {
				b.sig.WriteString(str(v["signature"]))
			}
			if b.text.Len() > 0 {
				if err := s.send(obj{"type": b.typ + "_delta", "delta": b.text.String()}); err != nil {
					return err
				}
			}
		case "tool_use":
			b.id = str(v["id"])
			b.name = str(v["name"])
			if o := object(v["input"]); o != nil {
				data, err := json.Marshal(o)
				if err != nil {
					return err
				}
				b.input.Write(data)
			}
			if err := s.send(obj{"type": "tool_call_start", "id": b.id, "name": b.name}); err != nil {
				return err
			}
			if err := s.send(endBlock(b)); err != nil {
				return err
			}
		}
	}
	return s.finish()
}

// Stream performs a single POST. Callback errors and context cancellation
// stop delivery; provider failures are terminal model events, never auto-retried.
func Stream(ctx context.Context, model, request map[string]any, apiKey string, client *http.Client, emit func(map[string]any) error) error {
	if ctx == nil || emit == nil {
		return errors.New("messages: context and callback required")
	}
	if ctx.Err() != nil {
		return emit(aborted())
	}
	base, verr := transport.Endpoint(str(model["baseUrl"]))
	if verr != nil {
		return emit(errEvent("模型端点地址无效："+verr.Error(), false, nil))
	}
	endpoint := base + "/v1/messages"
	if strings.HasSuffix(base, "/v1") {
		endpoint = base + "/messages"
	}
	u, err := url.Parse(endpoint)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return emit(errEvent("模型端点地址无效", false, nil))
	}
	wire, err := json.Marshal(Body(model, request))
	if err != nil {
		return emit(errEvent("模型请求参数无法编码", false, nil))
	}
	guard := transport.NewGuard(ctx, client)
	defer guard.Close()
	req, err := http.NewRequestWithContext(guard.Context(), http.MethodPost, u.String(), bytes.NewReader(wire))
	if err != nil {
		return emit(errEvent("模型端点地址无效", false, nil))
	}
	req.GetBody = nil // Do not let the HTTP transport rebuild a POST body for replay.
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")
	req.Header.Set("anthropic-version", "2023-06-01")
	if apiKey != "" {
		req.Header.Set("x-api-key", apiKey)
	}
	// No total deadline: the guard bounds header wait and body inactivity only.
	resp, err := guard.Do(client, req)
	if err != nil {
		if ctx.Err() != nil {
			return emit(aborted())
		}
		return emit(errEvent("模型请求失败："+clean(err.Error(), apiKey), true, nil))
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return emit(errEvent("模型请求失败：服务器重定向被拒绝", true, nil))
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		status := resp.StatusCode
		d, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<10))
		if ctx.Err() != nil {
			return emit(aborted())
		}
		m := fmt.Sprintf("模型请求失败（HTTP %d）", status)
		if detail := clean(string(d), apiKey); detail != "" {
			m += "：" + detail
		}
		return emit(errEvent(m, status == 408 || status == 429 || status >= 500, status))
	}
	var consumerErr error
	s := state{id: str(model["id"]), key: apiKey, blocks: make(map[int]*block), send: func(e obj) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err := emit(e); err != nil {
			consumerErr = err
			return err
		}
		return nil
	}}
	if err = s.send(obj{"type": "start", "model": s.id}); err == nil {
		if strings.Contains(strings.ToLower(resp.Header.Get("Content-Type")), "json") {
			err = s.plain(resp.Body)
		} else {
			err = sse.Decode(resp.Body, 0, s.frame)
		}
	}
	if consumerErr != nil {
		return consumerErr
	}
	if errors.Is(err, reachedTerminal) {
		return nil
	}
	if ctx.Err() != nil {
		return emit(aborted())
	}
	if err != nil {
		return emit(errEvent(clean(err.Error(), apiKey), true, nil))
	}
	return emit(errEvent("模型流在 message_stop 前中断", true, nil))
}
