// Package messages implements the Anthropic Messages wire adapter, independently
// of the desktop, session store and provider credentials registry.
package messages

import (
	"encoding/json"
	"math"
	"net/url"
	"strconv"
	"strings"

	"agentfusion/native/internal/kernel/toolimages"
)

type obj = map[string]any

func object(v any) obj { a, _ := v.(map[string]any); return a }
func list(v any) []any {
	switch a := v.(type) {
	case []any:
		return a
	case []map[string]any:
		out := make([]any, len(a))
		for i, e := range a {
			out[i] = e
		}
		return out
	}
	return nil
}
func str(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case bool:
		return strconv.FormatBool(x)
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	case int:
		return strconv.Itoa(x)
	case json.Number:
		return string(x)
	}
	return ""
}
func numeric(v any) (float64, bool) {
	var n float64
	switch x := v.(type) {
	case float64:
		n = x
	case int:
		n = float64(x)
	case int64:
		n = float64(x)
	case json.Number:
		var e error
		n, e = x.Float64()
		if e != nil {
			return 0, false
		}
	default:
		return 0, false
	}
	return n, !math.IsNaN(n) && !math.IsInf(n, 0)
}
func text(t string) obj { return obj{"type": "text", "text": t} }
func plainText(v any) string {
	if t, ok := v.(string); ok {
		return t
	}
	var result strings.Builder
	for _, x := range list(v) {
		b := object(x)
		if b["type"] == "text" {
			result.WriteString(str(b["text"]))
		}
	}
	return result.String()
}
func userBlocks(v any) []any {
	blocks := make([]any, 0)
	if t, ok := v.(string); ok {
		if t != "" {
			blocks = append(blocks, text(t))
		}
		return blocks
	}
	for _, x := range list(v) {
		b := object(x)
		switch b["type"] {
		case "text":
			if s := str(b["text"]); s != "" {
				blocks = append(blocks, text(s))
			}
		case "image":
			mime := str(b["mimeType"])
			if mime == "" {
				mime = "image/png"
			}
			blocks = append(blocks, obj{"type": "image", "source": obj{"type": "base64", "media_type": mime, "data": str(b["data"])}})
		}
	}
	return blocks
}
func cacheEnabled(model obj) bool {
	if flag, ok := model["cacheControl"].(bool); ok {
		return flag
	}
	u, e := url.Parse(str(model["baseUrl"]))
	return e == nil && strings.EqualFold(u.Hostname(), "api.anthropic.com")
}
func marker() obj { return obj{"type": "ephemeral"} }

// Body builds a new wire payload. Markers are applied only to the fresh wire
// blocks, not to history. Existing signed thinking is tied to the source model.
func Body(model, req obj) obj {
	out := make([]any, 0)
	push := func(role string, blocks []any) {
		if len(blocks) == 0 {
			return
		}
		if len(out) > 0 {
			last := object(out[len(out)-1])
			if last["role"] == role {
				last["content"] = append(list(last["content"]), blocks...)
				return
			}
		}
		out = append(out, obj{"role": role, "content": blocks})
	}
	var system []string
	if s, ok := req["system"].(string); ok && s != "" {
		system = append(system, s)
	}
	for _, raw := range list(req["messages"]) {
		m := object(raw)
		if m["role"] == "system" {
			if s := plainText(m["content"]); s != "" {
				system = append(system, s)
			}
		}
	}
	for _, m := range toolimages.InputMessages(req, model) {
		v := m["content"]
		switch m["role"] {
		case "user":
			push("user", userBlocks(v))
		case "assistant":
			var blocks []any
			if s, ok := v.(string); ok {
				blocks = userBlocks(s)
			}
			for _, x := range list(v) {
				b := object(x)
				switch b["type"] {
				case "text":
					if t := str(b["text"]); t != "" {
						blocks = append(blocks, text(t))
					}
				case "thinking":
					if sig := str(b["signature"]); sig != "" && str(m["model"]) == str(model["id"]) {
						t := obj{"type": "thinking", "signature": sig}
						if val, ok := b["text"]; ok {
							t["thinking"] = val
						}
						blocks = append(blocks, t)
					}
				case "tool_call":
					args := object(b["args"])
					if args == nil {
						args = obj{}
					}
					blocks = append(blocks, obj{"type": "tool_use", "name": str(b["name"]), "id": str(b["id"]), "input": args})
				}
			}
			push("assistant", blocks)
		case "tool":
			var result any = plainText(v)
			for _, x := range list(v) {
				if object(x)["type"] == "image" {
					result = userBlocks(v)
					break
				}
			}
			b := obj{"type": "tool_result", "tool_use_id": str(m["toolCallId"]), "content": result}
			if m["isError"] == true {
				b["is_error"] = true
			}
			push("user", []any{b})
		}
	}
	if len(out) > 0 && object(out[0])["role"] == "assistant" {
		out = append([]any{obj{"role": "user", "content": []any{text("(continue)")}}}, out...)
	}
	reserved, hasReservation := numeric(req["maxOutputTokens"])
	hasReservation = hasReservation && reserved > 0
	if !hasReservation {
		reserved = 8192
		if n, ok := numeric(model["maxTokens"]); ok && n > 0 && n < 8192 {
			reserved = n
		}
		if s, ok := model["maxTokens"].(string); ok {
			if n, e := strconv.ParseFloat(s, 64); e == nil && n > 0 && n < 8192 {
				reserved = n
			}
		}
	}
	reserved = math.Max(1, reserved)
	b := obj{"model": str(model["id"]), "stream": true, "messages": out}
	if model["reasoning"] == true {
		level := str(req["thinkingLevel"])
		mp := object(model["thinkingLevelMap"])
		o, exists := mp["off"]
		canDisable := !exists || o != nil
		if level != "" && level != "off" {
			budget := float64(4096)
			switch level {
			case "minimal", "low":
				budget = 1024
			case "high":
				budget = 8192
			case "xhigh", "max", "ultra", "persistent":
				budget = 16384
			}
			if n, ok := numeric(mp[level]); ok {
				budget = math.Max(1024, n)
			}
			if !hasReservation {
				reserved = math.Max(reserved, budget+1024)
			}
			if reserved > 1024 {
				b["thinking"] = obj{"type": "enabled", "budget_tokens": math.Min(budget, math.Max(1024, reserved-1024))}
			} else if canDisable {
				b["thinking"] = obj{"type": "disabled"}
			}
		} else if canDisable {
			b["thinking"] = obj{"type": "disabled"}
		}
	}
	b["max_tokens"] = reserved
	mark := cacheEnabled(model)
	if len(system) > 0 {
		s := strings.Join(system, "\n\n")
		b["system"] = s
		if mark && strings.TrimSpace(s) != "" {
			b["system"] = []any{obj{"type": "text", "text": s, "cache_control": marker()}}
		}
	}
	var tools []any
	for _, x := range list(req["tools"]) {
		t := object(x)
		if str(t["name"]) == "" {
			continue
		}
		schema := object(t["parameters"])
		if schema == nil {
			schema = obj{"type": "object", "properties": obj{}}
		}
		tools = append(tools, obj{"name": str(t["name"]), "description": str(t["description"]), "input_schema": schema})
	}
	if len(tools) > 0 {
		if mark {
			object(tools[len(tools)-1])["cache_control"] = marker()
		}
		b["tools"] = tools
	}
	if mark {
		seen := 0
		for i := len(out) - 1; i >= 0 && seen < 2; i-- {
			m := object(out[i])
			if m["role"] != "user" {
				continue
			}
			seen++
			c := list(m["content"])
			for j := len(c) - 1; j >= 0; j-- {
				last := object(c[j])
				switch last["type"] {
				case "text", "tool_result", "image":
					last["cache_control"] = marker()
				}
				if last["cache_control"] != nil {
					break
				}
			}
		}
	}
	return b
}
