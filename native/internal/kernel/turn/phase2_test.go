package turn

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"testing"
)

func TestM09BatchOracle(t *testing.T) {
	var cases []struct {
		Name, StopReason string
		Blocks           []Object
		W                struct {
			OK, Trunc bool
			Error     string
			IDs       []string
		}
	}
	raw, e := os.ReadFile("testdata/inspect_cases.json")
	if e != nil {
		t.Fatal(e)
	}
	if e = json.Unmarshal(raw, &cases); e != nil {
		t.Fatal(e)
	}
	for _, x := range cases {
		t.Run(x.Name, func(t *testing.T) {
			m := Object{"content": x.Blocks, "stopReason": x.StopReason}
			content, calls, e, trunc := inspectMessage(m, "test", 1)
			if (e == nil) != x.W.OK || (e != nil && e.Error() != x.W.Error) || trunc != x.W.Trunc {
				t.Fatalf("ok=%v err=%v truncated=%v want %+v", e == nil, e, trunc, x.W)
			}
			if !x.W.OK {
				if len(calls) != 0 {
					t.Fatal("partial calls")
				}
				return
			}
			if len(content) != len(x.Blocks) {
				t.Fatal("lost original non-tool blocks")
			}
			ids := []string{}
			for _, c := range calls {
				ids = append(ids, str(c["id"]))
			}
			eq(t, ids, x.W.IDs)
		})
	}
}

func TestDynamicSurfaceAndHooksThroughRunner(t *testing.T) {
	j := &testJournal{}
	var calls, steps, before, after int
	active := "read"
	rr := &Runner{Store: j, SessionID: "fixture", ModelID: "test", Surface: func(c context.Context, s Scope) (StepSurface, error) {
		return StepSurface{System: "system:" + active, Specs: []any{Object{"name": active}}}, nil
	},
		BeforeModel: func(c context.Context, b BeforeModelStep) error {
			before++
			if b.Scope.Step == 2 {
				return j.Append(c, b.Scope.TurnID, []Object{{"role": "user", "content": "changed by advisory hook"}})
			}
			return errors.New("advisory only")
		}, AfterStep: func(_ context.Context, a AfterModelStep) error {
			after++
			h, _ := j.History(context.Background())
			if len(a.Calls) > 0 && h[len(h)-1]["role"] != "tool" {
				t.Fatal("hook executed before tool result was durably recorded")
			}
			active = "write"
			return errors.New("advisory only")
		},
	}
	rr.Stream = func(c context.Context, q Object, emit func(Object) error) error {
		steps++
		n := str(obj(arr(q["tools"])[0])["name"])
		if q["system"] != "system:"+n {
			t.Fatal("mismatched surface")
		}
		switch steps {
		case 1:
			if n != "read" {
				t.Fatal(n)
			}
			return emit(finished([]any{Object{"type": "tool_call", "id": "a", "name": "read", "args": Object{}}}, "tool_calls"))
		case 2:
			if n != "write" {
				t.Fatal(n)
			}
			hist := q["messages"].([]Object)
			if hist[len(hist)-1]["content"] != "changed by advisory hook" {
				t.Fatal("hook change missing")
			}
			return emit(finished([]any{Object{"type": "tool_call", "id": "b", "name": "write", "args": Object{}}}, "tool_calls"))
		default:
			return emit(finished("done", "stop"))
		}
	}
	rr.Execute = func(c context.Context, b []Object, s Scope) ([]Object, error) {
		calls++
		return []Object{{"toolCallId": b[0]["id"], "toolName": b[0]["name"], "content": "ok"}}, nil
	}
	res, e := rr.Run(context.Background(), "r", "q", nil)
	if e != nil || res.Status != "completed" || calls != 2 || steps != 3 || after != 3 || before != 3 || j.ends != 1 {
		t.Fatal(res, e, calls, steps, before, after, j.ends)
	}
}

func TestPrepareCannotGrantOrReinstateTool(t *testing.T) {
	for _, n := range []string{"pruned", "invented"} {
		t.Run(n, func(t *testing.T) {
			j := &testJournal{}
			called := 0
			r := Runner{Store: j, Specs: []any{Object{"name": "pruned"}}, Prepare: func(_ context.Context, q Object) (Object, error) {
				q["tools"] = []any{Object{"name": "invented"}}
				return q, nil
			}, Stream: func(_ context.Context, _ Object, emit func(Object) error) error {
				return emit(finished([]any{Object{"type": "tool_call", "id": "x", "name": n, "args": Object{}}}, "tool_calls"))
			}, Execute: func(context.Context, []Object, Scope) ([]Object, error) { called++; return nil, nil }}
			res, e := r.Run(context.Background(), "r", "q", nil)
			if e != nil || res.Status != "error" || called != 0 || j.ends != 1 {
				t.Fatal(res, e, called)
			}
		})
	}
}

func TestUsageBeforeErrorNeverReplayed(t *testing.T) {
	j := &testJournal{}
	n := 0
	r := Runner{Store: j, RetryDelay: -1, Stream: func(_ context.Context, _ Object, emit func(Object) error) error {
		n++
		emit(Object{"type": "usage", "usage": Object{"input": 3}})
		return emit(Object{"type": "error", "retryable": true, "dispatchState": "not_sent", "message": "inconsistent signal"})
	}}
	res, e := r.Run(context.Background(), "z", "q", nil)
	if res.Status != "error" || e != nil || n != 1 || j.ends != 1 {
		t.Fatal(res, e, n, j.ends)
	}
}

func TestAbortRefusedDuringTerminalCommit(t *testing.T) {
	j := blockingEnd{&testJournal{}, make(chan struct{}), make(chan struct{})}
	r := &Runner{Store: j, Stream: func(_ context.Context, _ Object, emit func(Object) error) error {
		return emit(finished("done", "stop"))
	}}
	done := make(chan Result)
	go func() { res, _ := r.Run(context.Background(), "t", "q", nil); done <- res }()
	<-j.entered
	if r.Abort("too late") {
		t.Error("late cancellation reported as effective")
	}
	close(j.release)
	if res := <-done; res.Status != "completed" {
		t.Fatal(res)
	}
}

func TestM09UncertainReceiptsSealOnce(t *testing.T) {
	for _, mode := range []string{"missing", "wrong-id", "wrong-name", "no-id", "no-name", "extra"} {
		t.Run(mode, func(t *testing.T) {
			j := &testJournal{}
			writes, posts := 0, 0
			r := Runner{Store: j, Specs: []any{Object{"name": "append_fixture"}}, Stream: func(_ context.Context, _ Object, emit func(Object) error) error {
				posts++
				if posts > 1 {
					return emit(finished("unexpected second post", "stop"))
				}
				return emit(finished([]any{Object{"type": "tool_call", "id": "a", "name": "append_fixture", "args": Object{}}}, "tool_calls"))
			}, Execute: func(context.Context, []Object, Scope) ([]Object, error) {
				writes++
				v := Object{"toolCallId": "a", "toolName": "append_fixture", "content": "ok"}
				switch mode {
				case "missing":
					return nil, nil
				case "wrong-id":
					v["toolCallId"] = "other"
				case "wrong-name":
					v["toolName"] = "other"
				case "no-id":
					delete(v, "toolCallId")
				case "no-name":
					delete(v, "toolName")
				case "extra":
					return []Object{v, copyObj(v)}, nil
				}
				return []Object{v}, nil
			}}
			res, err := r.Run(context.Background(), "r", "q", nil)
			h, _ := j.History(context.Background())
			last := h[len(h)-1]
			if err != nil || res.Status != "error" || writes != 1 || posts != 1 || j.ends != 1 || last["role"] != "tool" || last["toolCallId"] != "a" || (mode != "extra" && last["isError"] != true) {
				t.Fatal(err, res.Status, writes, posts, j.ends, last)
			}
		})
	}
}
