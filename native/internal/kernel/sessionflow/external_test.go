package sessionflow

import (
	nativeclient "agentfusion/native/internal/client"
	"agentfusion/native/internal/kernel/external"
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

func TestScopedExternalServiceCallsRealIdleBrowserClose(t *testing.T) {
	inst, e := filepath.Abs("../../../..")
	if e != nil {
		t.Fatal(e)
	}
	node, e := exec.LookPath("node")
	if e != nil {
		t.Fatal(e)
	}
	approvals, started, closed := 0, 0, 0
	allow := false
	svc, e := newExternalService(&ExternalOptions{InstallDir: inst, Node: node, DataRoot: t.TempDir(), AllowBrowserClose: true, Approve: func(ctx context.Context, i external.Invocation) (bool, error) { approvals++; return allow, nil }, OnStart: func(external.Kind, int) { started++ }, OnClose: func(external.Kind, int) { closed++ }})
	if e != nil {
		t.Fatal(e)
	}
	defer svc.Close()
	if svc.Scope("s", "ro", true) {
		t.Fatal("readonly granted")
	}
	if !svc.Scope("s", "t", false) {
		t.Fatal("no scope")
	}
	run := func(id string) M {
		return svc.Run(t.Context(), "s", "t", false, M{"name": "browser_close", "id": id, "args": M{}})
	}
	if run("r")["isError"] != true || started != 0 {
		t.Fatal("rejection started worker")
	}
	allow = true
	if r := run("a"); r["isError"] != false {
		t.Fatal(r)
	}
	if started != 1 || approvals != 2 {
		t.Fatal(approvals, started)
	}
	if e = svc.Stop("s", "t"); e != nil || closed != 1 {
		t.Fatal(e, closed)
	}
	if run("after-stop")["isError"] != true || started != 1 {
		t.Fatal("stopped turn executed")
	}
}
func TestHTTPExternalOptInRoutesRealCloseOnly(t *testing.T) {
	root := t.TempDir()
	inst, e := filepath.Abs("../../../..")
	if e != nil {
		t.Fatal(e)
	}
	node, e := exec.LookPath("node")
	if e != nil {
		t.Fatal(e)
	}
	var mu sync.Mutex
	calls := map[string]int{}
	offers := map[string]bool{}
	results := map[string]string{}
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var p M
		if e := json.NewDecoder(r.Body).Decode(&p); e != nil {
			t.Error(e)
			return
		}
		mode := ""
		var result string
		for _, v := range p["messages"].([]any) {
			m := o(v)
			if m["role"] == "user" {
				mode = s(m["content"])
			}
			if m["role"] == "tool" {
				result = fmt.Sprint(m["content"])
			}
		}
		advertised := false
		if tools, ok := p["tools"].([]any); ok {
			for _, v := range tools {
				if o(o(v)["function"])["name"] == "browser_close" {
					advertised = true
				}
			}
		}
		mu.Lock()
		calls[mode]++
		n := calls[mode]
		if n == 1 {
			offers[mode] = advertised
		} else {
			results[mode] = result
		}
		mu.Unlock()
		msg := M{"role": "assistant", "content": "done"}
		stop := "stop"
		if n == 1 && mode != "ordinary" {
			msg = M{"role": "assistant", "content": nil, "tool_calls": []any{M{"id": "tool-ref", "type": "function", "function": M{"name": "browser_close", "arguments": "{}"}}}}
			stop = "tool_calls"
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(M{"id": "fixture", "choices": []any{M{"index": 0, "message": msg, "finish_reason": stop}}})
	}))
	defer mock.Close()
	srv, e := Open(t.Context(), root, mock.URL, nil)
	if e != nil {
		t.Fatal(e)
	}
	defer srv.Close()
	var yes atomic.Bool
	var asks, starts, stops atomic.Int32
	err := srv.SetExternal(&ExternalOptions{InstallDir: inst, Node: node, DataRoot: filepath.Join(root, "external-runtime"), AllowBrowserClose: true, Approve: func(context.Context, external.Invocation) (bool, error) { asks.Add(1); return yes.Load(), nil }, OnStart: func(external.Kind, int) { starts.Add(1) }, OnClose: func(external.Kind, int) { stops.Add(1) }})
	if err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"ordinary", "disabled", "denied", "approved"} {
		enabled := mode == "denied" || mode == "approved"
		yes.Store(mode == "approved")
		sID := "test-" + mode
		wire(t, srv, "POST", "/api/sessions", M{"session_id": sID, "prompt": mode, "settings": M{"allow_browser": enabled}}, 201)
		st := idle(t, srv, sID)
		if mode == "disabled" {
			if got := s(st["error"]); got != "工具未获授权：browser_close" {
				t.Fatalf("disabled backend must reject unadvertised tool, got %q", got)
			}
		} else if got := s(st["error"]); got != "" {
			t.Fatalf("%s turn error: %s", mode, got)
		}
		mu.Lock()
		ad, res := offers[mode], results[mode]
		mu.Unlock()
		if ad != enabled {
			t.Fatalf("%s wrong advertised state %v", mode, ad)
		}
		if mode != "approved" && starts.Load() != 0 {
			t.Fatal("unapproved request launched an external runtime")
		}
		if mode == "approved" && !strings.Contains(res, "已关闭") {
			t.Fatalf("model did not receive successful external result: %s", res)
		}
	}
	limit := time.Now().Add(4 * time.Second)
	for stops.Load() != 1 && time.Now().Before(limit) {
		time.Sleep(10 * time.Millisecond)
	}
	if asks.Load() != 2 || starts.Load() != 1 || stops.Load() != 1 {
		t.Fatalf("asks=%d starts=%d closed=%d", asks.Load(), starts.Load(), stops.Load())
	}
}
func TestHTTPApprovalBrokerThreeRealPendingExternalCalls(t *testing.T) {
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var p M
		_ = json.NewDecoder(r.Body).Decode(&p)
		msgs, _ := p["messages"].([]any)
		completed := false
		for _, v := range msgs {
			if o(v)["role"] == "tool" {
				completed = true
			}
		}
		msg := M{"role": "assistant", "content": "finished"}
		finish := "stop"
		if !completed {
			msg = M{"role": "assistant", "tool_calls": []any{M{"id": "same-call-ref", "type": "function", "function": M{"name": "browser_close", "arguments": "{}"}}}}
			finish = "tool_calls"
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(M{"choices": []any{M{"index": 0, "message": msg, "finish_reason": finish}}})
	}))
	defer mock.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	root := t.TempDir()
	server, e := Open(ctx, root, mock.URL, nil)
	if e != nil {
		t.Fatal(e)
	}
	defer server.Close()
	entry := httptest.NewServer(server)
	defer entry.Close()
	c, e := nativeclient.New(entry.URL, "fixture")
	if e != nil {
		t.Fatal(e)
	}
	inst, e := filepath.Abs("../../../..")
	if e != nil {
		t.Fatal(e)
	}
	node, e := exec.LookPath("node")
	if e != nil {
		t.Fatal(e)
	}
	var starts, stops atomic.Int32
	// No fake approval callback: production broker request and actual native
	// client decision endpoints are the only route to the real helper here.
	e = server.SetExternal(&ExternalOptions{InstallDir: inst, Node: node, DataRoot: filepath.Join(root, "external-runtime"), AllowBrowserClose: true, OnStart: func(external.Kind, int) { starts.Add(1) }, OnClose: func(external.Kind, int) { stops.Add(1) }})
	if e != nil {
		t.Fatal(e)
	}
	ids := []string{"accept-one", "reject-one", "abort-one"}
	for _, sid := range ids {
		if _, e = c.Do(ctx, "POST", "/api/sessions", M{"session_id": sid, "prompt": "close my isolated browser", "settings": M{"allow_browser": true}}); e != nil {
			t.Fatal(e)
		}
	}
	pending := map[string]string{}
	until := time.Now().Add(6 * time.Second)
	for len(pending) != 3 && time.Now().Before(until) {
		a, e := c.Approvals(ctx)
		if e != nil {
			t.Fatal(e)
		}
		for _, x := range a.Approvals {
			if x.Status == "pending" {
				if !x.OnceOnly || x.Tool != "browser_close" {
					t.Fatal("unexpected permission")
				}
				pending[x.SessionID] = x.ID
			}
		}
		if len(pending) != 3 {
			time.Sleep(10 * time.Millisecond)
		}
	}
	if len(pending) != 3 || starts.Load() != 0 {
		t.Fatalf("pending=%d started=%d", len(pending), starts.Load())
	}
	if a, e := c.DecideApproval(ctx, pending[ids[0]], "allow", "session", "user"); e == nil && (a != nil && a.OK) {
		t.Fatal("broad approval accepted")
	}
	a, e := c.DecideApproval(ctx, pending[ids[0]], "allow", "once", "user")
	if e != nil || !a.OK {
		t.Fatal(e, a)
	}
	if e = server.WaitIdle(ctx, ids[0]); e != nil {
		t.Fatal(e)
	}
	still, e := c.Approvals(ctx)
	if e != nil {
		t.Fatal(e)
	}
	left := map[string]bool{}
	for _, a := range still.Approvals {
		if a.Status == "pending" {
			left[a.ID] = true
		}
	}
	if starts.Load() != 1 || !left[pending[ids[1]]] || !left[pending[ids[2]]] {
		t.Fatal("one approval released a different pending call")
	}
	a, e = c.DecideApproval(ctx, pending[ids[1]], "deny", "once", "user")
	if e != nil || !a.OK {
		t.Fatal(e, a)
	}
	if e = server.WaitIdle(ctx, ids[1]); e != nil {
		t.Fatal(e)
	}
	st := wire(t, server, "GET", "/api/sessions/"+ids[2], nil, 200)
	wire(t, server, "POST", "/api/sessions/"+ids[2]+"/abort", M{"turn_id": st["active"]}, 200)
	if e = server.WaitIdle(ctx, ids[2]); e != nil {
		t.Fatal(e)
	}
	if _, e = c.DecideApproval(ctx, pending[ids[2]], "allow", "once", "user"); e == nil {
		t.Fatal("late approval accepted")
	}
	deadline := time.Now().Add(2 * time.Second)
	for stops.Load() != 1 && time.Now().Before(deadline) {
		time.Sleep(8 * time.Millisecond)
	}
	if starts.Load() != 1 || stops.Load() != 1 {
		t.Fatal("wrong lifecycle", starts.Load(), stops.Load())
	}
}
func TestNativeClientAutomationEmergencyStopResume(t *testing.T) {
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var p M
		_ = json.NewDecoder(r.Body).Decode(&p)
		msg := M{"role": "assistant", "content": "done"}
		finish := "stop"
		hasTool := false
		for _, x := range p["messages"].([]any) {
			if o(x)["role"] == "tool" {
				hasTool = true
			}
		}
		if !hasTool {
			finish = "tool_calls"
			msg = M{"role": "assistant", "tool_calls": []any{M{"id": "one", "type": "function", "function": M{"name": "browser_close", "arguments": "{}"}}}}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(M{"choices": []any{M{"index": 0, "message": msg, "finish_reason": finish}}})
	}))
	defer mock.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 18*time.Second)
	defer cancel()
	root := t.TempDir()
	srv, e := Open(ctx, root, mock.URL, nil)
	if e != nil {
		t.Fatal(e)
	}
	defer srv.Close()
	front := httptest.NewServer(srv)
	defer front.Close()
	c, e := nativeclient.New(front.URL, "synthetic-token")
	if e != nil {
		t.Fatal(e)
	}
	// Latch emergency stop even before a host injects its optional adapter.
	a, e := c.AutomationKill(ctx)
	if e != nil || !a.EmergencyStopped {
		t.Fatal(a, e)
	}
	inst, e := filepath.Abs("../../../..")
	if e != nil {
		t.Fatal(e)
	}
	node, e := exec.LookPath("node")
	if e != nil {
		t.Fatal(e)
	}
	var starts, stops atomic.Int32
	if e = srv.SetExternal(&ExternalOptions{InstallDir: inst, Node: node, DataRoot: filepath.Join(root, "external-runtime"), AllowBrowserClose: true, OnStart: func(external.Kind, int) { starts.Add(1) }, OnClose: func(external.Kind, int) { stops.Add(1) }}); e != nil {
		t.Fatal(e)
	}
	a, e = c.AutomationStatus(ctx)
	if e != nil || !a.EmergencyStopped || a.Browser.Available || a.Computer.Available || starts.Load() != 0 {
		t.Fatal("status misreported/started real page or desktop", a, e)
	}
	send := func(id string) {
		t.Helper()
		if _, e := c.Do(ctx, "POST", "/api/sessions", M{"session_id": id, "prompt": "close browser fixture", "settings": M{"allow_browser": true}}); e != nil {
			t.Fatal(e)
		}
	}
	pend := func(id string) string {
		t.Helper()
		until := time.Now().Add(5 * time.Second)
		for time.Now().Before(until) {
			v, e := c.Approvals(ctx)
			if e != nil {
				t.Fatal(e)
			}
			for _, a := range v.Approvals {
				if a.Status == "pending" && a.SessionID == id {
					return a.ID
				}
			}
			time.Sleep(8 * time.Millisecond)
		}
		t.Fatal("no pending approval")
		return ""
	}
	send("latched")
	if e = srv.WaitIdle(ctx, "latched"); e != nil {
		t.Fatal(e)
	}
	if starts.Load() != 0 {
		t.Fatal("new binding bypassed prior stop")
	}
	a, e = c.AutomationResume(ctx)
	if e != nil || a.EmergencyStopped {
		t.Fatal(e, a)
	}
	send("waiting")
	old := pend("waiting")
	a, e = c.AutomationKill(ctx)
	if e != nil || !a.EmergencyStopped {
		t.Fatal(a, e)
	}
	if e = srv.WaitIdle(ctx, "waiting"); e != nil {
		t.Fatal(e)
	}
	if _, e = c.DecideApproval(ctx, old, "allow", "once", "user"); e == nil {
		t.Fatal("approval after stop accepted")
	}
	if starts.Load() != 0 {
		t.Fatal("pending request ran through stop")
	}
	a, e = c.AutomationResume(ctx)
	if e != nil || a.EmergencyStopped {
		t.Fatal(a, e)
	}
	if starts.Load() != 0 {
		t.Fatal("resume replayed old actions")
	}
	send("fresh")
	id := pend("fresh")
	if id == old {
		t.Fatal("stale permit reused")
	}
	if _, e = c.DecideApproval(ctx, id, "allow", "once", "user"); e != nil {
		t.Fatal(e)
	}
	if e = srv.WaitIdle(ctx, "fresh"); e != nil {
		t.Fatal(e)
	}
	until := time.Now().Add(2 * time.Second)
	for stops.Load() != 1 && time.Now().Before(until) {
		time.Sleep(10 * time.Millisecond)
	}
	if starts.Load() != 1 || stops.Load() != 1 {
		t.Fatal(starts.Load(), stops.Load())
	}
}
