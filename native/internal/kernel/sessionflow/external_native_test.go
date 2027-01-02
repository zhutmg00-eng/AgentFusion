package sessionflow

import (
	nativeclient "agentfusion/native/internal/client"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestNativeToolApprovalAndPolicy(t *testing.T) {
	dir := t.TempDir()
	exe := filepath.Join(dir, "runtime.exe")
	if out, e := exec.Command("go", "build", "-o", exe, "../external/testdata/stdio").CombinedOutput(); e != nil {
		t.Fatal(e, string(out))
	}
	b, e := os.ReadFile(exe)
	if e != nil {
		t.Fatal(e)
	}
	digest := fmt.Sprintf("%x", sha256.Sum256(b))
	var runtimes []M
	for kind, name := range map[string]string{"mcp": "mcp__fixture__echo", "plugin": "plugin__fixture__echo", "browser": "browser_eval"} {
		key := "text"
		if kind == "browser" {
			key = "expression"
		}
		tool := spec(name, "test", M{key: M{"type": "string"}}, key)
		if kind == "mcp" {
			tool["method"] = "echo"
		}
		runtimes = append(runtimes, M{"kind": kind, "program": exe, "sha256": digest, "tools": []M{tool}})
	}
	file := filepath.Join(dir, "tools.json")
	raw, _ := json.Marshal(M{"version": 1, "runtimes": runtimes})
	if e = os.WriteFile(file, raw, 0600); e != nil {
		t.Fatal(e)
	}
	const marker = "private-fixture"
	var results atomic.Int32
	gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var p M
		if json.NewDecoder(r.Body).Decode(&p) != nil {
			t.Error("bad request")
			return
		}
		mode := ""
		count := 0
		messages := p["messages"].([]any)
		for j, x := range messages {
			msg := o(x)
			if msg["role"] == "user" {
				mode = s(msg["content"])
			}
			if msg["role"] == "tool" {
				count++
				if j == len(messages)-1 && strings.Contains(fmt.Sprint(msg["content"]), "fixture-result") {
					results.Add(1)
				}
			}
		}
		names := map[string]bool{}
		for _, x := range p["tools"].([]any) {
			names[s(o(o(x)["function"])["name"])] = true
		}
		writable := mode != "readonly" && mode != "planning" && mode != "latched"
		if names["browser_eval"] != (writable && mode == "evaluate") || names["mcp__fixture__echo"] != writable || names["plugin__fixture__echo"] != writable {
			t.Errorf("bad grant for %s", mode)
		}
		finish := "stop"
		msg := M{"role": "assistant", "content": "ok"}
		if (count == 0 || mode == "evaluate" && count == 1) && mode != "ordinary" && writable {
			tool := "mcp__fixture__echo"
			key := "text"
			if mode == "evaluate" {
				tool = "browser_eval"
				key = "expression"
			}
			if mode == "reject" || mode == "plugin" {
				tool = "plugin__fixture__echo"
			}
			if mode == "invalid" {
				key = "unexpected"
			}
			args, _ := json.Marshal(M{key: marker})
			msg = M{"role": "assistant", "tool_calls": []M{{"id": fmt.Sprint("call-", count), "type": "function", "function": M{"name": tool, "arguments": string(args)}}}}
			finish = "tool_calls"
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(M{"choices": []M{{"index": 0, "message": msg, "finish_reason": finish}}})
	}))
	defer gw.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	root := t.TempDir()
	v, e := Open(ctx, root, gw.URL, func(_, _, _ string, payload any, _ bool) error {
		data, _ := json.Marshal(payload)
		if strings.Contains(string(data), marker) {
			t.Error("approval preview leaked to events")
		}
		return nil
	})
	if e != nil {
		t.Fatal(e)
	}
	defer v.Close()
	if e = v.SetNativeTools(file); e != nil {
		t.Fatal(e)
	}
	host := httptest.NewServer(v)
	defer host.Close()
	c, e := nativeclient.New(host.URL, "test")
	if e != nil {
		t.Fatal(e)
	}
	send := func(mode string) {
		t.Helper()
		settings := M{"allow_browser": mode == "evaluate" || mode == "readonly" || mode == "planning"}
		if mode == "readonly" {
			settings["read_only"] = "session"
		}
		if mode == "planning" {
			settings["plan_mode"] = true
		}
		wire(t, v, "POST", "/api/sessions", M{"session_id": "session-" + mode, "prompt": mode, "settings": settings}, 201)
	}
	await := func(mode string) {
		t.Helper()
		if e := v.WaitIdle(ctx, "session-"+mode); e != nil {
			t.Fatal(mode, e)
		}
	}
	pend := func(mode string) string {
		t.Helper()
		until := time.Now().Add(5 * time.Second)
		for time.Now().Before(until) {
			list, e := c.Approvals(ctx)
			if e != nil {
				t.Fatal(e)
			}
			for _, a := range list.Approvals {
				if a.Status != "pending" {
					continue
				}
				if !a.OnceOnly || a.SessionID != "session-"+mode || !strings.Contains(string(a.Input), marker) {
					t.Fatal("bad approval preview or scope")
				}
				return a.ID
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatal("no approval", mode)
		return ""
	}
	for _, mode := range []string{"ordinary", "readonly", "planning", "invalid"} {
		send(mode)
		await(mode)
	}
	send("cancel")
	stale := pend("cancel")
	if _, e = c.AutomationKill(ctx); e != nil {
		t.Fatal(e)
	}
	await("cancel")
	send("latched")
	await("latched")
	if _, e = c.AutomationResume(ctx); e != nil {
		t.Fatal(e)
	}
	if _, e = c.DecideApproval(ctx, stale, "allow", "once", "user"); e == nil {
		t.Fatal("stale approval reused")
	}
	for _, mode := range []string{"reject", "plugin", "mcp", "evaluate"} {
		send(mode)
		seen := ""
		for i := 0; i == 0 || mode == "evaluate" && i == 1; i++ {
			id := pend(mode)
			if id == seen {
				t.Fatal("browser_eval reused approval")
			}
			seen = id
			decision := "allow"
			if mode == "reject" {
				decision = "deny"
			}
			if _, e = c.DecideApproval(ctx, id, decision, "once", "user"); e != nil {
				t.Fatal(e)
			}
		}
		await(mode)
	}
	if results.Load() != 4 {
		t.Fatal("wrong effect count", results.Load())
	}
	for _, path := range []string{"/api/approvals?status=all", "/api/approvals/audit"} {
		all := wire(t, v, "GET", path, nil, 200)
		data, _ := json.Marshal(all)
		if strings.Contains(string(data), marker) {
			t.Fatal("preview retained")
		}
	}
}

func TestNativeEdgeManifest(t *testing.T) {
	dir := t.TempDir()
	b, e := os.ReadFile("../external/testdata/edge-tools.json")
	if e != nil {
		t.Fatal(e)
	}
	var m M
	if e = json.Unmarshal(b, &m); e != nil {
		t.Fatal(e)
	}
	driver := o(m["runtimes"].([]any)[0])
	driver["program"] = filepath.Join(dir, "absent.exe")
	driver["sha256"] = strings.Repeat("0", 64)
	data, e := json.Marshal(m)
	if e != nil {
		t.Fatal(e)
	}
	file := filepath.Join(dir, "tools.json")
	if e = os.WriteFile(file, data, 0600); e != nil {
		t.Fatal(e)
	}
	srv := &Server{root: dir}
	if e = srv.SetNativeTools(file); e != nil {
		t.Fatal(e)
	}
	defer srv.external.Close()
	if !srv.external.hasBrowser() || len(srv.external.offer("a", "b", false, false)) != 0 || len(srv.external.offer("a", "c", true, true)) != 0 || len(srv.external.offer("a", "d", false, true)) != 7 {
		t.Fatal("unexpected browser grant")
	}
	for _, url := range []string{"data:text/html,test", "file:///bad", "https://user@localhost/"} {
		r := srv.external.Run(t.Context(), "a", "d", false, M{"id": "bad", "name": "browser_open", "args": M{"url": url}})
		if r["isError"] != true || !strings.Contains(fmt.Sprint(r["content"]), "HTTP") {
			t.Fatal("unsafe URL")
		}
	}
}
