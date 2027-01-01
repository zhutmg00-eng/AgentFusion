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
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// Enter through the actual Desktop Launcher and Controller (attachment-only)
// and desktop client (create, replay, follow-up, downloads, restart).
func TestPilotDesktopPrivateInputs(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "go-migration-pilot-materials")
	var posts atomic.Int32
	re := regexp.MustCompile("file_id: ([0-9a-f]{32})")
	gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "GET" && r.URL.Path == "/v1/models" {
			w.Header().Set("X-AgentFusion-Pilot-Fixture", "1")
			fmt.Fprint(w, "{\"data\":[{\"id\":\"pilot-chat\"}]}")
			return
		}
		if r.Method != "POST" || r.URL.Path != "/v1/chat/completions" {
			t.Error("bad route", r.URL.Path)
			w.WriteHeader(400)
			return
		}
		b, _ := io.ReadAll(r.Body)
		i := posts.Add(1)
		if i > 4 {
			t.Errorf("unexpected turn replay %d", i)
			w.WriteHeader(400)
			return
		}
		var req struct {
			Messages []struct {
				Role    string
				Content json.RawMessage
			}
		}
		if e := json.Unmarshal(b, &req); e != nil {
			t.Error(e)
			w.WriteHeader(400)
			return
		}
		last := ""
		for _, m := range req.Messages {
			if m.Role == "user" {
				last = string(m.Content)
			}
		}
		if strings.Contains(string(b), "PRIVATE-PEER") || strings.Contains(string(b), "NEVER-BULK") || strings.Contains(string(b), "NEVER-REFERENCE-BODY") {
			t.Error("unselected private content sent to fixture")
		}
		var delta map[string]any
		reason := "stop"
		head := "MARKDOWN-ONE"
		if i > 2 {
			head = "MARKDOWN-TWO"
		}
		if i%2 == 1 {
			found := re.FindStringSubmatch(last)
			if len(found) != 2 || strings.Contains(string(b), head) {
				t.Errorf("gateway got raw markdown or no exact reference on turn %d", i)
				w.WriteHeader(400)
				return
			}
			arg, _ := json.Marshal(map[string]any{"file_id": found[1], "line_count": 1})
			delta = map[string]any{"tool_calls": []any{map[string]any{"index": 0, "id": fmt.Sprintf("input-read-%d", i), "type": "function", "function": map[string]any{"name": "task_file_read", "arguments": string(arg)}}}}
			reason = "tool_calls"
		} else {
			if !strings.Contains(string(b), head) || !strings.Contains(string(b), "start_line") {
				t.Errorf("scoped read result/continuation missing on step %d", i)
			}
			delta = map[string]any{"content": "scoped fixture done"}
		}
		w.Header().Set("Content-Type", "text/event-stream")
		v, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"index": 0, "delta": delta, "finish_reason": reason}}})
		fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", v)
	}))
	defer gw.Close()
	_, launch, e := backendFor(flags{nativePilot: true, dataRoot: root, pilotEndpoint: gw.URL + "/v1", installDir: t.TempDir()})
	if e != nil {
		t.Fatal(e)
	}
	ctx := t.Context()
	var guard, ui sync.Mutex
	var srv *app.Service
	c := app.New(app.Options{DataRoot: root, Launch: func(ctx context.Context) (*app.Service, error) {
		v, e := launch(ctx)
		guard.Lock()
		srv = v
		guard.Unlock()
		return v, e
	}, Post: func(f func()) { ui.Lock(); defer ui.Unlock(); f() }})
	c.Start()
	defer c.Close()
	wait := func(msg string, ready func() bool) {
		t.Helper()
		end := time.Now().Add(20 * time.Second)
		for time.Now().Before(end) {
			if ready() {
				return
			}
			time.Sleep(15 * time.Millisecond)
		}
		t.Fatal(msg, "timed out", posts.Load())
	}
	wait("workbench", func() bool { return c.Phase() == app.PhaseWorkbench })
	guard.Lock()
	v := srv
	guard.Unlock()
	cl, e := client.New(v.BaseURL, v.Token)
	if e != nil {
		t.Fatal(e)
	}
	c.Actions().OnCreateTask(views.NewTaskSubmit{ProjectID: "pilot-project", Inputs: []views.Attachment{{Name: "shared.md", Content: "PRIVATE-PEER-A"}, {Name: "shared.md", Content: "PRIVATE-PEER-A-SECOND"}}})
	var a *client.Session
	wait("attachment only saved by controller", func() bool {
		ls, e := cl.Sessions(ctx, "")
		if e != nil || len(ls.Sessions) != 1 {
			return false
		}
		a, e = cl.Session(ctx, ls.Sessions[0].ID)
		return e == nil && len(a.Files) == 2
	})
	if a.Title != "已添加 2 份资料" || a.MessageCount != 0 || a.State != "idle" || posts.Load() != 0 {
		t.Fatal("created a spurious turn", a.Title, a.State, posts.Load())
	}
	b, e := cl.CreateSession(ctx, client.CreateSessionRequest{Inputs: []client.Input{{Name: "shared.md", Content: "PRIVATE-PEER-B"}}})
	if e != nil {
		t.Fatal(e)
	}
	if a.Files[0].FileID == b.Files[0].FileID || a.Files[0].Path != b.Files[0].Path || a.Files[0].Path == a.Files[1].Path {
		t.Fatal("same name collision")
	}
	for _, s := range []*client.Session{a, b} {
		for _, f := range s.Files {
			pr, e := cl.FilePreview(ctx, s.ID, f.FileID)
			if e != nil || !strings.HasPrefix(pr.Content, "PRIVATE-PEER") || pr.Name != f.Name || pr.Size != int64(len(pr.Content)) || len(f.Tags) != 1 || f.Tags[0] != "input" {
				t.Fatal("private preview", f, e)
			}
		}
	}
	p := func(sid, fid string) string { return "/api/sessions/" + sid + "/artifacts/" + fid + "/raw" }
	if _, e = cl.FilePreview(ctx, b.ID, a.Files[0].FileID); e == nil {
		t.Fatal("cross-session preview")
	}
	if _, e = cl.Do(ctx, "GET", p(a.ID, b.Files[0].FileID), nil); e == nil {
		t.Fatal("cross-session download")
	}
	if _, e = os.Stat(filepath.Join(root, "workspace", "inputs")); !os.IsNotExist(e) {
		t.Fatal("private input materialized in shared project workspace", e)
	}
	page, e := cl.ProjectArtifacts(ctx, "pilot-project", 0, 10, "")
	if e != nil || page.Total != 0 {
		t.Fatal("input promoted to project artifact", e)
	}
	ls0, e := cl.Sessions(ctx, "")
	if e != nil {
		t.Fatal(e)
	}
	for _, bad := range []any{map[string]any{"inputs": []any{map[string]any{"name": "bad.txt", "path": "C:\\forbidden"}}}, map[string]any{"prompt": "x", "images": []any{map[string]any{"name": "x.png"}}}} {
		if _, e = cl.Do(ctx, "POST", "/api/sessions", bad); e == nil {
			t.Fatal("unsupported input accepted")
		}
	}
	ls1, _ := cl.Sessions(ctx, "")
	if len(ls1.Sessions) != len(ls0.Sessions) || posts.Load() != 0 {
		t.Fatal("invalid ingress made side effects")
	}
	source := "MARKDOWN-ONE\r\n" + strings.Repeat("q", 1_950_000) + "NEVER-BULK"
	refs := []client.Input{}
	for _, name := range []string{"f.csv", "f.yaml", "f.LOG"} {
		refs = append(refs, client.Input{Name: name, Content: "NEVER-REFERENCE-BODY" + strings.Repeat("x", 100*1024-20)})
	}
	req := client.CreateSessionRequest{RequestID: strings.Repeat("a1", 16), Title: "explicit test title", Markdown: source, Inputs: refs}
	q, e := cl.CreateSession(ctx, req)
	if e != nil {
		t.Fatal(e)
	}
	sid := q.ID
	settled := func() bool {
		var err error
		q, err = cl.Session(ctx, sid)
		return err == nil && !q.Busy && q.MessageCount > 0
	}
	wait("first completed", settled)
	if posts.Load() != 2 || q.FileCount != 4 || q.Title != "explicit test title" || len(q.Messages) != 2 || q.Files[3].Name != "长文本.md" || q.Messages[0].Content != "长文本.md · "+q.Files[3].FileID {
		t.Fatalf("first snapshot mismatch: posts %d files %d messages %v", posts.Load(), q.FileCount, q.Messages)
	}
	fid := q.Files[3].FileID
	raw, e := cl.Do(ctx, "GET", p(sid, fid), nil)
	if e != nil || string(raw) != source {
		t.Fatal("initial source not exact", len(raw), e)
	}
	pr, e := cl.FilePreview(ctx, sid, fid)
	if e != nil || !pr.Truncated || pr.Size != int64(len(source)) || len(pr.Content) != 200000 {
		t.Fatal("bounded markdown preview", e)
	}
	dup, e := cl.CreateSession(ctx, req)
	if e != nil || dup.ID != sid || dup.FileCount != 4 || dup.Files[3].FileID != fid || posts.Load() != 2 {
		t.Fatal("non-idempotent replay", e)
	}
	altered := req
	altered.Markdown = "different"
	if _, e = cl.CreateSession(ctx, altered); e == nil {
		t.Fatal("request_id silently confused different materials")
	}
	_, e = cl.SendMessage(ctx, sid, "follow", "MARKDOWN-TWO\nNEVER-BULK", "")
	if e != nil {
		t.Fatal(e)
	}
	wait("follow-up completed", func() bool { return settled() && q.MessageCount == 4 })
	if posts.Load() != 4 || q.FileCount != 5 || q.Files[4].FileID == fid || q.Messages[2].Content != "follow\n\n长文本.md · "+q.Files[4].FileID {
		t.Fatal("follow-up overwrote material", posts.Load(), q.FileCount)
	}
	page, e = cl.ProjectArtifacts(ctx, "pilot-project", 0, 10, "")
	if e != nil || page.Total != 0 || q.PendingReview != nil {
		t.Fatal("wrong formal delivery", e)
	}
	c.Close()
	restart, e := launch(ctx)
	if e != nil {
		t.Fatal(e)
	}
	defer restart.Shutdown()
	again, e := client.New(restart.BaseURL, restart.Token)
	if e != nil {
		t.Fatal(e)
	}
	restored, e := again.CreateSession(ctx, req)
	if e != nil || restored.ID != sid || restored.FileCount != 5 || restored.Files[3].FileID != fid {
		t.Fatal("persistent IDs or replay failed", e)
	}
	raw, e = again.Do(ctx, "GET", p(sid, fid), nil)
	if e != nil || string(raw) != source || posts.Load() != 4 {
		t.Fatal("restart lost bytes or replayed model", e)
	}
}
