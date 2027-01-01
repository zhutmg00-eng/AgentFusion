package views

import (
	"slices"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"agentfusion/native/internal/components"
)

// recorder 记录视图上抛的动作：测试断言「点了什么被上抛出去」，
// 而不是断言视图自己改了状态。
type recorder struct {
	submits     []string
	stops       int
	accepts     int
	approvals   []string
	selected    []string
	opened      []string
	newTasks    int
	addProjects int
	models      []string
	creates     []NewTaskSubmit
}

func (r *recorder) actions() Actions {
	return Actions{
		OnSubmit:        func(text, markdown string) { r.submits = append(r.submits, text) },
		OnStop:          func() { r.stops++ },
		OnAccept:        func() { r.accepts++ },
		OnApproval:      func(id string, d ApprovalDecision) { r.approvals = append(r.approvals, id+":"+decisionName(d)) },
		OnSelectSession: func(id string) { r.selected = append(r.selected, id) },
		OnOpenFile:      func(id string) { r.opened = append(r.opened, id) },
		OnNewTask:       func() { r.newTasks++ },
		OnAddProject:    func() { r.addProjects++ },
		OnSelectModel:   func(id string) { r.models = append(r.models, id) },
		OnCreateTask:    func(req NewTaskSubmit) { r.creates = append(r.creates, req) },
	}
}

func decisionName(d ApprovalDecision) string {
	switch d {
	case DecideDeny:
		return "deny"
	case DecideApproveOnce:
		return "once"
	case DecideApproveSession:
		return "session"
	default:
		return "always"
	}
}

// 测试用的样例数据：只用纯 Go 值，不含任何 I/O。
const (
	titleFirst  = "整理新版交付清单"
	titleSecond = "梳理快捷键冲突"
	toolDetail  = "检查完成，输出 release.json。没有遗漏的变更编号。"
	secondBody  = "窗口跨屏后检查文字与按钮对齐，候选词确认时避免误发消息。"
)

func demoDetail(id, title string, state TaskState) *SessionDetail {
	d := &SessionDetail{
		ID: id, Title: title, Mode: "协作执行", ProjectName: "产品研发", Model: "gpt-x",
		State: state, UpdatedAt: "10:25",
		Blocks: []Block{
			{ID: id + "-m1", Kind: KindText, User: true, Status: StatusDone, Body: "把验收记录整理成发布清单。"},
			{ID: id + "-m2", Kind: KindThinking, Status: StatusDone, Elapsed: 1200 * time.Millisecond, Body: "先核对两份资料的行数，再合并。"},
			{ID: id + "-m3", Kind: KindTool, Status: StatusDone, Title: "运行 python check_release.py", Elapsed: 462 * time.Millisecond, Body: toolDetail},
			{ID: id + "-m4", Kind: KindSubagent, Status: StatusDone, Title: "审查", Model: "gpt-x-mini", Target: "复核多屏缩放与中文输入", Body: "两项均需真机复测。"},
			{ID: id + "-m5", Kind: KindText, Status: StatusDone, Body: "我核对了两份输入资料。**18 项已通过验收**，剩下两项需要复测。"},
		},
		Inputs: []FileItem{
			{ID: id + "-f1", Name: "验收记录.md", Role: FileInput, Size: 4096},
			{ID: id + "-f2", Name: "变更列表.csv", Role: FileInput, Size: 2048},
		},
		Deliverables: []FileItem{{ID: id + "-f3", Name: "发布清单.md", Role: FileDeliverable, Size: 1024}},
		Usage:        ContextUsage{HasData: true, Used: 30720, Limit: 128000, Main: 22528, Sub: 8192},
	}
	if id == "s2" {
		// 第二个会话有自己的一句正文，用来断言切换会话真的换了内容。
		d.Blocks[4].Body = secondBody
	}
	if state == StateRunning {
		d.Approvals = []Approval{{
			ID: id + "-a1", Source: "主代理", Tool: "写入项目文件",
			Reason: "将更新 docs/发布清单.md", Target: "docs/发布清单.md",
			Detail: "path=docs/发布清单.md\nmode=overwrite",
		}}
	}
	return d
}

func demoModel(state TaskState) *Model {
	m := NewModel()
	m.SetConn(ConnOnline)
	m.SetModelReady(true)
	m.SetProjects([]Project{{ID: "p1", Name: "产品研发", Path: `D:\work\af`}, {ID: "p2", Name: "文档站点"}})
	m.SetSessions([]SessionSummary{
		{ID: "s1", Title: titleFirst, State: state, ProjectID: "p1", ProjectName: "产品研发", Mode: "协作执行", Model: "gpt-x", Approvals: 1, UpdatedAt: "10:24"},
		{ID: "s2", Title: titleSecond, State: StateStopped, ProjectID: "p2", ProjectName: "文档站点", Mode: "文档交付", Model: "gpt-x", UpdatedAt: "昨天"},
	})
	m.SetDetails(demoDetail("s1", titleFirst, state), demoDetail("s2", titleSecond, StateStopped))
	m.SelectSession("s1")
	return m
}

// openTester 用 Fluent 双主题挂起「外壳 + 工作台」，与入口接线一致（app.root 用 Shell 包住各阶段）。
// 主题在视图第一次运行时装一次。
func openTester(t *testing.T, m *Model, a Actions, w, h float32) *ui.Tester {
	t.Helper()
	tt := ui.NewTester(func() {
		components.ApplyFluent(ui.Current(), false)
		Workbench(m, a)()
	}, w, h)
	return tt
}

// clickTask 在左栏选中一个任务：宽屏直接点任务行；图标栏下先点分组图标打开弹出层再点任务。
func clickTask(tt *ui.Tester, w float32, group, title string) error {
	if w < components.NavCompactThreshold {
		if err := tt.Click(group); err != nil {
			return err
		}
		tt.Advance(50 * time.Millisecond)
	}
	return tt.Click(title)
}

// TestWorkbenchLayouts 在 1320×860 与 1040×700 两个尺寸下走同一批操作。
func TestWorkbenchLayouts(t *testing.T) {
	for _, size := range []struct {
		name string
		w, h float32
	}{
		{"1320x860", 1320, 860},
		{"1040x700", 1040, 700},
	} {
		t.Run(size.name, func(t *testing.T) {
			rec := &recorder{}
			m := demoModel(StateRunning)
			tt := openTester(t, m, rec.actions(), size.w, size.h)
			defer tt.Close()

			// 关键文本与可访问名称。
			if tt.HasText("AgentFusion") || !tt.HasText(titleFirst) {
				t.Fatalf("缺少关键文本: %q", tt.Texts())
			}
			for _, name := range []string{"新对话", "停止", "发送", "切换主题", "设置"} {
				if _, ok := tt.AccessNamed(name); !ok {
					t.Errorf("缺少可访问名称 %q", name)
				}
			}
			if _, ok := tt.AccessByRole(ui.RoleButton, "新对话"); !ok {
				t.Error("新对话不是按钮角色")
			}
			// 状态用文字给出，不只靠颜色。
			if !tt.HasText("等待审批") {
				t.Errorf("运行中带审批应显示「等待审批」: %q", tt.Texts())
			}

			// 检查器：宽屏是右栏，窄屏是抽屉。
			narrow := size.w < components.DrawerThreshold
			if got := tt.HasText("验收记录.md"); got == narrow {
				t.Fatalf("窄屏=%v 时检查器可见=%v", narrow, got)
			}
			if narrow {
				if err := tt.Click("检查器"); err != nil {
					t.Fatalf("打开检查器抽屉: %v", err)
				}
				if !tt.HasText("验收记录.md") {
					t.Fatalf("抽屉里没有文件: %q", tt.Texts())
				}
			}
			if _, ok := tt.AccessByRole(ui.RoleTabList, ""); !ok {
				t.Error("检查器缺少标签页列表")
			}

			// 标签切换。
			if err := tt.Click("上下文"); err != nil {
				t.Fatalf("切到上下文: %v", err)
			}
			if !tt.HasText("上下文占用") || !tt.HasText("主代理") {
				t.Errorf("上下文面板缺内容: %q", tt.Texts())
			}
			if err := tt.Click("文件"); err != nil {
				t.Fatalf("切回文件: %v", err)
			}
			if !tt.HasText("发布清单.md") {
				t.Errorf("文件面板缺交付物: %q", tt.Texts())
			}
			if narrow {
				if err := tt.Click("检查器"); err != nil {
					t.Fatalf("收起抽屉: %v", err)
				}
			}

			// 折叠与展开：工具详情默认不在树里，展开后出现，收起后再消失。
			if tt.HasText(toolDetail) {
				t.Error("工具详情默认不应展开")
			}
			// 自然时间轴：已完成步骤默认合并成「已执行 N 个步骤」，先展开合并行再点工具行。
			if err := clickInTimeline(tt, "本回合步骤"); err != nil {
				t.Fatalf("展开步骤合并行: %v", err)
			}
			tt.Advance(300 * time.Millisecond)
			if err := clickInTimeline(tt, "运行 python check_release.py"); err != nil {
				t.Fatalf("展开工具行: %v", err)
			}
			tt.Advance(300 * time.Millisecond)
			if !tt.HasText(toolDetail) {
				t.Errorf("展开后没有详情: %q", tt.Texts())
			}
			if err := tt.Click("运行 python check_release.py"); err != nil {
				t.Fatalf("收起工具行: %v", err)
			}
			tt.Advance(300 * time.Millisecond)
			if tt.HasText(toolDetail) {
				t.Error("收起后详情仍在")
			}

			// 点击会话切换内容。
			if tt.HasText(secondBody) {
				t.Error("切换前不该有第二个会话的消息")
			}
			// 窄于 NavCompactThreshold（1180）时左栏是 56 DIP 图标栏，任务标题不在栏里：
			// 先点任务所在分组的图标（可访问名「分组（N 项）」）弹出该组任务，再点任务。
			// 宽屏仍直接点左栏的任务行。断言（上抛、内容切换）不变。
			if err := clickTask(tt, size.w, "已完成（1 项）", titleSecond); err != nil {
				t.Fatalf("切换会话: %v", err)
			}
			if !slices.Equal(rec.selected, []string{"s2"}) {
				t.Errorf("切换没有上抛: %v", rec.selected)
			}
			if m.Selected.Peek() != "s2" || !tt.HasText(secondBody) {
				t.Errorf("切换后内容未更新: %q", tt.Texts())
			}

			// 切回来，确认折叠状态与草稿都还在。
			if err := clickTask(tt, size.w, "需要我处理（1 项）", titleFirst); err != nil {
				t.Fatalf("切回会话: %v", err)
			}
			if tt.HasText(toolDetail) {
				t.Error("切回会话后工具详情应仍是收起的")
			}

			// 草稿输入生效，提交只上抛、不清空。
			if err := tt.Focus("补充要求"); err != nil {
				t.Fatalf("聚焦输入框: %v", err)
			}
			tt.Type("先核对变更列表")
			tt.Advance(50 * time.Millisecond)
			if got := m.Draft.Peek(); got != "先核对变更列表" {
				t.Fatalf("草稿信号没有跟随输入: %q", got)
			}

			// 运行中禁止重复提交：发送按钮禁用，点击也不上抛。
			send, ok := tt.AccessByRole(ui.RoleButton, "发送")
			if !ok {
				t.Fatal("没有发送按钮")
			}
			if !send.Disabled {
				t.Error("运行中发送按钮应禁用")
			}
			_ = tt.Click("发送")
			if len(rec.submits) != 0 {
				t.Errorf("运行中提交了: %v", rec.submits)
			}

			// 审批条：有数据才显示；点击只上抛，界面不假装已执行。
			if !tt.HasText("需要审批") {
				t.Errorf("运行中应显示审批条: %q", tt.Texts())
			}
			if err := tt.Click("允许一次"); err != nil {
				t.Fatalf("点击允许一次: %v", err)
			}
			if !slices.Equal(rec.approvals, []string{"s1-a1:once"}) {
				t.Errorf("审批决定没有上抛: %v", rec.approvals)
			}
			if !tt.HasText("允许一次") {
				t.Error("视图自己把审批假装成已执行了")
			}

			// 运行结束：发送可用，提交上抛且草稿留给调用方清。
			m.SetDetail(demoDetail("s1", titleFirst, StateReady))
			tt.Advance(50 * time.Millisecond)
			if tt.HasText("需要审批") {
				t.Error("没有审批数据时不该显示审批条")
			}
			if send, ok := tt.AccessByRole(ui.RoleButton, "发送"); !ok || send.Disabled {
				t.Error("没有运行时应能发送")
			}
			if err := tt.Click("发送"); err != nil {
				t.Fatalf("发送: %v", err)
			}
			if !slices.Equal(rec.submits, []string{"先核对变更列表"}) {
				t.Errorf("提交文本不对: %v", rec.submits)
			}
			if m.Draft.Peek() == "" {
				t.Error("视图不应自己清空草稿（要等服务端受理）")
			}
			if err := tt.Click("验收"); err != nil {
				t.Fatalf("验收: %v", err)
			}
			if rec.accepts != 1 {
				t.Errorf("验收没有上抛: %d", rec.accepts)
			}

			// 工作预算：没有未跟踪的读取，没有大范围重建。
			if u := tt.Untracked(); len(u) > 0 {
				t.Errorf("未跟踪的读取: %v", u)
			}
			for _, r := range tt.Remakes() {
				if r.Made > 32 {
					t.Errorf("重建过大: %s 造了 %d 个节点", r.At, r.Made)
				}
			}
			if stats := tt.Stats(); stats.Frames == 0 {
				t.Error("没有绘制任何帧")
			}
			t.Logf("%s: stats %+v", size.name, tt.Stats())
		})
	}
}

// clickInTimeline 点击时间轴里的一行；不在视野里时在时间轴上逐步上滚再试（用户查历史的路径）。
func clickInTimeline(tt *ui.Tester, label string) error {
	err := tt.Click(label)
	for i := 0; err != nil && i < 40; i++ {
		r, ok := tt.Find("消息时间线")
		if !ok {
			return err
		}
		dy := float32(-60) // 默认上滚（列表跟随最新、停在底部）
		if at, ok := tt.Find(label); ok && at.Y+at.H/2 > r.Y+r.H/2 {
			dy = 60 // 目标在下半部被浮钮等挡住时下滚
		}
		tt.Scroll(r.Center(), 0, dy)
		tt.Advance(50 * time.Millisecond)
		err = tt.Click(label)
	}
	return err
}

// TestWorkbenchEmptyAndOffline 覆盖空态、模型未配置与断线态。
func TestWorkbenchEmptyAndOffline(t *testing.T) {
	rec := &recorder{}
	m := NewModel() // 连接中、模型未就绪、没有会话

	tt := openTester(t, m, rec.actions(), 1320, 860)
	defer tt.Close()

	// Lane C：新建入口已改名「新对话」；没有选中会话时中栏是新对话面板。
	if !tt.HasText("新对话") || !tt.HasText("新对话输入") {
		t.Errorf("没有选中会话时应进入新对话面板: %q", tt.Texts())
	}
	if !tt.HasText("还没有最近会话") {
		t.Errorf("没有会话时左栏应有空态: %q", tt.Texts())
	}
	if !tt.HasText("尚未配置模型") {
		t.Errorf("模型未配置应有提示: %q", tt.Texts())
	}
	if _, ok := tt.AccessNamed("打开设置"); !ok {
		t.Error("模型未配置时应能直达设置")
	}
	if !tt.HasText("正在连接服务") {
		t.Errorf("左栏应显示连接状态: %q", tt.Texts())
	}

	// 断线：错误态就地呈现，草稿保留，可以重试。
	m.SetConn(ConnOffline)
	m.SelectSession("s1")
	m.SetDetails(demoDetail("s1", titleFirst, StateStopped))
	m.SetDraft("这段草稿要保持")
	tt.Advance(50 * time.Millisecond)
	if !tt.HasText("与服务断开连接") {
		t.Errorf("断线应有错误态: %q", tt.Texts())
	}
	if _, ok := tt.AccessNamed("重试"); !ok {
		t.Error("断线时应能重试")
	}
	if m.Draft.Peek() != "这段草稿要保持" {
		t.Error("断线不应清空草稿")
	}
	if u := tt.Untracked(); len(u) > 0 {
		t.Errorf("未跟踪的读取: %v", u)
	}
}

// TestWorkbenchStreaming 覆盖最后一条流式正文：增量进入 markdown.Stream，
// 封口后切换成完成态。
func TestWorkbenchStreaming(t *testing.T) {
	rec := &recorder{}
	m := demoModel(StateRunning)
	tt := openTester(t, m, rec.actions(), 1320, 860)
	defer tt.Close()

	blockID := "s1-live"
	m.SetDetail(&SessionDetail{
		ID: "s1", Title: titleFirst, State: StateRunning, Model: "gpt-x",
		Blocks: []Block{{ID: blockID, Kind: KindText, Status: StatusStreaming}},
	})
	tt.Advance(50 * time.Millisecond)
	if !m.AppendChunk(blockID, "正在核对") {
		t.Fatal("增量被拒绝")
	}
	tt.Advance(time.Second)
	if !tt.HasText("正在核对") {
		t.Fatalf("流式正文没有显示: %q", tt.Texts())
	}
	if !m.AppendChunk(blockID, "中文输入法。") {
		t.Fatal("后续增量被拒绝")
	}
	tt.Advance(time.Second)
	if !tt.HasText("正在核对中文输入法。") {
		t.Errorf("流式正文不完整: %q", tt.Texts())
	}

	// 封口后同一行切到完成态，且不再接受迟到增量。
	if !m.SealChunk(blockID) {
		t.Fatal("封口被拒绝")
	}
	tt.Advance(time.Second)
	if !tt.HasText("正在核对中文输入法。") {
		t.Errorf("封口后正文不见: %q", tt.Texts())
	}
	if m.AppendChunk(blockID, "迟到") {
		t.Error("封口后的块接受了增量")
	}
	if d := m.Current(); d.Blocks[0].Status != StatusDone {
		t.Errorf("封口后状态 = %v", d.Blocks[0].Status)
	}
	if u := tt.Untracked(); len(u) > 0 {
		t.Errorf("未跟踪的读取: %v", u)
	}
}

// TestWorkbenchReduceMotion 确认减少动效下没有自绘动画持续请求帧。
func TestWorkbenchReduceMotion(t *testing.T) {
	rec := &recorder{}
	m := demoModel(StateRunning)
	tt := openTester(t, m, rec.actions(), 1320, 860)
	defer tt.Close()
	tt.SetReduceMotion(true)
	tt.Advance(time.Second)
	if tt.Animating() {
		t.Error("减少动效下仍报告动画中")
	}
	before := tt.Stats()
	tt.Advance(2 * time.Second)
	if n := tt.Stats().Frames - before.Frames; n != 0 {
		t.Errorf("静止时又画了 %d 帧", n)
	}
}
