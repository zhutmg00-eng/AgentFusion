package sessionflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"agentfusion/native/internal/kernel/execution"
)

// swarmServer opens a session host with one running swarm board bound to work.
func swarmServer(t *testing.T, work string) (*Server, string, string) {
	t.Helper()
	gw := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(gw.Close)
	root := t.TempDir()
	root, _ = filepath.EvalSymlinks(root)
	v, e := Open(context.Background(), root, gw.URL, nil)
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { v.Close() })
	sid, tid := "sess-swarm", "turn-swarm"
	b := newBoard("写周报")
	b.Members = append(b.Members,
		M{"name": "intro", "role": "worker", "state": "active", "owns": []any{"intro.md"}},
		M{"name": "editor", "role": "worker", "state": "active", "owns": []any{"report.md"}})
	r := record{ID: sid, Preset: "collaborate", State: "running", Active: tid, Board: b, Files: map[string]file{}, Actions: map[string]bool{}, Turns: map[string]string{}}
	v.mu.Lock()
	v.liveFor(r.Board, work)
	e = v.save(r)
	v.mu.Unlock()
	if e != nil {
		t.Fatal(e)
	}
	return v, sid, tid
}

func req(path string) execution.Request {
	return execution.Request{Name: "write", Args: M{"path": path, "content": "x"}}
}

func TestSwarmDraftsModeGuardsBacksUpAndRestores(t *testing.T) {
	work := t.TempDir()
	if e := os.WriteFile(filepath.Join(work, "report.md"), []byte("原稿\n"), 0o644); e != nil {
		t.Fatal(e)
	}
	v, sid, tid := swarmServer(t, work)
	b := v.records[sid].Board
	if b.Isolation != "drafts" || b.DraftsState == nil {
		t.Fatalf("a plain folder uses drafts mode: %q", b.Isolation)
	}
	l := v.live[b.ID]
	_, fx, note, e := v.memberPlace(context.Background(), sid, tid, l, "intro", "worker", work)
	if e != nil || fx == nil || !strings.Contains(note, "草稿区") {
		t.Fatalf("writer place: %v %q", e, note)
	}
	if !fx.authorize(context.Background()) {
		t.Fatal("active member must be authorized")
	}
	var rf *execution.Refusal
	if e := fx.guard(req("report.md")); !errors.As(e, &rf) || !strings.Contains(rf.Reason, "由 @editor 负责") {
		t.Fatalf("owned by editor: %v", e)
	}
	if e := fx.guard(req("intro.md")); e != nil {
		t.Fatalf("own file: %v", e)
	}
	_, efx, _, _ := v.memberPlace(context.Background(), sid, tid, l, "editor", "worker", work)
	if e := efx.guard(req("report.md")); e != nil {
		t.Fatal(e)
	}
	for _, p := range []string{"report.md", "intro.md"} {
		if e := efx.before(req(p)); e != nil {
			t.Fatal(e)
		}
	}
	os.WriteFile(filepath.Join(work, "report.md"), []byte("合稿\n"), 0o644)
	os.WriteFile(filepath.Join(work, "intro.md"), []byte("概况\n"), 0o644)
	if e := fx.reserve("k"); e != nil || fx.reserve("k") == nil {
		t.Fatal("an effect is reserved once")
	}

	v.mu.Lock()
	r := clone(v.records[sid])
	r.Board.Status = "done"
	v.closeFS(r.Board, true)
	e = v.save(r)
	v.mu.Unlock()
	if e != nil {
		t.Fatal(e)
	}
	land := v.records[sid].Board.Landing
	if land == nil || land.Mode != "drafts" || !land.Restorable || len(land.Files) != 2 {
		t.Fatalf("landing: %+v", land)
	}
	if !strings.Contains(s(v.records[sid].Board.Posts[len(v.records[sid].Board.Posts)-1]["body"]), "一键还原") {
		t.Fatal("board should say the files can be restored")
	}
	out, e := v.restoreSwarm(sid)
	if e != nil || out["restored"] != 1 || out["removed"] != 1 {
		t.Fatalf("restore: %v %v", out, e)
	}
	if b, _ := os.ReadFile(filepath.Join(work, "report.md")); string(b) != "原稿\n" {
		t.Fatalf("report.md = %q", b)
	}
	if _, e := os.Stat(filepath.Join(work, "intro.md")); !errors.Is(e, os.ErrNotExist) {
		t.Fatal("created file not removed")
	}
	if l := v.records[sid].Board.Landing; !l.Restored || l.Restorable {
		t.Fatalf("landing after restore: %+v", l)
	}
	if out, e := v.restoreSwarm(sid); e != nil || out["already"] != true {
		t.Fatalf("second restore: %v %v", out, e)
	}
}

func TestSwarmWorktreeModeLandsOnFinish(t *testing.T) {
	if _, e := exec.LookPath("git"); e != nil {
		t.Skip("git not installed")
	}
	work := t.TempDir()
	for _, args := range [][]string{{"init", "-q"}} {
		if out, e := exec.Command("git", append([]string{"-C", work}, args...)...).CombinedOutput(); e != nil {
			t.Fatalf("%v %s", e, out)
		}
	}
	os.WriteFile(filepath.Join(work, "a.txt"), []byte("alpha\n"), 0o644)
	v, sid, tid := swarmServer(t, work)
	b := v.records[sid].Board
	if b.Isolation != "worktree" || b.Worktree == nil {
		t.Fatalf("a git project uses worktrees: %q", b.Isolation)
	}
	l := v.live[b.ID]
	dir, fx, _, e := v.memberPlace(context.Background(), sid, tid, l, "intro", "worker", work)
	if e != nil || fx == nil || dir == work {
		t.Fatalf("worker gets its own worktree: %q %v", dir, e)
	}
	os.WriteFile(filepath.Join(dir, "a.txt"), []byte("alpha by intro\n"), 0o644)
	if m := l.wt.Integrate("intro"); !m.OK {
		t.Fatalf("integrate: %+v", m)
	}
	vdir, vfx, _, _ := v.memberPlace(context.Background(), sid, tid, l, "check", "verifier", work)
	if vfx != nil || vdir != l.wt.IntegrationCwd() {
		t.Fatal("verifier reviews the integration copy read-only")
	}
	if b, _ := os.ReadFile(filepath.Join(work, "a.txt")); string(b) != "alpha\n" {
		t.Fatal("project changed before finish")
	}
	v.mu.Lock()
	r := clone(v.records[sid])
	r.Board.Status = "done"
	v.closeFS(r.Board, true)
	e = v.save(r)
	v.mu.Unlock()
	if e != nil {
		t.Fatal(e)
	}
	if b, _ := os.ReadFile(filepath.Join(work, "a.txt")); string(b) != "alpha by intro\n" {
		t.Fatalf("landing: %q", b)
	}
	if land := v.records[sid].Board.Landing; land == nil || !land.OK || land.Mode != "worktree" {
		t.Fatalf("landing: %+v", land)
	}
	if _, e := os.Stat(v.swarmRoot(b.ID)); !errors.Is(e, os.ErrNotExist) {
		t.Fatal("worktrees not cleaned up")
	}
}

// A writable member runs through the real child worker: the guard refuses a
// file another member owns (and the model sees why), its own file is written
// and backed up. A child without the swarm effects stays read-only.
func TestSwarmWriterChildThroughWorker(t *testing.T) {
	step := 0
	var refusal string
	gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body M
		_ = json.NewDecoder(r.Body).Decode(&body)
		msgs, _ := body["messages"].([]any)
		var tools []string
		for _, m := range msgs {
			if o(m)["role"] == "tool" {
				tools = append(tools, fmt.Sprint(o(m)["content"]))
			}
		}
		call := func(id, path string) M {
			args, _ := json.Marshal(M{"path": path, "content": "概况\n"})
			return M{"role": "assistant", "content": nil, "tool_calls": []any{M{"id": id, "type": "function", "function": M{"name": "write", "arguments": string(args)}}}}
		}
		msg, reason := M{"role": "assistant", "content": "写好了 intro.md"}, "stop"
		switch len(tools) {
		case 0:
			msg, reason = call("w1", "report.md"), "tool_calls"
		case 1:
			refusal = tools[0]
			msg, reason = call("w2", "intro.md"), "tool_calls"
		}
		step++
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(M{"choices": []any{M{"index": 0, "message": msg, "finish_reason": reason}}})
	}))
	defer gw.Close()
	root, _ := filepath.EvalSymlinks(t.TempDir())
	v, e := Open(context.Background(), root, gw.URL, nil)
	if e != nil {
		t.Fatal(e)
	}
	defer v.Close()
	work := t.TempDir()
	os.WriteFile(filepath.Join(work, "report.md"), []byte("原稿\n"), 0o644)
	sid, tid := "sess-writer", "turn-writer"
	b := newBoard("写周报")
	b.Members = append(b.Members,
		M{"name": "intro", "role": "worker", "state": "active", "owns": []any{"intro.md"}},
		M{"name": "editor", "role": "worker", "state": "active", "owns": []any{"report.md"}})
	r := record{ID: sid, Preset: "collaborate", State: "running", Active: tid, Board: b, Files: map[string]file{}, Actions: map[string]bool{}, Turns: map[string]string{}}
	v.mu.Lock()
	l := v.liveFor(r.Board, work)
	e = v.save(r)
	v.mu.Unlock()
	if e != nil {
		t.Fatal(e)
	}
	root2, fx, _, _ := v.memberPlace(context.Background(), sid, tid, l, "intro", "worker", work)
	res := v.children.runMember(context.Background(), "p1", sid, tid, root2, "worker", fx, M{"name": "subagent", "id": "m1", "args": M{"task": "写概况"}})
	if res["isError"] == true {
		t.Fatalf("member run failed: %v", res)
	}
	if !strings.Contains(refusal, "由 @editor 负责") {
		t.Fatalf("model should see why the write was refused: %q", refusal)
	}
	if b, _ := os.ReadFile(filepath.Join(work, "report.md")); string(b) != "原稿\n" {
		t.Fatal("owned file was overwritten")
	}
	if b, _ := os.ReadFile(filepath.Join(work, "intro.md")); string(b) != "概况\n" {
		t.Fatalf("own file not written: %q", b)
	}
	if got := l.dr.Changed(); len(got) != 1 || got[0] != "intro.md" {
		t.Fatalf("backup manifest: %v", got)
	}

	// Without effects the same lane cannot write: the child model call is refused.
	step = 0
	res = v.children.runMember(context.Background(), "p1", sid, tid, work, "worker", nil, M{"name": "subagent", "id": "m2", "args": M{"task": "写概况"}})
	if _, e := os.Stat(filepath.Join(work, "report.md")); e != nil {
		t.Fatal(e)
	}
	if b, _ := os.ReadFile(filepath.Join(work, "report.md")); string(b) != "原稿\n" {
		t.Fatal("read-only member wrote a file")
	}
}
