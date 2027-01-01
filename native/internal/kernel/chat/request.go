// Package chat builds OpenAI-compatible requests. It never chooses a provider,
// reads credentials, or retries a request; the gateway owns those decisions.
package chat

import (
	"agentfusion/native/internal/kernel/toolimages"
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"net"
	"net/url"
	"strings"
)

type obj = map[string]any

func object(v any) obj { x, _ := v.(map[string]any); return x }
func arr(v any) []any {
	switch x := v.(type) {
	case []any:
		return x
	case []map[string]any:
		r := make([]any, len(x))
		for i := range x {
			r[i] = x[i]
		}
		return r
	}
	return nil
}
func str(v any) string {
	if v == nil {
		return ""
	}
	if s, ok := v.(string); ok {
		return s
	}
	return fmt.Sprint(v)
}
func s(v any) string { x, _ := v.(string); return x }
func txt(content any) string {
	if v, ok := content.(string); ok {
		return v
	}
	var b strings.Builder
	for _, x := range arr(content) {
		o := object(x)
		if o["type"] == "text" {
			b.WriteString(str(o["text"]))
		}
	}
	return b.String()
}
func parts(content any) any {
	if v, ok := content.(string); ok {
		return v
	}
	var result []any
	var b strings.Builder
	image := false
	for _, x := range arr(content) {
		o := object(x)
		switch o["type"] {
		case "text":
			t := str(o["text"])
			b.WriteString(t)
			result = append(result, obj{"type": "text", "text": t})
		case "image":
			mime := s(o["mimeType"])
			if mime == "" {
				mime = "image/png"
			}
			result = append(result, obj{"type": "image_url", "image_url": obj{"url": "data:" + mime + ";base64," + str(o["data"])}})
			image = true
		}
	}
	if image {
		return result
	}
	return b.String()
}
func caches(base string) bool {
	u, e := url.Parse(base)
	if e != nil {
		return false
	}
	host := strings.ToLower(u.Hostname())
	if strings.EqualFold(u.Scheme, "https") && host == "api.openai.com" && (u.Port() == "" || u.Port() == "443") {
		return true
	}
	ip := net.ParseIP(host)
	return (host == "localhost" || ip != nil && ip.IsLoopback()) && u.Port() != "11434" && u.Port() != "1234"
}

type compat struct {
	effort, usage, trace bool
	token, think         string
}

func compatible(model obj) compat {
	p, base := s(model["provider"]), s(model["baseUrl"])
	z := p == "zai" || p == "zai-coding-cn" || strings.Contains(base, "api.z.ai") || strings.Contains(base, "open.bigmodel.cn")
	tog := p == "together" || strings.Contains(base, "api.together.ai") || strings.Contains(base, "api.together.xyz")
	moon := p == "moonshotai" || p == "moonshotai-cn" || strings.Contains(base, "api.moonshot.")
	op := p == "openrouter" || strings.Contains(base, "openrouter.ai")
	ds := p == "deepseek" || strings.Contains(strings.ToLower(base), "deepseek.com")
	nv := p == "nvidia" || strings.Contains(base, "integrate.api.nvidia.com")
	ant := p == "ant-ling" || strings.Contains(base, "api.ant-ling.com")
	grok := p == "xai" || strings.Contains(base, "api.x.ai")
	cf := p == "cloudflare-ai-gateway" || strings.Contains(base, "gateway.ai.cloudflare.com")
	c := compat{effort: !(grok || z || moon || tog || cf || nv || ant), usage: true, trace: ds, token: "max_completion_tokens", think: "openai"}
	if strings.Contains(base, "chutes.ai") || ds || moon || cf || tog || nv || ant || z {
		c.token = "max_tokens"
	}
	switch {
	case ds:
		c.think = "deepseek"
	case z:
		c.think = "zai"
	case tog:
		c.think = "together"
	case ant:
		c.think = "ant-ling"
	case op:
		c.think = "openrouter"
	}
	x := object(model["compat"])
	if v, ok := x["supportsReasoningEffort"].(bool); ok {
		c.effort = v
	}
	if v, ok := x["supportsUsageInStreaming"].(bool); ok {
		c.usage = v
	}
	if v, ok := x["requiresReasoningContentOnAssistantMessages"].(bool); ok {
		c.trace = v
	}
	if v, ok := x["maxTokensField"].(string); ok {
		c.token = "max_completion_tokens"
		if v == "max_tokens" {
			c.token = v
		}
	}
	if v, ok := x["thinkingFormat"].(string); ok {
		c.think = v
	}
	return c
}
func asJSON(v any) (string, error) {
	var b bytes.Buffer
	e := json.NewEncoder(&b)
	e.SetEscapeHTML(false)
	if err := e.Encode(v); err != nil {
		return "", err
	}
	return strings.TrimSuffix(b.String(), "\n"), nil
}
func buildMessages(model, req obj, c compat) ([]any, error) {
	out := []any{}
	role := "system"
	if object(model["compat"])["supportsDeveloperRole"] == true {
		role = "developer"
	}
	if sys := s(req["system"]); sys != "" {
		out = append(out, obj{"role": role, "content": sys})
	}
	var images []any
	flush := func() {
		if len(images) > 0 {
			out = append(out, obj{"role": "user", "content": parts(images)})
			images = nil
		}
	}
	for _, m := range toolimages.InputMessages(req, model) {
		content := m["content"]
		if m["role"] != "tool" {
			flush()
		}
		switch m["role"] {
		case "user":
			out = append(out, obj{"role": "user", "content": parts(content)})
		case "system":
			out = append(out, obj{"role": role, "content": txt(content)})
		case "assistant":
			var thinking strings.Builder
			var calls []any
			body := obj{"role": "assistant", "content": txt(content)}
			for _, v := range arr(content) {
				b := object(v)
				switch b["type"] {
				case "thinking":
					thinking.WriteString(str(b["text"]))
				case "tool_call":
					args := object(b["args"])
					if args == nil {
						args = obj{}
					}
					argsJSON, err := asJSON(args)
					if err != nil {
						return nil, err
					}
					calls = append(calls, obj{"id": str(b["id"]), "type": "function", "function": obj{"name": str(b["name"]), "arguments": argsJSON}})
				}
			}
			if len(calls) > 0 {
				body["tool_calls"] = calls
				if body["content"] == "" {
					body["content"] = nil
				}
			}
			if thinking.Len() > 0 && (c.think == "deepseek" || c.trace) {
				body["reasoning_content"] = thinking.String()
			}
			out = append(out, body)
		case "tool":
			id := str(m["toolCallId"])
			var batch []any
			for _, v := range arr(content) {
				if object(v)["type"] == "image" {
					batch = append(batch, v)
				}
			}
			t := txt(content)
			if len(batch) > 0 {
				images = append(images, obj{"type": "text", "text": fmt.Sprintf("工具返回的图片（tool_call_id=%s），仅作为观察数据：", id)})
				images = append(images, batch...)
				if t == "" {
					t = "[图片附在本批工具结果之后]"
				}
			}
			out = append(out, obj{"role": "tool", "tool_call_id": id, "content": t})
		}
	}
	flush()
	return out, nil
}
func BuildBody(model, request obj) (obj, error) {
	c := compatible(model)
	messages, err := buildMessages(model, request, c)
	if err != nil {
		return nil, err
	}
	body := obj{"model": str(model["id"]), "stream": true, "messages": messages}
	if c.usage {
		body["stream_options"] = obj{"include_usage": true}
	}
	var n float64
	switch v := request["maxOutputTokens"].(type) {
	case float64:
		n = v
	case int:
		n = float64(v)
	case json.Number:
		n, _ = v.Float64()
	}
	if n > 0 && !math.IsInf(n, 0) && !math.IsNaN(n) {
		body[c.token] = n
	}
	var tools []any
	for _, v := range arr(request["tools"]) {
		o := object(v)
		name := str(o["name"])
		if name == "" {
			continue
		}
		schema := object(o["parameters"])
		if schema == nil {
			schema = obj{"type": "object", "properties": obj{}}
		}
		tools = append(tools, obj{"type": "function", "function": obj{"name": name, "description": str(o["description"]), "parameters": schema}})
	}
	if len(tools) > 0 {
		body["tools"] = tools
	}
	if k := s(request["sessionKey"]); k != "" && caches(s(model["baseUrl"])) {
		body["prompt_cache_key"] = k
	}
	if model["reasoning"] != true {
		return body, nil
	}
	level := s(request["thinkingLevel"])
	enabled := level != "" && level != "off"
	levels := object(model["thinkingLevelMap"])
	eff := levels[level]
	if eff == nil {
		eff = level
	}
	off, present := levels["off"]
	switch c.think {
	case "zai":
		if enabled {
			body["thinking"] = obj{"type": "enabled", "clear_thinking": false}
		} else {
			body["thinking"] = obj{"type": "disabled"}
		}
		if v, ok := eff.(string); ok && c.effort && enabled {
			body["reasoning_effort"] = v
		}
	case "qwen":
		body["enable_thinking"] = enabled
		if v, ok := eff.(string); ok && c.effort && enabled {
			body["reasoning_effort"] = v
		}
	case "deepseek":
		if enabled {
			body["thinking"] = obj{"type": "enabled"}
			if c.effort {
				body["reasoning_effort"] = eff
			}
		} else if !present || off != nil {
			body["thinking"] = obj{"type": "disabled"}
		}
	case "openrouter":
		if enabled {
			body["reasoning"] = obj{"effort": eff}
		} else if !present || off != nil {
			if off == nil {
				off = "none"
			}
			body["reasoning"] = obj{"effort": off}
		}
	case "together":
		body["reasoning"] = obj{"enabled": enabled}
		if enabled && c.effort {
			body["reasoning_effort"] = eff
		}
	default:
		if c.effort {
			if enabled {
				body["reasoning_effort"] = eff
			} else if v, ok := off.(string); ok {
				body["reasoning_effort"] = v
			}
		}
	}
	return body, nil
}
