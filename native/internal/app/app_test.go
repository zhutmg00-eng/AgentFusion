package app

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"agentfusion/native/internal/client"
	"agentfusion/native/internal/components"
	"agentfusion/native/internal/views"
)

// pump 在一个真实运行的控制器下推进 MyGo 测试时钟，直到条件成立。
// 控制器在后台协程里投递更新（Post），只有推进帧它们才会进到视图上。
func pump(t *testing.T, tt *ui.Tester, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		tt.Frame()
		if cond() {
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatalf("等待超时：%s（当前文本 %q）", what, tt.Texts())
}

func openRoot(t *testing.T, o RootOptions) *ui.Tester {
	t.Helper()
	tt := ui.NewTester(func() {
		components.ApplyFluent(ui.Current(), false)
		Root(o)()
	}, 1320, 860)
	return tt
}

// TestRootStartupPhase 是启动页：数据根与「正在启动服务…」。
func TestRootStartupPhase(t *testing.T) {
	block := make(chan struct{})
	t.Cleanup(func() { close(block) })
	// 启动器一直不返回：阶段停在启动页。
	c := New(Options{
		DataRoot: `D:\AgentFusion\data`,
		Launch: func(ctx context.Context) (*Service, error) {
			select {
			case <-block:
			case <-ctx.Done():
			}
			return nil, errors.New("never")
		},
		NewAPI: func(baseURL, token string) (API, error) { return nil, errors.New("unused") },
		Post:   func(fn func()) { fn() },
	})
	t.Cleanup(c.Close)

	tt := openRoot(t, RootOptions{DataRoot: `D:\AgentFusion\data`, Controller: c})
	defer tt.Close()

	if !tt.HasText("正在启动服务") {
		t.Fatalf("启动页缺少「正在启动服务…」: %q", tt.Texts())
	}
	if !tt.HasText(`D:\AgentFusion\data`) {
		t.Fatalf("启动页缺少数据根: %q", tt.Texts())
	}
	if !tt.HasText("AgentFusion") {
		t.Fatalf("启动页缺少应用名: %q", tt.Texts())
	}
	if len(tt.Untracked()) > 0 {
		t.Fatalf("启动页有未跟踪读取: %v", tt.Untracked())
	}
}

// TestRootErrorPageButtons 是错误页：不依赖 HTTP 就能显示错误、日志尾部与数据根，
// 重试与退出按钮都可达且真的回调。
func TestRootErrorPageButtons(t *testing.T) {
	retries, exits := 0, 0
	tt := openRoot(t, RootOptions{
		DataRoot: `C:\Users\demo\AppData`,
		Prepare: func() (*Controller, error) {
			retries++
			return nil, &LaunchError{
				Err:  errors.New("host: 无法确定数据目录: 配置的目录无效"),
				Tail: "stderr tail: bad data root",
			}
		},
		Exit: func() { exits++ },
	})
	defer tt.Close()

	if !tt.HasText("无法确定数据目录") {
		t.Fatalf("错误页缺少错误信息: %q", tt.Texts())
	}
	if !tt.HasText("bad data root") {
		t.Fatalf("错误页缺少 stderr 尾部: %q", tt.Texts())
	}
	if !tt.HasText(`C:\Users\demo\AppData`) {
		t.Fatalf("错误页缺少数据根: %q", tt.Texts())
	}
	retryBtn, ok := tt.AccessByRole(ui.RoleButton, "重试")
	if !ok {
		t.Fatalf("重试按钮不可访问: %+v", tt.AccessAll())
	}
	if retryBtn.Disabled {
		t.Fatal("重试按钮不该禁用")
	}
	if _, ok := tt.AccessByRole(ui.RoleButton, "退出"); !ok {
		t.Fatalf("退出按钮不可访问: %+v", tt.AccessAll())
	}

	if err := tt.Click("重试"); err != nil {
		t.Fatalf("点击重试: %v", err)
	}
	if retries != 2 {
		t.Fatalf("重试没有再次解析数据根: %d 次", retries)
	}
	if err := tt.Click("退出"); err != nil {
		t.Fatalf("点击退出: %v", err)
	}
	if exits != 1 {
		t.Fatalf("退出回调没有触发: %d 次", exits)
	}
	if len(tt.Untracked()) > 0 {
		t.Fatalf("错误页有未跟踪读取: %v", tt.Untracked())
	}
}

// TestRootWorkbenchPhase 跑到工作台阶段：Fluent 主题 + views.Workbench 的可访问文本。
func TestRootWorkbenchPhase(t *testing.T) {
	f := newFake(t)
	l := &fakeLauncher{}
	c := newController(t, f, l)

	tt := openRoot(t, RootOptions{DataRoot: `D:\AgentFusion`, Controller: c})
	defer tt.Close()

	pump(t, tt, "工作台出现", func() bool {
		return tt.HasText("整理交付清单") && tt.HasText("新建任务")
	})
	// 自然对话化：左栏入口「新任务」改「新对话」，新对话页主按钮是「发送」。
	for _, name := range []string{"新对话", "发送", "设置", "切换主题"} {
		if _, ok := tt.AccessNamed(name); !ok {
			t.Errorf("工作台缺少可访问名称 %q", name)
		}
	}
	// 选中运行中的会话后出现会话输入区，运行中禁止重复提交：发送按钮禁用。
	if err := tt.Click("整理交付清单"); err != nil {
		t.Fatalf("选中会话: %v", err)
	}
	pump(t, tt, "会话详情加载", func() bool {
		_, ok := tt.AccessByRole(ui.RoleButton, "发送")
		return ok && tt.HasText("等待审批")
	})
	send, ok := tt.AccessByRole(ui.RoleButton, "发送")
	if !ok {
		t.Fatal("没有发送按钮")
	}
	if !send.Disabled {
		t.Error("运行中发送按钮应禁用")
	}
	// 启动页与错误页的文本都不在了。
	if tt.HasText("正在启动服务") || tt.HasText("无法确定数据目录") {
		t.Fatalf("阶段没有切干净: %q", tt.Texts())
	}
	if len(tt.Untracked()) > 0 {
		t.Fatalf("工作台有未跟踪读取: %v", tt.Untracked())
	}
}

func TestRootSettingsAndFilePreview(t *testing.T) {
	c := New(Options{})
	c.actionOpenSettings()
	if !c.Model().SettingsOpen.Peek() {
		t.Fatal("actionOpenSettings 应打开真实设置视图")
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.Header.Get("Authorization") != "Bearer test-token" {
			t.Error("expected authenticated preview request")
		}
		switch r.URL.Path {
		case "/api/sessions/s1/files/f1":
			w.Write([]byte(`{"session_id":"s1","file_id":"f1","content":"# 结果","truncated":true}`))
		case "/api/sessions/s1/files/f2":
			w.Write([]byte(`{"session_id":"s1","file_id":"f2","binary":true}`))
		case "/api/sessions/s1/files/f3":
			w.Write([]byte(`{"session_id":"other","file_id":"f3","content":"wrong session"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	api, err := client.New(srv.URL, "test-token")
	if err != nil {
		t.Fatal(err)
	}
	c.api = api
	for id, want := range map[string]views.Preview{
		"f1":      {Text: "# 结果", Notice: "文件较大，仅显示部分内容"},
		"f2":      {Notice: "此文件格式暂不支持文本预览"},
		"f3":      {Notice: "暂时无法读取文件"},
		"missing": {Notice: "文件不存在或已移除"},
	} {
		if got := c.Actions().LoadPreview(t.Context(), "s1", id); got != want {
			t.Errorf("%s: got %+v, want %+v", id, got, want)
		}
	}
}

// TestFailureOfKeepsTailAndDataRoot 是数据根失败的错误页内容。
func TestFailureOfKeepsTailAndDataRoot(t *testing.T) {
	f := FailureOf(&LaunchError{Err: errors.New("boom"), Tail: "tail"}, `D:\root`)
	if f.Title == "" || f.Detail != "boom" || f.Stderr != "tail" || f.DataRoot != `D:\root` {
		t.Fatalf("错误页内容 = %+v", f)
	}
}

var _ = views.NewTaskKey
