package contextview

import (
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"
)

type fixture struct {
	Budget []struct {
		Name                         string
		Messages                     Messages
		System                       string
		Tools                        []any
		Model, LastUsage, Suspension Object
		Expect                       []int
		Estimated                    int
		Effective                    *float64
		ShouldCompact                *bool
	}
	Prompt struct {
		Parts      []string
		Operations [][]string
		Expected   string
	}
	Branch struct {
		Entries []Object
		Cases   []struct {
			Leaf       string
			Ids, Roles []string
		}
	}
}

func fx(t *testing.T) fixture {
	t.Helper()
	p, e := os.ReadFile("testdata/contract.json")
	if e != nil {
		t.Fatal(e)
	}
	var f fixture
	if e = json.Unmarshal(p, &f); e != nil {
		t.Fatal(e)
	}
	return f
}
func TestBudgetContract(t *testing.T) {
	for _, s := range fx(t).Budget {
		t.Run(s.Name, func(t *testing.T) {
			b := NewTurnBudget(s.Model)
			m := b.Measure(s.System, s.Messages, s.Tools, s.LastUsage, s.Suspension)
			for i, v := range s.Messages {
				if n := EstimateMessageTokens(v); n != s.Expect[i] {
					t.Errorf("message %d invariant: %d want %d", i, n, s.Expect[i])
				}
			}
			if m.EstimatedTokens != s.Estimated || s.Effective != nil && m.EffectiveTokens != *s.Effective || s.ShouldCompact != nil && m.ShouldCompact != *s.ShouldCompact {
				t.Fatalf("budget mismatch: %+v", m)
			}
		})
	}
}
func TestPromptPrefix(t *testing.T) {
	f := fx(t).Prompt
	p := NewPromptBuilder(f.Parts)
	for _, pair := range f.Operations {
		p.SetSection(pair[0], pair[1])
	}
	fork := p.Clone()
	fork.Add("fork")
	fork.SetSection("stable", "")
	if p.Render() != f.Expected || p.Render() == fork.Render() {
		t.Error("cache prefix was not stable")
	}
}
func TestReplayContract(t *testing.T) {
	f := fx(t).Branch
	for _, s := range f.Cases {
		branch, e := BranchForLeaf(f.Entries, "", s.Leaf)
		if e != nil {
			t.Fatal(e)
		}
		view, e := ReplayBranch(branch, nil)
		if e != nil {
			t.Fatal(e)
		}
		var ids, roles []string
		for _, e := range view.MessageEntries {
			ids = append(ids, st(e["entryId"]))
		}
		for _, m := range view.Messages {
			roles = append(roles, st(m["role"]))
		}
		if !reflect.DeepEqual(s.Ids, ids) || !reflect.DeepEqual(s.Roles, roles) {
			t.Error(s.Leaf)
		}
		if s.Leaf == "g" {
			sum := view.Messages[0]
			if sum["synthetic"] != true || sum["timestamp"] != int64(1767225600000) || obj(array(sum["content"])[0])["text"] != "[Context summary]\nfolded" {
				t.Error("summary changed")
			}
			for i, v := range array(view.Messages[1]["content"]) {
				if obj(v)["id"] != view.Messages[2+i]["toolCallId"] {
					t.Error("unpaired result")
				}
			}
		}
	}
}
func entry(id string, m Object) Object {
	return Object{"entryId": id, "kind": "message", "payload": Object{"message": m}}
}
func testBranch(width int) []Object {
	b := []Object{entry("a", Object{"role": "user", "content": strings.Repeat("historical notes ", 32)}), entry("b", Object{"role": "assistant", "content": "past"})}
	var calls []any
	for i := 0; i < width; i++ {
		calls = append(calls, Object{"type": "tool_call", "id": fmt.Sprint("id-", i), "name": "read", "args": Object{}})
	}
	b = append(b, entry("batch", Object{"role": "assistant", "content": calls}))
	for i := 0; i < width; i++ {
		b = append(b, entry(fmt.Sprint("result", i), Object{"role": "tool", "toolCallId": fmt.Sprint("id-", i), "content": "ok"}))
	}
	return append(b, entry("auto", Object{"role": "user", "content": "continue", "synthetic": true}))
}
func TestForcedCutDoesNotOrphanToolsOrContinuation(t *testing.T) {
	for _, w := range []int{1, 2, 4, 8, 16} {
		br := testBranch(w)
		s, _ := ReplayBranch(br, nil)
		budget := Budget{4096, 0, 0, .8}
		cut := PlanCut(s, s.Messages, budget, "", nil, 1, true, budget.Measure("", s.Messages, nil, nil, nil))
		if cut.Reason != "ready" || cut.KeepFromEntryID != "batch" || len(cut.Prefix) != 2 || len(cut.Tail) != w+2 {
			t.Errorf("cut %d %v %d", w, cut.Reason, cut.First)
		}
		next := append(br, Object{"kind": "compaction", "entryId": "cp", "payload": Object{"keepFromEntryId": cut.KeepFromEntryID, "summary": "past"}})
		out, e := ReplayBranch(next, func() time.Time { return time.Unix(0, 0) })
		if e != nil || !reflect.DeepEqual(out.Messages[1:], s.Messages[2:]) {
			t.Error("replay lost batch", w, e)
		}
	}
}
func TestProjectionContract(t *testing.T) {
	log := "command\n" + strings.Repeat("a", 1200) + "\nerror 42\n" + strings.Repeat("b", 1200) + "\nexit:1"
	msgs := Messages{{"role": "tool", "toolCallId": "old", "content": log}, {"role": "assistant", "content": []any{}}, {"role": "tool", "toolCallId": "new", "content": log, "isError": true}}
	v := ProjectMessages(msgs, Object{}, 384)
	want := "command\n" + strings.Repeat("a", 29) + previewMarker + "error 42\n" + strings.Repeat("b", 30) + "\nexit:1"
	if got := obj(array(v[0]["content"])[0])["text"]; got != want {
		t.Error("evidence preview changed")
	}
	p := PruneToolHistory(msgs, 1, false)
	if p[2]["content"] != log || p[2]["isError"] != true || p[2]["toolCallId"] != "new" || msgs[0]["content"] != log {
		t.Error("latest tool or input history was changed")
	}
}
func TestIsolationAndInvalidBoundary(t *testing.T) {
	e := []Object{{"kind": "message", "entryId": "shared", "sessionId": "A"}, {"kind": "message", "entryId": "other", "parentId": "shared", "sessionId": "B"}}
	if _, err := BranchForLeaf(e, "B", "other"); err == nil {
		t.Fatal("borrowed entry from another session")
	}
	for _, id := range []string{"nope", "cp", "later"} {
		br := []Object{entry("first", Object{"role": "user", "content": "a"}), {"kind": "compaction", "entryId": "cp", "payload": Object{"summary": "s", "keepFromEntryId": id}}, entry("later", Object{"role": "user", "content": "b"})}
		if _, e := ReplayBranch(br, nil); e == nil {
			t.Error("accepted missing/future boundary")
		}
	}
}
func TestPriorUsageFences(t *testing.T) {
	a := entry("a", Object{"role": "assistant", "model": "blue", "usage": Object{"input": 9}, "promptEstimate": 12})
	for _, k := range []string{"model_change", "compaction"} {
		s := Snapshot{Branch: []Object{a, {"kind": k}}}
		if PriorUsage(s, "blue") != nil {
			t.Error("crossed", k)
		}
	}
	s := Snapshot{Branch: []Object{a}}
	if PriorUsage(s, "red") != nil || PriorUsage(s, "blue")["promptEstimate"] != 12 {
		t.Error("wrong prior request")
	}
}
func BenchmarkEstimateLargeToolLog(b *testing.B) {
	m := Object{"role": "tool", "content": strings.Repeat("中文\nlong ASCII test line\n", 1024)}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = EstimateMessageTokens(m)
	}
}
