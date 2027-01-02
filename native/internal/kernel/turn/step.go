package turn

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"agentfusion/native/internal/kernel/usage"
)

type stepOutcome struct {
	message Object
	raw     any
	partial string
	err     error
}

var stopStream = errors.New("turn: model terminal received")

func num(v any) float64 {
	switch n := v.(type) {
	case float64:
		return n
	case int:
		return float64(n)
	case int64:
		return float64(n)
	case string:
		f, _ := strconv.ParseFloat(n, 64)
		return f
	}
	return 0
}

// Retry only with explicit evidence no transport was dispatched. Missing
// evidence, a received delta, or even an expected-but-missing finish after
// dispatch is ambiguous; never replay that step against a backup backend.
func retryDelay(e Object, base time.Duration, attempt int) (time.Duration, bool) {
	if e["retryable"] != true || e["dispatchState"] != "not_sent" {
		return 0, false
	}
	n := int(num(e["code"]))
	if n >= 400 && n < 500 && n != 408 && n != 429 {
		return 0, false
	}
	delay := base * time.Duration(attempt)
	if n == 429 {
		if v, ok := e["retryAfterMs"]; ok {
			delay = time.Duration(num(v) * float64(time.Millisecond))
		} else if a := str(e["retryAfter"]); a != "" {
			if sec, er := strconv.ParseFloat(a, 64); er == nil {
				delay = time.Duration(sec * float64(time.Second))
			} else if t, er := http.ParseTime(a); er == nil {
				delay = time.Until(t)
			}
		}
	}
	return max(0, delay), delay <= 60*time.Second
}
func (r *Runner) step(ctx context.Context, req Object, emit func(Object)) stepOutcome {
	base := r.RetryDelay
	if base == 0 {
		base = 250 * time.Millisecond
	}
	timeout := r.InactivityTimeout
	if timeout == 0 {
		timeout = 120 * time.Second
	}
	var out stepOutcome
	for attempt := 0; ; attempt++ {
		if ctx.Err() != nil {
			out.err = context.Cause(ctx)
			return out
		}
		ac, cancel := context.WithCancelCause(ctx)
		// Keeping a generation counter avoids an old timer callback cancelling a
		// stream that has already received another event. Stream implementations
		// must respect the supplied context, including while waiting for first bytes.
		var lock sync.Mutex
		var timer *time.Timer
		var generation uint64
		touch := func() {
			if timeout <= 0 {
				return
			}
			lock.Lock()
			generation++
			g := generation
			if timer != nil {
				timer.Stop()
			}
			timer = time.AfterFunc(timeout, func() {
				lock.Lock()
				defer lock.Unlock()
				if generation == g {
					cancel(errors.New("model stream inactive"))
				}
			})
			lock.Unlock()
		}
		touch()
		var deltas strings.Builder
		var produced, terminal bool
		var failure Object
		var used usage.Usage
		toolNames := map[string]string{}
		toolBytes := map[string]int{}
		var lastToolProgress time.Time
		err := r.Stream(ac, req, func(e Object) error {
			if ac.Err() != nil {
				return context.Cause(ac)
			}
			if terminal {
				return stopStream
			}
			touch()
			switch e["type"] {
			case "text_delta", "thinking_delta":
				v := str(e["delta"])
				if v != "" {
					produced = true
					if e["type"] == "text_delta" {
						deltas.WriteString(v)
					}
					emit(Object{"type": e["type"], "delta": v})
				}
			case "tool_call_delta":
				produced = true
				id := str(e["id"])
				if frag := str(e["delta"]); frag != "" {
					toolBytes[id] += len(frag)
					now := r.clock()
					if now.Sub(lastToolProgress) >= 350*time.Millisecond {
						lastToolProgress = now
						emit(Object{"type": "tool_call_progress", "tool": toolNames[id], "toolCallId": id, "bytes": toolBytes[id]})
					}
				}
			case "tool_call_start", "tool_call_end":
				produced = true
				id := str(e["id"])
				name := str(e["name"])
				u := Object{"type": "tool_update", "tool": e["name"], "toolCallId": e["id"]}
				if e["type"] == "tool_call_start" {
					toolNames[id] = name
					toolBytes[id] = 0
					lastToolProgress = r.clock()
					u["partial"] = Object{"name": e["name"]}
					emit(Object{"type": "tool_call_progress", "tool": name, "toolCallId": id, "bytes": 0})
				} else {
					u["args"] = e["args"]
				}
				emit(u)
			case "usage":
				// Provider usage is evidence of dispatch even before text arrives.
				produced = true
				out.raw = e["usage"]
				used = used.Add(us(e["usage"]))
			case "error":
				failure = copyObj(e)
				terminal = true
				return stopStream
			case "finish":
				m := copyObj(obj(e["message"]))
				m["role"] = "assistant"
				m["content"] = blocks(m["content"])
				if str(m["stopReason"]) == "" {
					reason := str(e["reason"])
					if reason == "" {
						reason = "unknown"
					}
					m["stopReason"] = reason
				}
				if m["usage"] == nil {
					m["usage"] = used
				}
				if m["model"] == nil {
					m["model"] = r.ModelID
				}
				if m["timestamp"] == nil {
					m["timestamp"] = r.clock().UnixMilli()
				}
				out.message = m
				if out.raw == nil {
					out.raw = m["usage"]
				}
				terminal = true
				return stopStream
			}
			return nil
		})
		lock.Lock()
		generation++
		if timer != nil {
			timer.Stop()
		}
		lock.Unlock()
		cause := context.Cause(ac)
		cancel(nil)
		out.partial = deltas.String()
		if cause != nil {
			out.err = cause
			return out
		}
		if out.message != nil {
			return out
		}
		if failure == nil {
			if err != nil && !errors.Is(err, stopStream) {
				out.err = err
			} else {
				out.err = errors.New("模型流在 finish 之前结束")
			}
			return out
		}
		if failure["code"] == "aborted" {
			out.err = context.Canceled
			return out
		}
		message := str(failure["message"])
		if message == "" {
			message = "模型流错误"
		}
		pause, ok := retryDelay(failure, base, attempt+1)
		if produced || !ok || attempt >= limit(r.MaxRetries, 2) {
			out.err = errors.New(message)
			return out
		}
		emit(Object{"type": "retry", "attempt": attempt + 1, "maxAttempts": limit(r.MaxRetries, 2), "error": message})
		t := time.NewTimer(pause)
		select {
		case <-ctx.Done():
			t.Stop()
			out.err = context.Cause(ctx)
			return out
		case <-t.C:
		}
		out.raw = nil
	}
}
