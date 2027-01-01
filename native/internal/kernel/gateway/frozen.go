package gateway

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync/atomic"
)

// FrozenAux binds a trusted configuration/quote to one explicit auxiliary
// model and credential generation. Neither the token nor the origin is exposed
// to model input, the budget ledger, or the caller's logs.
type FrozenAux struct {
	parent     *Gateway
	generation *generation
	model      string
}

func (g *Gateway) FreezeAux(modelID string) (*FrozenAux, error) {
	if g == nil || strings.TrimSpace(modelID) == "" {
		return nil, errors.New("aux_model_unset")
	}
	g.mu.RLock()
	defer g.mu.RUnlock()
	gen := g.active
	if gen == nil || gen.models[modelID] == nil {
		return nil, errors.New("unknown_aux_model")
	}
	return &FrozenAux{parent: g, generation: gen, model: modelID}, nil
}
func (f *FrozenAux) Current() bool {
	if f == nil || f.parent == nil {
		return false
	}
	f.parent.mu.RLock()
	defer f.parent.mu.RUnlock()
	return f.generation == f.parent.active
}

type auxTransport func(*http.Request) (*http.Response, error)

func (a auxTransport) RoundTrip(q *http.Request) (*http.Response, error) { return a(q) }

// Generate sends only one tool-less POST. reserveDispatch is invoked exactly
// once immediately before entering the actual transport. Failing it cannot
// send a request. If refresh wins before this boundary, do not use stale
// prices. A request already dispatched stays on its original transport.
func (f *FrozenAux) Generate(ctx context.Context, purpose, system, content string, maxOut int, reserveDispatch func(context.Context) error) (OnceResult, error) {
	var none OnceResult
	if !f.Current() {
		return none, errors.New("aux_route_retired")
	}
	if !Aux(purpose) || maxOut <= 0 || reserveDispatch == nil {
		return none, errors.New("invalid_aux_request")
	}
	orig := f.parent.client
	if orig == nil {
		orig = http.DefaultClient
	}
	cl := *orig
	up := cl.Transport
	if up == nil {
		up = http.DefaultTransport
	}
	var once atomic.Bool
	cl.Transport = auxTransport(func(req *http.Request) (*http.Response, error) {
		if req.Method != http.MethodPost || !once.CompareAndSwap(false, true) {
			return nil, errors.New("aux_dispatch_replay_blocked")
		}
		if e := req.Context().Err(); e != nil {
			return nil, e
		}
		// The binding decision and durable reservation happen before a refresh may
		// publish a different generation. Do not hold the read lock over network I/O.
		f.parent.mu.RLock()
		valid := f.parent.active == f.generation
		if !valid {
			f.parent.mu.RUnlock()
			return nil, errors.New("aux_route_retired")
		}
		err := func() error { defer f.parent.mu.RUnlock(); return reserveDispatch(req.Context()) }()
		if err != nil {
			return nil, err
		}
		req = req.Clone(req.Context())
		req.GetBody = nil
		return up.RoundTrip(req)
	})
	cl.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	bound := &Gateway{active: f.generation, client: &cl} // separate usage observation: budget owns settlement.
	req := Obj{"modelId": f.model, "purpose": purpose, "thinkingLevel": "off", "system": system, "messages": []any{Obj{"role": "user", "content": content}}, "tools": []any{}, "maxOutputTokens": maxOut}
	return bound.GenerateOnce(ctx, req)
}
