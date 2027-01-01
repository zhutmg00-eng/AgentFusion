// Package external manages approved, optional external tool runtimes. It never
// starts a helper when constructed or when listing tools. All grant and tool
// metadata originate from the host, not from a model or a remote annotation.
package external

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
)

type Kind string

const (
	Browser Kind = "browser"
	MCP     Kind = "mcp"
	Plugin  Kind = "plugin"
)

type Tool struct {
	Name      string
	Kind      Kind
	ReadOnly  bool
	AlwaysAsk bool
	Required  []string
}
type Policy struct {
	Browser, MCP, Plugin, ReadOnly, Subagent bool
	Tools                                    map[string]bool
	Grants                                   map[string]bool
}
type Invocation struct {
	ID      string          `json:"id"`
	Session string          `json:"session"`
	Name    string          `json:"name"`
	Args    json.RawMessage `json:"args"`
}
type Worker interface {
	Call(context.Context, Invocation) (json.RawMessage, error)
	Close() error
}
type Factory func(ctx context.Context, session string, kind Kind) (Worker, error)
type Approve func(context.Context, Invocation) (bool, error)

var (
	ErrDenied      = errors.New("external tool denied")
	ErrStopped     = errors.New("external runtime stopped")
	ErrDuplicate   = errors.New("external call already handled; no replay")
	ErrUnavailable = errors.New("optional runtime unavailable")
	ErrProtocol    = errors.New("external runtime response invalid")
)

type slot struct {
	token chan struct{}
	w     Worker
}
type scope struct {
	p      Policy
	ctx    context.Context
	cancel context.CancelFunc
	slots  map[Kind]*slot
}
type Supervisor struct {
	life            sync.Mutex // serialize teardown/reconfiguration; old and replacement workers never overlap
	mu              sync.Mutex
	tools           map[string]Tool
	scopes          map[string]*scope
	seen            map[string]map[string]bool
	start           Factory
	approve         Approve
	stopped, closed bool
}

func New(tools []Tool, start Factory, approve Approve) (*Supervisor, error) {
	s := &Supervisor{tools: map[string]Tool{}, scopes: map[string]*scope{}, seen: map[string]map[string]bool{}, start: start, approve: approve}
	for _, t := range tools {
		if t.Name == "" || strings.ContainsRune(t.Name, 0) || (t.Kind != Browser && t.Kind != MCP && t.Kind != Plugin) {
			return nil, errors.New("invalid external registration")
		}
		if _, ok := s.tools[t.Name]; ok {
			return nil, errors.New("duplicate external registration")
		}
		if t.Name == "browser_eval" {
			if t.Kind != Browser {
				return nil, errors.New("browser_eval cannot be registered under another runtime")
			}
			t.AlwaysAsk = true
		}
		t.Required = append([]string(nil), t.Required...)
		s.tools[t.Name] = t
	}
	return s, nil
}
func clone(m map[string]bool) map[string]bool {
	r := map[string]bool{}
	for k, v := range m {
		r[k] = v
	}
	return r
}
func permits(p Policy, t Tool) bool {
	if !p.Tools[t.Name] {
		return false
	}
	for _, g := range t.Required {
		if !p.Grants[g] {
			return false
		}
	}
	switch t.Kind {
	case Browser:
		return p.Browser && !p.ReadOnly && !p.Subagent
	case MCP:
		return p.MCP && (!p.ReadOnly || t.ReadOnly)
	case Plugin:
		return p.Plugin && (!p.ReadOnly || t.ReadOnly)
	}
	return false
}
func newScope(p Policy) *scope {
	p.Tools = clone(p.Tools)
	p.Grants = clone(p.Grants)
	ctx, cancel := context.WithCancel(context.Background())
	v := &scope{p: p, ctx: ctx, cancel: cancel, slots: map[Kind]*slot{}}
	for _, k := range []Kind{Browser, MCP, Plugin} {
		v.slots[k] = &slot{token: make(chan struct{}, 1)}
	}
	return v
}
func closeScope(v *scope) error {
	if v == nil {
		return nil
	}
	v.cancel()
	var ee []error
	for _, x := range v.slots {
		x.token <- struct{}{}
		if x.w != nil {
			ee = append(ee, x.w.Close())
			x.w = nil
		}
		<-x.token
	}
	return errors.Join(ee...)
}

// Configure explicitly grants capabilities. A policy transition invalidates
// pending approvals and calls under its old generation; pending IDs do not
// become reusable. On coarse-grained reconfiguration all old helpers close.
func (s *Supervisor) Configure(id string, p Policy) error {
	s.life.Lock()
	defer s.life.Unlock()
	if strings.TrimSpace(id) == "" || len(id) > 512 {
		return ErrDenied
	}
	s.mu.Lock()
	if s.closed || s.stopped {
		s.mu.Unlock()
		return ErrStopped
	}
	old := s.scopes[id]
	if old != nil {
		old.cancel()
	}
	delete(s.scopes, id)
	s.mu.Unlock()
	if e := closeScope(old); e != nil {
		return e
	}
	s.mu.Lock()
	s.scopes[id] = newScope(p)
	s.mu.Unlock()
	return nil
}
func (s *Supervisor) Available(session, name string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	v := s.scopes[session]
	t, ok := s.tools[name]
	return !s.stopped && !s.closed && ok && v != nil && permits(v.p, t)
}
func (s *Supervisor) Invoke(ctx context.Context, in Invocation) (json.RawMessage, error) {
	if ctx == nil || in.ID == "" || len(in.ID) > 512 || len(in.Args) > 1<<20 || !json.Valid(in.Args) || len(strings.TrimSpace(string(in.Args))) == 0 || strings.TrimSpace(string(in.Args))[0] != '{' {
		return nil, ErrDenied
	}
	in.Args = append(json.RawMessage(nil), in.Args...)
	s.mu.Lock()
	v := s.scopes[in.Session]
	t, ok := s.tools[in.Name]
	if s.closed || s.stopped {
		s.mu.Unlock()
		return nil, ErrStopped
	}
	if !ok || v == nil || !permits(v.p, t) {
		s.mu.Unlock()
		return nil, ErrDenied
	}
	ids := s.seen[in.Session]
	if ids == nil {
		ids = map[string]bool{}
		s.seen[in.Session] = ids
	}
	if ids[in.ID] {
		s.mu.Unlock()
		return nil, ErrDuplicate
	}
	if len(ids) >= 16384 {
		s.mu.Unlock()
		return nil, errors.New("external call record full; close session")
	}
	ids[in.ID] = true
	s.mu.Unlock()
	op, cancel := context.WithCancel(ctx)
	defer cancel()
	cancelWhenStopped := context.AfterFunc(v.ctx, cancel)
	defer cancelWhenStopped()
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if v.ctx.Err() != nil {
		return nil, ErrStopped
	}
	if t.AlwaysAsk {
		if s.approve == nil {
			return nil, ErrDenied
		}
		allowed, e := s.approve(op, Invocation{in.ID, in.Session, in.Name, append(json.RawMessage(nil), in.Args...)})
		if e != nil || !allowed {
			return nil, ErrDenied
		}
	}
	x := v.slots[t.Kind]
	select {
	case x.token <- struct{}{}:
	case <-op.Done():
		return nil, op.Err()
	}
	defer func() { <-x.token }()
	s.mu.Lock()
	active := !s.closed && !s.stopped && s.scopes[in.Session] == v && permits(v.p, t)
	s.mu.Unlock()
	if !active || v.ctx.Err() != nil {
		return nil, ErrStopped
	}
	if e := op.Err(); e != nil {
		return nil, e
	}
	if x.w == nil {
		if s.start == nil {
			return nil, ErrUnavailable
		}
		w, e := s.start(op, in.Session, t.Kind)
		if e != nil {
			return nil, fmt.Errorf("%w: %w", ErrUnavailable, e)
		}
		if w == nil {
			return nil, ErrUnavailable
		}
		x.w = w
	}
	if e := op.Err(); e != nil {
		_ = x.w.Close()
		x.w = nil
		return nil, e
	}
	result, e := x.w.Call(op, in)
	if e != nil || op.Err() != nil {
		_ = x.w.Close()
		x.w = nil
		if op.Err() != nil {
			return nil, op.Err()
		}
		return nil, e
	}
	if v.ctx.Err() != nil {
		return nil, ErrStopped
	}
	return result, nil
}
func (s *Supervisor) StopSession(id string) error {
	s.life.Lock()
	defer s.life.Unlock()
	s.mu.Lock()
	v := s.scopes[id]
	if v != nil {
		v.cancel()
	}
	delete(s.scopes, id)
	s.mu.Unlock()
	return closeScope(v)
}
func (s *Supervisor) stopAll(permanent bool) error {
	s.life.Lock()
	defer s.life.Unlock()
	s.mu.Lock()
	if permanent {
		s.closed = true
	}
	s.stopped = true
	old := s.scopes
	s.scopes = map[string]*scope{}
	for _, v := range old {
		v.cancel()
	}
	s.mu.Unlock()
	var ee []error
	for _, v := range old {
		ee = append(ee, closeScope(v))
	}
	return errors.Join(ee...)
}
func (s *Supervisor) EmergencyStop() error { return s.stopAll(false) }

// Reset clears only the emergency latch. No old grant or helper is restored.
func (s *Supervisor) Reset() error {
	s.life.Lock()
	defer s.life.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return ErrStopped
	}
	s.stopped = false
	return nil
}
func (s *Supervisor) Close() error { return s.stopAll(true) }
