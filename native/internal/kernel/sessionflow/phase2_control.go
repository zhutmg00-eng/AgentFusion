package sessionflow

// Phase-2 seam: decide from a small host-owned snapshot before a send,
// review or terminal commit. This package cannot execute a model, tool,
// board transition, approval or database write via this entry point.
import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
)

type controlInput struct {
	Phase string          `json:"phase"`
	Facts map[string]bool `json:"facts"`
}

type controlDecision struct {
	Action       string `json:"action"`
	Code         string `json:"code,omitempty"`
	TurnReadOnly bool   `json:"turnReadOnly,omitempty"`
}

var phaseFields = map[string][]string{
	"admit":  {"plan", "goal", "swarm", "planning", "approval", "childrenAllowed", "effectiveRO", "requestedRO", "hasInput", "busy", "ready", "bindingMatches", "extraApprovalInput", "requestedTurnRO"},
	"finish": {"stopped", "aborted", "failed", "planning", "plan", "goal", "latestDelivery", "currentPlan", "hasDeliveries", "reviewRequested"},
	"accept": {"closed", "terminal", "planning", "badVersion", "already", "idMatches", "versionMatches", "pendingVersionCurrent"},
}

func decideControl(q controlInput) (controlDecision, error) {
	keys, ok := phaseFields[q.Phase]
	if !ok || len(keys) != len(q.Facts) {
		return controlDecision{}, errors.New("invalid session control snapshot")
	}
	for _, k := range keys {
		if _, ok := q.Facts[k]; !ok {
			return controlDecision{}, errors.New("incomplete session control snapshot")
		}
	}
	f := q.Facts
	reject := func(s string) controlDecision { return controlDecision{Action: "reject", Code: s} }
	var r controlDecision
	switch q.Phase {
	case "admit":
		mode := f["plan"] || f["goal"] || f["swarm"]
		switch {
		case mode && f["approval"]:
			r = reject("mode_with_approval")
		case f["swarm"] && (f["plan"] || f["planning"]):
			r = reject("swarm_plan")
		case f["swarm"] && !f["childrenAllowed"]:
			r = reject("swarm_disabled")
		case f["swarm"] && (f["effectiveRO"] || f["requestedRO"]):
			r = reject("swarm_readonly")
		case !f["hasInput"] && mode:
			r = reject("missing_task")
		case !f["hasInput"]:
			r = reject("missing_input")
		case f["busy"]:
			r = reject("busy")
		case f["approval"] && (!f["planning"] || !f["ready"] || !f["bindingMatches"]):
			r = reject("stale_plan")
		case f["approval"] && f["extraApprovalInput"]:
			r = reject("approval_extra")
		default:
			r.Action = "start"
			if f["approval"] {
				r.Action = "approve_start"
			}
			r.TurnReadOnly = f["requestedTurnRO"] || f["plan"] || (f["planning"] && !f["approval"])
		}
	case "finish":
		r.Action = "idle"
		switch {
		case f["stopped"]:
		case f["aborted"] || f["failed"]:
			r.Action = "attention"
		case f["planning"]:
			if f["latestDelivery"] || f["currentPlan"] {
				r.Action = "ready"
			}
		case f["hasDeliveries"] && (f["goal"] || f["plan"] || f["reviewRequested"]):
			r.Action = "ready"
		}
	case "accept":
		switch {
		case f["closed"]:
			r = reject("closed")
		case !f["terminal"]:
			r = reject("unfinished")
		case f["planning"]:
			r = reject("unapproved")
		case f["badVersion"]:
			r = reject("bad_version")
		case !f["idMatches"] && f["already"]:
			r = reject("accepted_id")
		case !f["versionMatches"] && f["already"]:
			r = reject("accepted_version")
		case f["already"]:
			r.Action = "idempotent"
		case !f["idMatches"]:
			r = reject("pending_id")
		case !f["versionMatches"]:
			r = reject("pending_version")
		case !f["pendingVersionCurrent"]:
			r = reject("outdated_version")
		default:
			r.Action = "accept"
		}
	}
	return r, nil
}

func HandleControl(ctx context.Context, raw json.RawMessage) (json.RawMessage, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(raw) > 4096 {
		return nil, errors.New("session control snapshot too large")
	}
	// Decode booleans explicitly: a JSON null must never become false.
	var wire struct {
		Phase string           `json:"phase"`
		Facts map[string]*bool `json:"facts"`
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if e := d.Decode(&wire); e != nil {
		return nil, errors.New("invalid session control request")
	}
	if e := d.Decode(new(any)); e != io.EOF {
		return nil, errors.New("invalid trailing session control data")
	}
	q := controlInput{Phase: wire.Phase, Facts: map[string]bool{}}
	for k, v := range wire.Facts {
		if v == nil {
			return nil, errors.New("non-boolean session control fact")
		}
		q.Facts[k] = *v
	}
	r, e := decideControl(q)
	if e != nil {
		return nil, e
	}
	return json.Marshal(r)
}
