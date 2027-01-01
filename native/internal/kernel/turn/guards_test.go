package turn

import (
	"agentfusion/native/internal/kernel/execution"
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func finished(content any, reason string) Object {
	return Object{"type": "finish", "reason": reason, "message": Object{"role": "assistant", "content": content, "stopReason": reason}}
}
func TestQueuedTurnsAndSteer(t *testing.T) {
	j := &testJournal{}
	var calls, active, peak atomic.Int32
	started := make(chan struct{})
	release := make(chan struct{})
	rr := Runner{Store: j, Stream: func(c context.Context, q Object, send func(Object) error) error {
		n := calls.Add(1)
		cur := active.Add(1)
		defer active.Add(-1)
		if cur > peak.Load() {
			peak.Store(cur)
		}
		if n == 1 {
			close(started)
			select {
			case <-release:
			case <-c.Done():
				return c.Err()
			}
		}
		return send(finished("ok", "stop"))
	}}
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		if out, e := rr.Run(context.Background(), "first", "one", nil); e != nil || out.Status != "completed" {
			t.Error(out, e)
		}
	}()
	<-started
	if !rr.Steer("check again") {
		t.Fatal("missing steer")
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		if out, e := rr.Run(context.Background(), "second", "two", nil); e != nil || out.Status != "completed" {
			t.Error(out, e)
		}
	}()
	close(release)
	wg.Wait()
	if j.ends != 2 || peak.Load() != 1 || calls.Load() != 3 || rr.Abort("late") || rr.Steer("late") {
		t.Fatal(j.ends, peak.Load(), calls.Load())
	}
}
func TestExecutionScopesOnDisk(t *testing.T) {
	for _, ro := range []bool{true, false} {
		j := &testJournal{}
		root := t.TempDir()
		x, e := execution.New(execution.Config{Root: root, SessionID: "fixture", Allowed: []string{"read", "write"}, ReadOnly: ro, Authorize: func(context.Context, execution.Request) bool { return true }})
		if e != nil {
			t.Fatal(e)
		}
		defer x.Close()
		specs := []any{}
		for _, s := range x.Specs() {
			specs = append(specs, s)
		}
		var calls int
		rr := Runner{Store: j, SessionID: "fixture", Specs: specs, Stream: func(c context.Context, q Object, send func(Object) error) error {
			calls++
			if calls == 1 {
				return send(finished([]any{Object{"type": "tool_call", "name": "write", "id": "same", "args": Object{"path": "result.txt", "content": "only on approval"}}}, "tool_calls"))
			}
			return send(finished("verified", "stop"))
		}, Execute: func(c context.Context, b []Object, s Scope) ([]Object, error) { return x.ExecuteBatch(c, b), nil }}
		out, e := rr.Run(context.Background(), "write", "fixture", nil)
		if e != nil {
			t.Fatal(e)
		}
		data, readErr := os.ReadFile(filepath.Join(root, "result.txt"))
		if ro {
			if !os.IsNotExist(readErr) || out.Status != "error" || calls != 1 {
				t.Fatal("read-only action escaped", readErr, out, calls)
			}
		} else {
			if string(data) != "only on approval" || readErr != nil || out.Status != "completed" || calls != 2 {
				t.Fatal(readErr, out, calls)
			}
		}
	}
}
func TestWrongResultStopsBeforeReplay(t *testing.T) {
	j := &testJournal{}
	var reqs, writes int
	r := Runner{Store: j, Specs: []any{Object{"name": "write"}}, Stream: func(_ context.Context, q Object, send func(Object) error) error {
		reqs++
		return send(finished([]any{Object{"type": "tool_call", "name": "write", "id": "X", "args": Object{}}}, "tool_calls"))
	}, Execute: func(context.Context, []Object, Scope) ([]Object, error) {
		writes++
		return []Object{{"toolCallId": "Y", "content": "ok"}}, nil
	}}
	res, e := r.Run(context.Background(), "turn", "write once", nil)
	if e != nil || res.Status != "error" || reqs != 1 || writes != 1 || j.ends != 1 || j.history[len(j.history)-1]["isError"] != true {
		t.Fatal(res, e, reqs, writes)
	}
}
func TestRetryTooLongAndAbortWhileWaiting(t *testing.T) {
	for _, tooLong := range []bool{true, false} {
		j := &testJournal{}
		calls := 0
		ctx, cancel := context.WithCancel(context.Background())
		r := Runner{Store: j, Stream: func(_ context.Context, _ Object, send func(Object) error) error {
			calls++
			ms := 5000
			if tooLong {
				ms = 60001
			}
			return send(Object{"type": "error", "dispatchState": "not_sent", "retryable": true, "code": 429, "retryAfterMs": ms, "message": "rate limit"})
		}}
		start := time.Now()
		res, e := r.Run(ctx, "rate", "q", func(v Object) {
			if v["type"] == "retry" {
				cancel()
			}
		})
		cancel()
		if e != nil || j.ends != 1 || calls != 1 || time.Since(start) > 2*time.Second || res.Aborted == tooLong {
			t.Fatal(res, e, calls)
		}
	}
}
func TestNoPersistenceAfterHardInputBudget(t *testing.T) {
	j := &testJournal{}
	n := 0
	r := Runner{Store: j, ValidateInput: func(Object) error { return errors.New("too large") }, Stream: func(context.Context, Object, func(Object) error) error { n++; return nil }}
	out, e := r.Run(context.Background(), "too-large", "long", nil)
	if e != nil || out.Status != "error" || n != 0 || len(j.history) != 0 || !reflect.DeepEqual(out.Segments, []string{}) {
		t.Fatal(out, e, n)
	}
}

// End to end through the runner: every step answers with call_0; each step's
// write runs once and the turn completes.
func TestRepeatedCallIDAcrossSteps(t *testing.T) {
	dir := t.TempDir()
	ex, e := execution.New(execution.Config{Root: dir, SessionID: "s", Allowed: []string{"write"}, Authorize: func(context.Context, execution.Request) bool { return true }})
	if e != nil {
		t.Fatal(e)
	}
	defer ex.Close()
	j := &testJournal{}
	n := 0
	rr := Runner{Store: j, Specs: []any{Object{"name": "write"}}, RetryDelay: -1,
		Stream: func(_ context.Context, q Object, send func(Object) error) error {
			n++
			if n <= 2 {
				c := Object{"type": "tool_call", "id": "call_0", "name": "write", "args": Object{"path": []string{"one.txt", "two.txt"}[n-1], "content": "x"}}
				return send(Object{"type": "finish", "reason": "tool_calls", "message": Object{"role": "assistant", "content": []any{c}, "stopReason": "tool_calls"}})
			}
			return send(finished("done", "stop"))
		},
		Execute: func(c context.Context, calls []Object, s Scope) ([]Object, error) {
			c = execution.WithStep(c, s.Step)
			out := []Object{}
			for _, call := range calls {
				out = append(out, ex.Execute(c, call))
			}
			return out, nil
		}}
	res, e := rr.Run(context.Background(), "t", "go", nil)
	if e != nil || res.Status != "completed" {
		t.Fatal(res, e)
	}
	for _, f := range []string{"one.txt", "two.txt"} {
		if _, e := os.Stat(filepath.Join(dir, f)); e != nil {
			t.Fatal(f, e)
		}
	}
	for _, m := range j.history {
		if m["role"] == "tool" && m["isError"] == true {
			t.Fatal("refused as replay:", m)
		}
	}
}
