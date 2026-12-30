package app

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"agentfusion/native/internal/client"
	"agentfusion/native/internal/views"
)

type w3Fake struct {
	token string
	srv   *httptest.Server

	mu              sync.Mutex
	reqs            []fakeReq
	settings        map[string]any
	models          []map[string]any
	approvalMode    string
	failSettingsPUT string
	failApprovalPUT bool
	failCreateOnce  bool
	failDelete      bool
	failRename      bool
	createStatus    int
	sessionDeleted  bool
	sessionTitle    string
	sessionState    string
	acceptConflict  bool
	abortReturned   bool
	decideConflict  bool
	auditFetches    int
	updateFetches   int
}

func newW3Fake(t *testing.T) *w3Fake {
	t.Helper()
	f := &w3Fake{
		token: "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
		settings: map[string]any{
			"model":                  "gpt-x",
			"provider":               "openai",
			"gateway_url":            "https://api.openai.com/v1",
			"api_key_configured":     false,
			"credential_persistence": "none",
			"version":                "0.4.0",
			"kernel":                 "AgentFusion",
			"kernel_version":         "0.4.0",
			"data_root":              `D:\AgentFusion`,
			"workspace_root":         `D:\AgentFusion\workspace`,
		},
		models: []map[string]any{
			{"id": "gpt-x", "name": "GPT X", "source": "catalog"},
		},
		approvalMode:  "smart",
		createStatus:  http.StatusCreated,
		sessionTitle:  "现有任务",
		sessionState:  "ready",
		abortReturned: true,
	}
	f.srv = httptest.NewServer(f)
	t.Cleanup(f.srv.Close)
	return f
}

func (f *w3Fake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "Bearer "+f.token {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":"unauthorized"}`))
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

	f.mu.Lock()
	defer f.mu.Unlock()
	f.reqs = append(f.reqs, fakeReq{Method: r.Method, Path: r.URL.Path, Body: string(raw)})

	writeJSON := func(status int, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(v)
	}

	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/api/health":
		writeJSON(http.StatusOK, map[string]any{
			"status":         "ok",
			"version":        "0.4.0",
			"kernel":         "AgentFusion",
			"kernel_version": "0.4.0",
			"model":          f.settings["model"],
			"data_root":      f.settings["data_root"],
			"workspace_root": f.settings["workspace_root"],
			"gateway":        map[string]any{"ok": true, "url": f.settings["gateway_url"], "models": len(f.models)},
			"wiring":         map[string]any{"harness": true, "approval": true},
		})
	case r.Method == http.MethodGet && r.URL.Path == "/api/presets":
		writeJSON(http.StatusOK, map[string]any{
			"default_preset": "collaborate",
			"presets": []map[string]any{
				{"key": "collaborate", "label": "协作执行", "tagline": "通用任务", "description": "通用描述"},
				{"key": "document", "label": "文档交付", "tagline": "文档任务", "description": "文档描述"},
				{"key": "research", "label": "深度调研", "tagline": "调研任务", "description": "调研描述", "read_only": true},
			},
		})
	case r.Method == http.MethodGet && r.URL.Path == "/api/projects":
		writeJSON(http.StatusOK, map[string]any{
			"projects": []map[string]any{
				{"id": "p1", "name": "核心项目", "root_path": `D:\work\core`, "active": true},
			},
			"active_project_id": "p1",
		})
	case r.Method == http.MethodGet && r.URL.Path == "/api/settings":
		writeJSON(http.StatusOK, f.settings)
	case r.Method == http.MethodPut && r.URL.Path == "/api/settings":
		if f.failSettingsPUT != "" {
			writeJSON(http.StatusBadRequest, map[string]any{"error": f.failSettingsPUT})
			return
		}
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		if v, ok := body["provider"].(string); ok {
			f.settings["provider"] = v
		}
		if v, ok := body["gateway_url"].(string); ok {
			f.settings["gateway_url"] = v
		}
		if v, ok := body["model"].(string); ok {
			f.settings["model"] = v
		}
		if rawKey, hasKey := body["api_key"]; hasKey {
			if ks, _ := rawKey.(string); ks == "" {
				f.settings["api_key_configured"] = false
				f.settings["credential_persistence"] = "none"
			} else {
				f.settings["api_key_configured"] = true
				f.settings["credential_persistence"] = "os"
			}
		}
		writeJSON(http.StatusOK, f.settings)
	case (r.Method == http.MethodGet && r.URL.Path == "/api/models") ||
		(r.Method == http.MethodPost && r.URL.Path == "/api/models/refresh"):
		if r.Method == http.MethodPost {
			f.models = []map[string]any{
				{"id": "gpt-x", "name": "GPT X", "source": "catalog"},
				{"id": "gpt-y", "name": "GPT Y", "source": "catalog"},
			}
		}
		writeJSON(http.StatusOK, map[string]any{
			"object":        "list",
			"data":          f.models,
			"current_model": f.settings["model"],
			"provider":      f.settings["provider"],
			"gateway_url":   f.settings["gateway_url"],
			"gateway_ok":    true,
		})
	case r.Method == http.MethodPost && r.URL.Path == "/api/models/verify":
		var body map[string]string
		_ = json.Unmarshal(raw, &body)
		writeJSON(http.StatusOK, map[string]any{
			"ok":      true,
			"model":   body["model"],
			"message": "该模型已通过一次实际对话请求。",
		})
	case r.Method == http.MethodGet && r.URL.Path == "/api/approval/mode":
		writeJSON(http.StatusOK, map[string]any{"mode": f.approvalMode})
	case r.Method == http.MethodPut && r.URL.Path == "/api/approval/mode":
		if f.failApprovalPUT {
			writeJSON(http.StatusBadRequest, map[string]any{"ok": false, "error": "未知审批模式"})
			return
		}
		var body map[string]string
		_ = json.Unmarshal(raw, &body)
		f.approvalMode = body["mode"]
		writeJSON(http.StatusOK, map[string]any{"ok": true, "mode": f.approvalMode})
	case r.Method == http.MethodGet && r.URL.Path == "/api/approvals":
		writeJSON(http.StatusOK, map[string]any{"approvals": []any{}, "mode": f.approvalMode})
	case r.Method == http.MethodGet && r.URL.Path == "/api/approvals/audit":
		f.auditFetches++
		writeJSON(http.StatusOK, map[string]any{"audit": []map[string]any{{"id": "ap-1", "decision": "deny"}}})
	case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/api/approvals/"):
		if f.decideConflict {
			writeJSON(http.StatusConflict, map[string]any{"ok": false, "error": "already_resolved"})
			return
		}
		writeJSON(http.StatusOK, map[string]any{"ok": true})
	case r.Method == http.MethodGet && r.URL.Path == "/api/update/status":
		f.updateFetches++
		latest := "0.5.0"
		writeJSON(http.StatusOK, map[string]any{
			"status":          "available",
			"current_version": "0.4.0",
			"latest_version":  latest,
			"release_url":     "https://github.com/zhutmg00-eng/AgentFusion/releases/tag/v0.5.0",
			"stale":           false,
		})
	case r.Method == http.MethodGet && r.URL.Path == "/api/sessions":
		var list []map[string]any
		if !f.sessionDeleted {
			list = append(list, map[string]any{
				"session_id": "s1", "id": "s1", "title": f.sessionTitle,
				"state": f.sessionState, "busy": f.sessionState == "running",
				"updated_at": "2026-12-29T10:00:00.000Z",
			})
		}
		writeJSON(http.StatusOK, map[string]any{"sessions": list, "active_project_id": "p1"})
	case r.Method == http.MethodPost && r.URL.Path == "/api/sessions":
		if f.failCreateOnce {
			f.failCreateOnce = false
			writeJSON(http.StatusInternalServerError, map[string]any{"error": "临时服务错误"})
			return
		}
		writeJSON(f.createStatus, map[string]any{
			"session_id": "s-new", "id": "s-new", "title": "新建的任务",
			"preset": "document", "preset_label": "文档交付", "state": "queued",
			"updated_at": "2026-12-29T11:00:00.000Z", "messages": []any{},
		})
	case r.Method == http.MethodDelete && r.URL.Path == "/api/sessions/s1":
		if f.failDelete {
			writeJSON(http.StatusInternalServerError, map[string]any{"error": "删除落盘失败"})
			return
		}
		f.sessionDeleted = true
		writeJSON(http.StatusOK, map[string]any{"ok": true, "session_id": "s1"})
	case r.Method == http.MethodPatch && r.URL.Path == "/api/sessions/s1":
		if f.failRename {
			writeJSON(http.StatusBadRequest, map[string]any{"error": "标题无效"})
			return
		}
		var body map[string]string
		_ = json.Unmarshal(raw, &body)
		f.sessionTitle = body["title"]
		writeJSON(http.StatusOK, map[string]any{
			"session_id": "s1", "id": "s1", "title": f.sessionTitle,
			"state": f.sessionState, "messages": []any{},
		})
	case r.Method == http.MethodPost && r.URL.Path == "/api/sessions/s1/abort":
		writeJSON(http.StatusOK, map[string]any{"ok": true, "session_id": "s1", "aborted": f.abortReturned})
	case r.Method == http.MethodPost && r.URL.Path == "/api/sessions/s1/accept":
		if f.acceptConflict {
			writeJSON(http.StatusConflict, map[string]any{"error": "任务尚未完成，不能验收"})
			return
		}
		f.sessionState = "accepted"
		writeJSON(http.StatusOK, map[string]any{
			"session_id": "s1", "id": "s1", "title": f.sessionTitle,
			"state": "accepted", "messages": []any{},
		})
	case strings.HasPrefix(r.URL.Path, "/api/sessions/"):
		if strings.HasSuffix(r.URL.Path, "/context") {
			writeJSON(http.StatusOK, map[string]any{"session_id": "s1", "source": "unavailable", "members": []any{}})
			return
		}
		id := strings.TrimPrefix(r.URL.Path, "/api/sessions/")
		writeJSON(http.StatusOK, map[string]any{
			"session_id": id, "id": id, "title": f.sessionTitle,
			"state": f.sessionState, "busy": f.sessionState == "running",
			"messages": []any{},
		})
	default:
		writeJSON(http.StatusNotFound, map[string]any{"error": "not found"})
	}
}

func (f *w3Fake) reqsBy(method, path string) []fakeReq {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []fakeReq
	for _, r := range f.reqs {
		if r.Method == method && r.Path == path {
			out = append(out, r)
		}
	}
	return out
}

func newW3Controller(t *testing.T, f *w3Fake, pickFiles func() ([]string, error)) *Controller {
	t.Helper()
	l := &fakeLauncher{}
	post := &serialPost{}
	c := New(Options{
		DataRoot:        `D:\AgentFusion`,
		Launch:          l.launch,
		NewAPI:          func(_, _ string) (API, error) { return client.New(f.srv.URL, f.token) },
		Post:            post.post,
		PickFiles:       pickFiles,
		HealthInterval:  5 * time.Second,
		RefreshDebounce: 5 * time.Millisecond,
		RequestTimeout:  2 * time.Second,
	})
	t.Cleanup(c.Close)
	c.Start()
	waitFor(t, "进入工作台", func() bool { return c.Phase() == PhaseWorkbench })
	return c
}

func TestControllerSettingsFlow(t *testing.T) {
	f := newW3Fake(t)
	c := newW3Controller(t, f, nil)

	// 1) Open settings: loads settings/models/approval/health, never auto-fetches update.
	c.Actions().OnOpenSettings()
	waitFor(t, "设置加载完成", func() bool {
		st := c.Model().Settings.Peek()
		return !st.Loading && st.Provider == "openai" && st.ApprovalMode == "smart" && len(st.Wiring) == 2
	})
	f.mu.Lock()
	updCount := f.updateFetches
	f.mu.Unlock()
	if updCount != 0 {
		t.Fatalf("打开设置不应自动请求 /api/update/status: %d", updCount)
	}

	// 2) Save API key -> OS persistence & clears write-only input.
	secret := "sk-w3-test-secret-001"
	c.Model().SettingsAPIKey.Set(secret)
	c.Actions().OnSaveConnection("openai", "https://api.openai.com/v1", &secret)
	waitFor(t, "密钥保存成功", func() bool {
		st := c.Model().Settings.Peek()
		return !st.Saving && st.APIKeyConfigured && st.CredentialPersistence == "os"
	})
	if c.Model().SettingsAPIKey.Peek() != "" {
		t.Fatal("保存成功后应清空只写 API Key 输入框")
	}

	// 3) Save failure -> shows error inline & preserves input (never clears).
	f.mu.Lock()
	f.failSettingsPUT = "网关地址必须使用 HTTPS"
	f.mu.Unlock()
	badKey := "sk-retain-on-error"
	c.Model().SettingsAPIKey.Set(badKey)
	c.Actions().OnSaveConnection("custom", "http://evil.example/v1", &badKey)
	waitFor(t, "保存失败错误提示", func() bool {
		st := c.Model().Settings.Peek()
		return !st.Saving && strings.Contains(st.ModelError, "HTTPS")
	})
	if c.Model().SettingsAPIKey.Peek() != badKey {
		t.Fatal("保存失败时不应清空输入")
	}

	// 4) Clear key -> sends explicit empty api_key.
	f.mu.Lock()
	f.failSettingsPUT = ""
	f.mu.Unlock()
	empty := ""
	c.Actions().OnSaveConnection("openai", "https://api.openai.com/v1", &empty)
	waitFor(t, "清除密钥成功", func() bool {
		st := c.Model().Settings.Peek()
		return !st.Saving && !st.APIKeyConfigured && st.CredentialPersistence == "none"
	})

	// 5) Refresh models + Verify manual model + Select model.
	c.Actions().OnRefreshModels()
	waitFor(t, "刷新模型目录", func() bool { return len(c.Model().Settings.Peek().Models) == 2 })
	c.Actions().OnVerifyModel("custom-m1")
	waitFor(t, "验证手动模型", func() bool {
		st := c.Model().Settings.Peek()
		return st.VerifyDone && st.VerifyOK && st.VerifyModelID == "custom-m1"
	})
	c.Actions().OnSelectModel("gpt-y")
	waitFor(t, "切换默认模型", func() bool { return c.Model().Settings.Peek().Model == "gpt-y" })

	// 6) Approval mode switch + error does not fake switch.
	c.Actions().OnSetApprovalMode("ask")
	waitFor(t, "切换审批模式", func() bool { return c.Model().Settings.Peek().ApprovalMode == "ask" })
	f.mu.Lock()
	f.failApprovalPUT = true
	f.mu.Unlock()
	c.Actions().OnSetApprovalMode("bad")
	waitFor(t, "审批模式错误", func() bool { return c.Model().Settings.Peek().ApprovalError != "" })
	if c.Model().Settings.Peek().ApprovalMode != "ask" {
		t.Fatal("审批模式失败不应假装切换成功")
	}

	// 7) Explicit update check.
	c.Actions().OnCheckUpdate()
	waitFor(t, "显式检查更新", func() bool {
		st := c.Model().Settings.Peek()
		return st.UpdateChecked && st.UpdateStatus == "available" && st.LatestVersion == "0.5.0"
	})
}

func TestControllerNewTaskRequestIDReuseAndAttachments(t *testing.T) {
	f := newW3Fake(t)
	f.mu.Lock()
	f.failCreateOnce = true
	f.createStatus = http.StatusOK // Verify 200 (idempotent match) also opens session!
	f.mu.Unlock()

	tmp := t.TempDir()
	goodFile := filepath.Join(tmp, "notes.md")
	badFile := filepath.Join(tmp, "bad.exe")
	if err := os.WriteFile(goodFile, []byte("# 资料内容"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(badFile, []byte("exe"), 0o644); err != nil {
		t.Fatal(err)
	}

	c := newW3Controller(t, f, func() ([]string, error) {
		return []string{goodFile, badFile}, nil
	})

	// Pick attachments: valid file added, invalid file reported inline (never silent).
	c.Actions().OnPickAttachments()
	waitFor(t, "资料校验结果", func() bool {
		return len(c.Model().NewTaskInputs.Peek()) == 1 && strings.Contains(c.Model().NewTaskError.Peek(), "不支持的资料格式")
	})

	// Submit fails once -> keeps draft/inputs/error; retry reuses EXACT same request_id.
	req := views.NewTaskSubmit{
		Prompt:    "整理发布材料",
		Markdown:  strings.Repeat("原文\n", 2000),
		Preset:    "document",
		ProjectID: "", // explicit unbind -> null
		Title:     "发布材料",
		Effort:    views.EffortHigh,
		Inputs:    c.Model().NewTaskInputs.Peek(),
	}
	c.Model().SetDraft(req.Prompt)
	c.Model().Markdown.Set(req.Markdown)
	c.Actions().OnCreateTask(req)
	waitFor(t, "首次提交失败", func() bool {
		return !c.Model().NewTaskSubmitting.Peek() && strings.Contains(c.Model().NewTaskError.Peek(), "临时服务错误")
	})
	if c.Model().Draft.Peek() != "整理发布材料" || c.Model().Markdown.Peek() != req.Markdown {
		t.Fatal("提交失败时不应清空草稿")
	}

	// Retry same immutable payload -> must reuse request_id!
	c.Actions().OnCreateTask(req)
	waitFor(t, "重试成功并打开会话", func() bool {
		return c.Model().Selected.Peek() == "s-new" && c.Model().Draft.Peek() == ""
	})

	posts := f.reqsBy(http.MethodPost, "/api/sessions")
	if len(posts) != 2 {
		t.Fatalf("应发送 2 次 POST /api/sessions，实际 %d", len(posts))
	}
	var p1, p2 map[string]any
	_ = json.Unmarshal([]byte(posts[0].Body), &p1)
	_ = json.Unmarshal([]byte(posts[1].Body), &p2)
	id1, _ := p1["request_id"].(string)
	id2, _ := p2["request_id"].(string)
	if p1["markdown_input"] != req.Markdown || p2["markdown_input"] != req.Markdown || c.Model().Markdown.Peek() != "" {
		t.Fatal("长文本重试未保留原文或成功后未清空")
	}
	if len(id1) != 32 || id1 != id2 {
		t.Fatalf("同一不可变新任务重试必须复用 request_id: first=%q second=%q", id1, id2)
	}
	if p2["preset"] != "document" || p2["title"] != "发布材料" || p2["thinking_level"] != "high" {
		t.Fatalf("请求体字段不对: %v", p2)
	}
	// Empty project -> explicit JSON null.
	if v, has := p2["project_id"]; !has || v != nil {
		t.Fatalf("未绑定项目应显式发送 project_id:null: %s", posts[1].Body)
	}
	if inputs, _ := p2["inputs"].([]any); len(inputs) != 1 {
		t.Fatalf("资料未发送: %v", p2["inputs"])
	}
}

func TestControllerDeleteRenameApprovalAuditAndExitGuard(t *testing.T) {
	f := newW3Fake(t)
	c := newW3Controller(t, f, nil)

	c.Model().SelectSession("s1")
	c.Actions().OnSelectSession("s1")
	waitFor(t, "加载 s1", func() bool { return c.Model().Current() != nil })

	// 1) Exit guard when session is ready (not active): direct exit, no confirm needed.
	confirmCalls := 0
	if c.HasActiveTasks() {
		t.Fatal("ready 状态且无审批时不应视为运行中任务")
	}
	if !ShouldConfirmExit(c.HasActiveTasks(), func() bool { confirmCalls++; return false }) {
		t.Fatal("无活动任务应直接允许退出")
	}
	if confirmCalls != 0 {
		t.Fatalf("无活动任务不应调用确认弹层: %d", confirmCalls)
	}

	// Mark session running -> exit guard requires confirmation.
	f.mu.Lock()
	f.sessionState = "running"
	f.mu.Unlock()
	c.Actions().OnRefresh()
	waitFor(t, "刷新为运行中", func() bool { return c.HasActiveTasks() })
	if ShouldConfirmExit(c.HasActiveTasks(), func() bool { confirmCalls++; return false }) {
		t.Fatal("用户取消时不应允许退出")
	}
	if !ShouldConfirmExit(c.HasActiveTasks(), func() bool { confirmCalls++; return true }) {
		t.Fatal("用户确认后应允许退出")
	}
	if confirmCalls != 2 {
		t.Fatalf("确认回调应调用 2 次: %d", confirmCalls)
	}

	// 2) Approval 409 refreshes audit too and never replays.
	f.mu.Lock()
	f.decideConflict = true
	f.mu.Unlock()
	c.Actions().OnApproval("ap-conflict", views.DecideApproveOnce)
	waitFor(t, "审批冲突后刷新审计", func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		return f.auditFetches >= 1
	})

	// 3) Rename failure keeps old title; rename success updates title.
	f.mu.Lock()
	f.failRename = true
	f.mu.Unlock()
	c.Actions().OnRenameSession("s1", "新标题")
	waitFor(t, "重命名失败提示", func() bool { return strings.Contains(c.Model().SessionError.Peek(), "标题无效") })
	f.mu.Lock()
	f.failRename = false
	f.mu.Unlock()
	c.Actions().OnRenameSession("s1", "最终标题")
	waitFor(t, "重命名生效", func() bool { return c.Model().Current() != nil && c.Model().Current().Title == "最终标题" })

	// 4) Accept 409 shows inline error; accept 200 updates state to accepted.
	f.mu.Lock()
	f.acceptConflict = true
	f.mu.Unlock()
	c.Actions().OnAccept()
	waitFor(t, "验收冲突报错", func() bool { return strings.Contains(c.Model().SessionError.Peek(), "尚未完成") })
	f.mu.Lock()
	f.acceptConflict = false
	f.mu.Unlock()
	c.Actions().OnAccept()
	waitFor(t, "验收成功", func() bool { return c.Model().Current() != nil && c.Model().Current().State == views.StateAccepted })

	// 5) Delete failure keeps session; delete success removes session & switches to empty.
	f.mu.Lock()
	f.failDelete = true
	f.mu.Unlock()
	c.Actions().OnDeleteSession("s1")
	waitFor(t, "删除失败保留会话", func() bool { return strings.Contains(c.Model().SessionError.Peek(), "删除落盘失败") })
	if c.Model().Selected.Peek() != "s1" {
		t.Fatal("删除失败不应切走会话")
	}

	f.mu.Lock()
	f.failDelete = false
	f.mu.Unlock()
	c.Actions().OnDeleteSession("s1")
	waitFor(t, "删除成功切回空态", func() bool {
		return c.Model().Selected.Peek() == "" && len(c.Model().Sessions.Peek()) == 0
	})
}
