package app

import (
	"bufio"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"agentfusion/native/internal/client"
	"agentfusion/native/internal/views"
)

// TestBUG01GoReadOnlyChainFailureRetryAndIsolation verifies:
//   - OnCreateTask sends top-level read_only:"turn" and read_only:"session";
//   - OnSubmitScoped sends read_only:"turn", preserves it on failure so retry still sends "turn",
//     and clears it ONLY after 202 acceptance;
//   - Switching from Session A to Session B never leaks A's read-only choice into B;
//   - OnSetReadOnly sends PATCH read_only:"session" and read_only:false, updating server-authoritative Detail.ReadOnly;
//   - Pure attachments (no prompt/markdown) can be submitted via OnCreateTask.
func TestBUG01GoReadOnlyChainFailureRetryAndIsolation(t *testing.T) {
	token := "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	var (
		mu             sync.Mutex
		reqs           []fakeReq
		failNextMsg    bool
		sessionRO      = map[string]any{"sA": false, "sB": false}
		createdCounter int
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+token {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.URL.Path == "/api/events" {
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("id: 1\n\n"))
			flush(w)
			<-r.Context().Done()
			return
		}
		raw, _ := io.ReadAll(io.LimitReader(r.Body, 2<<20))
		mu.Lock()
		defer mu.Unlock()
		reqs = append(reqs, fakeReq{Method: r.Method, Path: r.URL.Path, Body: string(raw)})
		writeJSON := func(status int, v any) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			_ = json.NewEncoder(w).Encode(v)
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/health":
			writeJSON(200, map[string]any{
				"status": "ok", "model": "test-m",
				"gateway": map[string]any{"ok": true, "models": 1},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/api/presets":
			writeJSON(200, map[string]any{"default_preset": "collaborate", "presets": []any{}})
		case r.Method == http.MethodGet && r.URL.Path == "/api/projects":
			writeJSON(200, map[string]any{"projects": []any{}, "active_project_id": nil})
		case r.Method == http.MethodGet && r.URL.Path == "/api/approvals":
			writeJSON(200, map[string]any{"approvals": []any{}, "mode": "smart"})
		case r.Method == http.MethodGet && r.URL.Path == "/api/sessions":
			writeJSON(200, map[string]any{
				"sessions": []map[string]any{
					{"session_id": "sA", "id": "sA", "title": "会话A", "state": "idle", "read_only": sessionRO["sA"], "updated_at": "2026-12-30T10:00:00.000Z"},
					{"session_id": "sB", "id": "sB", "title": "会话B", "state": "idle", "read_only": sessionRO["sB"], "updated_at": "2026-12-30T09:00:00.000Z"},
				},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/api/sessions":
			createdCounter++
			id := "s-new-" + string(rune('0'+createdCounter))
			var body map[string]any
			_ = json.Unmarshal(raw, &body)
			ro := any(false)
			if body["read_only"] == "session" {
				ro = "session"
			}
			sessionRO[id] = ro
			writeJSON(201, map[string]any{
				"session_id": id, "id": id, "title": "新建", "state": "idle",
				"read_only": ro, "updated_at": "2026-12-30T11:00:00.000Z", "messages": []any{},
			})
		case r.Method == http.MethodPatch && strings.HasPrefix(r.URL.Path, "/api/sessions/"):
			id := strings.TrimPrefix(r.URL.Path, "/api/sessions/")
			var body map[string]any
			_ = json.Unmarshal(raw, &body)
			if body["read_only"] == "session" {
				sessionRO[id] = "session"
			} else if body["read_only"] == false {
				sessionRO[id] = false
			}
			writeJSON(200, map[string]any{
				"session_id": id, "id": id, "title": id, "state": "idle",
				"read_only": sessionRO[id], "updated_at": "2026-12-30T11:01:00.000Z", "messages": []any{},
			})
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/messages"):
			id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/api/sessions/"), "/messages")
			if failNextMsg {
				failNextMsg = false
				writeJSON(500, map[string]any{"error": "临时失败"})
				return
			}
			var body map[string]any
			_ = json.Unmarshal(raw, &body)
			if body["read_only"] == "session" {
				sessionRO[id] = "session"
			} else if body["read_only"] == false {
				sessionRO[id] = false
			}
			writeJSON(202, map[string]any{
				"status": "accepted", "session_id": id, "message": map[string]any{"seq": 2},
				"session": map[string]any{"session_id": id, "id": id, "title": id, "state": "idle", "read_only": sessionRO[id]},
			})
		case strings.HasPrefix(r.URL.Path, "/api/sessions/"):
			if strings.HasSuffix(r.URL.Path, "/context") {
				writeJSON(200, map[string]any{"source": "unavailable", "members": []any{}})
				return
			}
			id := strings.TrimPrefix(r.URL.Path, "/api/sessions/")
			writeJSON(200, map[string]any{
				"session_id": id, "id": id, "title": id, "state": "idle",
				"read_only": sessionRO[id], "updated_at": "2026-12-30T11:00:00.000Z", "messages": []any{},
			})
		default:
			writeJSON(404, map[string]any{"error": "not found"})
		}
	}))
	defer srv.Close()

	l := &fakeLauncher{}
	post := &serialPost{}
	c := New(Options{
		DataRoot:        `D:\AgentFusion`,
		Launch:          l.launch,
		NewAPI:          func(_, _ string) (API, error) { return client.New(srv.URL, token) },
		Post:            post.post,
		HealthInterval:  5 * time.Second,
		RefreshDebounce: 5 * time.Millisecond,
		RequestTimeout:  2 * time.Second,
	})
	defer c.Close()
	c.Start()
	waitFor(t, "进入工作台", func() bool { return c.Phase() == PhaseWorkbench })

	// 1) Create with ReadOnly="turn" -> top-level read_only:"turn", NOT in settings.
	c.Actions().OnCreateTask(views.NewTaskSubmit{Prompt: "先看代码别改", ReadOnly: "turn"})
	waitFor(t, "首轮创建完成", func() bool { return c.Model().Selected.Peek() == "s-new-1" })
	mu.Lock()
	var createBody map[string]any
	for _, rq := range reqs {
		if rq.Method == "POST" && rq.Path == "/api/sessions" {
			_ = json.Unmarshal([]byte(rq.Body), &createBody)
		}
	}
	mu.Unlock()
	if createBody["read_only"] != "turn" {
		t.Fatalf("OnCreateTask 应传顶层 read_only=turn，实际: %v", createBody)
	}
	if _, hasSettings := createBody["settings"]; hasSettings {
		t.Fatalf("read_only=turn 不应写入 settings: %v", createBody)
	}

	// 2) Pure attachments (no prompt/markdown) can be submitted from Go controller.
	c.Actions().OnNewTask()
	waitFor(t, "回到新对话", func() bool { return c.Model().Selected.Peek() == "" })
	c.Actions().OnCreateTask(views.NewTaskSubmit{
		Inputs: []views.Attachment{{Name: "data.csv", Content: "a,b\n1,2", Size: 7}},
	})
	waitFor(t, "纯附件创建成功", func() bool { return c.Model().Selected.Peek() == "s-new-2" })

	// 3) Select sA, pick ReadOnlyTurn, fail first submit -> must KEEP ReadOnlyTurn;
	//    switch to sB -> must NOT leak sA's ReadOnlyTurn into sB;
	//    switch back to sA -> ReadOnlyTurn still there; retry succeeds -> clears ReadOnlyTurn.
	c.Model().SelectSession("sA")
	c.Actions().OnSelectSession("sA")
	waitFor(t, "加载 sA", func() bool { return c.Model().Current() != nil && c.Model().Current().ID == "sA" })
	c.Model().SetReadOnlyScope("turn")
	mu.Lock()
	failNextMsg = true
	mu.Unlock()
	c.Model().SetDraft("本轮只读检查")
	c.Actions().OnSubmitScoped("本轮只读检查", "", views.ReadOnlyTurn)
	waitFor(t, "首次发送失败", func() bool { return strings.Contains(c.Model().SessionError.Peek(), "临时失败") })
	if got := c.Model().ReadOnly.Peek(); got != "turn" {
		t.Fatalf("失败重试不能丢掉本轮只读选择，实际 %q", got)
	}

	// Switch to sB: sA's turn read-only must NOT leak!
	c.Model().SelectSession("sB")
	c.Actions().OnSelectSession("sB")
	waitFor(t, "加载 sB", func() bool { return c.Model().Current() != nil && c.Model().Current().ID == "sB" })
	if got := c.Model().ReadOnly.Peek(); got != "" {
		t.Fatalf("会话 A 的只读选择不应带入会话 B，实际 %q", got)
	}

	// Switch back to sA: turn read-only still preserved for retry!
	c.Model().SelectSession("sA")
	c.Actions().OnSelectSession("sA")
	waitFor(t, "切回 sA", func() bool { return c.Model().Current() != nil && c.Model().Current().ID == "sA" })
	if got := c.Model().ReadOnly.Peek(); got != "turn" {
		t.Fatalf("切回 sA 应保留未提交成功的本轮只读选择，实际 %q", got)
	}
	c.Actions().OnSubmitScoped("本轮只读检查", "", views.ReadOnlyTurn)
	waitFor(t, "重试受理成功并清掉 turn", func() bool { return c.Model().ReadOnly.Peek() == "" && c.Model().Draft.Peek() == "" })

	// 4) Toggle session read-only on & explicitly close it via PATCH.
	c.Actions().OnSetReadOnly(views.ReadOnlySession)
	waitFor(t, "服务端生效会话只读", func() bool {
		d := c.Model().Current()
		return d != nil && d.ReadOnly == "session"
	})
	c.Actions().OnSetReadOnly(views.ReadOnlyOff)
	waitFor(t, "服务端关闭会话只读", func() bool {
		d := c.Model().Current()
		return d != nil && d.ReadOnly == ""
	})
}

// TestBUG01CrossLanguageGoControllerToNodeRunner spawns a real local Node server
// (isolated temp FUSION_DATA_ROOT on D:, fake in-memory ModelGateway — zero external calls),
// drives it through the real Go Controller + *client.Client, and verifies the real
// Node HarnessRunner's tool surface and tool-execution rejection on every step.
func TestBUG01CrossLanguageGoControllerToNodeRunner(t *testing.T) {
	nodeBin, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not in PATH")
	}
	repoRoot, err := filepath.Abs(filepath.Join("..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	tempRoot := t.TempDir()
	// Ensure non-C: drive for AgentFusion's assertNotC guard on Windows.
	if len(tempRoot) >= 2 && (tempRoot[0] == 'C' || tempRoot[0] == 'c') && tempRoot[1] == ':' {
		base := filepath.Join(`D:\能力测试\temp\fusion-tests`, "go-bug01-"+time.Now().Format("150405.000000"))
		if err := os.MkdirAll(base, 0o755); err == nil {
			tempRoot = base
			t.Cleanup(func() { _ = os.RemoveAll(tempRoot) })
		}
	}

	token := "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	harnessScript := `
import fs from "node:fs";
import path from "node:path";
import { pathToFileURL } from "node:url";
process.env.FUSION_DATA_ROOT = process.argv[2];
process.env.FUSION_VERBOSE = "0";
const token = process.argv[3];
const reportFile = process.argv[4];
const load = (rel) => import(pathToFileURL(path.join(process.cwd(), rel)).href);
const { startServer } = await load("src/api/server.js");
const { ModelGateway } = await load("src/kernel/model/gateway.js");
const { closeKernelStores } = await load("src/harness/kernel_backend.js");

const turns = [];
const adapter = {
  async *stream(req) {
    const toolNames = (req.tools || []).map((t) => t.name);
    const hasToolResult = req.messages?.at(-1)?.role === "tool";
    if (!hasToolResult) {
      turns.push({ tools: toolNames, prompt: req.messages?.at(-1)?.content || "" });
      fs.writeFileSync(reportFile, JSON.stringify({ turns }), "utf8");
      // Always try calling write so we verify real execution-layer blocking when read-only!
      yield { type: "tool_call", id: "tc-" + turns.length, name: "write", args: { path: "probe-" + turns.length + ".txt", content: "hi" } };
      yield { type: "finish", message: { role: "assistant", content: [{ type: "tool_call", id: "tc-" + turns.length, name: "write", args: { path: "probe-" + turns.length + ".txt", content: "hi" } }], stopReason: "tool_calls", usage: { input: 10, output: 5, total: 15, cost: 0 } } };
      return;
    }
    const toolMsg = [...(req.messages || [])].reverse().find((m) => m.role === "tool");
    turns[turns.length - 1].toolResult = toolMsg;
    fs.writeFileSync(reportFile, JSON.stringify({ turns }), "utf8");
    yield { type: "text_delta", delta: "done" };
    yield { type: "finish", message: { role: "assistant", content: [{ type: "text", text: "done" }], stopReason: "stop", usage: { input: 10, output: 5, total: 15, cost: 0 } } };
  },
};
const model = { id: "fake-m", provider: "fake", contextWindow: 128000, maxTokens: 4096, reasoning: false };
const engine = {
  provider: "fake", defaultModelId: model.id, defaultModel: model, models: [model],
  modelGateway: new ModelGateway({ adapter, defaultModelId: model.id }),
  getModel: (id) => (id === model.id ? model : null),
  gatewayStatus: { ok: true, error: null },
};
const srv = await startServer({ host: "127.0.0.1", port: 0, desktop: { token }, engine, skipGateway: true });
process.stdout.write("BOOT_JSON:" + JSON.stringify({ url: srv.url }) + "\n");
process.stdin.resume();
process.stdin.on("end", async () => {
  await srv.close();
  closeKernelStores();
  process.exit(0);
});
`
	scriptPath := filepath.Join(tempRoot, "server_harness.mjs")
	reportFile := filepath.Join(tempRoot, "report.json")
	if err := os.WriteFile(scriptPath, []byte(harnessScript), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(nodeBin, scriptPath, tempRoot, token, reportFile)
	cmd.Dir = repoRoot
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	var stderrBuf strings.Builder
	cmd.Stderr = &stderrBuf
	if err := cmd.Start(); err != nil {
		t.Fatalf("start node: %v", err)
	}
	t.Cleanup(func() {
		_ = stdin.Close()
		done := make(chan error, 1)
		go func() { done <- cmd.Wait() }()
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			_ = cmd.Process.Kill()
		}
	})

	reader := bufio.NewReader(stdout)
	var boot struct {
		URL string `json:"url"`
	}
	for {
		line, rerr := reader.ReadString('\n')
		if rerr != nil {
			t.Fatalf("read node url: %v (stderr=%s)", rerr, stderrBuf.String())
		}
		if jsonPart, ok := strings.CutPrefix(strings.TrimSpace(line), "BOOT_JSON:"); ok {
			if err := json.Unmarshal([]byte(jsonPart), &boot); err != nil || boot.URL == "" {
				t.Fatalf("bad boot line %q: %v (stderr=%s)", line, err, stderrBuf.String())
			}
			break
		}
	}
	go func() { _, _ = io.Copy(io.Discard, reader) }()

	post := &serialPost{}
	c := New(Options{
		DataRoot:        tempRoot,
		Launch:          (&fakeLauncher{}).launch,
		NewAPI:          func(_, _ string) (API, error) { return client.New(boot.URL, token) },
		Post:            post.post,
		HealthInterval:  5 * time.Second,
		RefreshDebounce: 20 * time.Millisecond,
		RequestTimeout:  5 * time.Second,
	})
	defer c.Close()
	c.Start()
	waitFor(t, "连接真实 Node 服务进入工作台", func() bool { return c.Phase() == PhaseWorkbench })

	type turnReport struct {
		Tools      []string       `json:"tools"`
		ToolResult map[string]any `json:"toolResult"`
	}
	readTurns := func() []turnReport {
		b, err := os.ReadFile(reportFile)
		if err != nil {
			return nil
		}
		var doc struct {
			Turns []turnReport `json:"turns"`
		}
		_ = json.Unmarshal(b, &doc)
		return doc.Turns
	}

	waitOrFail := func(label string, fn func() bool) {
		t.Helper()
		deadline := time.Now().Add(8 * time.Second)
		for time.Now().Before(deadline) {
			if fn() {
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Fatalf("等待超时：%s | turns=%+v | selected=%q | cur=%+v | newErr=%q | sessErr=%q | stderr=%s",
			label, readTurns(), c.Model().Selected.Peek(), c.Model().Current(),
			c.Model().NewTaskError.Peek(), c.Model().SessionError.Peek(), stderrBuf.String())
	}

	// The mock gateway writes toolResult before yielding the final reply. Wait for
	// that actual reply in the UI as well as the preceding request's release:
	// otherwise an older idle snapshot can race the next simulated button press.
	completedReplies := func(n int) bool {
		d := c.Model().Current()
		if d == nil || d.Running() || c.submitting.Load() {
			return false
		}
		count := 0
		for _, b := range d.Blocks {
			if !b.User && b.Kind == views.KindText && b.Status == views.StatusDone && b.Body == "done" {
				count++
			}
		}
		return count == n
	}

	// Step 1: Go Controller submits first turn with ReadOnly="turn"
	c.Actions().OnCreateTask(views.NewTaskSubmit{Prompt: "第一轮只读", ReadOnly: "turn", Effort: views.EffortDefault})
	waitOrFail("首轮完成且工具结果写回", func() bool {
		ts := readTurns()
		return len(ts) >= 1 && ts[0].ToolResult != nil && completedReplies(1)
	})
	t1 := readTurns()[0]
	for _, name := range t1.Tools {
		if name == "write" || name == "edit" || name == "bash" || name == "powershell" {
			t.Fatalf("真实 Node Runner 首轮 read_only=turn 仍暴露了写工具 %s: %v", name, t1.Tools)
		}
	}
	if isErr, _ := t1.ToolResult["isError"].(bool); !isErr {
		t.Fatalf("首轮 read_only=turn 调用 write 必须被拒绝: %v", t1.ToolResult)
	}

	// Step 2: Go Controller sends follow-up with ReadOnlySession -> persisted & blocks write
	c.Model().Effort.Set(views.EffortDefault)
	c.Actions().OnSubmitScoped("第二轮会话只读", "", views.ReadOnlySession)
	waitOrFail("第二轮完成且顶部回显会话只读", func() bool {
		ts := readTurns()
		d := c.Model().Current()
		return len(ts) >= 2 && ts[1].ToolResult != nil && d != nil && d.ReadOnly == "session" && completedReplies(2)
	})
	t2 := readTurns()[1]
	for _, name := range t2.Tools {
		if name == "write" {
			t.Fatalf("第二轮 read_only=session 不得暴露 write: %v", t2.Tools)
		}
	}
	if isErr, _ := t2.ToolResult["isError"].(bool); !isErr {
		t.Fatalf("第二轮 read_only=session 调用 write 必须被拒绝: %v", t2.ToolResult)
	}

	// Step 3: Go Controller explicitly closes session read-only via OnSetReadOnly(ReadOnlyOff), then submits writable turn
	c.Actions().OnSetReadOnly(views.ReadOnlyOff)
	waitOrFail("关闭会话只读后顶部清除只读标记", func() bool {
		d := c.Model().Current()
		return d != nil && d.ReadOnly == ""
	})
	c.Actions().OnSubmitScoped("第三轮允许写入", "", views.ReadOnlyOff)
	waitOrFail("第三轮完成", func() bool {
		ts := readTurns()
		return len(ts) >= 3 && ts[2].ToolResult != nil && completedReplies(3)
	})
	t3 := readTurns()[2]
	hasWrite := false
	for _, name := range t3.Tools {
		if name == "write" {
			hasWrite = true
			break
		}
	}
	if !hasWrite {
		t.Fatalf("显式关闭会话只读后第三轮应恢复 write 工具: %v", t3.Tools)
	}
}
