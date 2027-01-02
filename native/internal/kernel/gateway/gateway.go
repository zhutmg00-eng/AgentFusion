// Package gateway binds a fixed credential and catalog generation to one request.
// There is no mid-request transport switch, automatic replay or hidden fallback.
package gateway

import (
	"agentfusion/native/internal/kernel/catalog"
	"agentfusion/native/internal/kernel/chat"
	"agentfusion/native/internal/kernel/messages"
	"agentfusion/native/internal/kernel/responses"
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
)

type Obj = map[string]any
type Provider func(context.Context, Obj, Obj, string, *http.Client, func(Obj) error) error

var errTerminal = errors.New("gateway end")
var separators = regexp.MustCompile(`[\s.\-]+`)

func Purpose(p any) string {
	s, _ := p.(string)
	s = separators.ReplaceAllString(strings.ToLower(strings.TrimSpace(s)), "_")
	if s == "" {
		return "main"
	}
	r := []rune(s)
	if len(r) > 40 {
		s = string(r[:40])
	}
	return s
}
func Aux(p string) bool { return p == "title" || p == "session_summary" || p == "reflection" }
func Route(api any) Provider {
	switch api {
	case "openai-responses":
		return responses.Stream
	case "anthropic-messages":
		return messages.Stream
	default:
		return chat.Stream
	}
}

type generation struct {
	models        map[string]Obj
	order         []string
	selected, key string
}
type UsageRecord struct {
	Purpose, Model string
	Usage          Obj
}

// Sink only receives the final usage snapshot, not prompts or credentials.
type UsageSink func(UsageRecord)
type Gateway struct {
	sink   UsageSink
	mu     sync.RWMutex
	active *generation
	client *http.Client
}

func safeBase(raw string, key string) bool {
	u, e := url.Parse(raw)
	if e != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || strings.ContainsAny(raw, "?#\\") || len(key) >= 8 && strings.Contains(raw, key) {
		return false
	}
	ip := net.ParseIP(u.Hostname())
	return u.Scheme == "https" || u.Scheme == "http" && (u.Hostname() == "localhost" || ip != nil && ip.IsLoopback())
}
func New(models []Obj, defaultID, key string, client *http.Client) (*Gateway, error) {
	return NewWithUsage(models, defaultID, key, client, nil)
}
func NewWithUsage(models []Obj, defaultID, key string, client *http.Client, sink UsageSink) (*Gateway, error) {
	g := &Gateway{client: client, sink: sink}
	if e := g.Replace(models, defaultID, key); e != nil {
		return nil, e
	}
	return g, nil
}

// Replace publishes all model/config bindings atomically. Already-started
// calls use their captured generation, including credentials. No other call
// adopts its identity even if the next provider offers the same model ID.
func (g *Gateway) Replace(models []Obj, defaultID, key string) error {
	n := &generation{models: map[string]Obj{}, selected: defaultID, key: key}
	origin := ""
	for _, m := range models {
		id, _ := m["id"].(string)
		base, _ := m["baseUrl"].(string)
		if !catalog.ValidID(id) || !safeBase(base, key) || n.models[id] != nil || key != "" && strings.Contains(id, key) {
			return errors.New("invalid or duplicate provider catalog entry")
		}
		if key != "" {
			u, _ := url.Parse(base)
			host := strings.ToLower(u.Scheme + "://" + u.Host)
			if origin != "" && origin != host {
				return errors.New("credential cannot span model origins")
			}
			origin = host
		}
		data, e := json.Marshal(m)
		if e != nil {
			return errors.New("invalid model metadata")
		}
		var v Obj
		if json.Unmarshal(data, &v) != nil {
			return errors.New("invalid model metadata")
		}
		n.models[id] = v
		n.order = append(n.order, id)
		if n.selected == "" {
			n.selected = id
		}
	}
	if n.selected != "" && n.models[n.selected] == nil {
		return errors.New("default model is absent")
	}
	g.mu.Lock()
	g.active = n
	g.mu.Unlock()
	return nil
}

// Selected returns the active default model ID, or "" when empty.
func (g *Gateway) Selected() string {
	g.mu.RLock()
	gen := g.active
	g.mu.RUnlock()
	if gen == nil {
		return ""
	}
	return gen.selected
}

// ModelIDs returns a copy of the active model IDs in catalog order.
func (g *Gateway) ModelIDs() []string {
	g.mu.RLock()
	gen := g.active
	g.mu.RUnlock()
	if gen == nil || len(gen.order) == 0 {
		return nil
	}
	out := make([]string, len(gen.order))
	copy(out, gen.order)
	return out
}
func (g *Gateway) Stream(ctx context.Context, request Obj, emit func(Obj) error) error {
	if request == nil || emit == nil {
		return errors.New("missing request or receiver")
	}
	switch request["messages"].(type) {
	case []any, []map[string]any:
	default:
		return errors.New("messages must be an array")
	}
	abort := func() error {
		return emit(Obj{"type": "error", "code": "aborted", "message": "aborted", "retryable": false})
	}
	if ctx.Err() != nil {
		return abort()
	}
	g.mu.RLock()
	gen := g.active
	g.mu.RUnlock()
	if gen == nil {
		return errors.New("uninitialized gateway")
	}
	id, _ := request["modelId"].(string)
	if id == "" {
		id = gen.selected
	}
	model := gen.models[id]
	if model == nil {
		return emit(Obj{"type": "error", "message": "no model available", "retryable": false})
	}
	req := make(Obj, len(request)+1)
	for k, v := range request {
		req[k] = v
	}
	p := Purpose(request["purpose"])
	req["modelId"], req["purpose"] = id, p
	if Aux(p) {
		req["tools"] = []any{}
	}
	var last Obj
	finished := false
	defer func() {
		if g.sink != nil && (last != nil || finished) {
			func() { defer func() { _ = recover() }(); g.sink(UsageRecord{Purpose: p, Model: id, Usage: last}) }()
		}
	}()
	done := false
	var consumer error
	stamp := func(v any) Obj {
		if v == nil {
			return nil
		}
		var out Obj
		switch u := v.(type) {
		case map[string]any:
			out = make(Obj, len(u)+1)
			for k, v := range u {
				out[k] = v
			}
		default:
			b, e := json.Marshal(v)
			if e != nil {
				return nil
			}
			if json.Unmarshal(b, &out) != nil || out == nil {
				return nil
			}
		}
		out["purpose"] = p
		return out
	}
	handle := func(e Obj) error {
		if done {
			return errTerminal
		}
		if ctx.Err() != nil {
			done = true
			consumer = abort()
			return errTerminal
		}
		switch e["type"] {
		case "usage":
			if u := stamp(e["usage"]); u != nil {
				last = u
				e["usage"] = u
			}
		case "finish":
			finished = true
			if m, ok := e["message"].(Obj); ok {
				if u := stamp(m["usage"]); u != nil {
					m["usage"] = u
					last = u
				} else if last != nil {
					m["usage"] = last
				}
			}
			done = true
		case "error":
			done = true
		}
		if consumer = emit(e); consumer != nil {
			return consumer
		}
		if done {
			return errTerminal
		}
		return nil
	}
	// A faulty RoundTripper may ignore cancellation. Return promptly, fence late
	// events from callers/accounting, and ask the transport to release its body.
	child, stop := context.WithCancel(ctx)
	defer stop()
	type message struct {
		event    Obj
		received chan error
	}
	items := make(chan message)
	finishedStream := make(chan error, 1)
	go func() {
		finishedStream <- Route(model["api"])(child, model, req, gen.key, g.client, func(e Obj) error {
			ack := make(chan error, 1)
			select {
			case <-child.Done():
				return child.Err()
			case items <- message{e, ack}:
			}
			select {
			case <-child.Done():
				return child.Err()
			case v := <-ack:
				return v
			}
		})
	}()
	var err error
streamLoop:
	for {
		select {
		case <-ctx.Done():
			if !done {
				done = true
				consumer = abort()
			}
			break streamLoop
		case msg := <-items:
			er := handle(msg.event)
			msg.received <- er
			if er != nil {
				err = er
				break streamLoop
			}
		case err = <-finishedStream:
			break streamLoop
		}
	}
	if consumer != nil {
		return consumer
	}
	if done {
		return nil
	}
	if ctx.Err() != nil {
		return abort()
	}
	if err != nil {
		return emit(Obj{"type": "error", "message": "model stream failed", "retryable": true})
	}
	return emit(Obj{"type": "error", "message": "model stream ended without finish", "retryable": true})
}
