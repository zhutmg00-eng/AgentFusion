package main

import (
	"agentfusion/native/internal/app"
	"agentfusion/native/internal/client"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestGoDesktopLifecycle(t *testing.T) {
	t.Setenv("AGENTFUSION_NODE", filepath.Join(t.TempDir(), "missing.exe"))
	t.Setenv("PATH", "")
	root := filepath.Join(t.TempDir(), "separate")
	args := []string{"--data-root", root}
	if !standaloneBuild {
		args = append(args, "--go-backend")
	}
	f := parseFlagsFrom(args)
	if f.parseErr != nil || !f.standalone {
		t.Fatal("not a standalone launch")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
	defer cancel()
	var srv *app.Service
	var c *client.Client
	start := func() {
		dir, launch, e := backendFor(f)
		if e != nil || dir != root {
			t.Fatal(e)
		}
		srv, e = launch(ctx)
		if e != nil {
			t.Fatal(e)
		}
		if srv.PID != os.Getpid() {
			t.Fatal("unexpected child")
		}
		c, e = client.New(srv.BaseURL, srv.Token)
		if e != nil {
			t.Fatal(e)
		}
		if other, e := launch(ctx); e == nil {
			other.Shutdown()
			t.Fatal("simultaneous writers")
		}
	}
	var gets, posts atomic.Int32
	blocked := make(chan struct{})
	gone := make(chan struct{})
	key := "synthetic-harmless-token"
	gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+key {
			t.Error("missing or wrong provider auth")
		}
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/v1/models" && r.Method == "GET" {
			gets.Add(1)
			io.WriteString(w, `{"data":[{"id":"local-model"}]}`)
			return
		}
		var q struct{ Model string }
		if r.URL.Path != "/v1/chat/completions" || json.NewDecoder(r.Body).Decode(&q) != nil || q.Model != "local-model" {
			t.Error("unexpected provider request")
			http.Error(w, "invalid", 400)
			return
		}
		n := posts.Add(1)
		if n == 3 {
			close(blocked)
			select {
			case <-r.Context().Done():
				close(gone)
			case <-ctx.Done():
			}
			return
		}
		msg := map[string]any{"role": "assistant", "content": "complete"}
		finish := "stop"
		if n == 1 || n == 5 || n == 7 {
			finish = "tool_calls"
			path := fmt.Sprintf("write%d.txt", n)
			tool := func(id, name string, body map[string]any) any {
				raw, _ := json.Marshal(body)
				return map[string]any{"id": id, "type": "function", "function": map[string]any{"name": name, "arguments": string(raw)}}
			}
			calls := []any{tool("w", "write", map[string]any{"path": path, "content": "approved"})}
			if n == 1 {
				calls = append(calls, tool("deliver", "task_file_save", map[string]any{"name": "result.md", "content": "snapshot", "deliver": true}))
			}
			msg["content"] = nil
			msg["tool_calls"] = calls
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"id": "response", "choices": []any{map[string]any{"index": 0, "message": msg, "finish_reason": finish}}, "usage": map[string]int{"prompt_tokens": 23, "completion_tokens": 7, "total_tokens": 30}})
	}))
	defer gw.Close()
	start()
	defer func() { _ = srv.Shutdown() }()
	h, e := c.Health(ctx)
	if e != nil || h.Gateway.OK || h.Gateway.SessionCompute != "go-native-v1" {
		t.Fatal("offline health", e)
	}
	if _, e := c.CreateProject(ctx, filepath.Dir(root)); e == nil {
		t.Fatal("exposed parent of storage")
	}
	if _, e := c.CreateProject(ctx, filepath.Join(root, "data")); e == nil {
		t.Fatal("exposed data root")
	}
	work := t.TempDir()
	registered, e := c.CreateProject(ctx, work)
	if e != nil || registered.Existed || registered.Project.RootPath != work {
		t.Fatal("project binding", e)
	}
	if other, e := c.CreateProject(ctx, work); e != nil || !other.Existed || other.Project.ID != registered.Project.ID {
		t.Fatal("duplicate binding", e)
	}
	provider, base := "custom", gw.URL+"/v1"
	cfg, e := c.UpdateSettings(ctx, client.UpdateSettingsRequest{Provider: &provider, GatewayURL: &base, APIKey: &key})
	if e != nil || cfg.Model != "local-model" || cfg.CredentialPersistence != "os" || posts.Load() != 0 {
		t.Fatal("connection", e)
	}
	if _, e := c.SetApprovalMode(ctx, "ask"); e != nil {
		t.Fatal("set ask approval mode", e)
	}
	req := client.CreateSessionRequest{RequestID: strings.Repeat("a", 32), Prompt: "save", Model: cfg.Model}
	token, e := c.ReserveAdmission(ctx, "create:"+req.RequestID)
	if e != nil {
		t.Fatal(e)
	}
	if state, e := c.CancelAdmission(ctx, token); e != nil || state != "cancelled" {
		t.Fatal("early stop", state, e)
	}
	if _, e := c.CreateSession(client.WithAdmission(ctx, token), req); e == nil {
		t.Fatal("accepted canceled request")
	}
	if rows, e := c.Sessions(ctx, ""); e != nil || len(rows.Sessions) != 0 || posts.Load() != 0 {
		t.Fatal("early effect")
	}
	token, e = c.ReserveAdmission(ctx, "create:"+req.RequestID)
	if e != nil {
		t.Fatal(e)
	}
	sess, e := c.CreateSession(client.WithAdmission(ctx, token), req)
	if e != nil {
		t.Fatal(e)
	}
	sid := sess.ID
	if sess.ProjectID == nil || *sess.ProjectID != registered.Project.ID {
		t.Fatal("session not bound to active project")
	}
	if _, e := c.CreateProject(ctx, t.TempDir()); e != nil {
		t.Fatal("change project", e)
	}
	wantError := ""
	wait := func() *client.Session {
		t.Helper()
		for ctx.Err() == nil {
			s, e := c.Session(ctx, sid)
			if e != nil {
				t.Fatal(e)
			}
			if !s.Busy {
				if s.Error == nil && wantError != "" || s.Error != nil && *s.Error != wantError {
					t.Fatalf("unexpected session outcome %v", s.State)
				}
				return s
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatal("timeout")
		return nil
	}
	approve := func(n int, decision string) {
		t.Helper()
		for ctx.Err() == nil {
			a, e := c.Approvals(ctx)
			if e != nil {
				t.Fatal(e)
			}
			if len(a.Approvals) == 1 {
				one := a.Approvals[0]
				path := fmt.Sprintf("write%d.txt", n)
				if one.Tool != "write" || !bytes.Contains(one.Input, []byte(path)) {
					t.Fatal("missing approval preview")
				}
				if _, e = os.Stat(filepath.Join(work, path)); !os.IsNotExist(e) {
					t.Fatal("early write")
				}
				if _, e := c.DecideApproval(ctx, one.ID, decision, "once", "user"); e != nil {
					t.Fatal(e)
				}
				return
			}
			if cur, _ := c.Session(ctx, sid); cur != nil && !cur.Busy {
				t.Fatal("no approval", cur.State)
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatal("approval timeout")
	}
	approve(1, "allow")
	sess = wait()
	if got, e := os.ReadFile(filepath.Join(work, "write1.txt")); e != nil || string(got) != "approved" {
		t.Fatal("file", e)
	}
	if sess.MessageCount != 2 || posts.Load() != 2 {
		t.Fatal("message count", sess.MessageCount, posts.Load())
	}
	if _, e = c.CreateSession(ctx, req); e != nil || posts.Load() != 2 {
		t.Fatal("duplicate create", e)
	}
	if _, e = c.SendMessage(ctx, sid, "stop", "", ""); e != nil {
		t.Fatal(e)
	}
	select {
	case <-blocked:
	case <-ctx.Done():
		t.Fatal("request not started")
	}
	if state, e := c.CancelAdmission(ctx, token); e != nil || state != "settled" {
		t.Fatal("wrong-turn cancellation", state, e)
	}
	if _, e = c.UpdateSettings(ctx, client.UpdateSettingsRequest{Model: &cfg.Model}); e == nil {
		t.Fatal("reconfigured live session")
	}
	if r, e := c.Abort(ctx, sid, ""); e != nil || !r.Aborted {
		t.Fatal("stop", e)
	}
	select {
	case <-gone:
	case <-ctx.Done():
		t.Fatal("upstream did not close")
	}
	wait()
	if e = srv.Shutdown(); e != nil {
		t.Fatal(e)
	}
	db, e := os.ReadFile(filepath.Join(root, "data", "go-pilot.db"))
	if e != nil || bytes.Contains(db, []byte(key)) {
		t.Fatal("unprotected secret or missing store")
	}
	start()
	if state, e := c.CancelAdmission(ctx, token); e != nil || state != "unknown" {
		t.Fatal("revived ticket", state, e)
	}
	sess = wait()
	var usage map[string]int
	if json.Unmarshal(sess.Usage, &usage) != nil || usage["calls"] != 2 || usage["input_tokens"] != 46 || usage["output_tokens"] != 14 || posts.Load() != 3 || gets.Load() != 1 {
		t.Fatal("restart/accounting", string(sess.Usage), posts.Load(), gets.Load())
	}
	home, e := c.Artifacts(ctx)
	if e != nil || len(home.Groups) != 1 || len(home.Groups[0].Latest) != 1 {
		t.Fatal("artifacts", e)
	}
	file := home.Groups[0].Latest[0]
	raw, e := c.ArtifactRaw(ctx, file.ArtifactID, 1)
	if e != nil || string(raw) != "snapshot" {
		t.Fatal("snapshot", e)
	}
	if _, e = c.SendMessage(ctx, sid, "resume", "", ""); e != nil {
		t.Fatal(e)
	}
	wait()
	if _, e = c.SendMessage(ctx, sid, "deny", "", ""); e != nil {
		t.Fatal(e)
	}
	approve(5, "deny")
	wait()
	if _, e = c.SendMessageScoped(ctx, sid, "readonly", "", "", "turn"); e != nil {
		t.Fatal(e)
	}
	wantError = "工具未获授权：write"
	wait()
	for _, n := range []int{5, 7} {
		if _, e = os.Stat(filepath.Join(work, fmt.Sprintf("write%d.txt", n))); !os.IsNotExist(e) {
			t.Fatal("unauthorized write")
		}
	}
	if file.ProjectID == nil || *file.ProjectID != registered.Project.ID {
		t.Fatal("delivery escaped project")
	}
	if rows, e := c.Sessions(ctx, registered.Project.ID); e != nil || len(rows.Sessions) != 1 || *rows.ActiveProjectID == registered.Project.ID {
		t.Fatal("project filtering and restart", e)
	}
	var leaked atomic.Bool
	alternate := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.Header.Get("Authorization") != "" {
			leaked.Store(true)
		}
		io.WriteString(w, `{"data":[{"id":"local-model"}]}`)
	}))
	defer alternate.Close()
	other := alternate.URL + "/v1"
	if cfg, e := c.UpdateSettings(ctx, client.UpdateSettingsRequest{GatewayURL: &other}); e != nil || cfg.APIKeyConfigured || cfg.Model != "local-model" {
		t.Fatal("new origin", e)
	}
	if _, e := c.SendMessage(ctx, sid, "must not cross origins", "", ""); e == nil || leaked.Load() {
		t.Fatal("cross-origin replay or credential leak")
	}
	if posts.Load() != 7 {
		t.Fatal("unexpected posts", posts.Load())
	}
	t.Logf("desktop=Go, PID=self, PATH=empty, GET=%d POST=%d (1 canceled), approval allow/deny and read-only, artifact v1, restart, zero replay", gets.Load(), posts.Load())
}

func TestGoDesktopRefusesMixedRoots(t *testing.T) {
	root := t.TempDir()
	if e := os.WriteFile(filepath.Join(root, "fusion.db"), []byte("untouched"), 0600); e != nil {
		t.Fatal(e)
	}
	if _, _, e := backendFor(flags{standalone: true, dataRoot: root}); e == nil {
		t.Fatal("opened legacy root")
	}
	for _, arg := range []string{"--model-backend=node", "--catalog-backend=node", "--session-compute=node", "--node=none", "--native-pilot"} {
		if parseFlagsFrom([]string{"--go-backend", arg}).parseErr == nil {
			t.Fatal(arg)
		}
	}
	if standaloneBuild && parseFlagsFrom([]string{"--go-backend=false"}).parseErr == nil {
		t.Fatal("standalone downgrade")
	}
}

func TestDefaultBuildChoosesOneWriter(t *testing.T) {
	f := parseFlagsFrom(nil)
	if f.parseErr != nil || f.standalone != standaloneBuild {
		t.Fatal("unflagged backend choice disagrees with build")
	}
	if !standaloneBuild {
		return
	} // the opt-in legacydesktop build has its independent startup suite
	if f := parseFlagsFrom([]string{"--native-pilot", "--data-root", "D:/fixtures", "--pilot-endpoint=http://127.0.0.1:9"}); f.parseErr == nil {
		t.Fatal("Go default accepted old pilot")
	}
	for _, args := range [][]string{{"--go-backend=false"}, {"--install-dir=D:/old"}, {"--node=archived"}, {"--session-compute=node"}, {"--model-backend=node"}, {"--catalog-backend=node"}} {
		if f := parseFlagsFrom(args); f.parseErr == nil {
			t.Fatal("accepted a legacy override")
		}
	}
	for _, args := range [][]string{{"--packaged=private-value"}, {"private-value"}} {
		if e := parseFlagsFrom(args).parseErr; e == nil || strings.Contains(e.Error(), "private-value") {
			t.Fatal("startup error was not redacted")
		}
	}
}
