package turn

import (
	"errors"
	"fmt"
	"time"
)

// DecideStep reduces a single finished step or pre-dispatch failure. It is pure:
// there are no callbacks, mutations, logs, sleeping, credentials or I/O here.
// The session owner applies at most one answer and commits terminal state once.
func DecideStep(p Object) (Object, error) {
	if p["kind"] == "retry" {
		return decideRetry(p)
	}
	if p["kind"] != "finish" {
		return nil, errors.New("turn.step.v1: unknown kind")
	}
	batch := obj(p["batch"])
	state := obj(p["state"])
	inspect, e := InspectBatch(batch)
	if e != nil {
		return nil, e
	}
	step, _ := indexOf(batch["step"])
	counts := map[string]int{}
	for _, k := range []string{"maxSteps", "maxRepairs", "repairs", "truncations", "auto", "maxAuto", "nudges", "maxNudges"} {
		n, ok := indexOf(state[k])
		if !ok || n < 0 {
			return nil, fmt.Errorf("turn.step.v1: invalid %s", k)
		}
		counts[k] = n
	}
	b := map[string]bool{}
	for _, k := range []string{"report", "repeated", "empty", "announced"} {
		v, ok := state[k].(bool)
		if !ok {
			return nil, fmt.Errorf("turn.step.v1: invalid %s", k)
		}
		b[k] = v
	}
	n := len(arr(inspect["calls"]))
	reason := str(batch["stopReason"])
	action, why := "done", ""
	if inspect["valid"] != true || (b["report"] && n > 0) {
		why = str(inspect["error"])
		if why == "" {
			why = "max_steps"
		}
		if inspect["truncated"] == true && counts["truncations"] >= 1 {
			action = "stop_truncated"
		} else if b["report"] || step >= counts["maxSteps"] || counts["repairs"] >= counts["maxRepairs"] {
			action = "invalid_stop"
			if b["repeated"] {
				why = "相同工具调用连续失败"
			}
		} else {
			action = "repair"
		}
	} else if n > 0 {
		action = "tools"
	} else if b["empty"] {
		action = "empty"
		why = "模型返回了空响应"
		if reason == "length" {
			why = "模型输出被截断，未返回有效内容"
		}
	} else if reason == "length" {
		if counts["auto"] >= counts["maxAuto"] || step >= counts["maxSteps"] {
			action = "length_stop"
			why = "模型输出被截断，已达自动续写或步数上限，任务未完成"
		} else {
			action = "continue_length"
		}
	} else if !b["report"] && reason == "stop" && b["announced"] && counts["nudges"] < counts["maxNudges"] {
		action = "nudge"
	}
	return Object{"batch": inspect, "action": action, "error": why}, nil
}

func decideRetry(p Object) (Object, error) {
	attempt, a := indexOf(p["attempt"])
	maxR, b := indexOf(p["maxRetries"])
	base, c := indexOf(p["baseMs"])
	wait, d := indexOf(p["retryAfterMs"])
	if !a || !b || !c || !d || attempt < 1 {
		return nil, errors.New("turn.step.v1: invalid retry envelope")
	}
	produced, yes := p["produced"].(bool)
	if !yes {
		return nil, errors.New("turn.step.v1: missing produced")
	}
	can, yes := p["retryable"].(bool)
	if !yes {
		return nil, errors.New("turn.step.v1: missing retryable")
	}
	kind := str(p["class"])
	dispatch := str(p["dispatchState"])
	answer := Object{"action": "stop", "waitMs": 0}
	if !can || produced || attempt > maxR || dispatch != "not_sent" || (kind != "retryable" && kind != "rate_limited") {
		return answer, nil
	}
	if p["hasRetryAfter"] != true || kind != "rate_limited" {
		if base != 0 && attempt > 60000/base {
			return answer, nil
		}
		wait = attempt * base
	}
	if time.Duration(wait)*time.Millisecond > 60*time.Second {
		return answer, nil
	}
	answer["action"] = "retry"
	answer["waitMs"] = wait
	return answer, nil
}
