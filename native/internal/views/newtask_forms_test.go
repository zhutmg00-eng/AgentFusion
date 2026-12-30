package views

import (
	"slices"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"agentfusion/native/internal/components"
)

// TestNewTaskInboxEntriesOrder：「等你处理」按审批 > 失败 > 待验收排序，其余状态不进收件箱。
func TestNewTaskInboxEntriesOrder(t *testing.T) {
	got := newTaskInboxEntries([]SessionSummary{
		{ID: "r", Title: "待验收", State: StateReady},
		{ID: "x", Title: "运行中", State: StateRunning},
		{ID: "f", Title: "失败", State: StateNeedsAttention},
		{ID: "a", Title: "审批", State: StateRunning, Approvals: 2},
		{ID: "d", Title: "已验收", State: StateAccepted},
	})
	ids := make([]string, 0, len(got))
	for _, e := range got {
		ids = append(ids, e.ID)
	}
	if !slices.Equal(ids, []string{"a", "f", "r"}) {
		t.Fatalf("收件箱顺序 = %v", ids)
	}
	if got[0].Tone != components.ToneNeedsMe || got[1].Tone != components.ToneFailed || got[2].Tone != components.ToneReview {
		t.Fatalf("收件箱语气不对: %+v", got)
	}
}

// TestNewTaskPanelInboxCtrlEnterAndIME：收件箱点击切到会话；Ctrl+Enter 提交，输入法组合期间不提交。
func TestNewTaskPanelInboxCtrlEnterAndIME(t *testing.T) {
	var (
		created  []NewTaskSubmit
		selected []string
	)
	m := demoModel(StateRunning)
	m.SetSessions([]SessionSummary{
		{ID: "s1", Title: titleFirst, State: StateRunning, Approvals: 1},
		{ID: "s2", Title: titleSecond, State: StateReady},
	})
	m.SelectSession("")
	tt := openTester(t, m, Actions{
		OnCreateTask:    func(req NewTaskSubmit) { created = append(created, req) },
		OnSelectSession: func(id string) { selected = append(selected, id) },
	}, 1320, 860)
	defer tt.Close()

	if !tt.HasText("去审批") || tt.HasText("去验收") {
		t.Fatal("默认只直达紧急审批")
	}
	if err := tt.Click("等你处理"); err != nil {
		t.Fatal(err)
	}
	tt.Advance(time.Second)
	if !tt.HasText("等你处理") || !tt.HasText("去审批") || !tt.HasText("去验收") {
		t.Fatalf("新任务页缺「等你处理」: %q", tt.Texts())
	}

	// 输入法组合期间 Ctrl+Enter 不提交；提交组合后 Ctrl+Enter 提交。
	if err := tt.Focus("新对话输入"); err != nil {
		t.Fatalf("聚焦输入框: %v", err)
	}
	tt.Type("整理")
	tt.Compose("fabu", 4)
	tt.Key(ui.Ctrl, ui.KeyEnter)
	if len(created) != 0 {
		t.Fatalf("组合输入期间不应提交: %v", created)
	}
	tt.Type("发布")
	tt.Advance(50 * time.Millisecond)
	tt.Key(ui.Ctrl, ui.KeyEnter)
	if len(created) != 1 || created[0].Prompt != "整理发布" {
		t.Fatalf("Ctrl+Enter 应提交一次: %+v (draft=%q)", created, m.Draft.Peek())
	}

	// 收件箱：点「去验收」切到对应会话。
	if err := tt.Click("去验收"); err != nil {
		t.Fatalf("点击去验收: %v", err)
	}
	if !slices.Equal(selected, []string{"s2"}) || m.Selected.Peek() != "s2" {
		t.Fatalf("收件箱未切到会话: %v sel=%q", selected, m.Selected.Peek())
	}
	if u := tt.Untracked(); len(u) > 0 {
		t.Fatalf("新任务页存在未跟踪读取: %v", u)
	}
}

// TestFormsMotionSettles：新对话页与会话之间的切换、设置弹窗开合在 600 ms 内静止，
// 之后不出帧；减少动效同样静止。（方式卡片已随预设迁移到技能移除，动效场景改为视图切换。）
func TestFormsMotionSettles(t *testing.T) {
	for _, reduce := range []bool{false, true} {
		m := demoModel(StateReady)
		m.SelectSession("")
		tt := openTester(t, m, Actions{OnNewTask: func() { m.SelectSession("") }}, 1320, 860)
		tt.SetReduceMotion(reduce)
		settle := func(what string) {
			t.Helper()
			tt.Advance(600 * time.Millisecond)
			before := tt.Stats().Frames
			tt.Advance(time.Second)
			if got := tt.Stats().Frames - before; got > 0 {
				t.Fatalf("reduce=%v %s 后仍在出帧: %d", reduce, what, got)
			}
		}
		if err := tt.Click("整理新版交付清单"); err != nil {
			t.Fatalf("切到会话: %v", err)
		}
		settle("切换到会话")
		if err := tt.Click("新对话"); err != nil {
			t.Fatalf("回到新对话: %v", err)
		}
		// 新对话页自动聚焦输入框，光标常驻闪烁是预期行为（§01「光标直接落在输入框」，
		// 减少动效下不闪）：零帧断言前把焦点移到按钮上，闪烁不进断言。
		if err := tt.Click("设置"); err != nil {
			t.Fatalf("打开设置: %v", err)
		}
		settle("回到新对话页并打开设置")
		if err := tt.Click("审批"); err != nil {
			t.Fatalf("切审批: %v", err)
		}
		settle("切换分区")
		tt.Key(0, ui.KeyEscape)
		settle("关闭设置")
		if !tt.Focused("设置") {
			t.Fatal("关闭设置后焦点应回到「设置」")
		}
		tt.Close()
	}
}

// 两种左栏下待办均在输入框下方，展开后能够操作，空列表不占位。
func TestInboxBelowComposer(t *testing.T) {
	for _, w := range []float32{900, 1000, 1040, 1179, 1180, 1320, 1600} {
		m := demoModel(StateRunning)
		m.SelectSession("")
		tt := openTester(t, m, Actions{}, w, 700)
		tt.Advance(time.Second)
		prompt, ok := tt.Find("新对话输入")
		inbox, found := tt.Find("等你处理")
		send, sent := tt.Find("发送")
		if !ok || !found || !sent || inbox.Y < send.Y+send.H || prompt.W < min(w-360, 720) || send.X+send.W > w {
			t.Errorf("w=%v prompt=%v inbox=%v send=%v", w, prompt, inbox, send)
		}
		if err := tt.Click("等你处理"); err != nil {
			t.Fatal(err)
		}
		tt.Advance(time.Second)
		if r, ok := tt.Find("去审批"); !ok || r.Y+r.H > 700 {
			t.Errorf("审批不可达 %v", r)
		}
		m.SetSessions(nil)
		tt.Advance(time.Second)
		if tt.HasText("等你处理") {
			t.Error("空列表仍占位")
		}
		tt.Close()
	}
}

func TestNewTaskHidesInspector(t *testing.T) {
	m := demoModel(StateReady)
	m.SelectSession("")
	tt := openTester(t, m, Actions{}, 1320, 860)
	defer tt.Close()
	if _, ok := tt.Find("交付物"); ok {
		t.Fatalf("新任务页不应显示检查器: %q", tt.Texts())
	}
	inbox, ok := tt.Find("等你处理")
	if !ok {
		t.Fatalf("缺「等你处理」: %q", tt.Texts())
	}
	prompt, ok := tt.Find("新对话输入")
	if !ok {
		t.Fatal("缺输入框")
	}
	if inbox.Y < prompt.Y+prompt.H || inbox.X < prompt.X || inbox.X > prompt.X+prompt.W {
		t.Fatalf("1320 宽「等你处理」应在输入框下方: inbox=%+v prompt=%+v", inbox, prompt)
	}
	m.SelectSession(m.Sessions.Peek()[0].ID)
	tt.Advance(time.Second)
	if _, ok := tt.Find("交付物"); !ok {
		t.Fatalf("选中任务后应显示检查器: %q", tt.Texts())
	}
}

// TestAttachmentSizeLabel：不足 1 KB 的资料写字节数，不显示成「0.0 KB」。
func TestAttachmentSizeLabel(t *testing.T) {
	for _, c := range []struct {
		n    int
		want string
	}{{8, "8 B"}, {1023, "1023 B"}, {1024, "1.0 KB"}, {2048 + 512, "2.5 KB"}} {
		if got := attachmentSizeLabel(c.n); got != c.want {
			t.Errorf("attachmentSizeLabel(%d) = %q，想要 %q", c.n, got, c.want)
		}
	}
}
