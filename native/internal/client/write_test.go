package client

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
)

// record is one captured request of the fake service.
type record struct {
	Method string
	Path   string
	Auth   string
	Body   string
}

// fakeService records every request and replies with the scripted handler.
type fakeService struct {
	requests []record
	handler  func(w http.ResponseWriter, r *http.Request, body string)
}

func (f *fakeService) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	body := string(raw)
	f.requests = append(f.requests, record{
		Method: r.Method,
		Path:   r.URL.Path,
		Auth:   r.Header.Get("Authorization"),
		Body:   body,
	})
	if r.Header.Get("Authorization") != "Bearer test-token-0123456789" {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":"unauthorized"}`))
		return
	}
	f.handler(w, r, body)
}

func (f *fakeService) last(t *testing.T) record {
	t.Helper()
	if len(f.requests) == 0 {
		t.Fatal("没有收到任何请求")
	}
	return f.requests[len(f.requests)-1]
}

func newFake(t *testing.T, h func(w http.ResponseWriter, r *http.Request, body string)) (*Client, *fakeService) {
	t.Helper()
	f := &fakeService{handler: h}
	c, _ := newTestClient(t, f)
	return c, f
}

func writeJSON(w http.ResponseWriter, status int, body string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write([]byte(body))
}

func TestProjects(t *testing.T) {
	c, f := newFake(t, func(w http.ResponseWriter, r *http.Request, _ string) {
		writeJSON(w, 200, `{"projects":[{"id":"p1","name":"研发","root_path":"D:\\work","active":true,"exists":true,"git_branch":"main"}],"active_project_id":"p1"}`)
	})
	list, err := c.Projects(context.Background())
	if err != nil {
		t.Fatalf("Projects: %v", err)
	}
	if len(list.Projects) != 1 || list.Projects[0].RootPath != `D:\work` || !list.Projects[0].Active {
		t.Fatalf("项目列表不对: %+v", list.Projects)
	}
	if list.ActiveProjectID == nil || *list.ActiveProjectID != "p1" {
		t.Fatalf("active_project_id = %v", list.ActiveProjectID)
	}
	if got := f.last(t); got.Method != "GET" || got.Path != "/api/projects" || got.Auth == "" {
		t.Fatalf("请求不对: %+v", got)
	}
}

func TestCreateSession201And200BothReturnSnapshot(t *testing.T) {
	for _, status := range []int{201, 200} {
		c, f := newFake(t, func(w http.ResponseWriter, r *http.Request, _ string) {
			writeJSON(w, status, `{"session_id":"task-abc","id":"task-abc","title":"整理清单","state":"queued","preset":"document","preset_label":"文档交付"}`)
		})
		sess, err := c.CreateSession(context.Background(), CreateSessionRequest{
			Prompt:        "整理交付清单",
			Preset:        "document",
			ThinkingLevel: "high",
			RequestID:     "0123456789abcdef0123456789abcdef",
		})
		if err != nil {
			t.Fatalf("status %d: CreateSession: %v", status, err)
		}
		if sess.SessionID != "task-abc" || sess.Title != "整理清单" {
			t.Fatalf("status %d: 快照不对: %+v", status, sess)
		}
		got := f.last(t)
		if got.Method != "POST" || got.Path != "/api/sessions" {
			t.Fatalf("status %d: 请求不对: %+v", status, got)
		}
		var sent map[string]any
		if err := json.Unmarshal([]byte(got.Body), &sent); err != nil {
			t.Fatalf("status %d: 请求体不是 JSON: %v", status, err)
		}
		if sent["prompt"] != "整理交付清单" || sent["thinking_level"] != "high" || sent["preset"] != "document" {
			t.Fatalf("status %d: 请求体不对: %v", status, sent)
		}
		if sent["request_id"] != "0123456789abcdef0123456789abcdef" {
			t.Fatalf("status %d: request_id 没传: %v", status, sent)
		}
		// project_id 省略时服务端取当前项目，请求体里不应出现空值。
		if _, ok := sent["project_id"]; ok {
			t.Fatalf("status %d: 不该带 project_id: %v", status, sent)
		}
	}
}

func TestCreateSessionProjectRef(t *testing.T) {
	c, f := newFake(t, func(w http.ResponseWriter, r *http.Request, _ string) {
		writeJSON(w, 201, `{"session_id":"s1"}`)
	})
	bound := ProjectRef{Value: "p1"}
	if _, err := c.CreateSession(context.Background(), CreateSessionRequest{Prompt: "x", ProjectID: &bound}); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if body := f.last(t).Body; !strings.Contains(body, `"project_id":"p1"`) {
		t.Fatalf("绑定项目没写进请求体: %s", body)
	}
	unbind := ProjectRef{}
	if _, err := c.CreateSession(context.Background(), CreateSessionRequest{Prompt: "x", ProjectID: &unbind}); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if body := f.last(t).Body; !strings.Contains(body, `"project_id":null`) {
		t.Fatalf("解绑应显式传 null: %s", body)
	}
}

func TestSendMessage202And409(t *testing.T) {
	c, f := newFake(t, func(w http.ResponseWriter, r *http.Request, body string) {
		if strings.Contains(body, "忙") {
			writeJSON(w, 409, `{"error":"任务正在执行，请等当前回合结束"}`)
			return
		}
		writeJSON(w, 202, `{"status":"accepted","session_id":"s 1","message":{"seq":3,"speaker":"user","content":"继续"}}`)
	})
	res, err := c.SendMessage(context.Background(), "s 1", "继续", "", "low")
	if err != nil {
		t.Fatalf("SendMessage: %v", err)
	}
	if res.Status != "accepted" || res.SessionID != "s 1" {
		t.Fatalf("202 结果不对: %+v", res)
	}
	got := f.last(t)
	if got.Method != "POST" || got.Path != "/api/sessions/s 1/messages" {
		t.Fatalf("路径没做转义: %+v", got)
	}
	var sent map[string]any
	_ = json.Unmarshal([]byte(got.Body), &sent)
	if sent["content"] != "继续" || sent["thinking_level"] != "low" {
		t.Fatalf("请求体不对: %v", sent)
	}

	_, err = c.SendMessage(context.Background(), "s 1", "忙的时候发", "", "low")
	if err == nil {
		t.Fatal("409 应该是错误")
	}
	var ce *Error
	if !errors.As(err, &ce) || ce.Kind != KindConflict || !IsConflict(err) {
		t.Fatalf("409 应映射为 KindConflict，得到 %v", err)
	}
	if !strings.Contains(err.Error(), "409") {
		t.Fatalf("错误串缺少状态码: %v", err)
	}
}

func TestAbortSendsTurnID(t *testing.T) {
	c, f := newFake(t, func(w http.ResponseWriter, r *http.Request, _ string) {
		writeJSON(w, 200, `{"ok":true,"session_id":"s1","aborted":true}`)
	})
	res, err := c.Abort(context.Background(), "s1", "turn-7")
	if err != nil {
		t.Fatalf("Abort: %v", err)
	}
	if !res.OK || !res.Aborted {
		t.Fatalf("abort 结果不对: %+v", res)
	}
	got := f.last(t)
	if got.Path != "/api/sessions/s1/abort" || got.Method != "POST" {
		t.Fatalf("请求不对: %+v", got)
	}
	if !strings.Contains(got.Body, `"turn_id":"turn-7"`) {
		t.Fatalf("没有带 turn_id: %s", got.Body)
	}
	// 空回合：不写 turn_id 字段。
	if _, err := c.Abort(context.Background(), "s1", ""); err != nil {
		t.Fatalf("Abort: %v", err)
	}
	if body := f.last(t).Body; strings.Contains(body, "turn_id") {
		t.Fatalf("空回合不该带 turn_id: %s", body)
	}
	if _, err := c.Abort(context.Background(), "", "turn-7"); err == nil {
		t.Fatal("空会话 id 应报错")
	}
}

func TestAccept(t *testing.T) {
	c, f := newFake(t, func(w http.ResponseWriter, r *http.Request, _ string) {
		writeJSON(w, 200, `{"session_id":"s1","state":"accepted","title":"整理清单"}`)
	})
	sess, err := c.Accept(context.Background(), "s1")
	if err != nil {
		t.Fatalf("Accept: %v", err)
	}
	if sess.State != "accepted" {
		t.Fatalf("验收后的状态 = %q", sess.State)
	}
	if got := f.last(t); got.Method != "POST" || got.Path != "/api/sessions/s1/accept" {
		t.Fatalf("请求不对: %+v", got)
	}
}

func TestAcceptConflict(t *testing.T) {
	c, _ := newFake(t, func(w http.ResponseWriter, r *http.Request, _ string) {
		writeJSON(w, 409, `{"error":"当前任务还未完成执行"}`)
	})
	if _, err := c.Accept(context.Background(), "s1"); !IsConflict(err) {
		t.Fatalf("未完成任务的验收应为冲突错误: %v", err)
	}
}

func TestDecideApprovalBody(t *testing.T) {
	c, f := newFake(t, func(w http.ResponseWriter, r *http.Request, _ string) {
		writeJSON(w, 200, `{"ok":true,"approval":{"id":"ap-1","status":"approved"}}`)
	})
	res, err := c.DecideApproval(context.Background(), "ap-1", DecisionAllow, ScopeSession, "")
	if err != nil {
		t.Fatalf("DecideApproval: %v", err)
	}
	if !res.OK {
		t.Fatalf("裁决结果不对: %+v", res)
	}
	got := f.last(t)
	if got.Path != "/api/approvals/ap-1" || got.Method != "POST" {
		t.Fatalf("请求不对: %+v", got)
	}
	var sent map[string]any
	_ = json.Unmarshal([]byte(got.Body), &sent)
	if sent["decision"] != "allow" || sent["scope"] != "session" || sent["by"] != "user" {
		t.Fatalf("裁决请求体不对: %v", sent)
	}

	// 重复裁决：服务端 409 + ok=false。
	c2, _ := newFake(t, func(w http.ResponseWriter, r *http.Request, _ string) {
		writeJSON(w, 409, `{"ok":false,"error":"already_resolved","status":"approved"}`)
	})
	_, err = c2.DecideApproval(context.Background(), "ap-1", DecisionDeny, ScopeOnce, "user")
	if !IsConflict(err) {
		t.Fatalf("重复裁决应为冲突错误: %v", err)
	}
	if _, err := c.DecideApproval(context.Background(), "", DecisionDeny, ScopeOnce, "user"); err == nil {
		t.Fatal("空审批 id 应报错")
	}
}

func TestDecideApprovalDefaultsScopeAndBy(t *testing.T) {
	c, f := newFake(t, func(w http.ResponseWriter, r *http.Request, _ string) {
		writeJSON(w, 200, `{"ok":true}`)
	})
	if _, err := c.DecideApproval(context.Background(), "ap-2", DecisionDeny, "", ""); err != nil {
		t.Fatalf("DecideApproval: %v", err)
	}
	var sent map[string]any
	_ = json.Unmarshal([]byte(f.last(t).Body), &sent)
	if sent["scope"] != "once" || sent["by"] != "user" || sent["decision"] != "deny" {
		t.Fatalf("默认值不对: %v", sent)
	}
}

func TestSessionContextAndFiles(t *testing.T) {
	c, f := newFake(t, func(w http.ResponseWriter, r *http.Request, _ string) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/context"):
			writeJSON(w, 200, `{"session_id":"s1","source":"live","members":[{"bot_id":"main","context_window_tokens":128000,"input_tokens":30720,"output_tokens":900,"usage_pct":24.7,"compactions":1}]}`)
		default:
			writeJSON(w, 200, `{"session_id":"s1","files":[{"file_id":"f1","name":"a.md","tags":["input"]},{"file_id":"f2","name":"b.md","tags":[]}]}`)
		}
	})
	report, err := c.SessionContext(context.Background(), "s1")
	if err != nil {
		t.Fatalf("SessionContext: %v", err)
	}
	if report.Source != "live" || len(report.Members) != 1 || report.Members[0].ContextWindowTokens != 128000 || report.Members[0].UsagePct != 24.7 {
		t.Fatalf("上下文报告不对: %+v", report)
	}
	files, err := c.SessionFiles(context.Background(), "s1")
	if err != nil {
		t.Fatalf("SessionFiles: %v", err)
	}
	if len(files) != 2 || files[0].FileID != "f1" {
		t.Fatalf("文件列表不对: %+v", files)
	}
	if got := f.last(t); got.Path != "/api/sessions/s1/files" {
		t.Fatalf("请求不对: %+v", got)
	}
}

func TestWriteMethodsRejectInvalidResponses(t *testing.T) {
	c, _ := newFake(t, func(w http.ResponseWriter, r *http.Request, _ string) {
		writeJSON(w, 200, `not json`)
	})
	if _, err := c.CreateSession(context.Background(), CreateSessionRequest{Prompt: "x"}); err == nil {
		t.Fatal("非法 JSON 应是解码错误")
	} else {
		var ce *Error
		if !errors.As(err, &ce) || ce.Kind != KindDecode {
			t.Fatalf("错误类型 = %v", err)
		}
	}
	if _, err := c.Projects(context.Background()); err == nil {
		t.Fatal("非法 JSON 应是解码错误")
	}
	if _, err := c.SendMessage(context.Background(), "s1", "hi", "", ""); err == nil {
		t.Fatal("非法 JSON 应是解码错误")
	}
	if _, err := c.DecideApproval(context.Background(), "a", DecisionDeny, ScopeOnce, "user"); err == nil {
		t.Fatal("非法 JSON 应是解码错误")
	}
}

func TestApprovalExpiresAtIsTyped(t *testing.T) {
	c, _ := newFake(t, func(w http.ResponseWriter, r *http.Request, _ string) {
		writeJSON(w, 200, `{"approvals":[{"id":"ap-1","tool":"write_file","expires_at":"2026-12-29T10:00:00.000Z","ttl_ms":120000}],"mode":"ask"}`)
	})
	list, err := c.Approvals(context.Background())
	if err != nil {
		t.Fatalf("Approvals: %v", err)
	}
	if len(list.Approvals) != 1 || list.Approvals[0].ExpiresAt != "2026-12-29T10:00:00.000Z" {
		t.Fatalf("expires_at 没解析: %+v", list.Approvals)
	}
}
