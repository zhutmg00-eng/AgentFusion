package views

import (
	"testing"
	"time"
)

// TestThinkingChainStaysOpenWhileStreaming 回归验证：思考链连续吐字（每次更新 Block.Body
// 与 LiveThinking 信号）时，已展开的思考面板不会被重建/强制合上，且正文实时更新、
// 折叠摘要显示最新一行而非永远停在首句。
func TestThinkingChainStaysOpenWhileStreaming(t *testing.T) {
	m := NewModel()
	m.SetConn(ConnOnline)
	m.SetModelReady(true)
	base := &SessionDetail{
		ID:    "s-think",
		Title: "连续思考测试",
		State: StateRunning,
		Model: "deepseek-v4.1-flash",
		Blocks: []Block{
			{ID: "u1", Kind: KindText, User: true, Status: StatusDone, Body: "生成复习资料"},
			{ID: "live:s-think:t1::thinking", Kind: KindThinking, Status: StatusStreaming, Body: "第一步：检查工作区文件\n第二步：分析章节目录"},
		},
	}
	m.SetSessions([]SessionSummary{{ID: "s-think", Title: "连续思考测试", State: StateRunning}})
	m.SetDetail(base)
	m.SelectSession("s-think")

	tt := openTester(t, m, Actions{}, 1280, 820)
	defer tt.Close()
	tt.Advance(200 * time.Millisecond)

	// 1. 折叠状态应显示最新一行摘要，而不是永远卡在首句。
	if !tt.HasText("第二步：分析章节目录") {
		t.Fatal("流式思考摘要应展示最新一行")
	}

	// 2. 点击「正在思考」展开面板。
	if err := tt.Click("正在思考"); err != nil {
		t.Fatalf("点击展开思考链失败: %v", err)
	}
	tt.Advance(300 * time.Millisecond)
	if !tt.HasText("第一步：检查工作区文件") {
		t.Fatal("点击后思考链正文未展开")
	}

	// 3. 模拟连续 20 次吐字（同时经 SetDetail 改 Body，复现 controller.patchThinking 的真实路径）。
	body := "第一步：检查工作区文件\n第二步：分析章节目录"
	for i := 1; i <= 20; i++ {
		body += "\n第" + itoa(i) + "批吐字：正在规划第三部分假设检验"
		next := base.clone()
		next.Blocks[1].Body = body
		m.SetDetail(next)
		tt.Advance(30 * time.Millisecond)
	}
	tt.Advance(150 * time.Millisecond)

	// 展开状态必须保持，且最新内容已实时可见。
	if !tt.HasText("第一步：检查工作区文件") || !tt.HasText("第20批吐字：正在规划第三部分假设检验") {
		t.Fatal("连续吐字后思考链被错误收起或未实时刷新正文")
	}

	// 4. 再次点击可正常收起。
	if err := tt.Click("正在思考"); err != nil {
		t.Fatalf("再次点击收起思考链失败: %v", err)
	}
	tt.Advance(300 * time.Millisecond)
	if tt.HasText("第一步：检查工作区文件") {
		t.Fatal("再次点击后思考链未收起")
	}
}

// TestLiveActivityStripShowsPhasesAndStopsWhenIdle 验证实时流程条在运行期清晰展示
// 当前步骤/阶段/接收字节与耗时，并在回到空闲后完全隐藏、保持零出帧。
func TestLiveActivityStripShowsPhasesAndStopsWhenIdle(t *testing.T) {
	m := NewModel()
	m.SetConn(ConnOnline)
	m.SetModelReady(true)
	d := &SessionDetail{
		ID:    "s-act",
		Title: "流程可见性",
		State: StateRunning,
		Model: "deepseek-v4.1-flash",
		Blocks: []Block{
			{ID: "u1", Kind: KindText, User: true, Status: StatusDone, Body: "写一份完整 PDF"},
		},
	}
	m.SetSessions([]SessionSummary{{ID: "s-act", Title: "流程可见性", State: StateRunning}})
	m.SetDetail(d)
	m.SelectSession("s-act")
	m.SetLiveActivity(LiveActivity{
		SessionID: "s-act",
		TurnID:    "t1",
		Phase:     "tool_generating",
		Step:      42,
		MaxSteps:  120,
		Tool:      "write",
		Target:    "build/body_3.html",
		Bytes:     15155,
		PhaseSec:  18,
		TurnSec:   192,
	})

	tt := openTester(t, m, Actions{}, 1280, 820)
	defer tt.Close()
	tt.Advance(200 * time.Millisecond)

	if !tt.HasText("第 42 步 · 正在生成调用参数：写入文件（build/body_3.html）") {
		t.Fatal("实时流程条未展示当前步骤、工具与目标文件")
	}
	if !tt.HasText("已接收 14.8 KB · 本步 18 秒 · 总计 3 分 12 秒") {
		t.Fatal("实时流程条未展示流式字节数与跳秒耗时")
	}

	// 切到 AI 自动审阅阶段，状态条应立即切换。
	m.SetLiveActivity(LiveActivity{
		SessionID: "s-act",
		TurnID:    "t1",
		Phase:     "approval_review",
		Step:      43,
		Tool:      "powershell",
		PhaseSec:  3,
		TurnSec:   196,
	})
	tt.Advance(100 * time.Millisecond)
	if !tt.HasText("第 43 步 · AI 自动审阅 PowerShell 命令") {
		t.Fatal("AI 自动审阅阶段未体现在实时流程条中")
	}

	// 回合结束回到空闲：流程条消失且静止时零帧。
	done := d.clone()
	done.State = StateIdle
	m.SetDetail(done)
	m.SetLiveActivity(LiveActivity{})
	tt.Advance(600 * time.Millisecond)
	if tt.HasText("AI 自动审阅") {
		t.Fatal("空闲态不应继续展示实时流程条")
	}
	before := tt.Stats().Frames
	tt.Advance(time.Second)
	if got := tt.Stats().Frames - before; got > 0 {
		t.Fatalf("空闲态仍有出帧: %d", got)
	}
}
