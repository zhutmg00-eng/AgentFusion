package contextview

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"math"
)

// bounded reduction: scalar facts from the selected read-only view. No stored
// server cursor, head IDs, messages or repeated model/tool calls. Both phases
// independently validate the same input; cancellation has no lasting state.
type reduceCut struct {
	Index int `json:"index"`
	Tail  int `json:"tail"`
	Trim  int `json:"trim"`
	Bare  int `json:"bare"`
}
type reduceInput struct {
	Version       int       `json:"version"`
	Phase         string    `json:"phase"`
	Mode          string    `json:"mode"`
	Budget        Budget    `json:"budget"`
	Head          int       `json:"head"`
	Total         int       `json:"total"`
	LastUsage     Object    `json:"lastUsage"`
	Suspension    Object    `json:"suspension"`
	HasCompaction bool      `json:"hasCompaction"`
	Added         int       `json:"added"`
	AddedCost     int       `json:"addedCost"`
	Switched      bool      `json:"switched"`
	FailedSteps   int       `json:"failedSteps"` // -1 = no matching mark
	Keep          int       `json:"keep"`
	MinSteps      int       `json:"minSteps"`
	Count         int       `json:"count"`
	Aligned       bool      `json:"aligned"`
	After         int       `json:"after"`
	WithoutImages int       `json:"withoutImages"`
	Standard      reduceCut `json:"standard"`
	Fitting       reduceCut `json:"fitting"`
}
type reduceOutput struct {
	Version     int         `json:"version"`
	Phase       string      `json:"phase"`
	Target      int         `json:"target"`
	Emergency   bool        `json:"emergency"`
	FitTokens   int         `json:"fitTokens"`
	Choice      string      `json:"choice"`
	Reason      string      `json:"reason"`
	First       int         `json:"first"`
	Allowance   int         `json:"allowance"`
	Displaced   int         `json:"displaced"`
	Measurement Measurement `json:"measurement"`
}

func reduceContext(ctx context.Context, raw json.RawMessage) (json.RawMessage, error) {
	var q reduceInput
	invalid := errors.New("invalid scalar context reduction")
	if len(raw) > 16384 {
		return nil, invalid
	}
	var fields map[string]json.RawMessage
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if json.Unmarshal(raw, &fields) != nil || decoder.Decode(&q) != nil {
		return nil, invalid
	}
	required := []string{"version", "mode", "phase", "budget", "head", "total", "lastUsage", "suspension", "hasCompaction", "added", "addedCost", "switched", "failedSteps", "keep", "minSteps", "count", "aligned"}
	if q.Phase == "resolve" {
		required = append(required, "after", "withoutImages", "standard", "fitting")
	}
	if len(fields) != len(required) {
		return nil, invalid
	}
	for _, k := range required {
		if fields[k] == nil {
			return nil, invalid
		}
	}
	numeric := func(m Object, allowed ...string) bool {
		for k, x := range m {
			found := false
			for _, a := range allowed {
				if k == a {
					found = true
					break
				}
			}
			n, ok := x.(float64)
			if !found || !ok || math.Abs(n) > 1<<52 {
				return false
			}
		}
		return true
	}
	if !numeric(q.LastUsage, "input", "cacheRead", "cacheWrite", "totalPromptTokens", "promptEstimate") || !numeric(q.Suspension, "contextWindow", "baselineTokens") {
		return nil, invalid
	}
	good := func(v int) bool { return v >= 0 && v <= 1<<50 }
	b := q.Budget
	if q.Version != 2 || (q.Phase != "measure" && q.Phase != "resolve") || (q.Mode != "view" && q.Mode != "plan") || b.ContextWindow <= 0 || !good(b.ContextWindow) || !good(b.MaxOutputTokens) || !good(b.ReserveTokens) || b.Threshold <= 0 || b.Threshold > 1 || !good(q.Head) || !good(q.Total) || q.Total+q.Head > 1<<51 || q.FailedSteps < -1 || !good(q.Added) || !good(q.AddedCost) || q.AddedCost > q.Total || q.Keep <= 0 || q.MinSteps < 0 || !good(q.Count) {
		return nil, invalid
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	m := func(amount int) Measurement {
		return b.Measure("", nil, []any{ownedHeader(q.Head + amount)}, q.LastUsage, q.Suspension)
	}
	pre := m(q.Total)
	overhead := 4 + EstimateTokens(SummaryPrefix+"\n")
	r := reduceOutput{Version: 2, Phase: q.Phase, Choice: "normal", Measurement: pre, Emergency: pre.OverBudget, FitTokens: int(math.Floor(.75*float64(b.Available()-q.Head))) - overhead}
	if r.FitTokens < 0 {
		r.FitTokens = -1
	}
	if q.Mode == "view" {
		if pre.OverBudget {
			r.Target = int(math.Ceil(pre.EffectiveTokens - float64(b.Available())))
		}
	} else if pre.ThresholdReached {
		r.Target = int(math.Ceil(pre.EffectiveTokens - math.Floor(float64(b.Available())*b.Threshold*.9)))
	}
	if q.Phase == "measure" {
		return json.Marshal(r)
	}
	if !good(q.After) || !good(q.WithoutImages) {
		return nil, invalid
	}
	after := m(q.After)
	if q.Mode == "view" {
		r.Reason = "view"
		if pre.OverBudget {
			r.Choice = "pruned"
			r.Measurement = after
			if after.OverBudget {
				r.Choice = "bare"
				r.Measurement = m(q.WithoutImages)
			}
		}
	} else if q.FailedSteps >= 0 && q.FailedSteps < 2 && !pre.OverBudget {
		r.Reason = "throttled"
	} else if pre.ThresholdReached && q.After != q.Total && (!after.ThresholdReached || pre.OverBudget && !after.OverBudget) {
		r.Reason = "pruned"
		r.Choice = "pruned"
		r.Measurement = after
	} else if q.HasCompaction && (q.Added == 0 && !(pre.OverBudget && q.Switched) || !pre.OverBudget && q.MinSteps > 0 && (q.Added < q.MinSteps || pre.ThresholdReached && q.Added > 0 && float64(q.AddedCost) < math.Min(1024, float64(b.Available())*.1))) {
		r.Reason = "throttled"
	} else if pre.Suspended {
		r.Reason = "suspended"
	} else if !pre.ShouldCompact {
		r.Reason = "below_threshold"
	} else if q.Count == 0 {
		r.Reason = "too_short"
	} else {
		s := q.Standard
		if q.Aligned && b.Available()-q.Head > overhead && (pre.OverBudget || q.Count <= q.Keep) {
			s = q.Fitting
		}
		if s.Index < 0 || s.Index >= q.Count || !good(s.Tail) || s.Tail > q.Total || !good(s.Trim) || !good(s.Bare) {
			return nil, invalid
		}
		if s.Index == 0 && !(pre.OverBudget && q.HasCompaction && q.Aligned) {
			r.Reason = "too_short"
		} else {
			room := b.Available() - q.Head - overhead - s.Tail
			if room < 1 && pre.OverBudget {
				room = b.Available() - q.Head - overhead - s.Trim
				if room < 1 {
					room = b.Available() - q.Head - overhead - s.Bare
				}
			}
			displaced := q.Total - s.Tail
			allowance := min(room, int(math.Floor(float64(displaced)*.7))-overhead)
			if allowance < 1 || !pre.OverBudget && pre.MeasuredTokens == 0 && float64(displaced) < math.Min(512, float64(b.Available()-q.Head)*.1) {
				r.Reason = "no_room"
			} else {
				r.Reason = "ready"
				r.First = s.Index
				r.Allowance = allowance
				r.Displaced = displaced
			}
		}
	}
	return json.Marshal(r)
}
