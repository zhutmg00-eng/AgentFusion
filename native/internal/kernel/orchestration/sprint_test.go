package orchestration

import (
	"agentfusion/native/internal/kernel/persistence"
	"agentfusion/native/internal/kernel/turn"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type sprintCase struct {
	Name                                 string
	Plan                                 []Object
	Reports                              []Object
	MaxAttempts                          int
	Pass, EvaluatorFails, GeneratorFails bool
	States, Phases                       []string
}

func TestSprintOracle(t *testing.T) {
	raw, e := os.ReadFile("testdata/sprints.json")
	if e != nil {
		t.Fatal(e)
	}
	var cases []sprintCase
	if e = json.Unmarshal(raw, &cases); e != nil {
		t.Fatal(e)
	}
	for _, tc := range cases {
		t.Run(tc.Name, func(t *testing.T) {
			p := parent(t)
			p.MaxSteps = 20
			_, db := seed(t)
			defer db.Close()
			var phases []string
			i := 0
			m, e := New(db, map[string]Lane{"worker": {ReadOnly: true, MaxSteps: 20}}, 2, func(ctx context.Context, c Child, b *Meter) (turn.Result, error) {
				if e := b.BeforeRequest(); e != nil {
					return turn.Result{}, e
				}
				phases = append(phases, c.Agent)
				if !c.ReadOnly || c.SprintAttempts != 0 {
					t.Fatal("role escaped scope")
				}
				switch c.Agent {
				case "planner":
					return turn.Result{Status: "completed", Text: js(tc.Plan)}, nil
				case "generator":
					if tc.GeneratorFails {
						return turn.Result{Status: "error"}, errors.New("generator failed")
					}
					return turn.Result{Status: "completed", Text: "generated real sample"}, nil
				case "evaluator":
					if i >= len(tc.Reports) {
						return turn.Result{}, errors.New("extra evaluation")
					}
					o := turn.Result{Status: "completed", Text: js(tc.Reports[i])}
					i++
					if tc.EvaluatorFails {
						return o, errors.New("fixture evaluator failed")
					}
					return o, nil
				}
				return turn.Result{}, errors.New("unknown phase")
			})
			if e != nil {
				t.Fatal(e)
			}
			a := filepath.Join(t.TempDir(), "sprints")
			if e = m.EnableSprint(a); e != nil {
				t.Fatal(e)
			}
			args := Object{"task": "bounded sprint fixture", "handoff": Object{"harness": Object{"enabled": true, "maxIterationsPerSprint": tc.MaxAttempts}}}
			result, e := m.Run(t.Context(), p, "sprint-call", args)
			if e != nil {
				t.Fatal(e)
			}
			if result.IsError == tc.Pass || !reflect.DeepEqual(phases, tc.Phases) {
				t.Fatal(result, phases, tc.Phases)
			}
			states := []string{}
			e = db.KernelLedgerTx(t.Context(), func(tx *persistence.LedgerTx) error {
				rs, e := tx.Query("SELECT status FROM mission_sprints ORDER BY sprint_number")
				if e != nil {
					return e
				}
				for _, r := range rs {
					states = append(states, st(r["status"]))
				}
				return nil
			})
			if e != nil || !reflect.DeepEqual(states, tc.States) {
				t.Fatal(e, states, tc.States)
			}
			if tc.Pass {
				second, e := m.Run(t.Context(), p, "sprint-call", args)
				if e != nil || second.IsError || !second.Runs[0].Recovered || len(phases) != len(tc.Phases) {
					t.Fatal(e, second, phases)
				}
				evidence := filepath.Join(a, second.Runs[0].ID, "sprint-1-1-generator.md")
				if tc.MaxAttempts > 1 {
					evidence = filepath.Join(a, second.Runs[0].ID, "sprint-1-2-generator.md")
				}
				if e = os.WriteFile(evidence, []byte("changed"), 0600); e != nil {
					t.Fatal(e)
				}
				third, e := m.Run(t.Context(), p, "sprint-call", args)
				if e != nil || !third.IsError || third.Runs[0].Status != "interrupted" || len(phases) != len(tc.Phases) {
					t.Fatal("stale pass or replay", third, e)
				}
			}
		})
	}
}
func TestParallelSprintEvidenceAndCancellation(t *testing.T) {
	_, db := seed(t)
	defer db.Close()
	p := parent(t)
	p.MaxSteps = 20
	started := make(chan struct{}, 2)
	release := make(chan struct{})
	var planners atomic.Int32
	var mu sync.Mutex
	byTask := map[string][]string{}
	m, _ := New(db, map[string]Lane{"worker": {ReadOnly: true, MaxSteps: 10}}, 2, func(ctx context.Context, c Child, b *Meter) (turn.Result, error) {
		if e := b.BeforeRequest(); e != nil {
			return turn.Result{}, e
		}
		mu.Lock()
		byTask[c.ID] = append(byTask[c.ID], c.Agent)
		mu.Unlock()
		switch c.Agent {
		case "planner":
			planners.Add(1)
			started <- struct{}{}
			select {
			case <-ctx.Done():
				return turn.Result{}, ctx.Err()
			case <-release:
			}
			return turn.Result{Status: "completed", Text: `[{"number":1,"title":"sample","criteria":[{"id":"x","description":"kept","threshold":70}]}]`}, nil
		case "generator":
			return turn.Result{Status: "completed", Text: "evidence:" + c.ID}, nil
		case "evaluator":
			return turn.Result{Status: "completed", Text: `{"grades":[{"criterionId":"x","score":100,"passed":true}]}`}, nil
		}
		return turn.Result{}, errors.New("unexpected role")
	})
	a := filepath.Join(t.TempDir(), "proof")
	if e := m.EnableSprint(a); e != nil {
		t.Fatal(e)
	}
	h := Object{"harness": Object{"enabled": true, "maxIterationsPerSprint": 1}}
	args := Object{"tasks": []Object{{"task": "a", "handoff": h}, {"task": "b", "handoff": h}}}
	done := make(chan Report, 1)
	go func() {
		res, e := m.Run(t.Context(), p, "pair", args)
		if e != nil {
			t.Error(e)
		}
		done <- res
	}()
	for range 2 {
		select {
		case <-started:
		case <-time.After(4 * time.Second):
			t.Fatal("no concurrent sprint planners")
		}
	}
	close(release)
	res := <-done
	if res.IsError || planners.Load() != 2 {
		t.Fatal(res)
	}
	var outputs []string
	for _, r := range res.Runs {
		data, e := os.ReadFile(filepath.Join(a, r.ID, "sprint-1-1-generator.md"))
		if e != nil {
			t.Fatal(e)
		}
		outputs = append(outputs, string(data))
		if r.Requests != 3 {
			t.Fatal(r)
		}
	}
	if outputs[0] == outputs[1] || !strings.HasPrefix(outputs[0], "evidence:phase_") {
		t.Fatal("sprint evidence collision", outputs)
	}
	// A fresh manager with an interrupted planner never spawns generator/evaluator.
	ctx, cancel := context.WithCancel(context.Background())
	entered := make(chan struct{})
	var n atomic.Int32
	m, _ = New(db, map[string]Lane{"worker": {ReadOnly: true, MaxSteps: 6}}, 1, func(ctx context.Context, c Child, b *Meter) (turn.Result, error) {
		n.Add(1)
		close(entered)
		<-ctx.Done()
		return turn.Result{}, ctx.Err()
	})
	if e := m.EnableSprint(a); e != nil {
		t.Fatal(e)
	}
	p.TurnID = "new"
	q := Object{"task": "cancel", "handoff": h}
	go func() {
		out, e := m.Run(ctx, p, "cancel", q)
		if e != nil {
			t.Error(e)
		}
		done <- out
	}()
	<-entered
	cancel()
	out := <-done
	if !out.IsError || out.Runs[0].Status != "aborted" || n.Load() != 1 {
		t.Fatal(out)
	}
}
