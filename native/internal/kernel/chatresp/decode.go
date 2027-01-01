// Package chatresp normalizes a successful Chat Completions response into
// kernel stream events. It owns no network, tool execution or persistent state.
package chatresp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"

	"agentfusion/native/internal/kernel/sse"
	"agentfusion/native/internal/kernel/usage"
)

const maxResponseBytes = 32 << 20 // additional guard on unique accumulated provider data
var errDone = errors.New("chat stream complete")

type event = map[string]any
type tool struct {
	index               float64
	id, name, startedAs string
	started             bool
	args                strings.Builder
}

func (t *tool) actualID() string {
	if t.id != "" {
		return t.id
	}
	return "call_" + strconv.FormatFloat(t.index, 'f', -1, 64)
}

type stream struct {
	ctx                context.Context
	model, key, reason string
	text, thinking     strings.Builder
	tools              map[float64]*tool
	u                  usage.Usage
	done               bool
	consumed           int
	out                func(event) error
	sinkErr            error
}

func obj(a any) map[string]any { v, _ := a.(map[string]any); return v }
func str(a any) string         { v, _ := a.(string); return v }
func list(a any) []any         { v, _ := a.([]any); return v }
func first(a any) any {
	if l := list(a); len(l) > 0 {
		return l[0]
	}
	return nil
}
func jsString(a any) string {
	switch v := a.(type) {
	case nil:
		return ""
	case string:
		return v
	case map[string]any:
		return "[object Object]"
	case []any:
		out := make([]string, len(v))
		for i, it := range v {
			out[i] = jsString(it)
		}
		return strings.Join(out, ",")
	default:
		return fmt.Sprint(v)
	}
}
func truth(a any) bool {
	switch v := a.(type) {
	case nil:
		return false
	case string:
		return v != ""
	case bool:
		return v
	case float64:
		return v != 0
	default:
		return true
	}
}
func redact(text, key string) string {
	if len(utf16.Encode([]rune(key))) >= 4 {
		text = strings.ReplaceAll(text, key, "***")
	}
	text = strings.Join(strings.Fields(text), " ")
	units := utf16.Encode([]rune(text))
	if len(units) > 300 {
		text = string(utf16.Decode(units[:300])) + "…"
	}
	return text
}
func (s *stream) emit(e event) error {
	if s.sinkErr != nil {
		return s.sinkErr
	}
	if err := s.out(e); err != nil {
		s.sinkErr = err
		return err
	}
	return nil
}
func (s *stream) terminalError(msg string) error {
	return s.emit(event{"type": "error", "message": msg, "retryable": true})
}
func (s *stream) aborted() error {
	return s.emit(event{"type": "error", "message": "aborted", "retryable": false, "code": "aborted"})
}
func (s *stream) errorPayload(v any, asJSON bool) error {
	msg := str(obj(v)["message"])
	if msg == "" && asJSON {
		b, _ := json.Marshal(v)
		msg = string(b)
	} else if msg == "" {
		msg = jsString(v)
	}
	msg = redact(msg, s.key)
	if msg == "" {
		msg = "未知错误"
	}
	return s.terminalError("模型请求失败：" + msg)
}
func (s *stream) getTool(idx float64) *tool {
	if t := s.tools[idx]; t != nil {
		return t
	}
	t := &tool{index: idx}
	s.tools[idx] = t
	return t
}
func (s *stream) orderedTools() []*tool {
	v := make([]*tool, 0, len(s.tools))
	for _, t := range s.tools {
		v = append(v, t)
	}
	sort.Slice(v, func(i, j int) bool { return v[i].index < v[j].index })
	return v
}
func (s *stream) announce(t *tool) error {
	if t.started {
		return nil
	}
	t.started = true
	t.startedAs = t.actualID()
	return s.emit(event{"type": "tool_call_start", "id": t.startedAs, "name": t.name})
}
func parseArguments(text string) (map[string]any, string) {
	text = strings.TrimSpace(text)
	if text == "" {
		return map[string]any{}, ""
	}
	var raw any
	if err := json.Unmarshal([]byte(text), &raw); err != nil {
		return map[string]any{}, "工具参数不是合法 JSON：解析失败"
	}
	if o := obj(raw); o != nil {
		return o, ""
	}
	return map[string]any{}, "工具参数不是 JSON 对象"
}
func toolEvent(kind, id string, t *tool, args map[string]any, why string) event {
	e := event{"type": kind, "id": id, "name": t.name, "args": args}
	if why != "" {
		e["argumentsError"] = why
	}
	return e
}
func (s *stream) writeText(v string, reasoning bool) error {
	if v == "" {
		return nil
	}
	k := "text_delta"
	if reasoning {
		s.thinking.WriteString(v)
		k = "thinking_delta"
	} else {
		s.text.WriteString(v)
	}
	return s.emit(event{"type": k, "delta": v})
}
func (s *stream) consume(frame sse.Frame) error {
	if e := s.ctx.Err(); e != nil {
		return e
	}
	s.consumed += len(frame.Data)
	if s.consumed > maxResponseBytes {
		return errors.New("Chat response exceeds byte limit")
	}
	raw := strings.TrimSpace(frame.Data)
	if raw == "" {
		return nil
	}
	if raw == "[DONE]" {
		s.done = true
		return errDone
	}
	var p map[string]any
	if err := json.Unmarshal([]byte(raw), &p); err != nil || p == nil {
		return nil
	}
	if truth(p["error"]) && !truth(p["choices"]) {
		if e := s.errorPayload(p["error"], false); e != nil {
			return e
		}
		return errTerminal
	}
	choice := obj(first(p["choices"]))
	rawUsage := p["usage"]
	if rawUsage == nil {
		rawUsage = choice["usage"]
	}
	if u := obj(rawUsage); u != nil {
		s.u = usage.Chat(u)
	}
	if choice == nil {
		return nil
	}
	d := obj(choice["delta"])
	think := str(d["reasoning_content"])
	if think == "" {
		think = str(d["reasoning"])
	}
	if e := s.writeText(think, true); e != nil {
		return e
	}
	if e := s.writeText(str(d["content"]), false); e != nil {
		return e
	}
	for _, part := range list(d["content"]) {
		v := str(part)
		if v == "" {
			v = str(obj(part)["text"])
		}
		if e := s.writeText(v, false); e != nil {
			return e
		}
	}
	for _, c := range list(d["tool_calls"]) {
		call := obj(c)
		if call == nil {
			continue
		}
		idx, _ := call["index"].(float64)
		if math.Trunc(idx) != idx {
			idx = 0
		}
		t := s.getTool(idx)
		if id := str(call["id"]); id != "" {
			t.id = id
		}
		fn := obj(call["function"])
		if n := str(fn["name"]); n != "" {
			t.name = n
		}
		frag := str(fn["arguments"])
		if !t.started && (frag != "" || t.name != "") {
			if e := s.announce(t); e != nil {
				return e
			}
		}
		if frag != "" {
			t.args.WriteString(frag)
			if t.started {
				if e := s.emit(event{"type": "tool_call_delta", "id": t.startedAs, "delta": frag}); e != nil {
					return e
				}
			}
		}
	}
	if v := str(choice["finish_reason"]); v != "" {
		s.reason = v
	}
	return nil
}

var errTerminal = errors.New("chat terminal event already emitted")

func (s *stream) jsonBody(r io.Reader) error {
	b, err := io.ReadAll(io.LimitReader(r, maxResponseBytes+1))
	if len(b) > maxResponseBytes {
		return s.terminalError("Chat response exceeds byte limit")
	}
	if s.ctx.Err() != nil {
		return s.aborted()
	}
	if err != nil {
		return s.terminalError("模型响应格式无法解析")
	}
	var p map[string]any
	if json.Unmarshal(b, &p) != nil {
		return s.terminalError("模型响应格式无法解析")
	}
	if truth(p["error"]) && !truth(p["choices"]) {
		return s.errorPayload(p["error"], true)
	}
	c := first(p["choices"])
	if !truth(c) {
		return s.terminalError("模型响应格式无法解析")
	}
	choice := obj(c)
	m := obj(choice["message"])
	if e := s.writeText(str(m["content"]), false); e != nil {
		return e
	}
	if u := obj(p["usage"]); u != nil {
		s.u = usage.Chat(u)
		if e := s.emit(event{"type": "usage", "usage": s.u}); e != nil {
			return e
		}
	}
	for i, c := range list(m["tool_calls"]) {
		call := obj(c)
		fn := obj(call["function"])
		t := s.getTool(float64(i))
		t.id = jsString(call["id"])
		t.name = jsString(fn["name"])
		t.args.WriteString(jsString(fn["arguments"]))
		if e := s.announce(t); e != nil {
			return e
		}
		args, why := parseArguments(t.args.String())
		if e := s.emit(toolEvent("tool_call_end", t.actualID(), t, args, why)); e != nil {
			return e
		}
	}
	s.reason = str(choice["finish_reason"])
	return s.finish(false)
}
func (s *stream) finish(closeTools bool) error {
	if s.ctx.Err() != nil {
		return s.aborted()
	}
	content := make([]event, 0, len(s.tools)+2)
	if s.thinking.Len() > 0 {
		content = append(content, event{"type": "thinking", "text": s.thinking.String()})
	}
	if s.text.Len() > 0 {
		content = append(content, event{"type": "text", "text": s.text.String()})
	}
	for _, t := range s.orderedTools() {
		args, why := parseArguments(t.args.String())
		id := t.actualID()
		if closeTools {
			if e := s.announce(t); e != nil {
				return e
			}
			if t.startedAs != id {
				if e := s.emit(toolEvent("tool_call_end", t.startedAs, t, args, why)); e != nil {
					return e
				}
			}
			if e := s.emit(toolEvent("tool_call_end", id, t, args, why)); e != nil {
				return e
			}
		}
		content = append(content, toolEvent("tool_call", id, t, args, why))
	}
	reason := s.reason
	switch reason {
	case "length", "stop", "tool_calls":
	case "function_call":
		reason = "tool_calls"
	case "content_filter":
		// Filtered output is not a normal completion (Responses maps it the same).
		reason = "unknown"
	default:
		if len(s.tools) > 0 {
			reason = "tool_calls"
		} else {
			reason = "stop"
		}
	}
	if e := s.emit(event{"type": "usage", "usage": s.u}); e != nil {
		return e
	}
	return s.emit(event{"type": "finish", "reason": reason, "message": event{"role": "assistant", "content": content, "stopReason": reason, "usage": s.u, "model": s.model, "timestamp": time.Now().UnixMilli()}})
}

// Decode emits kernel events for one successful response. HTTP failures are
// handled by the caller before start. The caller owns/interrupts and closes r.
// Model errors are emitted as terminal events; an emit error is returned verbatim.
// No requests are issued/retried here, including after partial tool arguments.
func Decode(ctx context.Context, modelID, contentType string, r io.Reader, apiKey string, emit func(map[string]any) error) error {
	if ctx == nil || r == nil || emit == nil {
		return errors.New("missing chat response context, body, or receiver")
	}
	s := &stream{ctx: ctx, model: modelID, key: apiKey, tools: make(map[float64]*tool), out: emit}
	if e := s.emit(event{"type": "start", "model": modelID}); e != nil {
		return e
	}
	if ctx.Err() != nil {
		return s.aborted()
	}
	if strings.Contains(strings.ToLower(contentType), "json") {
		return s.jsonBody(r)
	}
	e := sse.Decode(r, 0, s.consume)
	if s.sinkErr != nil {
		return s.sinkErr
	}
	if errors.Is(e, errTerminal) {
		return nil
	}
	if ctx.Err() != nil {
		return s.aborted()
	}
	if e != nil && !errors.Is(e, errDone) {
		return s.terminalError(redact(e.Error(), apiKey))
	}
	if !s.done && s.reason == "" {
		return s.terminalError("Chat 流在结束标记前中断")
	}
	return s.finish(true)
}
