package orchestration

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"agentfusion/native/internal/kernel/execution"
	"agentfusion/native/internal/kernel/persistence"
	"agentfusion/native/internal/kernel/turn"
)

type stepJournal struct{ messages []Object }

func (*stepJournal) Begin(context.Context, string) error            { return nil }
func (*stepJournal) End(context.Context, string, turn.Result) error { return nil }
func (j *stepJournal) Append(_ context.Context, _ string, ms []Object) error {
	j.messages = append(j.messages, ms...)
	return nil
}
func (j *stepJournal) History(context.Context) ([]Object, error) { return j.messages, nil }

func TestNativeWorkerUsesChildSteps(t *testing.T) {
	c := Child{ID: "job", SessionID: "child", Root: t.TempDir(), Prompt: "test", Allowed: []string{"write"}, MaxSteps: 3}
	var steps []int
	meter := &Meter{limit: 3}
	w := NativeWorker{
		Journal:   func(context.Context, Child) (turn.Journal, error) { return &stepJournal{}, nil },
		Authorize: func(context.Context, Child, execution.Request) bool { return true },
		ReserveEffect: func(_ context.Context, _ Child, req execution.Request) error {
			steps = append(steps, req.Step)
			return nil
		},
		Stream: func(_ context.Context, _ Child, _ Object, emit func(Object) error) error {
			reason, block := "stop", Object{"type": "text", "text": "done"}
			if n := meter.Used(); n <= 2 {
				reason = "tool_calls"
				block = Object{"type": "tool_call", "id": "call_0", "name": "write", "args": Object{"path": fmt.Sprintf("%d.txt", n), "content": "ok"}}
			}
			return emit(Object{"type": "finish", "reason": reason, "message": Object{"role": "assistant", "content": []any{block}, "stopReason": reason}})
		},
	}
	res, err := w.Run(execution.WithStep(t.Context(), 7), c, meter)
	if err != nil || res.Status != "completed" || !reflect.DeepEqual(steps, []int{1, 2}) {
		t.Fatal(steps, res, err)
	}
}

func openDB(t *testing.T, file string) *persistence.DB {
	t.Helper()
	d, e := persistence.OpenExclusive(file)
	if e != nil {
		t.Fatal(e)
	}
	if e = d.MigrateKernel(); e != nil {
		d.Close()
		t.Fatal(e)
	}
	return d
}
func seed(t *testing.T) (string, *persistence.DB) {
	t.Helper()
	file := filepath.Join(t.TempDir(), "kernel.db")
	if e := os.WriteFile(file, nil, 0600); e != nil {
		t.Fatal(e)
	}
	return file, openDB(t, file)
}
func lanes() map[string]Lane {
	return map[string]Lane{"worker": {Allowed: []string{"read", "write", "subagent"}, MaxSteps: 3}, "reviewer": {Allowed: []string{"read", "write"}, ReadOnly: true, MaxSteps: 3}, "explore": {Allowed: []string{"read"}, ReadOnly: true, MaxSteps: 3}}
}
func parent(t *testing.T) Parent {
	return Parent{ProjectID: "p", SessionID: "s", TurnID: "t", Root: t.TempDir(), Model: "fixture", MaxSteps: 12, Allowed: []string{"read", "write", "subagent"}}
}
func ok(c Child) turn.Result { return turn.Result{Status: "completed", Text: "result-" + c.Agent} }

type script struct {
	Name    string
	Args    Object
	Invalid bool
	Want    Object
}

func TestSharedDelegations(t *testing.T) {
	data, e := os.ReadFile("testdata/cases.json")
	if e != nil {
		t.Fatal(e)
	}
	var cs []script
	if e = json.Unmarshal(data, &cs); e != nil {
		t.Fatal(e)
	}
	for _, c := range cs {
		t.Run(c.Name, func(t *testing.T) {
			_, d := seed(t)
			defer d.Close()
			starts := atomic.Int32{}
			p := parent(t)
			m, e := New(d, lanes(), 4, func(ctx context.Context, ch Child, b *Meter) (turn.Result, error) {
				starts.Add(1)
				if e := b.BeforeRequest(); e != nil {
					return turn.Result{}, e
				}
				if ch.Task == "fail" || strings.HasPrefix(ch.Task, "fail\n") {
					return turn.Result{Status: "error", Error: "test failure"}, nil
				}
				if ch.Agent != "worker" && !ch.ReadOnly {
					return turn.Result{}, errors.New("lost readonly")
				}
				if strings.Contains(ch.Prompt, "parent-private") || !strings.Contains(ch.Prompt, "<handoff>") {
					t.Error("handoff scope")
				}
				if c.Name == "chain" && ch.Index == 1 && !strings.Contains(ch.Prompt, "inspect result-worker") {
					t.Error("chain token")
				}
				if c.Name == "chain" && ch.Index == 2 && !strings.Contains(ch.Prompt, "上一步结果（供参考）\nresult-reviewer") {
					t.Error("chain prior")
				}
				return ok(ch), nil
			})
			if e != nil {
				t.Fatal(e)
			}
			resp, e := m.Run(t.Context(), p, "call", c.Args)
			if c.Invalid {
				if e == nil || starts.Load() != 0 {
					t.Fatal("invalid job dispatched", e)
				}
				return
			}
			if e != nil {
				t.Fatal(e)
			}
			statuses := []any{}
			for _, r := range resp.Runs {
				statuses = append(statuses, r.Status)
			}
			if resp.Mode != c.Want["mode"] || !reflect.DeepEqual(statuses, c.Want["status"]) || resp.IsError != c.Want["errors"] || int(starts.Load()) != int(c.Want["starts"].(float64)) {
				t.Fatal(resp, e, starts.Load())
			}
			second, e := m.Run(t.Context(), p, "call", c.Args)
			if e != nil || int(starts.Load()) != int(c.Want["starts"].(float64)) {
				t.Fatal("replayed worker", e)
			}
			for _, r := range second.Runs {
				if !r.Recovered {
					t.Fatal("missing durable reuse", r)
				}
			}
		})
	}
}
func TestScopeBudgetAndRecoveryAcrossReopen(t *testing.T) {
	file, d := seed(t)
	p := parent(t)
	p.ReadOnly = true
	p.MaxSteps = 4
	args := Object{"tasks": []Object{{"agent": "worker", "task": "a"}, {"agent": "reviewer", "task": "b"}}}
	ls := lanes()
	var runs atomic.Int32
	work := func(ctx context.Context, c Child, b *Meter) (turn.Result, error) {
		runs.Add(1)
		if !c.ReadOnly || !reflect.DeepEqual(c.Allowed, []string{"read"}) || c.Root != p.Root || c.MaxSteps != 2 {
			t.Error("expanded scope", c)
		}
		if e := b.BeforeRequest(); e != nil {
			t.Fatal(e)
		}
		if e := b.BeforeRequest(); e != nil {
			t.Fatal(e)
		}
		if e := b.BeforeRequest(); e == nil {
			t.Error("exceeded quota")
		}
		return ok(c), nil
	}
	m, _ := New(d, ls, 2, work)
	res, e := m.Run(t.Context(), p, "c", args)
	if e != nil || res.IsError {
		t.Fatal(e, res)
	}
	for _, v := range res.Runs {
		if v.Requests != 2 || len(v.Accepted) != 0 {
			t.Fatal(v)
		}
	}
	if _, e = m.Run(t.Context(), p, "c", Object{"task": "changed"}); e == nil {
		t.Fatal("ID collision")
	}
	if _, e = m.Run(t.Context(), p, "new", Object{"task": "not enough budget"}); e == nil {
		t.Fatal("free second reservation")
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	d = openDB(t, file)
	defer d.Close()
	m, _ = New(d, ls, 2, work)
	res, e = m.Run(t.Context(), p, "c", args)
	if e != nil || res.IsError || runs.Load() != 2 {
		t.Fatal(res, e, runs.Load())
	}
	other, e := m.Records(t.Context(), "unrelated", p.SessionID, p.TurnID)
	if e != nil || len(other) > 0 {
		t.Fatal("leaked records", other, e)
	}
	recs, e := m.Records(t.Context(), p.ProjectID, p.SessionID, p.TurnID)
	if e != nil || len(recs) != 2 {
		t.Fatal(recs, e)
	}
	p.IsChild = true
	if _, e = m.Run(t.Context(), p, "nested", args); e == nil {
		t.Fatal("recursive escalation")
	}
}
func TestConcurrentExecutionAndFailureIsolation(t *testing.T) {
	_, d := seed(t)
	defer d.Close()
	p := parent(t)
	p.MaxSteps = 16
	var active, peak atomic.Int32
	reached := make(chan struct{}, 2)
	release := make(chan struct{})
	var seen sync.Map
	m, _ := New(d, lanes(), 2, func(ctx context.Context, c Child, b *Meter) (turn.Result, error) {
		if e := b.BeforeRequest(); e != nil {
			return turn.Result{}, e
		}
		n := active.Add(1)
		defer active.Add(-1)
		for {
			v := peak.Load()
			if n <= v || peak.CompareAndSwap(v, n) {
				break
			}
		}
		if c.Index < 2 || n <= 2 {
			select {
			case reached <- struct{}{}:
			default:
			}
		}
		select {
		case <-ctx.Done():
			return turn.Result{}, ctx.Err()
		case <-release:
		}
		if _, dup := seen.LoadOrStore(c.ID, true); dup {
			t.Error("duplicate")
		}
		if c.Index == 2 {
			return turn.Result{}, errors.New("synthetic child failed")
		}
		return ok(c), nil
	})
	args := Object{"tasks": []Object{{"task": "a"}, {"task": "b"}, {"task": "c"}, {"task": "d"}}}
	finished := make(chan Report, 1)
	go func() {
		out, e := m.Run(t.Context(), p, "batch", args)
		if e != nil {
			t.Error(e)
		}
		finished <- out
	}()
	for i := 0; i < 2; i++ {
		select {
		case <-reached:
		case <-time.After(3 * time.Second):
			close(release)
			t.Fatal("no real overlap")
		}
	}
	recs, e := m.Records(t.Context(), p.ProjectID, p.SessionID, p.TurnID)
	if e != nil {
		t.Fatal(e)
	}
	var during []string
	for _, r := range recs {
		during = append(during, r.Status)
	}
	sort.Strings(during)
	close(release)
	out := <-finished
	if !reflect.DeepEqual(during, []string{"created", "created", "running", "running"}) || peak.Load() != 2 || !out.IsError || len(out.Runs) != 4 {
		t.Fatal(during, peak.Load(), out)
	}
	for i, r := range out.Runs {
		if i != 2 && r.Status != "done" {
			t.Fatal(r)
		}
	}
}
func TestPendingAndCancellationNoReplay(t *testing.T) {
	_, d := seed(t)
	defer d.Close()
	p := parent(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var calls atomic.Int32
	started := make(chan struct{})
	m, _ := New(d, lanes(), 1, func(ctx context.Context, c Child, b *Meter) (turn.Result, error) {
		calls.Add(1)
		if e := b.BeforeRequest(); e != nil {
			return turn.Result{}, e
		}
		close(started)
		<-ctx.Done()
		return turn.Result{Aborted: true}, ctx.Err()
	})
	args := Object{"tasks": []Object{{"task": "one"}, {"task": "two"}}}
	done := make(chan Report, 1)
	go func() {
		r, e := m.Run(ctx, p, "a", args)
		if e != nil {
			t.Error(e)
		}
		done <- r
	}()
	<-started
	cancel()
	out := <-done
	if calls.Load() != 1 {
		t.Fatal("queued child started", calls.Load())
	}
	for _, v := range out.Runs {
		if v.Status != "aborted" {
			t.Fatal(v)
		}
	}
	p.TurnID = "new"
	s := Object{"task": "crash"}
	_, jobs, e := m.plan(p, "crashed", s)
	if e != nil {
		t.Fatal(e)
	}
	if e = m.reserve(t.Context(), p, "crashed", jobs, key("bundle_", s)); e != nil {
		t.Fatal(e)
	}
	if _, claimed, e := m.claim(t.Context(), jobs[0], ""); e != nil || !claimed {
		t.Fatal(e)
	}
	recovered, e := m.Run(t.Context(), p, "crashed", s)
	if e != nil || recovered.Runs[0].Status != "interrupted" || calls.Load() != 1 {
		t.Fatal(recovered, e)
	}
}
func TestStrictSprintAndUntrustedScope(t *testing.T) {
	_, d := seed(t)
	defer d.Close()
	p := parent(t)
	m, _ := New(d, lanes(), 1, func(context.Context, Child, *Meter) (turn.Result, error) {
		return turn.Result{}, fmt.Errorf("should never execute")
	})
	if _, e := m.Run(t.Context(), p, "bad", Object{"task": "x", "handoff": Object{"harness": Object{"enabled": true}}}); e == nil {
		t.Fatal("silent downgrade for sprint")
	}
	p.Allowed = []string{"read"}
	if _, e := m.Run(t.Context(), p, "bad2", Object{"task": "x", "root": "arbitrary", "allowed": []string{"subagent"}}); e == nil {
		t.Fatal("model expanded parent grant")
	}
}

// Backends that restart call IDs at call_0 every step must not have a later
// step's delegation refused (or silently replayed) as the earlier one.
func TestDelegationKeyIsPerStep(t *testing.T) {
	_, d := seed(t)
	defer d.Close()
	starts := atomic.Int32{}
	m, e := New(d, lanes(), 4, func(ctx context.Context, ch Child, b *Meter) (turn.Result, error) {
		starts.Add(1)
		if e := b.BeforeRequest(); e != nil {
			return turn.Result{}, e
		}
		return turn.Result{Status: "completed", Text: "did " + ch.Task}, nil
	})
	if e != nil {
		t.Fatal(e)
	}
	p := parent(t)
	for step, task := range []string{"first", "second"} {
		p.Step = step + 1
		r, e := m.Run(t.Context(), p, "call_0", Object{"agent": "explore", "task": task})
		if e != nil || r.IsError || len(r.Runs) != 1 || r.Runs[0].Recovered || r.Runs[0].Result != "did "+task {
			t.Fatal(step, r, e)
		}
	}
	// Same arguments in another step is a new call, not a durable replay.
	p.Step = 3
	if r, e := m.Run(t.Context(), p, "call_0", Object{"agent": "explore", "task": "first"}); e != nil || r.Runs[0].Recovered {
		t.Fatal("later step reused earlier reservation", r, e)
	}
	if starts.Load() != 3 {
		t.Fatal("starts", starts.Load())
	}
	// Within one step the same ID is still a replay / conflict.
	if r, e := m.Run(t.Context(), p, "call_0", Object{"agent": "explore", "task": "first"}); e != nil || !r.Runs[0].Recovered {
		t.Fatal("same-step replay not recovered", r, e)
	}
	if _, e := m.Run(t.Context(), p, "call_0", Object{"agent": "explore", "task": "other"}); e == nil {
		t.Fatal("same-step ID reuse with different request accepted")
	}
	if _, e := m.Run(t.Context(), p, " ", Object{"task": "x"}); e == nil {
		t.Fatal("blank call ID accepted")
	}
}
