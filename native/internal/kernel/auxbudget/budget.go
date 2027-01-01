// Package auxbudget owns bounded, explicitly selected auxiliary model calls.
// It never enables a background scheduler or defaults to the main model.
package auxbudget

import (
	contextview "agentfusion/native/internal/kernel/context"
	"agentfusion/native/internal/kernel/gateway"
	"context"
	"encoding/json"
	"errors"
	"math"
	"math/big"
	"strconv"
	"strings"
	"time"
)

type Tokens struct {
	Input  int64 `json:"input"`
	Output int64 `json:"output"`
}
type Prices struct{ InputPerMillion, OutputPerMillion float64 }
type Config struct {
	ModelID string
	Prices  *Prices
	// nil disables the daily money ceiling, but a known explicit price is
	// always needed. An explicitly quoted pair of zeroes means a free model.
	MoneyLimit  *float64
	Caps        map[string]Tokens
	DailyCounts map[string]int
	Now         func() time.Time
}
type Ledger interface {
	UpdatePilotAux(context.Context, func(json.RawMessage) (json.RawMessage, error)) error
}
type Plan struct {
	Fits       bool   `json:"fits"`
	Estimated  int    `json:"estimated"`
	MaxOut     int    `json:"maxOut"`
	User       string `json:"user"`
	Compressed bool   `json:"compressed"`
	Reason     string `json:"reason,omitempty"`
}
type Service struct {
	store   Ledger
	bind    *gateway.FrozenAux
	model   string
	rates   [2]int64
	ceiling *int64
	caps    map[string]Tokens
	daily   Tokens
	now     func() time.Time
}

const scale int64 = 1000000000000 // Integer trillionths of one configured currency.
const maxParam int64 = 1000000000

var defaults = map[string]Tokens{"title": {320, 32}, "session_summary": {1600, 240}, "reflection": {2000, 320}}
var counts = map[string]int{"title": 50, "session_summary": 10, "reflection": 2}

func scaled(v float64, f int64, ceil bool) (int64, error) {
	if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
		return 0, errors.New("invalid_price_or_limit")
	}
	rat, ok := new(big.Rat).SetString(strconv.FormatFloat(v, 'f', -1, 64))
	if !ok {
		return 0, errors.New("invalid_decimal")
	}
	rat.Mul(rat, big.NewRat(f, 1))
	q, rem := new(big.Int), new(big.Int)
	q.QuoRem(rat.Num(), rat.Denom(), rem)
	if ceil && rem.Sign() > 0 {
		q.Add(q, big.NewInt(1))
	}
	if !q.IsInt64() {
		return 0, errors.New("money_overflow")
	}
	return q.Int64(), nil
}
func plus(a, b int64) (int64, error) {
	if a < 0 || b < 0 || b > math.MaxInt64-a {
		return 0, errors.New("budget_overflow")
	}
	return a + b, nil
}
func mul(a, b int64) (int64, error) {
	if a < 0 || b < 0 || a != 0 && b > math.MaxInt64/a {
		return 0, errors.New("budget_overflow")
	}
	return a * b, nil
}
func cost(r [2]int64, q Tokens) (int64, error) {
	a, e := mul(r[0], q.Input)
	if e != nil {
		return 0, e
	}
	b, e := mul(r[1], q.Output)
	if e != nil {
		return 0, e
	}
	return plus(a, b)
}
func New(g *gateway.Gateway, store Ledger, c Config) (*Service, error) {
	if store == nil {
		return nil, errors.New("aux_store_unavailable")
	}
	if strings.TrimSpace(c.ModelID) == "" {
		return nil, errors.New("aux_model_unset")
	}
	if c.Prices == nil {
		return nil, errors.New("price_unknown")
	}
	f, e := g.FreezeAux(c.ModelID)
	if e != nil {
		return nil, e
	}
	s := &Service{store: store, bind: f, model: c.ModelID, caps: map[string]Tokens{}, now: c.Now}
	if s.now == nil {
		s.now = time.Now
	}
	for i, n := range []float64{c.Prices.InputPerMillion, c.Prices.OutputPerMillion} {
		x, e := scaled(n, 1000000, true)
		if e != nil {
			return nil, e
		}
		s.rates[i] = x
	}
	if c.MoneyLimit != nil {
		v, e := scaled(*c.MoneyLimit, scale, false)
		if e != nil {
			return nil, e
		}
		s.ceiling = &v
	}
	for p, base := range defaults {
		v := base
		if c.Caps != nil {
			if pv, ok := c.Caps[p]; !ok {
				continue
			} else {
				v = pv
			}
		}
		n := counts[p]
		if c.DailyCounts != nil {
			n = 0
			if nv, ok := c.DailyCounts[p]; ok {
				n = nv
			}
		}
		if v.Input < 1 || v.Output < 1 || v.Input > maxParam || v.Output > maxParam || n < 0 || n > 100000 {
			return nil, errors.New("invalid_token_cap")
		}
		s.caps[p] = v
		s.daily.Input += v.Input * int64(n)
		s.daily.Output += v.Output * int64(n)
		if _, e := cost(s.rates, v); e != nil {
			return nil, e
		}
	}
	return s, nil
}
func (s *Service) Plan(p, system, user, keep string) Plan {
	cap, ok := s.caps[p]
	if !ok {
		return Plan{Reason: "unknown_purpose"}
	}
	n := contextview.EstimateTokens(system)
	if int64(n)+4 >= cap.Input {
		return Plan{Compressed: true, Estimated: n, MaxOut: int(cap.Output), Reason: "prompt_too_large"}
	}
	room := int(cap.Input) - n - 4
	compressed := contextview.EstimateTokens(user) > room
	if compressed {
		rs := []rune(user)
		used := 0
		if keep == "tail" {
			i := len(rs)
			for i > 0 {
				w := max(1, contextview.EstimateTokens(string(rs[i-1])))
				if used+w > room {
					break
				}
				used += w
				i--
			}
			user = string(rs[i:])
		} else {
			i := 0
			for i < len(rs) {
				w := max(1, contextview.EstimateTokens(string(rs[i])))
				if used+w > room {
					break
				}
				used += w
				i++
			}
			user = string(rs[:i])
		}
	}
	return Plan{Fits: true, Estimated: n + contextview.EstimateTokens(user) + 4, MaxOut: int(cap.Output), User: user, Compressed: compressed}
}
