package auxbudget

import (
	"agentfusion/native/internal/kernel/gateway"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"regexp"
	"time"
)

var idRE = regexp.MustCompile("^[A-Za-z0-9_.:-]{1,96}$")

type Receipt struct {
	ID, Day, Model, Purpose, State, Method string
	Reserve, Charged                       Tokens
	Rates                                  [2]int64
	ReservedPico, ChargedPico              int64
}
type document struct {
	Version int
	Entries map[string]Receipt
}
type Summary struct {
	Day                    string
	Spent, Pending         Tokens
	SpentPico, PendingPico int64
	Calls, Held            int64
}
type Result struct {
	OK           bool
	Text, Reason string
	Receipt      Receipt
}

func parse(b json.RawMessage) (document, error) {
	if len(b) == 0 {
		return document{1, map[string]Receipt{}}, nil
	}
	var d document
	if json.Unmarshal(b, &d) != nil || d.Version != 1 || d.Entries == nil || len(d.Entries) > 8192 {
		return d, errors.New("invalid_aux_ledger")
	}
	for id, r := range d.Entries {
		if !idRE.MatchString(id) || id != r.ID || r.Model == "" || !gateway.Aux(r.Purpose) || r.Reserve.Input <= 0 || r.Reserve.Output <= 0 || r.ReservedPico < 0 || r.ChargedPico < 0 || r.Charged.Input < 0 || r.Charged.Output < 0 {
			return d, errors.New("bad_aux_entry")
		}
		if _, e := time.Parse("2006-01-02", r.Day); e != nil {
			return d, e
		}
		val, e := cost(r.Rates, r.Reserve)
		if e != nil || val != r.ReservedPico {
			return d, errors.New("bad_aux_reservation")
		}
		switch r.State {
		case "reserved", "sent", "settled", "released":
		default:
			return d, errors.New("unknown_aux_state")
		}
		if r.State != "settled" && (r.Charged.Input != 0 || r.Charged.Output != 0 || r.ChargedPico != 0) {
			return d, errors.New("invalid_aux_charge")
		}
	}
	return d, nil
}
func totals(d document, day string) (Summary, error) {
	s := Summary{Day: day}
	for _, v := range d.Entries {
		if v.Day != day {
			continue
		}
		var qty Tokens
		var in, out, money *int64
		var charge int64
		switch v.State {
		case "settled":
			s.Calls++
			qty, charge = v.Charged, v.ChargedPico
			in, out, money = &s.Spent.Input, &s.Spent.Output, &s.SpentPico
		case "reserved", "sent":
			s.Held++
			qty, charge = v.Reserve, v.ReservedPico
			in, out, money = &s.Pending.Input, &s.Pending.Output, &s.PendingPico
		default:
			continue
		}
		for _, a := range []struct {
			p *int64
			n int64
		}{{in, qty.Input}, {out, qty.Output}, {money, charge}} {
			u, e := plus(*a.p, a.n)
			if e != nil {
				return s, e
			}
			*a.p = u
		}
	}
	return s, nil
}
func (s *Service) mutate(ctx context.Context, fn func(*document) error) error {
	return s.store.UpdatePilotAux(ctx, func(b json.RawMessage) (json.RawMessage, error) {
		d, e := parse(b)
		if e != nil {
			return nil, e
		}
		if e = fn(&d); e != nil {
			return nil, e
		}
		return json.Marshal(d)
	})
}
func (s *Service) Inspect(ctx context.Context, id string) (r Receipt, ok bool, e error) {
	e = s.store.UpdatePilotAux(ctx, func(b json.RawMessage) (json.RawMessage, error) {
		d, x := parse(b)
		if x != nil {
			return nil, x
		}
		r, ok = d.Entries[id]
		return nil, nil
	})
	return
}
func (s *Service) Snapshot(ctx context.Context) (v Summary, e error) {
	day := s.now().UTC().Format("2006-01-02")
	e = s.store.UpdatePilotAux(ctx, func(b json.RawMessage) (json.RawMessage, error) {
		d, x := parse(b)
		if x != nil {
			return nil, x
		}
		v, x = totals(d, day)
		return nil, x
	})
	return
}
func fits(spent, held, want, limit int64) bool {
	if spent > limit {
		return false
	}
	return held <= limit-spent && want <= limit-spent-held
}
func (s *Service) reserve(ctx context.Context, id, purpose string) (r Receipt, err error) {
	if !idRE.MatchString(id) {
		return r, errors.New("invalid_aux_request_id")
	}
	cap, ok := s.caps[purpose]
	if !ok {
		return r, errors.New("unknown_purpose")
	}
	if !s.bind.Current() {
		return r, errors.New("aux_route_retired")
	}
	v, e := cost(s.rates, cap)
	if e != nil {
		return r, e
	}
	day := s.now().UTC().Format("2006-01-02")
	r = Receipt{ID: id, Day: day, Model: s.model, Purpose: purpose, State: "reserved", Reserve: cap, Rates: s.rates, ReservedPico: v}
	err = s.mutate(ctx, func(d *document) error {
		if _, seen := d.Entries[id]; seen {
			return errors.New("aux_request_already_recorded")
		}
		if len(d.Entries) >= 8192 {
			return errors.New("aux_ledger_full")
		}
		t, e := totals(*d, day)
		if e != nil {
			return e
		}
		if !fits(t.Spent.Input, t.Pending.Input, cap.Input, s.daily.Input) {
			return errors.New("daily_input")
		}
		if !fits(t.Spent.Output, t.Pending.Output, cap.Output, s.daily.Output) {
			return errors.New("daily_output")
		}
		if s.ceiling != nil && !fits(t.SpentPico, t.PendingPico, v, *s.ceiling) {
			return errors.New("money_limit")
		}
		d.Entries[id] = r
		return nil
	})
	return
}
func positive(v any) (int64, bool) {
	var f float64
	switch n := v.(type) {
	case float64:
		f = n
	case int:
		f = float64(n)
	case int64:
		if n < 0 || n > 1000000000000 {
			return 0, false
		}
		return n, true
	default:
		return 0, false
	}
	if math.IsNaN(f) || math.IsInf(f, 0) || f < 0 || f > 1000000000000 {
		return 0, false
	}
	return int64(math.Ceil(f)), true
}
func bill(r Receipt, model gateway.OnceResult) (Tokens, int64, string, error) {
	input, _ := positive(model.Usage["input"])
	total, _ := positive(model.Usage["totalPromptTokens"])
	output, _ := positive(model.Usage["output"])
	q := Tokens{max(input, total), output}
	// For strict caps, include reported cache shares at the quoted input price.
	// Normalized providers can report zero/empty usage for missing metadata.
	method := "measured"
	explicit := float64(0)
	if n, ok := model.Usage["cost"].(float64); ok && n > 0 {
		explicit = n
	}
	if !model.OK {
		q.Input = max(q.Input, r.Reserve.Input)
		q.Output = max(q.Output, r.Reserve.Output)
		method = "conservative"
	} else if q.Input == 0 && q.Output == 0 && explicit == 0 {
		q = r.Reserve
		method = "conservative"
	}
	c, e := cost(r.Rates, q)
	if e != nil {
		return q, 0, method, e
	}
	if explicit > 0 {
		b, e := scaled(explicit, scale, true)
		if e != nil {
			return q, 0, method, e
		}
		if model.OK {
			c = b
		} else {
			c = max(b, c)
		}
	}
	return q, c, method, nil
}
func (s *Service) finish(ctx context.Context, id string, model gateway.OnceResult) (out Receipt, err error) {
	err = s.mutate(ctx, func(d *document) error {
		r, ok := d.Entries[id]
		if !ok {
			return errors.New("aux_reservation_missing")
		}
		switch r.State {
		case "reserved":
			r.State = "released"
			r.Method = "not_dispatched"
		case "sent":
			var e error
			r.Charged, r.ChargedPico, r.Method, e = bill(r, model)
			if e != nil {
				return e
			}
			r.State = "settled"
		case "settled", "released":
			out = r
			return nil
		}
		d.Entries[id] = r
		out = r
		return nil
	})
	return
}

// Generate executes at most once for a caller-supplied durable ID. It returns
// explicit errors and never buys credits, falls back to another model, or
// replays uncertain output. Pending charges survive crashes and UTC rollover.
func (s *Service) Generate(ctx context.Context, id, purpose, system, user, keep string) (out Result, err error) {
	if ctx == nil {
		return out, errors.New("missing context")
	}
	if e := ctx.Err(); e != nil {
		return out, e
	}
	if len(system) > 8<<20 || len(user) > 8<<20 {
		return out, errors.New("aux_input_over_limit")
	}
	plan := s.Plan(purpose, system, user, keep)
	if !plan.Fits {
		return out, errors.New(plan.Reason)
	}
	if _, e := s.reserve(ctx, id, purpose); e != nil {
		return out, e
	}
	markFailure := make(chan error, 1)
	model, e := s.bind.Generate(ctx, purpose, system, plan.User, plan.MaxOut, func(c context.Context) error {
		er := s.mutate(c, func(d *document) error {
			r, ok := d.Entries[id]
			if !ok || r.State != "reserved" {
				return errors.New("aux_dispatch_replay_blocked")
			}
			r.State = "sent"
			d.Entries[id] = r
			return nil
		})
		if er != nil {
			select {
			case markFailure <- er:
			default:
			}
		}
		return er
	})
	end, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	receipt, settleErr := s.finish(end, id, model)
	out = Result{OK: model.OK, Text: model.Text, Reason: model.Reason, Receipt: receipt}
	if settleErr != nil {
		out.OK = false
		out.Text = ""
		out.Reason = "settlement_unresolved"
		return out, fmt.Errorf("aux settlement unresolved; do not resend: %w", settleErr)
	}
	select {
	case markErr := <-markFailure:
		return out, markErr
	default:
	}
	if e != nil {
		return out, e
	}
	if !model.OK {
		if err := ctx.Err(); err != nil {
			return out, err
		}
		return out, errors.New("aux_model_failed")
	}
	return out, nil
}
