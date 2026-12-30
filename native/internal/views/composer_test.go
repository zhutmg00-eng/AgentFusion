package views

import (
	"slices"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
)

// TestSessionComposerSendStopEffortAndIME 覆盖会话输入区：发送/停止本轮交叉淡化、
// Enter 发送与输入法组合期不发送、本轮思考强度分段控件双向同步。
func TestSessionComposerSendStopEffortAndIME(t *testing.T) {
	var (
		submits []string
		stops   int
		efforts []Effort
	)
	m := demoModel(StateRunning)
	tt := openTester(t, m, Actions{
		OnSubmit:       func(text, markdown string) { submits = append(submits, text) },
		OnStop:         func() { stops++ },
		OnChangeEffort: func(e Effort) { efforts = append(efforts, e) },
	}, 1320, 860)
	defer tt.Close()

	// 运行中：停止本轮可点，发送仍在树里但禁用。
	if send, ok := tt.AccessByRole(ui.RoleButton, "发送"); !ok || !send.Disabled {
		t.Fatalf("运行中「发送」应存在且禁用: ok=%v", ok)
	}
	if err := tt.Click("停止本轮"); err != nil {
		t.Fatalf("点击停止本轮: %v", err)
	}
	if stops != 1 {
		t.Fatalf("停止本轮未上抛: %d", stops)
	}
	if _, ok := tt.AccessNamed("本轮思考强度"); !ok {
		t.Fatal("缺少本轮思考强度分段控件")
	}

	// 运行结束：停止本轮淡出离场，发送可用。
	m.SetDetail(demoDetail("s1", titleFirst, StateReady))
	tt.Advance(400 * time.Millisecond)
	if _, ok := tt.AccessByRole(ui.RoleButton, "停止本轮"); ok {
		t.Fatal("空闲时不应还有「停止本轮」")
	}

	// 输入法组合期间 Enter 不发送；提交后 Enter 发送。
	if err := tt.Focus("补充要求"); err != nil {
		t.Fatalf("聚焦输入框: %v", err)
	}
	tt.Compose("hebing", 6)
	tt.Key(0, ui.KeyEnter)
	if len(submits) != 0 {
		t.Fatalf("组合输入期间 Enter 不应发送: %v", submits)
	}
	tt.Type("合并")
	tt.Advance(50 * time.Millisecond)
	tt.Key(0, ui.KeyEnter)
	if !slices.Equal(submits, []string{"合并"}) {
		t.Fatalf("Enter 应发送草稿: %v (draft=%q)", submits, m.Draft.Peek())
	}

	// 思考强度：点选上抛一次；模型侧回写只同步不上抛。
	if err := tt.Click("高"); err != nil {
		t.Fatalf("点选高: %v", err)
	}
	tt.Advance(50 * time.Millisecond)
	if m.Effort.Peek() != EffortHigh || !slices.Equal(efforts, []Effort{EffortHigh}) {
		t.Fatalf("思考强度未同步: %v %v", m.Effort.Peek(), efforts)
	}
	m.Effort.Set(EffortLow)
	tt.Advance(50 * time.Millisecond)
	if len(efforts) != 1 {
		t.Fatalf("模型侧回写不应上抛: %v", efforts)
	}
	if u := tt.Untracked(); len(u) > 0 {
		t.Fatalf("输入区存在未跟踪读取: %v", u)
	}
	// 静止后不再请求帧。
	tt.Advance(time.Second)
	before := tt.Stats().Frames
	tt.Advance(time.Second)
	if got := tt.Stats().Frames - before; got > 0 {
		t.Fatalf("静止后仍在出帧: %d", got)
	}
}
