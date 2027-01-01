package sessionflow

import (
	"agentfusion/native/internal/kernel/extensions"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func TestBoundReadOnlyExtensionsReachModelWithoutExecutingContent(t *testing.T) {
	var aChecks, bChecks atomic.Int32
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var q M
		if e := json.NewDecoder(r.Body).Decode(&q); e != nil {
			t.Error(e)
			return
		}
		raw, _ := json.Marshal(q["messages"])
		isB := strings.Contains(string(raw), "case B")
		if isB {
			bChecks.Add(1)
			if strings.Contains(string(raw), "own-memory-marker") || strings.Contains(string(raw), "skill-body-marker") {
				t.Error("unbound payload leaked")
			}
		}
		specs, _ := json.Marshal(q["tools"])
		if strings.Contains(string(specs), "\"skill_invoke\"") == isB {
			t.Error("mis-scoped extension specs")
		}
		var calls []any
		add := func(id, name string, args M) {
			s, _ := json.Marshal(args)
			calls = append(calls, M{"id": id, "type": "function", "function": M{"name": name, "arguments": string(s)}})
		}
		if !strings.Contains(string(raw), "\"role\":\"tool\"") {
			add("invoke", "skill_invoke", M{"name": "review"})
			if !isB {
				add("catalog", "skill_list", M{})
				add("memory-read", "memory", M{"action": "list", "scope": "session"})
				add("memory-deny", "memory", M{"action": "remove", "id": "m1"})
			}
		} else {
			msgs := q["messages"].([]any)
			outs := map[string]string{}
			for _, m := range msgs {
				item := o(m)
				if item["role"] == "tool" {
					outs[s(item["tool_call_id"])] = s(item["content"])
				}
			}
			if isB {
				if strings.Contains(string(raw), "skill-body-marker") || strings.Contains(string(raw), "own-memory-marker") {
					t.Error("cross-thread data")
				}
				if len(outs) != 1 || outs["invoke"] == "" {
					t.Error("unavailable call not reported")
				}
				t.Error("unavailable capability resulted in an extra model call")
			} else {
				if !strings.Contains(outs["invoke"], "skill-body-marker") || !strings.Contains(outs["catalog"], "review") || !strings.Contains(outs["memory-read"], "[m1]") || !strings.Contains(outs["memory-deny"], "only read-only list") {
					t.Error("missing or unsafe tool outcome", outs)
				}
				if strings.Contains(string(raw), "other-room-marker") {
					t.Error("foreign row")
				}
				aChecks.Add(1)
			}
		}
		msg := M{"role": "assistant", "content": "completed"}
		stop := "stop"
		if len(calls) > 0 {
			msg = M{"role": "assistant", "content": nil, "tool_calls": calls}
			stop = "tool_calls"
		}
		w.Header().Set("content-type", "application/json")
		_ = json.NewEncoder(w).Encode(M{"choices": []any{M{"index": 0, "message": msg, "finish_reason": stop}}})
	}))
	defer gateway.Close()
	root := t.TempDir()
	v, e := Open(context.Background(), root, gateway.URL, nil)
	if e != nil {
		t.Fatal(e)
	}
	defer v.Close()
	dir := filepath.Join(root, "synthetic-skills")
	if os.MkdirAll(filepath.Join(dir, "review"), 0700) != nil {
		t.Fatal("skill dir")
	}
	if e = os.WriteFile(filepath.Join(dir, "review", "SKILL.md"), []byte("---\nname: review\ndescription: Check evidence\nallowed-tools: shell\n---\nskill-body-marker (not a permission grant)"), 0600); e != nil {
		t.Fatal(e)
	}
	for _, sid := range []string{"A", "B"} {
		wire(t, v, "POST", "/api/sessions", M{"session_id": sid, "allow_empty": true}, 201)
	}
	snap, e := extensions.Load(extensions.Scope{ProjectID: "pilot-project", SessionID: "A", Role: "main", Root: v.workspace, ReadTools: []string{"skill_invoke", "skill_list", "memory"}, SkillRoots: []extensions.Source{{Kind: "user", Dir: dir}}, Memory: []extensions.MemoryRow{{ID: "m1", Target: "memory", Scope: "room", RoomID: "A", Content: "own-memory-marker"}, {ID: "m2", Scope: "room", RoomID: "B", Content: "other-room-marker"}}})
	if e != nil {
		t.Fatal(e)
	}
	if e = v.SetSessionExtensions("A", snap); e != nil {
		t.Fatal(e)
	}
	for _, sid := range []string{"A", "B"} {
		wire(t, v, "POST", "/api/sessions/"+sid+"/messages", M{"content": "case " + sid}, 202)
		st := idle(t, v, sid)
		if sid == "B" {
			if !strings.Contains(s(st["error"]), "工具未获授权") || st["state"] == "idle" {
				t.Fatal("unscoped attempt was not stopped", st["state"], st["error"])
			}
			continue
		}
		if st["state"] != "idle" {
			t.Fatalf("%v", st["error"])
		}
	}
	if aChecks.Load() != 1 || bChecks.Load() != 1 {
		t.Fatal(aChecks.Load(), bChecks.Load())
	}
}
