//go:build windows

package main

import (
	"agentfusion/native/internal/app"
	"agentfusion/native/internal/client"
	"agentfusion/native/internal/kernel/external"
	"agentfusion/native/internal/views"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// The actual external operation is close on a new, idle helper in our own pilot
// data root; no real browser window is opened or selected.
func TestPilotControllerFreshApprovals(t *testing.T) {
	inst, e := filepath.Abs("../../..")
	if e != nil {
		t.Fatal(e)
	}
	node, e := exec.LookPath("node")
	if e != nil {
		t.Skip("optional real helper test requires explicit local Node")
	}
	root := filepath.Join(t.TempDir(), "go-migration-pilot-approvals")
	var active, finished atomic.Int32
	var post sync.Mutex
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/models" {
			w.Header().Set("X-AgentFusion-Pilot-Fixture", "1")
			fmt.Fprint(w, `{"data":[{"id":"pilot-chat"}]}`)
			return
		}
		if r.URL.Path != "/v1/chat/completions" {
			w.WriteHeader(404)
			return
		}
		var b struct {
			Messages []struct{ Role, Content string }
		}
		var raw map[string]any
		if e := json.NewDecoder(r.Body).Decode(&raw); e != nil {
			t.Error(e)
			return
		}
		encoded, _ := json.Marshal(raw["messages"])
		_ = json.Unmarshal(encoded, &b.Messages)
		call := true
		for _, m := range b.Messages {
			if m.Role == "tool" {
				call = false
			}
		}
		m := map[string]any{"role": "assistant", "content": "complete"}
		reason := "stop"
		if call {
			m = map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{"id": "independent-call", "type": "function", "function": map[string]any{"name": "browser_close", "arguments": "{}"}}}}
			reason = "tool_calls"
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"index": 0, "message": m, "finish_reason": reason}}})
	}))
	defer mock.Close()
	_, launch, e := backendWithObserver(flags{nativePilot: true, pilotBrowserClose: true, pilotToolNode: node, installDir: inst, dataRoot: root, pilotEndpoint: mock.URL + "/v1"}, pilotObserver{func(external.Kind, int) { active.Add(1) }, func(external.Kind, int) { finished.Add(1) }})
	if e != nil {
		t.Fatal(e)
	}
	ch := make(chan *app.Service, 1)
	ctl := app.New(app.Options{DataRoot: root, Post: func(f func()) { post.Lock(); defer post.Unlock(); f() }, RefreshDebounce: 15 * time.Millisecond, Launch: func(ctx context.Context) (*app.Service, error) {
		x, e := launch(ctx)
		if e == nil {
			ch <- x
		}
		return x, e
	}})
	ctl.Start()
	defer ctl.Close()
	wait := func(label string, ok func() bool) {
		t.Helper()
		end := time.Now().Add(12 * time.Second)
		for time.Now().Before(end) {
			if ok() {
				return
			}
			time.Sleep(15 * time.Millisecond)
		}
		t.Fatalf("%s; phase=%v failure=%v start=%d closed=%d", label, ctl.Phase(), ctl.Failure(), active.Load(), finished.Load())
	}
	wait("workbench", func() bool { return ctl.Phase() == app.PhaseWorkbench })
	svc := <-ch
	api, e := client.New(svc.BaseURL, svc.Token)
	if e != nil {
		t.Fatal(e)
	}
	for _, id := range []string{"pilot-first", "pilot-second", "pilot-third"} {
		_, e = api.Do(t.Context(), "POST", "/api/sessions", map[string]any{"session_id": id, "prompt": id, "project_id": "pilot-project", "settings": map[string]any{"allow_browser": true}})
		if e != nil {
			t.Fatal(e)
		}
	}
	by := map[string]string{}
	wait("three distinct pending", func() bool {
		a, e := api.Approvals(t.Context())
		if e != nil {
			return false
		}
		for _, r := range a.Approvals {
			if r.OnceOnly {
				key := r.SessionID
				if key == "" {
					key = strings.TrimPrefix(r.RoomID, "session:")
				}
				by[key] = r.ID
			}
		}
		return len(a.Approvals) == 3 && len(by) == 3
	})
	no := by["pilot-first"]
	yes := by["pilot-second"]
	rest := by["pilot-third"]
	if no == "" || yes == "" || rest == "" || no == yes || yes == rest || no == rest {
		t.Fatal("request identities not distinct")
	}
	ctl.Actions().OnApproval(no, views.DecideDeny)
	wait("two still pending", func() bool { a, e := api.Approvals(t.Context()); return e == nil && len(a.Approvals) == 2 })
	if active.Load() != 0 {
		t.Fatal("denied operation launched a process")
	}
	ctl.Actions().OnApproval(yes, views.DecideApproveOnce)
	wait("exactly one helper started then closed", func() bool { return active.Load() == 1 && finished.Load() == 1 })
	a, e := api.Approvals(t.Context())
	if e != nil || len(a.Approvals) != 1 || a.Approvals[0].ID != rest {
		t.Fatal("other request was consumed", a, e)
	}
	ctl.Actions().OnApproval(yes, views.DecideApproveOnce)
	if _, e = api.DecideApproval(t.Context(), yes, "allow", "once", "user"); e == nil {
		t.Fatal("late repeat accepted")
	}
	s, e := api.Session(t.Context(), "pilot-third")
	if e != nil || s.ActiveTurnID == nil {
		t.Fatal("pending turn missing", s, e)
	}
	_, e = api.Abort(t.Context(), "pilot-third", *s.ActiveTurnID)
	if e != nil {
		t.Fatal(e)
	}
	wait("cancel withdrew third approval", func() bool { a, e := api.Approvals(t.Context()); return e == nil && len(a.Approvals) == 0 })
	if active.Load() != 1 || finished.Load() != 1 {
		t.Fatal("extra side effect", active.Load(), finished.Load())
	}
	// A global stop while a fresh request waits must retract it; resuming
	// cannot retroactively authorize that request or start another process.
	_, e = api.Do(t.Context(), "POST", "/api/sessions", map[string]any{"session_id": "pilot-fourth", "prompt": "stop-during-wait", "project_id": "pilot-project", "settings": map[string]any{"allow_browser": true}})
	if e != nil {
		t.Fatal(e)
	}
	var fourth string
	wait("fourth separate approval", func() bool {
		a, e := api.Approvals(t.Context())
		if e != nil || len(a.Approvals) != 1 {
			return false
		}
		fourth = a.Approvals[0].ID
		return fourth != ""
	})
	st, e := api.AutomationKill(t.Context())
	if e != nil || !st.EmergencyStopped {
		t.Fatal("global stop not recorded", st, e)
	}
	wait("stop withdrew pending", func() bool { a, e := api.Approvals(t.Context()); return e == nil && len(a.Approvals) == 0 })
	st, e = api.AutomationStatus(t.Context())
	if e != nil || !st.EmergencyStopped || st.Browser.Available || st.Computer.Available {
		t.Fatal("capability incorrectly advertised", st, e)
	}
	st, e = api.AutomationResume(t.Context())
	if e != nil || st.EmergencyStopped {
		t.Fatal("reset failed", st, e)
	}
	if _, e = api.DecideApproval(t.Context(), fourth, "allow", "once", "user"); e == nil {
		t.Fatal("old approval restored after reset")
	}
	if active.Load() != 1 || finished.Load() != 1 {
		t.Fatal("stop/reset executed an action")
	}
}
