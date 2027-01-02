package sessionflow

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func wire(t *testing.T, v *Server, method, path string, b M, code int) M {
	t.Helper()
	raw, _ := json.Marshal(b)
	if b == nil {
		raw = nil
	}
	req := httptest.NewRequest(method, path, strings.NewReader(string(raw)))
	res := httptest.NewRecorder()
	v.ServeHTTP(res, req)
	var out M
	_ = json.Unmarshal(res.Body.Bytes(), &out)
	if res.Code != code {
		t.Fatalf("%s %s: got %d want %d: %v", method, path, res.Code, code, out["error"])
	}
	return out
}
func mockChat(t *testing.T) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var q M
		if json.NewDecoder(r.Body).Decode(&q) != nil || r.URL.Path != "/chat/completions" {
			http.Error(w, "invalid fixture call", 400)
			return
		}
		msgs, _ := q["messages"].([]any)
		mode := ""
		steps := 0
		for _, v := range msgs {
			m := o(v)
			if m["role"] == "user" {
				mode = s(m["content"])
				steps = 0
			}
			if m["role"] == "tool" {
				steps++
			}
		}
		var calls []any
		add := func(id, name string, args M) {
			b, _ := json.Marshal(args)
			calls = append(calls, M{"id": id, "type": "function", "function": M{"name": name, "arguments": string(b)}})
		}
		if steps == 0 {
			switch {
			case strings.Contains(mode, "build plan"):
				// A distinct denial case below exercises unauthorized model output.
				add("p", "task_file_save", M{"name": "计划.md", "content": "plan version one", "deliver": true})
			case strings.Contains(mode, "execute result"):
				add("w", "write", M{"path": "result.txt", "content": "verified fixture"})
				add("f", "task_file_save", M{"name": "report.md", "content": "verified fixture", "deliver": true})
			case strings.Contains(mode, "take input"):
				add("ask", "ask_user", M{"question": " choose ", "options": []string{"A", "A", "B", "", "C", "D", "E"}})
			case strings.Contains(mode, "test read-only"):
				add("r", "write", M{"path": "ro.txt", "content": "should not exist"})
			}
		}
		msg := M{"role": "assistant", "content": "complete"}
		finish := "stop"
		if len(calls) > 0 {
			finish = "tool_calls"
			msg = M{"role": "assistant", "content": nil, "tool_calls": calls}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(M{"id": "fixture", "choices": []any{M{"index": 0, "message": msg, "finish_reason": finish}}})
	}))
}
func idle(t *testing.T, v *Server, sid string) M {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if e := v.WaitIdle(ctx, sid); e != nil {
		t.Fatal(e)
	}
	return wire(t, v, "GET", "/api/sessions/"+sid, nil, 200)
}
func TestFixtureFlowMatrix(t *testing.T) {
	raw, e := os.ReadFile("testdata/flow.json")
	if e != nil {
		t.Fatal(e)
	}
	var f struct {
		Modes []struct {
			Text, Plain       string
			Plan, Goal, Swarm bool
		}
		Ended []struct {
			Preset, Text, Result string
			Plan, Goal           bool
		}
	}
	if e = json.Unmarshal(raw, &f); e != nil {
		t.Fatal(e)
	}
	for _, x := range f.Modes {
		t1, p, g, sw := modes(x.Text)
		if t1 != x.Plain || p != x.Plan || g != x.Goal || sw != x.Swarm {
			t.Error("mode", x.Text)
		}
	}
	for _, x := range f.Ended {
		r, _, e := startRecord(M{"preset": x.Preset, "settings": M{"plan_mode": x.Plan, "goal_mode": x.Goal}, "prompt": x.Text})
		if e != nil {
			t.Fatal(e)
		}
		ready := r.Plan || r.Goal || review(x.Text)
		if ready != (x.Result == "ready") {
			t.Error("delivery disposition", x)
		}
	}
}
func TestNativeSessionHTTPRoundTrip(t *testing.T) {
	srv := mockChat(t)
	defer srv.Close()
	root := t.TempDir()
	var ends atomic.Int32
	v, e := Open(context.Background(), root, srv.URL, func(_, topic, _ string, _ any, _ bool) error {
		if strings.HasSuffix(topic, ".turn_completed") {
			ends.Add(1)
		}
		return nil
	})
	if e != nil {
		t.Fatal(e)
	}
	defer v.Close()
	sid := "test-flow"
	p := "/api/sessions/" + sid
	q := M{"session_id": sid, "prompt": "/plan /goal build plan"}
	wire(t, v, "POST", "/api/sessions", q, 201)
	st := idle(t, v, sid)
	if st["plan_pending"] != true || st["goal_mode"] != true || st["state"] != "ready" {
		t.Fatalf("plan not ready %v %v", st["state"], st["error"])
	}
	if _, e := os.Stat(filepath.Join(root, "workspace", "not-allowed")); !os.IsNotExist(e) {
		t.Fatal("plan allowed write")
	}
	wire(t, v, "POST", "/api/sessions", q, 200)
	wire(t, v, "POST", "/api/sessions", M{"session_id": sid, "prompt": "different"}, 409)
	a := o(st["pending_review"])
	wire(t, v, "POST", p+"/accept", a, 422) // extra read-only presentation fields are not accepted
	bind := M{"artifact_id": a["artifact_id"], "version": a["version"]}
	wire(t, v, "POST", p+"/accept", bind, 409)
	wire(t, v, "POST", p+"/messages", M{"content": "execute result", "approve_plan": M{"artifact_id": a["artifact_id"], "version": 99}}, 409)
	wire(t, v, "POST", p+"/messages", M{"content": "execute result", "approve_plan": bind}, 202)
	st = idle(t, v, sid)
	if st["state"] != "ready" {
		t.Fatalf("goal not ready: %v %v", st["state"], st["error"])
	}
	b, e := os.ReadFile(filepath.Join(root, "workspace", "result.txt"))
	if e != nil || string(b) != "verified fixture" {
		t.Fatal("disk output mismatch", e)
	}
	artifact := o(st["pending_review"])
	wire(t, v, "POST", p+"/accept", bind, 409)
	if e = v.Close(); e != nil {
		t.Fatal(e)
	}
	v, e = Open(context.Background(), root, srv.URL, nil)
	if e != nil {
		t.Fatal(e)
	}
	defer v.Close()
	st = wire(t, v, "GET", p, nil, 200)
	if o(st["pending_review"])["artifact_id"] != artifact["artifact_id"] {
		t.Fatal("pending binding lost")
	}
	req := M{"artifact_id": artifact["artifact_id"], "version": artifact["version"]}
	wire(t, v, "POST", p+"/accept", req, 200)
	wire(t, v, "POST", p+"/accept", req, 200)
	wire(t, v, "POST", p+"/accept", M{"artifact_id": req["artifact_id"], "version": 2}, 409)
	if ends.Load() != 2 {
		t.Fatal("duplicate end or replay")
	}
	wire(t, v, "PATCH", p, M{"read_only": "session"}, 200)
	wire(t, v, "POST", p+"/messages", M{"content": "test read-only"}, 202)
	if failed := idle(t, v, sid); failed["state"] != "attention" {
		t.Fatal("unauthorized tool call did not stop")
	}
	if _, e := os.Stat(filepath.Join(root, "workspace", "ro.txt")); !os.IsNotExist(e) {
		t.Fatal("readonly policy failed")
	}
}
func TestAskAnswerAbort(t *testing.T) {
	g := mockChat(t)
	defer g.Close()
	v, e := Open(context.Background(), t.TempDir(), g.URL, nil)
	if e != nil {
		t.Fatal(e)
	}
	defer v.Close()
	sid := "ask1"
	p := "/api/sessions/" + sid
	wire(t, v, "POST", "/api/sessions", M{"session_id": sid, "prompt": "/plan /goal take input"}, 201)
	get := func() (M, M) {
		until := time.Now().Add(10 * time.Second)
		for time.Now().Before(until) {
			v := wire(t, v, "GET", p, nil, 200)
			arr, _ := v["pending_asks"].([]any)
			if len(arr) > 0 {
				return v, o(arr[0])
			}
			if v["state"] == "attention" {
				t.Fatalf("turn failed %v", v["error"])
			}
			time.Sleep(5 * time.Millisecond)
		}
		t.Fatal("ask not received")
		return nil, nil
	}
	_, a := get()
	if !reflect.DeepEqual(a["options"], []any{"A", "B", "C", "D"}) {
		t.Fatal("options changed")
	}
	ap := p + "/asks/" + s(a["id"]) + "/answer"
	wire(t, v, "POST", ap, M{"text": "yes"}, 200)
	wire(t, v, "POST", ap, M{"text": "again"}, 409)
	st := idle(t, v, sid)
	if st["accepted_review"] != nil || st["state"] == "accepted" || o(o(st["settings"])["workbench"])["approved_plan"] != nil {
		t.Fatal("answer changed approval")
	}
	wire(t, v, "POST", p+"/messages", M{"content": "take input"}, 202)
	st, a = get()
	wire(t, v, "POST", p+"/abort", M{"turn_id": "wrong"}, 200)
	wire(t, v, "POST", p+"/abort", M{"turn_id": st["active"]}, 200)
	st = idle(t, v, sid)
	if st["state"] != "idle" {
		t.Fatal("abort")
	}
	wire(t, v, "POST", p+"/asks/"+s(a["id"])+"/answer", M{"text": "late"}, 409)
}

var _ = fmt.Sprint
