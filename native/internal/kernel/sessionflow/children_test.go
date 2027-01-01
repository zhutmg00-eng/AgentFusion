package sessionflow

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// Full parent HTTP -> gateway -> subagent -> two actual concurrent child
// model requests -> native read -> second child model calls -> parent result.
// A fresh service then reopens the kernel ledger. Parent text is not supplied
// to either child. All data and gateway responses belong to this fixture.
func TestChildDispatchThroughSessionAPI(t *testing.T) {
	var parentCalls, childCalls, reads, seen, maxLive atomic.Int32
	release := make(chan struct{})
	gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/chat/completions" {
			http.NotFound(w, r)
			return
		}
		var body M
		if e := json.NewDecoder(r.Body).Decode(&body); e != nil {
			t.Error(e)
			return
		}
		msgs, _ := body["messages"].([]any)
		var user string
		var tools []string
		for _, v := range msgs {
			x := o(v)
			if x["role"] == "user" {
				user = fmt.Sprint(x["content"])
			}
			if x["role"] == "tool" {
				tools = append(tools, fmt.Sprint(x["content"]))
			}
		}
		answer := "verified parent result"
		var calls []any
		call := func(id, n string, args M) {
			b, _ := json.Marshal(args)
			calls = append(calls, M{"id": id, "type": "function", "function": M{"name": n, "arguments": string(b)}})
		}
		if strings.Contains(user, "<handoff>") {
			childCalls.Add(1)
			which := "alpha"
			if strings.Contains(user, "inspect beta") {
				which = "beta"
			}
			for _, v := range msgs {
				if strings.Contains(fmt.Sprint(v), "PRIVATE-PARENT-FIXTURE") {
					t.Error("parent-only context leaked")
				}
			}
			if len(tools) == 0 {
				n := seen.Add(1)
				for {
					a := maxLive.Load()
					if n <= a || maxLive.CompareAndSwap(a, n) {
						break
					}
				}
				if n == 2 {
					close(release)
				}
				select {
				case <-release:
				case <-r.Context().Done():
					return
				case <-time.After(4 * time.Second):
					t.Error("no child model request overlap")
					return
				}
				seen.Add(-1)
				call("read-shared-id", "read", M{"path": which + ".txt"})
			} else {
				if !strings.Contains(strings.Join(tools, ""), "proof-"+which) {
					t.Errorf("wrong child disk evidence: %s %v", which, tools)
				}
				reads.Add(1)
				answer = "verified proof-" + which
			}
		} else {
			parentCalls.Add(1)
			if len(tools) == 0 {
				call("childbatch", "subagent", M{"tasks": []M{{"agent": "reviewer", "task": "inspect alpha"}, {"agent": "worker", "task": "inspect beta"}}})
			} else if !strings.Contains(strings.Join(tools, ""), "verified proof-alpha") || !strings.Contains(strings.Join(tools, ""), "verified proof-beta") {
				t.Errorf("missing child outputs in parent context: %v", tools)
			}
		}
		msg := M{"role": "assistant", "content": answer}
		reason := "stop"
		if len(calls) > 0 {
			reason = "tool_calls"
			msg = M{"role": "assistant", "content": nil, "tool_calls": calls}
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(M{"choices": []any{M{"index": 0, "message": msg, "finish_reason": reason}}})
	}))
	defer gw.Close()
	root := t.TempDir()
	srv, e := Open(context.Background(), root, gw.URL, nil)
	if e != nil {
		t.Fatal(e)
	}
	defer srv.Close()
	for _, n := range []string{"alpha", "beta"} {
		if e = os.WriteFile(filepath.Join(root, "workspace", n+".txt"), []byte("proof-"+n), 0600); e != nil {
			t.Fatal(e)
		}
	}
	const sid = "parent-separate"
	wire(t, srv, "POST", "/api/sessions", M{"session_id": sid, "prompt": "PRIVATE-PARENT-FIXTURE delegate"}, 201)
	state := idle(t, srv, sid)
	if parentCalls.Load() != 2 || childCalls.Load() != 4 || reads.Load() != 2 || maxLive.Load() != 2 || state["state"] == "attention" {
		t.Fatal(state["state"], state["error"], parentCalls.Load(), childCalls.Load(), reads.Load(), maxLive.Load())
	}
	srv.mu.Lock()
	tid := ""
	for k := range srv.records[sid].Turns {
		tid = k
	}
	srv.mu.Unlock()
	if tid == "" {
		t.Fatal("turn ID missing")
	}
	if e = srv.Close(); e != nil {
		t.Fatal(e)
	}
	next, e := Open(context.Background(), root, gw.URL, nil)
	if e != nil {
		t.Fatal(e)
	}
	defer next.Close()
	// Recover from the dedicated on-disk ledger and confirm no model dispatches.
	ro := next.children
	if ro == nil {
		t.Fatal("child service missing after recovery")
	}
	recs, e := ro.manager.Records(t.Context(), filepath.Join(root, "workspace"), sid, tid)
	if e != nil || len(recs) != 2 {
		t.Fatal(recs, e)
	}
	for _, v := range recs {
		if v.Status != "done" || v.Requests != 2 || v.Tools != 1 || !v.Recovered || len(v.Accepted) != 0 {
			t.Fatal("invented acceptance or lost independent evidence", v)
		}
	}
	if parentCalls.Load() != 2 || childCalls.Load() != 4 {
		t.Fatal("replayed on restore")
	}
}
func TestSprintThroughParentHTTP(t *testing.T) {
	for _, good := range []bool{true, false} {
		t.Run(fmt.Sprint(good), func(t *testing.T) {
			var parent, planner, generator, evaluator atomic.Int32
			gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var b M
				if e := json.NewDecoder(r.Body).Decode(&b); e != nil {
					t.Error(e)
					return
				}
				var system, last string
				prior := false
				for _, raw := range b["messages"].([]any) {
					m := o(raw)
					switch m["role"] {
					case "system", "developer":
						system += fmt.Sprint(m["content"])
					case "user":
						last = fmt.Sprint(m["content"])
					case "tool":
						prior = true
						if good && !strings.Contains(fmt.Sprint(m["content"]), "1/1 sprints passed") {
							t.Error("final sprint verdict missing")
						}
					}
				}
				response := "parent completed"
				reason := "stop"
				var tc []M
				switch {
				case strings.Contains(system, "[Sprint role: planner]") || strings.HasPrefix(last, "Plan the following work."):
					planner.Add(1)
					response = `[{"number":1,"title":"read-only draft","criteria":[{"id":"c1","description":"includes a validated check","threshold":80}]}]`
				case strings.Contains(system, "[Sprint role: generator]") || strings.HasPrefix(last, "Produce a concrete result"):
					generator.Add(1)
					response = "A read-only checklist with one validated check."
				case strings.Contains(system, "[Sprint role: evaluator]") || strings.HasPrefix(last, "Review the generator evidence"):
					evaluator.Add(1)
					score := 90
					if !good {
						score = 65
					}
					response = fmt.Sprintf(`{"grades":[{"criterionId":"c1","score":%d,"passed":true}],"overallPassed":true,"feedbackSummary":"scored independently"}`, score)
				default:
					parent.Add(1)
					if !prior {
						reason = "tool_calls"
						tc = []M{{"id": "check-sprint", "type": "function", "function": M{"name": "subagent", "arguments": `{"agent":"reviewer","task":"draft a checklist","handoff":{"harness":{"enabled":true,"maxIterationsPerSprint":1}}}`}}}
					}
				}
				msg := M{"role": "assistant", "content": response}
				if len(tc) > 0 {
					msg = M{"role": "assistant", "content": nil, "tool_calls": tc}
				}
				w.Header().Set("Content-Type", "application/json")
				json.NewEncoder(w).Encode(M{"choices": []M{{"index": 0, "message": msg, "finish_reason": reason}}})
			}))
			defer gw.Close()
			root := t.TempDir()
			v, e := Open(context.Background(), root, gw.URL, nil)
			if e != nil {
				t.Fatal(e)
			}
			defer v.Close()
			wire(t, v, "POST", "/api/sessions", M{"session_id": "p", "prompt": "do the explicit sprint"}, 201)
			idle(t, v, "p")
			v.mu.Lock()
			tid := ""
			for k := range v.records["p"].Turns {
				tid = k
			}
			v.mu.Unlock()
			if parent.Load() != 2 || planner.Load() != 1 || generator.Load() != 1 || evaluator.Load() != 1 {
				t.Fatal("actual dispatch counts", parent.Load(), planner.Load(), generator.Load(), evaluator.Load())
			}
			recs, e := v.children.manager.Records(t.Context(), filepath.Join(root, "workspace"), "p", tid)
			if e != nil || len(recs) != 1 || recs[0].Requests != 3 || (recs[0].Status == "done") != good {
				t.Fatal(recs, e)
			}
			file := filepath.Join(root, "data", "go-pilot-sprints", recs[0].ID, "sprint-1-1-generator.md")
			proof, e := os.ReadFile(file)
			if e != nil || string(proof) != "A read-only checklist with one validated check." {
				t.Fatal("wrong independent generator artifact", e)
			}
			if e = v.Close(); e != nil {
				t.Fatal(e)
			}
			next, e := Open(context.Background(), root, gw.URL, nil)
			if e != nil {
				t.Fatal(e)
			}
			defer next.Close()
			data, e := os.ReadFile(file)
			if e != nil || string(data) != string(proof) {
				t.Fatal("lost sprint evidence", e)
			}
			if parent.Load() != 2 || planner.Load() != 1 || generator.Load() != 1 || evaluator.Load() != 1 {
				t.Fatal("model replayed on restart")
			}
		})
	}
}
func TestRejectUnknownChildLedgerBeforeMigration(t *testing.T) {
	root := t.TempDir()
	if e := os.Mkdir(filepath.Join(root, "data"), 0700); e != nil {
		t.Fatal(e)
	}
	f := filepath.Join(root, "data", "go-pilot-children.db")
	old := []byte("not a pilot kernel ledger")
	if e := os.WriteFile(f, old, 0600); e != nil {
		t.Fatal(e)
	}
	gw := mockChat(t)
	defer gw.Close()
	srv, e := Open(context.Background(), root, gw.URL, nil)
	if e == nil {
		srv.Close()
		t.Fatal("foreign file accepted")
	}
	got, e := os.ReadFile(f)
	if e != nil || string(got) != string(old) {
		t.Fatal("foreign database changed")
	}
}

// A zero-byte ledger left by a crash during the former in-place creation is
// replaced by a complete, marked ledger instead of blocking every start.
func TestBlankChildLedgerIsRecreated(t *testing.T) {
	root := t.TempDir()
	if e := os.Mkdir(filepath.Join(root, "data"), 0700); e != nil {
		t.Fatal(e)
	}
	f := filepath.Join(root, "data", "go-pilot-children.db")
	if e := os.WriteFile(f, nil, 0600); e != nil {
		t.Fatal(e)
	}
	gw := mockChat(t)
	defer gw.Close()
	for i := 0; i < 2; i++ {
		srv, e := Open(context.Background(), root, gw.URL, nil)
		if e != nil {
			t.Fatal(i, e)
		}
		srv.Close()
	}
	if fi, e := os.Stat(f); e != nil || fi.Size() == 0 {
		t.Fatal("ledger not created", e)
	}
}
