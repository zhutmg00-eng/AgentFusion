package turn

import (
	contextview "agentfusion/native/internal/kernel/context"
	"context"
	"errors"
	"fmt"
)

// ErrNeedsCompaction is never treated as authorization to truncate user input
// or switch backend. The owner can provide the full M08 compactor + CAS logic.
var ErrNeedsCompaction = errors.New("context summary required")

// ContextPolicy builds a request projector backed by the M08 estimator. Without
// a real compactor this adapter stops on a requested cut rather than silently
// claiming the summary has been saved. Supply a real branch when available.
func ContextPolicy(model Object, snapshot func(context.Context) (contextview.Snapshot, error)) (func(Object) error, PrepareFunc) {
	validate := func(m Object) error {
		b := contextview.NewTurnBudget(model)
		measurement := b.Measure("", []Object{m}, nil, nil, nil)
		if measurement.OverBudget {
			return fmt.Errorf("输入超出上下文预算（%d/%d tokens），请缩短输入或减少附件。", measurement.EstimatedTokens, measurement.AvailableInputTokens)
		}
		return nil
	}
	prepare := func(ctx context.Context, request Object) (Object, error) {
		hist, ok := request["messages"].([]Object)
		if !ok {
			return nil, errors.New("turn: context policy requires normalized history")
		}
		s := contextview.Snapshot{Messages: hist, LastCompaction: -1}
		if snapshot != nil {
			var err error
			s, err = snapshot(ctx)
			if err != nil {
				return nil, err
			}
		}
		system := str(request["system"])
		tools := arr(request["tools"])
		out := contextview.Prepare(contextview.Input{Snapshot: s, Model: model, System: system, Tools: tools, Override: hist})
		if out.Reason == "ready" {
			return nil, ErrNeedsCompaction
		}
		out = contextview.FinalView(out, system, tools)
		if out.Measurement.OverBudget {
			return nil, fmt.Errorf("上下文超出输入预算（%.0f/%d tokens）", out.Measurement.EffectiveTokens, out.Measurement.AvailableInputTokens)
		}
		next := copyObj(request)
		next["messages"] = out.Messages
		next["maxOutputTokens"] = out.Budget.MaxOutputTokens
		return next, nil
	}
	return validate, prepare
}
