package responses

import (
	"encoding/json"
	"strconv"
	"strings"
	"time"

	"agentfusion/native/internal/kernel/usage"
)

type call struct {
	item, id, name string
	callID         string
	index          int
	indexed        bool
	order          int
	args           strings.Builder
	started, ended bool
}

func (c *call) externalID() string { return first(c.id, c.callID, "call_"+strconv.Itoa(c.order)) }

type streamState struct {
	model, key     string
	emit           func(obj) error
	text, thinking strings.Builder
	seen           map[string]bool
	calls          []*call
}

func newState(model, key string, emit func(obj) error) *streamState {
	return &streamState{model: model, key: key, emit: emit, seen: map[string]bool{}}
}
func (st *streamState) ensure(item, id string, index any) *call {
	f, ok := numeric(index)
	i := int(f)
	ok = ok && float64(i) == f
	for _, c := range st.calls {
		if item != "" && item == c.item || id != "" && (id == c.callID || id == c.id) || ok && c.indexed && c.index == i {
			return c
		}
	}
	c := &call{item: item, id: id, callID: id, index: i, indexed: ok, order: len(st.calls)}
	st.calls = append(st.calls, c)
	return c
}
func (st *streamState) announce(c *call) error {
	if c.started {
		return nil
	}
	c.started = true
	return st.emit(obj{"type": "tool_call_start", "id": c.externalID(), "name": c.name})
}
func parseArgs(v any) (obj, string) {
	if o := object(v); o != nil {
		return o, ""
	}
	t := strings.TrimSpace(s(v))
	if t == "" {
		return obj{}, ""
	}
	var args any
	if json.Unmarshal([]byte(t), &args) != nil {
		return obj{}, "工具参数不是合法 JSON：解析失败"
	}
	if o := object(args); o != nil {
		return o, ""
	}
	return obj{}, "工具参数不是 JSON 对象"
}
func toolEvent(typ, id, name string, raw any) obj {
	args, why := parseArgs(raw)
	e := obj{"type": typ, "id": id, "name": name, "args": args}
	if why != "" {
		e["argumentsError"] = why
	}
	return e
}
func (st *streamState) close(c *call, raw string) error {
	if c.ended {
		return nil
	}
	c.ended = true
	return st.emit(toolEvent("tool_call_end", c.externalID(), c.name, first(raw, c.args.String())))
}
func redact(detail, key string) string {
	if key != "" {
		detail = strings.ReplaceAll(detail, key, "***")
	}
	detail = strings.Join(strings.Fields(detail), " ")
	r := []rune(detail)
	if len(r) > 300 {
		return string(r[:300]) + "…"
	}
	return detail
}
func (st *streamState) fail(p obj) obj {
	e := object(object(p["response"])["error"])
	if e == nil {
		e = object(p["error"])
	}
	code := first(s(e["code"]), s(e["type"]))
	m := redact(first(s(e["message"]), s(p["message"]), "response failed"), st.key)
	out := obj{"type": "error", "message": first(m, "response failed"), "retryable": code == "server_error" || code == "rate_limit_exceeded" || code == "rate_limit_error" || code == "overloaded"}
	if code != "" {
		out["code"] = code
	}
	return out
}
func (st *streamState) finish(p obj) error {
	content := []any{}
	hasCall := false
	for _, v := range array(p["output"]) {
		o := object(v)
		switch o["type"] {
		case "message":
			for _, pv := range array(o["content"]) {
				part := object(pv)
				var value string
				switch part["type"] {
				case "output_text", "text":
					value = s(part["text"])
				case "refusal":
					value = s(part["refusal"])
				}
				if value != "" {
					content = append(content, obj{"type": "text", "text": value})
				}
			}
		case "reasoning":
			parts := array(o["summary"])
			if parts == nil {
				parts = array(o["content"])
			}
			var b strings.Builder
			for _, pv := range parts {
				if t, ok := object(pv)["text"].(string); ok {
					b.WriteString(t)
				}
			}
			if b.Len() > 0 {
				content = append(content, obj{"type": "thinking", "text": b.String()})
			}
		case "function_call":
			hasCall = true
			content = append(content, toolEvent("tool_call", first(s(o["call_id"]), s(o["id"])), s(o["name"]), o["arguments"]))
		}
	}
	if len(content) == 0 {
		if st.thinking.Len() > 0 {
			content = append(content, obj{"type": "thinking", "text": st.thinking.String()})
		}
		if st.text.Len() > 0 {
			content = append(content, obj{"type": "text", "text": st.text.String()})
		}
		for _, c := range st.calls {
			hasCall = true
			content = append(content, toolEvent("tool_call", c.externalID(), c.name, c.args.String()))
		}
	}
	reason := "stop"
	if hasCall {
		reason = "tool_calls"
	}
	if p["status"] == "incomplete" {
		switch object(p["incomplete_details"])["reason"] {
		case "max_output_tokens":
			reason = "length"
		case "content_filter":
			reason = "unknown"
		}
	}
	stats := usage.Responses(object(p["usage"]))
	u := obj{"input": stats.Input, "output": stats.Output, "cacheRead": stats.CacheRead, "cacheMiss": stats.CacheMiss, "cacheWrite": stats.CacheWrite, "totalPromptTokens": stats.TotalPromptTokens, "total": stats.Total, "cost": stats.Cost, "cacheHitRatePct": stats.CacheHitRatePct, "reasoning": stats.Reasoning}
	if err := st.emit(obj{"type": "usage", "usage": u}); err != nil {
		return err
	}
	return st.emit(obj{"type": "finish", "reason": reason, "message": obj{"role": "assistant", "content": content, "stopReason": reason, "usage": u, "model": st.model, "timestamp": time.Now().UnixMilli()}})
}
func (st *streamState) process(typ string, p obj) (bool, error) {
	switch typ {
	case "response.output_text.delta":
		d := s(p["delta"])
		if id := s(p["item_id"]); id != "" {
			st.seen[id] = true
		}
		if d != "" {
			st.text.WriteString(d)
			return false, st.emit(obj{"type": "text_delta", "delta": d})
		}
	case "response.output_text.done":
		id, t := s(p["item_id"]), s(p["text"])
		if t != "" && !st.seen[id] {
			st.seen[id] = true
			st.text.WriteString(t)
			return false, st.emit(obj{"type": "text_delta", "delta": t})
		}
	case "response.reasoning_summary_text.delta", "response.reasoning_text.delta":
		d := s(p["delta"])
		if d != "" {
			st.thinking.WriteString(d)
			return false, st.emit(obj{"type": "thinking_delta", "delta": d})
		}
	case "response.output_item.added", "response.output_item.done":
		item := object(p["item"])
		if item["type"] != "function_call" {
			break
		}
		c := st.ensure(s(item["id"]), s(item["call_id"]), p["output_index"])
		c.id = first(s(item["call_id"]), s(item["id"]), c.id)
		if item["name"] != nil {
			c.name = s(item["name"])
		}
		raw, has := item["arguments"].(string)
		if has && (typ == "response.output_item.added" || raw != "") {
			c.args.Reset()
			c.args.WriteString(raw)
		}
		if e := st.announce(c); e != nil {
			return false, e
		}
		if typ == "response.output_item.done" {
			return false, st.close(c, raw)
		}
	case "response.function_call_arguments.delta":
		c := st.ensure(s(p["item_id"]), s(p["call_id"]), p["output_index"])
		d := s(p["delta"])
		c.args.WriteString(d)
		if e := st.announce(c); e != nil {
			return false, e
		}
		if d != "" {
			return false, st.emit(obj{"type": "tool_call_delta", "id": c.externalID(), "delta": d})
		}
	case "response.completed", "response.incomplete":
		for _, c := range st.calls {
			if !c.ended {
				if e := st.announce(c); e != nil {
					return false, e
				}
				if e := st.close(c, c.args.String()); e != nil {
					return false, e
				}
			}
		}
		r := object(p["response"])
		if r == nil {
			r = p
		}
		return true, st.finish(r)
	case "response.failed", "error":
		return true, st.emit(st.fail(p))
	}
	return false, nil
}
