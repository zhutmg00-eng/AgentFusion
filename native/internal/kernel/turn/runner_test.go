package turn

import (
	"agentfusion/native/internal/kernel/messages"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type testJournal struct {
	mu         sync.Mutex
	history    []Object
	began      map[string]bool
	ends       int
	pending    bool
	failAppend bool
}

func (j *testJournal) Begin(ctx context.Context, id string) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.pending {
		return errors.New("writer already active")
	}
	if j.began == nil {
		j.began = map[string]bool{}
	}
	if j.began[id] {
		return errors.New("duplicate turn ID")
	}
	j.began[id] = true
	j.pending = true
	return nil
}
func (j *testJournal) History(ctx context.Context) ([]Object, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	return append([]Object{}, j.history...), nil
}
func (j *testJournal) Append(ctx context.Context, id string, ms []Object) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if j.failAppend {
		return errors.New("test writer fault")
	}
	j.history = append(j.history, ms...)
	return nil
}
func (j *testJournal) End(ctx context.Context, id string, r Result) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.pending = false
	j.ends++
	return ctx.Err()
}
func eq(t *testing.T, a, b any) {
	t.Helper()
	a1, _ := json.Marshal(a)
	b1, _ := json.Marshal(b)
	var x, y any
	json.Unmarshal(a1, &x)
	json.Unmarshal(b1, &y)
	if !reflect.DeepEqual(x, y) {
		t.Fatalf("got %s, want %s", a1, b1)
	}
}

type turnCase struct {
	Name      string
	Steps     [][]Object
	MaxSteps  int
	ErrorTool bool
	Want      Object
}

func TestSharedTurns(t *testing.T) {
	data, e := os.ReadFile("testdata/turns.json")
	if e != nil {
		t.Fatal(e)
	}
	var cases []turnCase
	if e = json.Unmarshal(data, &cases); e != nil {
		t.Fatal(e)
	}
	for _, c := range cases {
		t.Run(c.Name, func(t *testing.T) {
			j := &testJournal{}
			cnt := 0
			calls := []string{}
			rr := Runner{Store: j, SessionID: "offline-case", ModelID: "offline", Specs: []any{Object{"name": "read"}}, MaxSteps: c.MaxSteps, RetryDelay: -1,
				Stream: func(_ context.Context, req Object, emit func(Object) error) error {
					if cnt >= len(c.Steps) {
						t.Fatalf("extra request %d", cnt+1)
					}
					idx := cnt
					cnt++
					if c.Name == "multi-tool-persist-then-next-request" && idx == 1 {
						m := req["messages"].([]Object)
						eq(t, []any{m[2]["toolCallId"], plain(m[2]["content"]), m[3]["toolCallId"], plain(m[3]["content"])}, []any{"a", "ok:a", "b", "ok:b"})
					}
					for _, v := range c.Steps[idx] {
						if e := emit(v); e != nil {
							return e
						}
					}
					return nil
				},
				Execute: func(ctx context.Context, b []Object, _ Scope) ([]Object, error) {
					var out []Object
					for _, call := range b {
						id := str(call["id"])
						calls = append(calls, id)
						s := "ok:" + id
						if c.ErrorTool {
							s = "denied"
						}
						out = append(out, Object{"toolCallId": id, "toolName": call["name"], "content": s, "isError": c.ErrorTool})
					}
					return out, nil
				}}
			res, e := rr.Run(context.Background(), "turn-1", "fixture", nil)
			if e != nil {
				t.Fatal(e)
			}
			roles := []string{}
			for _, m := range j.history {
				roles = append(roles, str(m["role"]))
			}
			eq(t, Object{"roles": roles, "calls": calls, "terminal": res.Status, "requests": cnt, "steps": res.Steps, "text": res.Text}, c.Want)
			if j.ends != 1 {
				t.Fatal("expected one persisted terminal")
			}
		})
	}
}

// Real loopback Messages adapter, real disk at one synthetic path, no paid model
// and no real project. Readback and a second same-turn-ID attempt are independent.
func TestEndpointThroughTurnAndDisk(t *testing.T) {
	dir := t.TempDir()
	var requests, writes atomic.Int32
	j := &testJournal{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		var body Object
		if e := json.NewDecoder(r.Body).Decode(&body); e != nil {
			t.Error(e)
			return
		}
		n := requests.Add(1)
		if n == 1 {
			fmt.Fprint(w, `{"type":"message","stop_reason":"tool_use","content":[{"type":"tool_use","id":"c1","name":"save","input":{"text":"checked"}}]}`)
			return
		}
		if !strings.Contains(fmt.Sprint(body["messages"]), "saved:c1") {
			t.Error("result not fed back")
		}
		fmt.Fprint(w, `{"type":"message","stop_reason":"end_turn","content":[{"type":"text","text":"complete"}]}`)
	}))
	defer srv.Close()
	model := Object{"id": "local", "baseUrl": srv.URL, "contextWindow": 4096, "maxTokens": 1024}
	validate, prepare := ContextPolicy(model, nil)
	rr := Runner{Store: j, SessionID: "s", ModelID: "local", Specs: []any{Object{"name": "save"}}, ValidateInput: validate, Prepare: prepare,
		Stream: func(c context.Context, q Object, emit func(Object) error) error {
			return messages.Stream(c, model, q, "", srv.Client(), emit)
		},
		Execute: func(_ context.Context, b []Object, s Scope) ([]Object, error) {
			if len(b) != 1 || s.SessionID != "s" || s.TurnID != "round" || b[0]["name"] != "save" {
				return nil, errors.New("not authorized")
			}
			writes.Add(1)
			if e := os.WriteFile(filepath.Join(dir, "result.txt"), []byte(str(obj(b[0]["args"])["text"])), 0600); e != nil {
				return nil, e
			}
			return []Object{{"toolCallId": "c1", "toolName": "save", "content": "saved:c1"}}, nil
		}}
	res, e := rr.Run(context.Background(), "round", "compose", nil)
	if e != nil || res.Status != "completed" || res.Text != "complete" {
		t.Fatal(res, e)
	}
	if _, e = rr.Run(context.Background(), "round", "replay", nil); e == nil {
		t.Fatal("duplicate turn run")
	}
	b, e := os.ReadFile(filepath.Join(dir, "result.txt"))
	if e != nil || string(b) != "checked" || writes.Load() != 1 || requests.Load() != 2 || j.ends != 1 {
		t.Fatal(e, string(b), writes.Load(), requests.Load(), j.ends)
	}
}
func TestNoRetryAfterDispatchAndNoToolsBeforeFinish(t *testing.T) {
	j := &testJournal{}
	calls, operations := 0, 0
	rr := Runner{Store: j, Specs: []any{Object{"name": "write"}}, Stream: func(_ context.Context, q Object, emit func(Object) error) error {
		calls++
		return emit(Object{"type": "error", "retryable": true, "message": "response lost", "code": 503})
	}, Execute: func(context.Context, []Object, Scope) ([]Object, error) { operations++; return nil, nil }}
	res, e := rr.Run(context.Background(), "only", "a", nil)
	if e != nil || res.Status != "error" || calls != 1 || operations != 0 || j.ends != 1 {
		t.Fatal(e, res, calls, operations)
	}
}
func TestStopWatchdogAndWriterFault(t *testing.T) {
	j := &testJournal{}
	rr := Runner{Store: j, InactivityTimeout: 12 * time.Millisecond, Stream: func(c context.Context, q Object, emit func(Object) error) error { <-c.Done(); return context.Cause(c) }}
	res, e := rr.Run(context.Background(), "t", "q", nil)
	if e != nil || !res.Aborted || j.ends != 1 {
		t.Fatal(res, e, j.ends)
	}
	j.failAppend = true
	res, e = rr.Run(context.Background(), "t2", "q", nil)
	if e == nil || res.Status != "error" || j.ends != 2 {
		t.Fatal(res, e, j.ends)
	}
}
