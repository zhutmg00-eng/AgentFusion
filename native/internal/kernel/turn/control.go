package turn

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"math"
)

// ControlTurn is the phase-2 pre-append, pre-dispatch and post-receipt
// state machine. No store, payload, credentials, transport or tool executor.
func ControlTurn(ctx context.Context, raw json.RawMessage) (json.RawMessage, error) {
	invalid := errors.New("invalid turn control envelope")
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(raw) == 0 || len(raw) > 2048 {
		return nil, invalid
	}
	var q struct {
		Version     int      `json:"version"`
		Kind        string   `json:"kind"`
		Estimated   *int64   `json:"estimated"`
		Window      *int64   `json:"window"`
		Output      *int64   `json:"output"`
		Reserve     *int64   `json:"reserve"`
		Step        *int     `json:"step"`
		Limit       *float64 `json:"limit"`
		Repeated    *bool    `json:"repeated"`
		FinalReport *bool    `json:"finalReport"`
		Expected    *int     `json:"expected"`
		Received    *int     `json:"received"`
		Uncertain   *bool    `json:"uncertain"`
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if !json.Valid(raw) || d.Decode(&q) != nil || q.Version != 2 {
		return nil, invalid
	}
	result := map[string]any{"version": 2, "kind": q.Kind}
	switch q.Kind {
	case "admit":
		for _, v := range []*int64{q.Estimated, q.Window, q.Output, q.Reserve} {
			if v == nil || *v < 0 || *v > 1<<52 {
				return nil, invalid
			}
		}
		available := max(int64(0), *q.Window-*q.Output-*q.Reserve)
		result["available"] = available
		result["action"] = "admit"
		if *q.Window > 0 && (available == 0 || *q.Estimated > available) {
			result["action"] = "reject"
		}
	case "open":
		if q.Step == nil || *q.Step < 0 || q.Limit == nil || math.IsNaN(*q.Limit) || math.IsInf(*q.Limit, 0) || q.Repeated == nil || q.FinalReport == nil {
			return nil, invalid
		}
		result["action"] = "model"
		if float64(*q.Step) >= *q.Limit {
			result["action"] = "limit"
		} else if *q.Repeated || (*q.FinalReport && float64(*q.Step) == *q.Limit-1) {
			result["action"] = "report"
		}
	case "seal":
		if q.Expected == nil || *q.Expected < 1 || *q.Expected > 32 || q.Received == nil || *q.Received < 0 || q.Uncertain == nil {
			return nil, invalid
		}
		result["action"] = "next"
		if *q.Uncertain || *q.Expected != *q.Received {
			result["action"] = "stop_unknown"
		}
	default:
		return nil, invalid
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return json.Marshal(result)
}
