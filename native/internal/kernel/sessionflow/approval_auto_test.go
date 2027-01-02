package sessionflow

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// autoServer opens a host whose desktop profile has one model served by a
// fake reviewer that answers reply.
func autoServer(t *testing.T, reply *atomic.Value, calls *atomic.Int32) *Server {
	t.Helper()
	gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		var body M
		_ = json.NewDecoder(r.Body).Decode(&body)
		if !strings.Contains(fmt.Sprint(body["messages"]), "独立审批员") {
			t.Error("reviewer prompt missing")
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(M{"choices": []any{M{"index": 0, "message": M{"role": "assistant", "content": reply.Load().(string)}, "finish_reason": "stop"}}})
	}))
	t.Cleanup(gw.Close)
	root, _ := filepath.EvalSymlinks(t.TempDir())
	v, e := Open(context.Background(), root, gw.URL, nil)
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { v.Close() })
	v.desktop = &desktopState{client: &http.Client{}, profile: desktopProfile{Model: "pilot-chat", Models: []M{{"id": "pilot-chat"}}}}
	return v
}

// decideNext waits for the next pending human approval and answers it.
func decideNext(t *testing.T, v *Server, allow bool) <-chan string {
	out := make(chan string, 1)
	go func() {
		for i := 0; i < 200; i++ {
			_, body, _ := v.approvals.HTTP("GET", "/api/approvals", url.Values{}, nil)
			items, _ := body.(M)["approvals"].([]M)
			if len(items) > 0 {
				id := s(items[0]["id"])
				d := "deny"
				if allow {
					d = "allow"
				}
				raw, _ := json.Marshal(items[0]["input"])
				v.approvals.HTTP("POST", "/api/approvals/"+id, url.Values{}, M{"decision": d, "scope": "once"})
				out <- string(raw)
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		out <- "<none>"
	}()
	return out
}

func TestAutoApprovalModes(t *testing.T) {
	var reply atomic.Value
	var calls atomic.Int32
	reply.Store("ALLOW")
	v := autoServer(t, &reply, &calls)
	ctx := context.Background()
	q := func(name string, inside bool, call string) approvalAsk {
		return approvalAsk{sid: "s1", tid: "t1", call: call, name: name, preview: M{"url": "https://example.com"}, inside: inside, actor: "主代理", task: "整理周报"}
	}

	// Default is assist: edits inside the workspace and swarm orchestration pass by rule, no model call.
	if mode, reviewer, _ := v.approvalSetting(); mode != "assist" || reviewer != "pilot-chat" {
		t.Fatalf("default: %s %s", mode, reviewer)
	}
	if ok, e := v.approve(ctx, q("write", true, "c1")); !ok || e != nil || calls.Load() != 0 {
		t.Fatalf("workspace write should pass by rule: %v %v calls=%d", ok, e, calls.Load())
	}
	if ok, e := v.approve(ctx, q("swarm_add_worker", false, "c1b")); !ok || e != nil || calls.Load() != 0 {
		t.Fatalf("swarm_add_worker should pass by rule in assist: %v %v calls=%d", ok, e, calls.Load())
	}
	if ok, e := v.approve(ctx, q("swarm_finish", false, "c1c")); !ok || e != nil || calls.Load() != 0 {
		t.Fatalf("swarm_finish should pass by rule in assist: %v %v calls=%d", ok, e, calls.Load())
	}
	// Other actions go to the reviewer; ALLOW passes without a human.
	if ok, e := v.approve(ctx, q("browser_open", false, "c2")); !ok || e != nil || calls.Load() != 1 {
		t.Fatalf("reviewer ALLOW: %v %v calls=%d", ok, e, calls.Load())
	}
	// Anything else asks the user, with the reviewer's reason attached.
	reply.Store("ASK: 要提交表单")
	human := decideNext(t, v, false)
	if ok, _ := v.approve(ctx, q("browser_click", false, "c3")); ok {
		t.Fatal("user denied")
	}
	if got := <-human; !strings.Contains(got, "要提交表单") {
		t.Fatalf("human request should carry the reviewer note: %s", got)
	}
	// A vague answer is not an approval.
	reply.Store("好的，可以执行")
	human = decideNext(t, v, true)
	if ok, _ := v.approve(ctx, q("browser_click", false, "c4")); !ok {
		t.Fatal("user approved")
	}
	<-human
	// Desktop takeover always asks, even in yolo.
	v.desktop.profile.Approval = &approvalConfig{Mode: "yolo"}
	human = decideNext(t, v, false)
	if ok, _ := v.approve(ctx, q("computer_click", false, "c5")); ok {
		t.Fatal("computer_* must ask the user")
	}
	<-human
	if ok, _ := v.approve(ctx, q("browser_eval", false, "c6")); !ok {
		t.Fatal("yolo passes ordinary tools")
	}
	// ask mode: a write asks the user.
	v.desktop.profile.Approval = &approvalConfig{Mode: "ask"}
	human = decideNext(t, v, true)
	if ok, _ := v.approve(ctx, q("write", true, "c7")); !ok {
		t.Fatal("user approved")
	}
	if got := <-human; got == "<none>" {
		t.Fatal("ask mode must ask")
	}
	// A reviewer that is not in the catalog makes review unavailable (falls back to the user).
	v.desktop.profile.Approval = &approvalConfig{Mode: "assist", Reviewer: "gone"}
	if _, reviewer, unavailable := v.approvalSetting(); reviewer != "pilot-chat" || unavailable {
		t.Fatalf("missing chosen reviewer falls back to the default: %s %v", reviewer, unavailable)
	}
	view := v.approvalModeView()
	if view["mode"] != "assist" || view["review_model"] != "pilot-chat" || view["review_setting"] != "gone" {
		t.Fatalf("view: %v", view)
	}
}
