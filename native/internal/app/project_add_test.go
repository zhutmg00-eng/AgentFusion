package app

import (
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"agentfusion/native/internal/client"
)

// 添加现有项目（W2 补齐）：文件夹选择 → POST /api/projects → 本地列表合并、
// 筛选切换与反馈信号。取消与失败的边界路径在这里验收。

func newPickFolderController(t *testing.T, f *fake, pick func() (string, error)) *Controller {
	t.Helper()
	l := &fakeLauncher{}
	post := &serialPost{}
	c := New(Options{
		DataRoot: `D:\AgentFusion`,
		Launch:   l.launch,
		NewAPI: func(baseURL, token string) (API, error) {
			return client.New(f.srv.URL, f.token)
		},
		Post:            post.post,
		PickFolder:      pick,
		HealthInterval:  40 * time.Millisecond,
		OfflineAfter:    150 * time.Millisecond,
		RefreshDebounce: 5 * time.Millisecond,
		RequestTimeout:  2 * time.Second,
	})
	t.Cleanup(c.Close)
	c.Start()
	waitFor(t, "进入工作台", func() bool { return c.Phase() == PhaseWorkbench })
	return c
}

func TestAddProjectCreatesAndSwitchesFilter(t *testing.T) {
	f := newFake(t)
	c := newPickFolderController(t, f, func() (string, error) { return `D:\work\new`, nil })

	c.Actions().OnAddProject()

	waitFor(t, "发出创建项目请求", func() bool {
		return len(f.requestsWith("/api/projects", http.MethodPost)) == 1
	})
	body := f.requestsWith("/api/projects", http.MethodPost)[0].Body
	if !strings.Contains(body, `"root_path":"D:\\work\\new"`) || !strings.Contains(body, `"activate":true`) {
		t.Fatalf("请求体 = %s", body)
	}
	waitFor(t, "切到新项目并给出反馈", func() bool {
		return c.Model().ProjectID.Peek() == "p9" && c.Model().WorkbenchNotice.Peek() != ""
	})
	if notice := c.Model().WorkbenchNotice.Peek(); !strings.Contains(notice, "已添加项目「新项目」") {
		t.Fatalf("反馈 = %q", notice)
	}
	if c.Model().WorkbenchError.Peek() != "" {
		t.Fatalf("成功时不应有失败反馈: %q", c.Model().WorkbenchError.Peek())
	}
	found := false
	for _, p := range c.Model().Projects.Get() {
		if p.ID == "p9" {
			found = true
		}
	}
	if !found {
		t.Fatal("新项目没有进入列表")
	}
}

func TestAddProjectCancelHasNoSideEffect(t *testing.T) {
	f := newFake(t)
	c := newPickFolderController(t, f, func() (string, error) { return "", nil })

	c.Actions().OnAddProject()
	tt := time.Now()
	for time.Since(tt) < 100*time.Millisecond {
		if len(f.requestsWith("/api/projects", http.MethodPost)) > 0 {
			t.Fatal("取消选择不应发请求")
		}
		if c.Model().WorkbenchNotice.Peek() != "" || c.Model().WorkbenchError.Peek() != "" {
			t.Fatal("取消选择不应产生反馈")
		}
		time.Sleep(2 * time.Millisecond)
	}
	if c.Model().ProjectID.Peek() != "" {
		t.Fatalf("取消选择不应改项目筛选: %q", c.Model().ProjectID.Peek())
	}
}

func TestAddProjectDuplicateFocusesExisting(t *testing.T) {
	f := newFake(t)
	f.mu.Lock()
	f.projectCreateJSON = `{"project":{"id":"p1","name":"产品研发","root_path":"D:\\work\\af","active":true},` +
		`"active_project_id":"p1","existed":true}`
	f.mu.Unlock()
	c := newPickFolderController(t, f, func() (string, error) { return `D:\work\af`, nil })

	c.Actions().OnAddProject()

	waitFor(t, "重复添加给出已存在反馈", func() bool {
		return c.Model().ProjectID.Peek() == "p1" && c.Model().WorkbenchNotice.Peek() != ""
	})
	if notice := c.Model().WorkbenchNotice.Peek(); !strings.Contains(notice, "已添加过") {
		t.Fatalf("反馈 = %q", notice)
	}
	dup := 0
	for _, p := range c.Model().Projects.Get() {
		if p.ID == "p1" {
			dup++
		}
	}
	if dup != 1 {
		t.Fatalf("重复添加不应在列表里复制项目: %d 个 p1", dup)
	}
}

func TestAddProjectNestedFolderKeepsBothWithNote(t *testing.T) {
	f := newFake(t)
	f.mu.Lock()
	f.projectCreateJSON = `{"project":{"id":"p2","name":"子目录","root_path":"D:\\work\\af\\sub","active":true},` +
		`"active_project_id":"p2"}`
	f.mu.Unlock()
	c := newPickFolderController(t, f, func() (string, error) { return `D:\work\af\sub`, nil })

	c.Actions().OnAddProject()

	waitToSettle(t, f)
	notice := c.Model().WorkbenchNotice.Peek()
	if !strings.Contains(notice, "位于项目「产品研发」目录内") {
		t.Fatalf("嵌套说明 = %q", notice)
	}
	if !strings.Contains(notice, "两个项目会同时保留、各自独立") {
		t.Fatalf("嵌套说明 = %q", notice)
	}
	// 两个项目都保留在列表里（p1 原有 + p2 新加）。
	ids := map[string]bool{}
	for _, p := range c.Model().Projects.Get() {
		ids[p.ID] = true
	}
	if !ids["p1"] || !ids["p2"] {
		t.Fatalf("嵌套目录的项目应并存: %v", ids)
	}
}

func TestAddProjectInvalidFolderShowsServerError(t *testing.T) {
	f := newFake(t)
	f.mu.Lock()
	f.projectCreateStatus = http.StatusBadRequest
	f.projectCreateJSON = `{"error":"请选择磁盘上的文件夹，而不是整个磁盘。"}`
	f.mu.Unlock()
	c := newPickFolderController(t, f, func() (string, error) { return `D:\`, nil })

	c.Actions().OnAddProject()

	waitFor(t, "失败反馈", func() bool { return c.Model().WorkbenchError.Peek() != "" })
	msg := c.Model().WorkbenchError.Peek()
	if !strings.Contains(msg, "请选择磁盘上的文件夹") {
		t.Fatalf("错误反馈 = %q", msg)
	}
	if c.Model().WorkbenchNotice.Peek() != "" {
		t.Fatalf("失败不应留下成功反馈: %q", c.Model().WorkbenchNotice.Peek())
	}
	if c.Model().ProjectID.Peek() != "" {
		t.Fatalf("失败不应改项目筛选: %q", c.Model().ProjectID.Peek())
	}
}

func TestAddProjectPickerFailureShowsError(t *testing.T) {
	f := newFake(t)
	c := newPickFolderController(t, f, func() (string, error) { return "", errors.New("窗口已关闭") })

	c.Actions().OnAddProject()

	waitFor(t, "选择器失败反馈", func() bool { return c.Model().WorkbenchError.Peek() != "" })
	if msg := c.Model().WorkbenchError.Peek(); !strings.Contains(msg, "打开文件夹选择器失败") {
		t.Fatalf("错误反馈 = %q", msg)
	}
	if len(f.requestsWith("/api/projects", http.MethodPost)) != 0 {
		t.Fatal("选择器失败不应发请求")
	}
}

// waitToSettle 等待创建请求到达并完成投影。
func waitToSettle(t *testing.T, f *fake) {
	t.Helper()
	waitFor(t, "发出创建项目请求", func() bool {
		return len(f.requestsWith("/api/projects", http.MethodPost)) == 1
	})
	time.Sleep(20 * time.Millisecond)
}
