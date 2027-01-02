package sessionflow

import (
	"context"
	"encoding/json"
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

func TestParseVerifierVerdictCases(t *testing.T) {
	cases := []struct {
		name   string
		in     string
		wantV  string
		wantOK bool
	}{
		{"plain_pass", `{"verdict":"pass","reason":"全部核对一致"}`, "pass", true},
		{"plain_fail", `{"verdict":"fail","reason":"缺少第3章"}`, "fail", true},
		{"fenced_json", "以下是核对结论：\n```json\n{\"verdict\": \"PASS\", \"reason\": \"文件与内容完整\"}\n```", "pass", true},
		{"fenced_plain", "```\n{\"verdict\":\"fail\",\"reason\":\"公式错误\"}\n```", "fail", true},
		{"prose_trailing_json", "我逐一检查了产物，结论如下：{\"verdict\":\"pass\",\"reason\":\"检查通过\"} 谢谢。", "pass", true},
		{"empty_reason", `{"verdict":"pass","reason":"   "}`, "", false},
		{"bad_verdict", `{"verdict":"maybe","reason":"不确定"}`, "", false},
		{"not_json", "看起来没问题，通过！", "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			v, r, ok := parseVerifierVerdict(tc.in)
			if ok != tc.wantOK || v != tc.wantV {
				t.Fatalf("parseVerifierVerdict(%q) = (%q, %q, %v), want (%q, _, %v)", tc.in, v, r, ok, tc.wantV, tc.wantOK)
			}
			if ok && strings.TrimSpace(r) == "" {
				t.Fatalf("expected non-empty reason for %s", tc.name)
			}
		})
	}
}

func TestSwarmOrchestratorPromptWorkerReadSkillLiveEventsAndFencedVerifier(t *testing.T) {
	work := t.TempDir()
	if err := os.WriteFile(filepath.Join(work, "ch1.pdf"), tinyPDF(t, "Statistics Chapter 1"), 0o644); err != nil {
		t.Fatal(err)
	}

	var (
		sawOrchestratorPrompt atomic.Bool
		sawConflictingPrompt  atomic.Bool
		sawCoordForbiddenTool atomic.Bool
		sawScoutReadDocument  atomic.Bool
		sawScoutReadSkill     atomic.Bool
		sawWorkerReadSkill    atomic.Bool
		sawWorkerGotGuide     atomic.Bool
		workerStep            atomic.Int32
	)

	gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/v1/models" {
			_, _ = io.WriteString(w, `{"data":[{"id":"swarm-e2e-model"}]}`)
			return
		}
		body, _ := io.ReadAll(r.Body)
		var q struct {
			Tools []struct {
				Function struct{ Name string }
			}
			Messages []struct {
				Role    string
				Content json.RawMessage
			}
		}
		if err := json.Unmarshal(body, &q); err != nil {
			t.Error(err)
			return
		}
		toolSet := map[string]bool{}
		for _, tl := range q.Tools {
			toolSet[tl.Function.Name] = true
		}
		var sysText string
		var toolResults []string
		for _, m := range q.Messages {
			var txt string
			if json.Unmarshal(m.Content, &txt) != nil {
				txt = string(m.Content)
			}
			switch m.Role {
			case "system":
				sysText += txt + "\n"
			case "tool":
				toolResults = append(toolResults, txt)
			}
		}
		replyCall := func(id, name string, args M) {
			raw, _ := json.Marshal(args)
			_ = json.NewEncoder(w).Encode(M{
				"id": "r-call", "model": "swarm-e2e-model",
				"choices": []any{M{
					"index": 0,
					"message": M{
						"role": "assistant", "content": nil,
						"tool_calls": []any{M{"id": id, "type": "function", "function": M{"name": name, "arguments": string(raw)}}},
					},
					"finish_reason": "tool_calls",
				}},
			})
		}
		replyText := func(txt string) {
			_ = json.NewEncoder(w).Encode(M{
				"id": "r-txt", "model": "swarm-e2e-model",
				"choices": []any{M{
					"index":         0,
					"message":       M{"role": "assistant", "content": txt},
					"finish_reason": "stop",
				}},
			})
		}

		// Coordinator turn
		if toolSet["swarm_add_worker"] {
			if strings.Contains(sysText, "Orchestrator") && strings.Contains(sysText, "总协调者") {
				sawOrchestratorPrompt.Store(true)
			}
			if strings.Contains(sysText, "用 write / edit 修改项目文件") {
				sawConflictingPrompt.Store(true)
			}
			for _, badTool := range []string{"write", "edit", "powershell", "bash", "task_file_save"} {
				if toolSet[badTool] {
					sawCoordForbiddenTool.Store(true)
				}
			}
			switch len(toolResults) {
			case 0:
				replyCall("c-1", "swarm_add_worker", M{"name": "scout1", "role": "scout", "brief": "只读检查 ch1.pdf"})
			case 1:
				replyCall("c-2", "swarm_add_worker", M{"name": "writer1", "role": "worker", "owns": []string{"notes.md"}, "brief": "先用 read_skill 读取 pdf 指南，再生成 notes.md"})
			case 2:
				replyCall("c-3", "swarm_add_worker", M{"name": "verifier1", "role": "verifier", "brief": "独立核对 writer1 的结果"})
			case 3:
				replyCall("c-4", "swarm_finish", M{"summary": "已完成调研、编写与独立验证"})
			default:
				replyText("Swarm 协作全部完成并已通过验证。")
			}
			return
		}

		fullReq := string(body)
		// Verifier child: returns Markdown-fenced uppercase PASS verdict with surrounding prose.
		if strings.Contains(fullReq, "verdict") {
			replyText("我已核对所有产出文件，结论如下：\n```json\n{\"verdict\": \"PASS\", \"reason\": \"notes.md 已生成且内容与 ch1.pdf 一致\"}\n```")
			return
		}
		// Scout child (read-only): verify it receives both read_document and read_skill.
		if !toolSet["write"] {
			if toolSet["read_document"] {
				sawScoutReadDocument.Store(true)
			}
			if toolSet["read_skill"] {
				sawScoutReadSkill.Store(true)
			}
			if len(toolResults) == 0 {
				replyCall("sc-1", "read_document", M{"path": "ch1.pdf"})
				return
			}
			replyText("已读取 ch1.pdf：" + toolResults[0])
			return
		}
		// Writable worker child: call read_skill("pdf") first, then write notes.md.
		if toolSet["read_skill"] {
			sawWorkerReadSkill.Store(true)
		}
		switch workerStep.Add(1) {
		case 1:
			replyCall("wk-1", "read_skill", M{"name": "pdf"})
		case 2:
			if len(toolResults) > 0 && strings.Contains(strings.ToLower(toolResults[0]), "pdf") {
				sawWorkerGotGuide.Store(true)
			}
			replyCall("wk-2", "write", M{"path": "notes.md", "content": "# 第一章复习要点\n已按 PDF 指南整理。"})
		default:
			replyText("已参考内置 PDF 指南并写入 notes.md。")
		}
	}))
	defer gw.Close()

	var (
		evMu          sync.Mutex
		swarmUpdates  int
		memberActSeen bool
	)
	publish := func(thread, topic, sender string, payload any, persistent bool) error {
		evMu.Lock()
		defer evMu.Unlock()
		if strings.HasSuffix(topic, ".swarm_updated") && persistent {
			swarmUpdates++
		}
		if strings.HasSuffix(topic, ".activity") && !persistent {
			if m, ok := payload.(M); ok {
				if tgt := s(m["target"]); strings.Contains(tgt, "@writer1") || strings.Contains(tgt, "@scout1") {
					memberActSeen = true
				}
			}
		}
		return nil
	}

	root := t.TempDir()
	srv, err := OpenDesktop(context.Background(), root, fakeVault{}, publish)
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()

	wire(t, srv, "PUT", "/api/settings", M{"provider": "custom", "gateway_url": gw.URL + "/v1", "api_key": "synthetic-key"}, 200)
	wire(t, srv, "POST", "/api/projects", M{"root_path": work}, 201)
	// Default assist mode: swarm_add_worker, write inside workspace, and swarm_finish pass by rule.
	created := wire(t, srv, "POST", "/api/sessions", M{"prompt": "/swarm 整理统计复习资料", "preset": "collaborate"}, 201)
	sid := s(created["id"])

	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		snap := wire(t, srv, "GET", "/api/sessions/"+sid, nil, 200)
		if snap["busy"] != true {
			if snap["error"] != nil {
				t.Fatalf("swarm turn failed: %v", snap["error"])
			}
			break
		}
		time.Sleep(15 * time.Millisecond)
	}

	if !sawOrchestratorPrompt.Load() {
		t.Fatal("coordinator did not receive explicit Orchestrator system prompt")
	}
	if sawConflictingPrompt.Load() {
		t.Fatal("coordinator received conflicting single-agent write/edit prompt")
	}
	if sawCoordForbiddenTool.Load() {
		t.Fatal("coordinator was unexpectedly offered a write/shell/delivery tool")
	}
	if !sawScoutReadDocument.Load() {
		t.Fatal("read-only scout did not receive read_document (contract.go intersection bug)")
	}
	if !sawScoutReadSkill.Load() {
		t.Fatal("read-only scout did not receive read_skill")
	}
	if !sawWorkerReadSkill.Load() || !sawWorkerGotGuide.Load() {
		t.Fatalf("swarm worker read_skill check failed: offered=%v gotGuide=%v", sawWorkerReadSkill.Load(), sawWorkerGotGuide.Load())
	}

	evMu.Lock()
	gotUpdates, gotMemberAct := swarmUpdates, memberActSeen
	evMu.Unlock()
	if gotUpdates < 5 {
		t.Fatalf("expected real-time swarm_updated SSE events during run, got %d", gotUpdates)
	}
	if !gotMemberAct {
		t.Fatal("expected live ephemeral activity events reporting subagent progress")
	}

	snap := wire(t, srv, "GET", "/api/sessions/"+sid, nil, 200)
	sw := o(snap["swarm"])
	if sw == nil {
		t.Fatal("missing swarm board in session snapshot")
	}
	if s(sw["status"]) != "done" {
		t.Fatalf("swarm status = %v, want done (stop_reason=%v)", sw["status"], sw["stop_reason"])
	}
	if s(sw["title"]) != "整理统计复习资料" {
		t.Fatalf("swarm title = %q, want %q", sw["title"], "整理统计复习资料")
	}
	// Verify round-trip mentions (worker/verifier -> coordinator) for Relationship Graph.
	posts, _ := sw["posts"].([]any)
	sawResultMention, sawVerdictMention := false, false
	for _, raw := range posts {
		p := o(raw)
		kind := s(p["kind"])
		mentions, _ := p["mentions"].([]any)
		for _, mm := range mentions {
			if s(mm) == "coordinator" {
				if kind == "result" {
					sawResultMention = true
				}
				if kind == "verdict" {
					sawVerdictMention = true
				}
			}
		}
	}
	if !sawResultMention || !sawVerdictMention {
		t.Fatalf("expected result & verdict posts to mention coordinator for graph edges: result=%v verdict=%v", sawResultMention, sawVerdictMention)
	}
	if _, err := os.Stat(filepath.Join(work, "notes.md")); err != nil {
		t.Fatalf("worker file notes.md not written: %v", err)
	}
}

func TestSwarmLongMarkdownPromptAllowed(t *testing.T) {
	gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/v1/models" {
			_, _ = io.WriteString(w, `{"data":[{"id":"m1"}]}`)
			return
		}
		_ = json.NewEncoder(w).Encode(M{
			"id": "r1", "model": "m1",
			"choices": []any{M{"index": 0, "message": M{"role": "assistant", "content": "ok"}, "finish_reason": "stop"}},
		})
	}))
	defer gw.Close()
	root := t.TempDir()
	srv, err := OpenDesktop(context.Background(), root, fakeVault{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	wire(t, srv, "PUT", "/api/settings", M{"provider": "custom", "gateway_url": gw.URL + "/v1", "api_key": "synthetic-key"}, 200)
	// Empty /swarm with no markdown is still rejected.
	wire(t, srv, "POST", "/api/sessions", M{"prompt": "/swarm"}, 400)
	// /swarm paired with long pasted markdown_input succeeds and initializes the board.
	created := wire(t, srv, "POST", "/api/sessions", M{"prompt": "/swarm", "markdown_input": "# 统计学五天复习方案\n详细内容..."}, 201)
	sw := o(created["swarm"])
	if sw == nil || s(sw["title"]) == "" || s(sw["objective"]) == "" {
		t.Fatalf("expected initialized board from markdown_input, got %v", created["swarm"])
	}
}
