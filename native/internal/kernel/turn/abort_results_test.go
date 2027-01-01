package turn

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"
)

func toolCallsMsg(ids ...string) Object {
	content := []any{}
	for _, id := range ids {
		content = append(content, Object{"type": "tool_call", "id": id, "name": "write", "args": Object{"p": id}})
	}
	return Object{"role": "assistant", "content": content, "stopReason": "tool_calls"}
}

// requirePaired fails when any tool_call in the request lacks a following result.
func requirePaired(t *testing.T, msgs []Object) {
	t.Helper()
	for i, m := range msgs {
		if m["role"] != "assistant" {
			continue
		}
		seen := map[string]bool{}
		for j := i + 1; j < len(msgs) && msgs[j]["role"] == "tool"; j++ {
			seen[str(msgs[j]["toolCallId"])] = true
		}
		for _, x := range blocks(m["content"]) {
			if b := obj(x); b["type"] == "tool_call" && !seen[str(b["id"])] {
				t.Fatalf("tool_call %v has no paired result in request: %v", b["id"], msgs)
			}
		}
	}
}

// Stop while the first call of a batch is executing: the executed result and an
// aborted placeholder for the rest are persisted, every tool_start gets a
// tool_end, and the next turn's request has a result for every tool_call.
func TestAbortDuringToolExecutionKeepsResults(t *testing.T) {
	j := &testJournal{}
	running := make(chan struct{})
	requests := 0
	var rr *Runner
	rr = &Runner{Store: j, Specs: []any{Object{"name": "write"}}, RetryDelay: -1,
		Stream: func(_ context.Context, q Object, emit func(Object) error) error {
			requests++
			if requests == 1 {
				return emit(Object{"type": "finish", "reason": "tool_calls", "message": toolCallsMsg("a", "b")})
			}
			requirePaired(t, q["messages"].([]Object))
			return emit(finished("next ok", "stop"))
		},
		Execute: func(c context.Context, calls []Object, _ Scope) ([]Object, error) {
			out := []Object{}
			for _, call := range calls {
				if c.Err() != nil {
					return out, c.Err()
				}
				close(running)
				<-c.Done() // side effect happened; Stop lands before return
				out = append(out, Object{"toolCallId": call["id"], "toolName": call["name"], "content": "wrote " + str(call["id"])})
			}
			return out, nil
		}}
	var mu sync.Mutex
	events := []Object{}
	go func() { <-running; time.Sleep(5 * time.Millisecond); rr.Abort("user stop") }()
	res, e := rr.Run(context.Background(), "t1", "go", func(ev Object) { mu.Lock(); events = append(events, ev); mu.Unlock() })
	if e != nil || !res.Aborted || res.Status != "aborted" {
		t.Fatal(res, e)
	}
	roles := []string{}
	for _, m := range j.history {
		roles = append(roles, str(m["role"]))
	}
	eq(t, roles, []string{"user", "assistant", "tool", "tool"})
	if got := plain(j.history[2]["content"]); got != "wrote a" || j.history[2]["isError"] == true {
		t.Fatal("executed result lost:", j.history[2])
	}
	if got := plain(j.history[3]["content"]); !strings.Contains(got, "已中止·未执行") || j.history[3]["isError"] != true || j.history[3]["toolCallId"] != "b" {
		t.Fatal("missing aborted placeholder:", j.history[3])
	}
	ends := map[any]bool{}
	for _, ev := range events {
		if ev["type"] == "tool_end" {
			ends[ev["toolCallId"]] = true
		}
	}
	if !ends["a"] || !ends["b"] {
		t.Fatal("tool_end missing", events)
	}
	if len(res.ToolCalls) != 2 {
		t.Fatal(res.ToolCalls)
	}
	res, e = rr.Run(context.Background(), "t2", "continue", nil)
	if e != nil || res.Status != "completed" || requests != 2 {
		t.Fatal(res, e, requests)
	}
}

// Stop after the assistant message is durable but before dispatch: no call
// runs, and each still receives an aborted result and a tool_end.
func TestAbortBeforeDispatchWritesPlaceholders(t *testing.T) {
	j := &testJournal{}
	executed := 0
	var rr *Runner
	rr = &Runner{Store: j, Specs: []any{Object{"name": "write"}}, RetryDelay: -1,
		Stream: func(_ context.Context, q Object, emit func(Object) error) error {
			return emit(Object{"type": "finish", "reason": "tool_calls", "message": toolCallsMsg("x")})
		},
		Execute: func(context.Context, []Object, Scope) ([]Object, error) { executed++; return nil, nil }}
	ends := 0
	res, _ := rr.Run(context.Background(), "t", "go", func(ev Object) {
		if ev["type"] == "tool_start" {
			rr.Abort("stop")
		}
		if ev["type"] == "tool_end" {
			ends++
		}
	})
	if !res.Aborted || executed != 0 || ends != 1 || len(j.history) != 3 || !strings.Contains(plain(j.history[2]["content"]), "已中止·未执行") {
		t.Fatal(res, executed, ends, j.history)
	}
}

// An orphan tool_call already on disk (crash between appends) is paired in the
// request view only, with a do-not-replay result; the journal is untouched.
func TestOrphanToolCallPairedInRequest(t *testing.T) {
	j := &testJournal{history: []Object{
		{"role": "user", "content": "old"},
		toolCallsMsg("p", "q"),
		{"role": "tool", "toolCallId": "p", "toolName": "write", "content": "done"},
	}}
	var seen []Object
	rr := Runner{Store: j, Stream: func(_ context.Context, q Object, emit func(Object) error) error {
		seen = q["messages"].([]Object)
		return emit(finished("ok", "stop"))
	}}
	if res, e := rr.Run(context.Background(), "t", "new", nil); e != nil || res.Status != "completed" {
		t.Fatal(res, e)
	}
	requirePaired(t, seen)
	if seen[3]["toolCallId"] != "q" || !strings.Contains(plain(seen[3]["content"]), "执行状态未知，勿重放") || seen[4]["role"] != "user" {
		t.Fatal(seen)
	}
	if len(j.history) != 5 || j.history[3]["role"] != "user" {
		t.Fatal("journal must not be rewritten", j.history)
	}
	if out := PairToolResults(j.history[:1]); len(out) != 1 {
		t.Fatal(out)
	}
}
