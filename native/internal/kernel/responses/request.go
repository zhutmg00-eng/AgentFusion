// Package responses implements the OpenAI Responses request and stream contract.
// It does not own a session, execute tools, or replay failed requests.
package responses

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"strings"

	"agentfusion/native/internal/kernel/toolimages"
)

type obj = map[string]any

func object(v any) obj { o, _ := v.(map[string]any); return o }
func array(v any) []any {
	switch a := v.(type) {
	case []any:
		return a
	case []map[string]any:
		b := make([]any, len(a))
		for i := range a {
			b[i] = a[i]
		}
		return b
	}
	return nil
}
func s(v any) string {
	if v == nil {
		return ""
	}
	if o, ok := v.(string); ok {
		return o
	}
	return fmt.Sprint(v)
}
func first(v ...string) string {
	for _, s := range v {
		if s != "" {
			return s
		}
	}
	return ""
}
func inputContent(content any, typ string) []any {
	out := []any{}
	if text, ok := content.(string); ok {
		if text != "" {
			out = append(out, obj{"type": typ, "text": text})
		}
		return out
	}
	for _, v := range array(content) {
		b := object(v)
		switch b["type"] {
		case "text":
			if value := s(b["text"]); value != "" {
				out = append(out, obj{"type": typ, "text": value})
			}
		case "image":
			out = append(out, obj{"type": "input_image", "detail": "auto", "image_url": "data:" + first(s(b["mimeType"]), "image/png") + ";base64," + s(b["data"])})
		}
	}
	return out
}
func textOf(content any) string {
	if t, ok := content.(string); ok {
		return t
	}
	var b strings.Builder
	for _, v := range array(content) {
		o := object(v)
		if o["type"] == "text" {
			b.WriteString(s(o["text"]))
		}
	}
	return b.String()
}
func marshal(v any) ([]byte, error) {
	var b bytes.Buffer
	e := json.NewEncoder(&b)
	e.SetEscapeHTML(false)
	if err := e.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(b.Bytes(), []byte("\n")), nil
}
func numeric(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, !math.IsNaN(n) && !math.IsInf(n, 0)
	case int:
		return float64(n), true
	case json.Number:
		f, e := n.Float64()
		return f, e == nil && !math.IsNaN(f) && !math.IsInf(f, 0)
	}
	return 0, false
}

// BuildRequest accepts JSON-decoded model and request maps; argument JSON is
// encoded structurally, not by concatenating caller strings.
func BuildRequest(model, request map[string]any) (map[string]any, error) {
	items := []any{}
	for _, m := range toolimages.InputMessages(request, model) {
		role := s(m["role"])
		switch role {
		case "user", "system", "assistant":
			typ := "input_text"
			if role == "assistant" {
				typ = "output_text"
			}
			parts := inputContent(m["content"], typ)
			if len(parts) > 0 {
				items = append(items, obj{"role": role, "content": parts})
			}
			if role == "assistant" {
				for _, v := range array(m["content"]) {
					b := object(v)
					if b["type"] != "tool_call" {
						continue
					}
					args := object(b["args"])
					if args == nil {
						args = obj{}
					}
					encoded, e := marshal(args)
					if e != nil {
						return nil, e
					}
					items = append(items, obj{"type": "function_call", "call_id": s(b["id"]), "name": s(b["name"]), "arguments": string(encoded)})
				}
			}
		case "tool":
			var output any = textOf(m["content"])
			if toolimages.HasImage(m["content"]) {
				output = inputContent(m["content"], "input_text")
			}
			items = append(items, obj{"type": "function_call_output", "call_id": s(m["toolCallId"]), "output": output})
		}
	}
	body := obj{"model": s(model["id"]), "stream": true, "input": items}
	if t, ok := request["system"].(string); ok && t != "" {
		body["instructions"] = t
	}
	if n, ok := numeric(request["maxOutputTokens"]); ok && n > 0 {
		body["max_output_tokens"] = n
	}
	tools := []any{}
	for _, v := range array(request["tools"]) {
		t := object(v)
		if s(t["name"]) == "" {
			continue
		}
		p := object(t["parameters"])
		if p == nil {
			p = obj{"type": "object", "properties": obj{}}
		}
		tools = append(tools, obj{"type": "function", "name": s(t["name"]), "description": s(t["description"]), "parameters": p})
	}
	if len(tools) > 0 {
		body["tools"] = tools
	}
	if yes, _ := model["reasoning"].(bool); yes {
		lvl, _ := request["thinkingLevel"].(string)
		levels := object(model["thinkingLevelMap"])
		if lvl != "" && lvl != "off" {
			eff := levels[lvl]
			if eff == nil {
				eff = lvl
			}
			body["reasoning"] = obj{"effort": eff, "summary": "auto"}
		} else if eff, ok := levels["off"]; !ok || eff != nil {
			if !ok {
				eff = "none"
			}
			body["reasoning"] = obj{"effort": eff}
		}
	}
	return body, nil
}
