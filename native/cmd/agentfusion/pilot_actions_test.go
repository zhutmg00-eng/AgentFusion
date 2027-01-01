//go:build windows

package main

import (
	"agentfusion/native/internal/app"
	"agentfusion/native/internal/client"
	"agentfusion/native/internal/views"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// This runs the real UI actions and Launcher/HTTP/SSE/Go kernel -> SQLite and
// workspace path, with a serial dispatcher instead of driving the real mouse.
// The separate EXE-window smoke is still required for Windows process wiring.
func TestGoPilotDesktopActions(t *testing.T) {
	base := t.TempDir()
	bin := filepath.Join(base, "empty-install")
	if e := os.Mkdir(bin, 0700); e != nil {
		t.Fatal(e)
	}
	root := filepath.Join(base, "go-migration-pilot-workbench")
	t.Setenv("PATH", bin)
	t.Setenv("AGENTFUSION_NODE", filepath.Join(bin, "nonexistent-node.exe"))
	var calls atomic.Int32
	slow := make(chan struct{}, 1)
	ended := make(chan struct{}, 1)
	gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "GET" && r.URL.Path == "/v1/models" {
			w.Header().Set("X-AgentFusion-Pilot-Fixture", "1")
			fmt.Fprint(w, `{"data":[{"id":"pilot-chat"}]}`)
			return
		}
		if r.URL.Path != "/v1/chat/completions" || r.Method != "POST" {
			t.Errorf("unexpected gateway route: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(400)
			return
		}
		b, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		index := calls.Add(1)
		var delta map[string]any
		reason := "stop"
		if strings.Contains(string(b), "slow-fixture-marker") {
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(200)
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"working\"}}]}\n\n")
			w.(http.Flusher).Flush()
			select {
			case slow <- struct{}{}:
			default:
			}
			select {
			case <-r.Context().Done():
			case <-time.After(5 * time.Second):
			}
			select {
			case ended <- struct{}{}:
			default:
			}
			return
		}
		switch index {
		case 1, 2:
			name := "write"
			args := map[string]any{"path": "oracle.txt", "content": "fixture-42\n"}
			if index == 2 {
				name = "task_file_save"
				args = map[string]any{"name": "delivery.md", "content": "fixture-output", "deliver": true}
				if !strings.Contains(string(b), "proof-1") {
					t.Error("tool association absent in second request")
				}
			}
			ab, _ := json.Marshal(args)
			delta = map[string]any{"tool_calls": []any{map[string]any{"index": 0, "id": fmt.Sprintf("proof-%d", index), "type": "function", "function": map[string]any{"name": name, "arguments": string(ab)}}}}
			reason = "tool_calls"
		case 3:
			delta = map[string]any{"content": "fixture finished"}
			if !strings.Contains(string(b), "proof-2") {
				t.Error("second tool association absent")
			}
		default:
			t.Errorf("unexpected model replay %d", index)
			w.WriteHeader(500)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		v, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"index": 0, "delta": delta, "finish_reason": reason}}})
		fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", v)
	}))
	defer gw.Close()
	p := flags{nativePilot: true, dataRoot: root, pilotEndpoint: gw.URL + "/v1", installDir: bin}
	wait := func(label string, condition func() bool) {
		t.Helper()
		end := time.Now().Add(10 * time.Second)
		for time.Now().Before(end) {
			if condition() {
				return
			}
			time.Sleep(12 * time.Millisecond)
		}
		t.Fatalf("%s: timed out (model calls %d)", label, calls.Load())
	}
	open := func() (*app.Controller, *client.Client) {
		t.Helper()
		_, launch, e := backendFor(p)
		if e != nil {
			t.Fatal(e)
		}
		var mu sync.Mutex
		var srv *app.Service
		wrapped := func(ctx context.Context) (*app.Service, error) {
			v, e := launch(ctx)
			mu.Lock()
			srv = v
			mu.Unlock()
			return v, e
		}
		var ui sync.Mutex
		c := app.New(app.Options{DataRoot: root, Launch: wrapped, Post: func(f func()) { ui.Lock(); defer ui.Unlock(); f() }, RefreshDebounce: 15 * time.Millisecond})
		c.Start()
		t.Cleanup(c.Close)
		wait("workbench", func() bool { return c.Phase() == app.PhaseWorkbench })
		mu.Lock()
		v := srv
		mu.Unlock()
		if v == nil || v.PID != os.Getpid() {
			t.Fatal("unexpected backend owner")
		}
		cl, e := client.New(v.BaseURL, v.Token)
		if e != nil {
			t.Fatal(e)
		}
		return c, cl
	}
	c, cl := open()
	c.Actions().OnCreateTask(views.NewTaskSubmit{Title: "fixture-file", Prompt: "write and deliver the fixture", Preset: "collaborate", ProjectID: "pilot-project", Model: "pilot-chat", GoalMode: true})
	var sid, fid string
	wait("tool + delivery", func() bool {
		rows, e := cl.Sessions(t.Context(), "")
		if e != nil || len(rows.Sessions) != 1 {
			return false
		}
		q, e := cl.Session(t.Context(), rows.Sessions[0].SessionID)
		if e != nil || q.State != "ready" || q.PendingReview == nil || len(q.Files) != 1 {
			return false
		}
		sid = q.SessionID
		fid = q.Files[0].FileID
		return true
	})
	txt, e := os.ReadFile(filepath.Join(root, "workspace", "oracle.txt"))
	if e != nil || string(txt) != "fixture-42\n" || calls.Load() != 3 {
		t.Fatalf("independent disk oracle %q, %v, calls=%d", txt, e, calls.Load())
	}
	pr, e := cl.FilePreview(t.Context(), sid, fid)
	if e != nil || pr.Content != "fixture-output" {
		t.Fatal("delivery readback", pr, e)
	}
	wait("first task settled in workbench", func() bool {
		d := c.Model().Current()
		return d != nil && d.ID == sid && !d.Running() && !c.Model().NewTaskSubmitting.Peek()
	})
	c.Actions().OnNewTask()
	wait("composer detached", func() bool { return c.Model().Selected.Peek() == "" })
	c.Actions().OnCreateTask(views.NewTaskSubmit{Title: "slow", Prompt: "slow-fixture-marker", Preset: "collaborate", ProjectID: "pilot-project", Model: "pilot-chat"})
	select {
	case <-slow:
	case <-time.After(8 * time.Second):
		t.Fatalf("slow call never began; UI error=%q, selected=%q, fixture calls=%d", c.Model().NewTaskError.Peek(), c.Model().Selected.Peek(), calls.Load())
	}
	wait("slow task selected and running", func() bool { d := c.Model().Current(); return d != nil && d.ID != sid && d.Running() })
	c.Actions().OnStop()
	select {
	case <-ended:
	case <-time.After(3 * time.Second):
		t.Fatal("stop did not reach gateway")
	}
	wait("stop reached model state", func() bool { d := c.Model().Current(); return d != nil && !d.Running() })
	c.Close()
	c2, again := open()
	defer c2.Close()
	q, e := again.Session(t.Context(), sid)
	if e != nil || q.State != "ready" || q.PendingReview == nil {
		t.Fatal("restart lost binding", q, e)
	}
	pr, e = again.FilePreview(t.Context(), sid, fid)
	if e != nil || pr.Content != "fixture-output" || calls.Load() != 4 {
		t.Fatal("restore replayed or lost delivery", e, calls.Load())
	}
}
