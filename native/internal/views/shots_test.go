package views

import (
	"image/png"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"agentfusion/native/internal/components"
)

// 截图验收（DEV_CONVENTIONS §2.4：绘图/截图类测试串行）。
//
// 默认只渲染并断言、不写文件；设置 AF_SHOTS_DIR 时把 PNG 写到该目录（不进仓库）：
//
//	AF_SHOTS_DIR=/path/to/shots go test -count=1 -run TestShots ./internal/views/
//
// 字体：正式字体常量是 Windows 字体族（components.FontUI 等）。沙箱/CI 没有这些字体时，
// 只在测试进程里注册 AF_FONT_DIR 下的 Noto Sans SC / JetBrains Mono。
// Windows 默认使用系统字体目录的 Noto Sans SC 和 Consolas。找不到字体文件就跳过。

var shotFontsOnce sync.Once
var shotFontsErr error

func registerShotFonts(t *testing.T) {
	t.Helper()
	shotFontsOnce.Do(func() {
		dir := os.Getenv("AF_FONT_DIR")
		sansName, monoName := "NotoSansSC.ttf", "JetBrainsMono.ttf"
		if dir == "" && runtime.GOOS == "windows" {
			dir = filepath.Join(os.Getenv("SystemRoot"), "Fonts")
			sansName, monoName = "NotoSansSC-VF.ttf", "consola.ttf"
		} else if dir == "" {
			dir = "/workspace/tools/fonts"
		}
		sans, err := os.ReadFile(filepath.Join(dir, sansName))
		if err != nil {
			shotFontsErr = err
			return
		}
		mono, err := os.ReadFile(filepath.Join(dir, monoName))
		if err != nil {
			shotFontsErr = err
			return
		}
		for _, fam := range []string{components.FontUI, components.FontLatin} {
			if err := ui.RegisterFont(sans, fam); err != nil {
				shotFontsErr = err
				return
			}
		}
		shotFontsErr = ui.RegisterFont(mono, components.FontMono)
	})
	if shotFontsErr != nil {
		t.Skipf("截图字体不可用：%v", shotFontsErr)
	}
}

// openShell 像正式入口一样渲染：Shell（标题栏 + 内容层）包住工作台，明暗由 dark 锁定。
func openShell(t *testing.T, m *Model, dark bool, w, h float32) *ui.Tester {
	t.Helper()
	registerShotFonts(t)
	return openShellActions(t, m, dark, w, h, Actions{})
}

func openShellActions(t *testing.T, m *Model, dark bool, w, h float32, a Actions) *ui.Tester {
	t.Helper()
	registerShotFonts(t)
	tt := ui.NewTesterWith(func() {
		th := components.ApplyFluent(ui.Current(), false)
		th.SetDark(dark)
		Workbench(m, a)()
	}, w, h, ui.TesterOptions{Now: time.Unix(1767000000, 0)})
	// AF_SHOTS_SCALE=1.25 / 1.5 按分数 DPI 出图（设备像素 = DIP × 缩放），用来检查 MyGo 升级后
	// 整像素对齐有没有带来布局回归；不设时是 1.0，现有截图与断言不变。
	if v, err := strconv.ParseFloat(os.Getenv("AF_SHOTS_SCALE"), 32); err == nil && v > 0 {
		tt.SetScale(float32(v))
	}
	return tt
}

func writeShot(t *testing.T, tt *ui.Tester, name string) {
	t.Helper()
	tt.MoveTo(ui.Point{X: 80, Y: 2}) // 指针停在标题栏空白处，避免悬停态进截图
	tt.Advance(2 * time.Second)
	dir := os.Getenv("AF_SHOTS_DIR")
	if dir == "" {
		return
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	f, err := os.Create(filepath.Join(dir, name))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := png.Encode(f, tt.Image()); err != nil {
		t.Fatal(err)
	}
}

func TestShots(t *testing.T) {
	for _, mode := range []struct {
		suffix string
		dark   bool
	}{{"light", false}, {"dark", true}} {
		t.Run(mode.suffix, func(t *testing.T) {
			// 工作台（新对话第一屏：无方式卡、无标题引导，光标落输入框）。
			{
				m := demoModel(StateRunning)
				m.SelectSession("")
				_ = m.AddAttachment("验收记录.md", []byte("# 验收\n"))
				tt := openShell(t, m, mode.dark, 1320, 860)
				writeShot(t, tt, "01-workbench-"+mode.suffix+".png")
				if !tt.HasText("新对话") || !tt.HasText("新对话输入") {
					t.Errorf("工作台缺内容: %q", tt.Texts())
				}
				tt.Close()
			}
			// 会话：运行中 + 审批 InfoBar + 展开一个工具行。
			{
				m := demoModel(StateRunning)
				tt := openShell(t, m, mode.dark, 1320, 860)
				if err := tt.Click("本回合步骤"); err != nil {
					t.Fatalf("展开合并步骤: %v", err)
				}
				tt.Advance(300 * time.Millisecond)
				if err := tt.Click("运行 python check_release.py"); err != nil {
					t.Fatalf("展开工具行: %v", err)
				}
				writeShot(t, tt, "02-session-running-"+mode.suffix+".png")
				if !tt.HasText("需要审批") || !tt.HasText("等待审批") {
					t.Errorf("会话缺审批: %q", tt.Texts())
				}
				tt.Close()
			}
			// 会话：待验收 + 窄窗抽屉。
			{
				m := demoModel(StateReady)
				tt := openShell(t, m, mode.dark, 1040, 700)
				if err := tt.Click("检查器"); err != nil {
					t.Fatalf("打开抽屉: %v", err)
				}
				writeShot(t, tt, "03-session-review-narrow-"+mode.suffix+".png")
				if !tt.HasText("待验收") || !tt.HasText("发布清单.md") {
					t.Errorf("待验收/抽屉缺内容: %q", tt.Texts())
				}
				tt.Close()
			}
			// 设置 › 模型连接、审批。
			{
				m := demoModel(StateStopped)
				m.SetSettings(SettingsState{
					Provider: "openai", GatewayURL: "https://api.openai.com/v1", Model: "gpt-x",
					APIKeyConfigured: true, CredentialPersistence: "os", ApprovalMode: "smart",
					Models: []ModelOption{{ID: "gpt-x"}, {ID: "gpt-x-mini"}}, GatewayOK: true,
					ModelNotice: "已保存连接。",
				}, true)
				m.OpenSettings(SettingsModel)
				tt := openShell(t, m, mode.dark, 1320, 860)
				writeShot(t, tt, "04-settings-model-"+mode.suffix+".png")
				if !tt.HasText("模型连接") {
					t.Errorf("设置缺内容: %q", tt.Texts())
				}
				if err := tt.Click("审批"); err != nil {
					t.Fatalf("切到审批: %v", err)
				}
				writeShot(t, tt, "05-settings-approval-"+mode.suffix+".png")
				tt.Close()
			}
			// lane-forms：新对话页——大输入卡 + 资料胶囊 + 可展开的「等你处理」（方式卡已随预设迁移到技能移除）。
			{
				m := demoModel(StateRunning)
				m.SetSessions([]SessionSummary{
					{ID: "s1", Title: "迁移设置页到原生视图", State: StateRunning, Approvals: 1, ProjectName: "AgentFusion", Mode: "协作执行"},
					{ID: "s3", Title: "整理新版交付清单", State: StateReady, ProjectName: "AgentFusion", Mode: "文档交付"},
					{ID: "s4", Title: "复核项目目录权限", State: StateNeedsAttention, ProjectName: "AgentFusion", Mode: "协作执行"},
					{ID: "s5", Title: "调研 MyGo 列表虚拟化开销", State: StateRunning, ProjectName: "AgentFusion", Mode: "深度调研"},
				})
				m.SelectSession("")
				m.SetDraft("把检查器改成可停靠的右侧抽屉，窗口窄于 1180 时自动收起，并补上 1040×700 的截图测试。")
				_ = m.AddAttachment("检查器抽屉草图.md", []byte("# 草图\n"+string(make([]byte, 2048))))
				_ = m.AddAttachment("MYGO_SCREENS.md", []byte("# 验收\n"))
				tt := openShell(t, m, mode.dark, 1320, 860)
				writeShot(t, tt, "forms-newtask-"+mode.suffix+".png")
				if err := tt.Click("等你处理"); err != nil {
					t.Fatal(err)
				}
				writeShot(t, tt, "inbox-"+mode.suffix+".png")
				if !tt.HasText("等你处理") || !tt.HasText("去审批") || !tt.HasText("去验收") || !tt.HasText("需要处理") {
					t.Errorf("新对话页缺「等你处理」: %q", tt.Texts())
				}
				tt.Close()
				// 宽窗：「等你处理」仍在下方。
				tt = openShell(t, m, mode.dark, 1600, 900)
				writeShot(t, tt, "forms-newtask-wide-"+mode.suffix+".png")
				if !tt.HasText("等你处理") {
					t.Errorf("宽窗缺「等你处理」: %q", tt.Texts())
				}
				tt.Close()
			}
			// lane-forms：设置 › 模型连接（滚到模型目录 + 验证结果）。
			{
				m := demoModel(StateStopped)
				m.SetSettings(SettingsState{
					Provider: "deepseek", GatewayURL: "https://api.deepseek.com/v1", Model: "deepseek-chat",
					APIKeyConfigured: true, CredentialPersistence: "os", ApprovalMode: "ask",
					Models:     []ModelOption{{ID: "deepseek-chat"}, {ID: "deepseek-reasoner"}, {ID: "deepseek-coder"}},
					GatewayOK:  true,
					VerifyDone: true, VerifyOK: true, VerifyModelID: "deepseek-reasoner", VerifyMessage: "响应 820 ms",
				}, true)
				m.OpenSettings(SettingsModel)
				tt := openShell(t, m, mode.dark, 1320, 860)
				tt.Scroll(ui.Point{X: 760, Y: 430}, 0, 600)
				writeShot(t, tt, "forms-settings-model-catalog-"+mode.suffix+".png")
				tt.Scroll(ui.Point{X: 760, Y: 430}, 0, 3000)
				writeShot(t, tt, "aux-"+mode.suffix+".png")
				if !tt.HasText("验证通过（deepseek-reasoner）") {
					t.Errorf("缺验证结果: %q", tt.Texts())
				}
				tt.Close()
			}
			// lane-forms：会话输入区——运行中（停止本轮）与空闲（聚焦光环 + 草稿）。
			{
				m := demoModel(StateRunning)
				tt := openShell(t, m, mode.dark, 1320, 860)
				writeShot(t, tt, "forms-composer-running-"+mode.suffix+".png")
				if !tt.HasText("停止本轮") || !tt.HasText("运行中，可先写下一条") {
					t.Errorf("运行中输入区缺内容: %q", tt.Texts())
				}
				tt.Close()
			}
			{
				m := demoModel(StateReady)
				tt := openShell(t, m, mode.dark, 1320, 860)
				if err := tt.Focus("补充要求"); err != nil {
					t.Fatalf("聚焦输入框: %v", err)
				}
				tt.Type("先核对变更列表，再补 1040×700 的截图")
				writeShot(t, tt, "forms-composer-idle-"+mode.suffix+".png")
				if tt.HasText("停止本轮") {
					t.Errorf("空闲时不应有停止本轮")
				}
				tt.Close()
			}
		})
	}
}

// ---------- lane-timeline（PR5–PR8）截图 ----------

// missionDetail 是一个运行中的协作任务：理解 → 执行 → 委派（n 个子代理）+ 主代理流式小结 + 审批。
func missionDetail(n int) *SessionDetail {
	ms := func(v int) time.Duration { return time.Duration(v) * time.Millisecond }
	blocks := []Block{
		{ID: "u1", Kind: KindText, User: true, Status: StatusDone, Body: "把旧网页的「模型连接」和「审批」两个设置区迁移成 MyGo 原生视图，保留只写密钥语义，补齐离线测试。"},
		{ID: "t1", Kind: KindTool, Status: StatusDone, Title: "读取 docs/MYGO_SCREENS.md", Elapsed: ms(18), Body: "1,204 行 · 命中 §2 设置、§3 审批"},
		{ID: "t2", Kind: KindTool, Status: StatusDone, Title: "读取 web/js/settings.js", Elapsed: ms(22), Body: "612 行"},
		{ID: "th1", Kind: KindThinking, Status: StatusDone, Elapsed: ms(12400), Body: "两个区相互独立：模型连接涉及服务商目录、网关、只写密钥和验证；审批区复用内联审批组件。\n原生版需要区分保持 / 替换 / 清除三种意图。"},
		{ID: "c1", Kind: KindText, Status: StatusDone, Body: "范围确认：**模型连接**（服务商、网关地址、只写密钥、模型验证）和 **审批模式**（smart / ask / yolo）。两区相互独立，适合并行。"},
		{ID: "t3", Kind: KindTool, Status: StatusDone, Title: "读取 native/internal/views/settings.go", Elapsed: ms(31), Body: "743 行"},
		{ID: "t4", Kind: KindTool, Status: StatusDone, Title: "运行 go test ./internal/views/...", Elapsed: ms(4200), Body: "ok  agentfusion/native/internal/views  4.18s\n现有 13 个用例全部通过。"},
		{ID: "t5", Kind: KindTool, Status: StatusDone, Title: "写入 native/internal/views/provider_catalog.go", Elapsed: ms(64), Body: "+86 行"},
		{ID: "c2", Kind: KindText, Status: StatusDone, Body: "已有骨架和 13 个通过的用例。我先生成了单一来源的服务商目录 `provider_catalog.go`，接下来把工作委派给子代理并行。"},
	}
	subs := []Block{
		{ID: "sa1", Kind: KindSubagent, Status: StatusStreaming, Title: "worker", Model: "gpt-5.1-codex", Target: "实现模型连接区", Elapsed: ms(126000), Body: "读取 provider_catalog.go\n生成 connectionSection()\n请求写入 settings.go"},
		{ID: "sa2", Kind: KindSubagent, Status: StatusDone, Title: "explore", Model: "gpt-5.1-mini", Target: "盘点旧网页审批交互", Elapsed: ms(108000), Body: "检索 web/js/approval*.js\n4 种裁决，永久需二次确认"},
		{ID: "sa3", Kind: KindSubagent, Status: StatusStreaming, Title: "reviewer", Model: "claude-sonnet-4.5", Target: "审查只写密钥处理", Elapsed: ms(52000), Body: "读取 model.go\n比对 SettingsAPIKey 清空时机…"},
		{ID: "sa4", Kind: KindSubagent, Status: StatusFailed, Title: "worker·2", Model: "gpt-5.1-codex", Target: "迁移审批区", Elapsed: ms(41000), Body: "路径不在授权范围"},
		{ID: "sa5", Kind: KindSubagent, Status: StatusDone, Title: "researcher", Model: "gpt-5.1-mini", Target: "收集 Win11 设置页规范", Elapsed: ms(73000), Body: "SettingsCard 最小高 64"},
	}
	for i := range subs {
		subs[i].ParallelID = "mission/settings"
		subs[i].RunID = subs[i].ID
	}
	blocks = append(blocks, subs[:n]...)
	blocks = append(blocks, Block{ID: "live", Kind: KindText, Status: StatusDone,
		Body: "**explore 已返回**：旧网页的审批共有 4 种裁决——拒绝、允许一次、本会话、永久；其中「永久」必须二次确认。\n\n- 审批区直接复用内联审批组件\n- 等 worker 写入 `settings.go` 后合并 reviewer 的意见再进入汇总"})
	return &SessionDetail{
		ID: "s1", Title: "迁移设置页到原生视图", Mode: "协作执行", ProjectName: "AgentFusion", Model: "gpt-5.1-codex",
		State: StateRunning, Blocks: blocks,
		Inputs: []FileItem{{ID: "f1", Name: "设置页需求.md", Role: FileInput, Size: 6144}},
		Approvals: []Approval{{
			ID: "ap1", Source: "worker", Tool: "写入项目文件", Reason: "新增模型连接区视图与 12 行测试辅助",
			Target: "native/internal/views/settings.go", Detail: "+148 −23 · 2 个函数 · 不触及密钥存储",
		}},
		Usage: ContextUsage{HasData: true, Used: 61440, Limit: 128000, Main: 38000, Sub: 23440},
	}
}

func missionModel(n int) *Model {
	m := demoModel(StateRunning)
	// 左栏这一行与会话头保持同一个任务（标题、项目、模型），截图里两处不打架。
	ss := append([]SessionSummary(nil), m.Sessions.Peek()...)
	ss[0].Title, ss[0].ProjectName, ss[0].Model = "迁移设置页到原生视图", "AgentFusion", "gpt-5.1-codex"
	m.SetSessions(ss)
	m.SetDetail(missionDetail(n))
	return m
}

// scrollTimelineTop 把时间轴滚到最上面（截图看阶段与车道全貌）。
func scrollTimelineTop(tt *ui.Tester) {
	r, ok := tt.Find("消息时间线")
	if !ok {
		return
	}
	for i := 0; i < 30; i++ {
		tt.Scroll(r.Center(), 0, -200)
	}
	tt.Advance(time.Second)
}

func scrollTimelineBy(tt *ui.Tester, dy float32) {
	if r, ok := tt.Find("消息时间线"); ok {
		tt.Scroll(r.Center(), 0, dy)
		tt.Advance(time.Second)
	}
}

func TestShotsTimeline(t *testing.T) {
	for _, mode := range []struct {
		suffix string
		dark   bool
	}{{"light", false}, {"dark", true}} {
		t.Run(mode.suffix, func(t *testing.T) {
			// 运行中：3 子代理车道 + 审批 InfoBar（时间轴停在最新）。
			{
				tt := openShell(t, missionModel(3), mode.dark, 1320, 860)
				writeShot(t, tt, "tl-01-running-3lanes-"+mode.suffix+".png")
				if !tt.HasText("需要审批 · 写入项目文件") || !tt.HasText("委派") {
					t.Errorf("缺内容: %q", tt.Texts())
				}
				tt.Close()
			}
			// 5 子代理：前 2 车道 + 「+3 个子代理」卡；再展开 +N。
			{
				tt := openShell(t, missionModel(5), mode.dark, 1320, 860)
				scrollTimelineBy(tt, -200)
				writeShot(t, tt, "tl-02-5lanes-more-"+mode.suffix+".png")
				if !tt.HasText("已执行") {
					t.Errorf("缺合并步骤行: %q", tt.Texts())
				}
				if err := clickInTimeline(tt, "更多子代理"); err != nil {
					t.Fatalf("展开子代理: %v", err)
				}
				scrollTimelineBy(tt, 170)
				writeShot(t, tt, "tl-03-5lanes-expanded-"+mode.suffix+".png")
				tt.Close()
			}
			// 行内永久确认。
			{
				tt := openShell(t, missionModel(3), mode.dark, 1320, 860)
				if err := tt.Click("永久允许…"); err != nil {
					t.Fatalf("永久允许: %v", err)
				}
				writeShot(t, tt, "tl-04-inline-always-"+mode.suffix+".png")
				if !tt.HasText("确认永久允许") {
					t.Errorf("缺行内确认: %q", tt.Texts())
				}
				tt.Close()
			}
			// 展开的步骤：展开「理解」阶段折叠行与其中的思考详情。
			{
				tt := openShell(t, missionModel(3), mode.dark, 1320, 860)
				scrollTimelineTop(tt)
				if err := tt.Click("本回合步骤"); err != nil {
					t.Fatalf("展开合并步骤: %v", err)
				}
				tt.Advance(time.Second)
				if err := tt.Click("思考过程"); err != nil {
					t.Fatalf("展开思考: %v", err)
				}
				tt.Advance(time.Second)
				scrollTimelineTop(tt)
				writeShot(t, tt, "tl-05-steps-expanded-"+mode.suffix+".png")
				if !tt.HasText("原生版需要区分") {
					t.Errorf("思考详情未展开: %q", tt.Texts())
				}
				tt.Close()
			}
		})
	}
}

// ---------- lane-nav：分组左栏、图标栏、检查器两页、审阅队列 ----------

func navShotModel() *Model {
	m := NewModel()
	m.SetConn(ConnOnline)
	m.SetModelReady(true)
	m.SetProjects([]Project{{ID: "p1", Name: "产品研发"}, {ID: "p2", Name: "文档站点"}})
	m.SetSessions([]SessionSummary{
		{ID: "n1", Title: "迁移设置页到新版控件", State: StateRunning, Approvals: 2, ProjectID: "p1", ProjectName: "产品研发"},
		{ID: "n2", Title: "修复导出 PDF 乱码", State: StateNeedsAttention, ProjectID: "p1", ProjectName: "产品研发"},
		{ID: "n3", Title: "整理多屏缩放复测记录", State: StateRunning, ProjectID: "p1", ProjectName: "产品研发"},
		{ID: "r1", Title: reviewTitle1, State: StateReady, ProjectID: "p1", ProjectName: "产品研发"},
		{ID: "r2", Title: reviewTitle2, State: StateReady, ProjectID: "p2", ProjectName: "文档站点"},
		{ID: "d1", Title: "梳理快捷键冲突", State: StateAccepted, ProjectID: "p2", ProjectName: "文档站点", UpdatedAt: "昨天"},
		{ID: "d2", Title: "调研 Markdown 分块", State: StateStopped, ProjectID: "p1", ProjectName: "产品研发", UpdatedAt: "周一"},
	})
	d := demoDetail("r1", reviewTitle1, StateReady)
	m.SetDetails(d, demoDetail("r2", reviewTitle2, StateReady), demoDetail("n1", "迁移设置页到新版控件", StateRunning))
	m.SelectSession("r1")
	return m
}

func TestShotsNav(t *testing.T) {
	for _, mode := range []struct {
		suffix string
		dark   bool
	}{{"light", false}, {"dark", true}} {
		t.Run(mode.suffix, func(t *testing.T) {
			// 分组工作台 + 检查器文件页。
			{
				m := navShotModel()
				tt := openShell(t, m, mode.dark, 1320, 860)
				writeShot(t, tt, "nav-01-groups-files-"+mode.suffix+".png")
				if !tt.HasText("需要我处理") || !tt.HasText("交付物") {
					t.Errorf("分组/检查器缺内容: %q", tt.Texts())
				}
				if err := tt.Click("上下文"); err != nil {
					t.Fatal(err)
				}
				writeShot(t, tt, "nav-02-inspector-context-"+mode.suffix+".png")
				if !tt.HasText("上下文水位与用量") || !tt.HasText("任务信息") {
					t.Errorf("上下文页缺内容: %q", tt.Texts())
				}
				for _, label := range []string{"切换侧栏", "检查器"} {
					if err := tt.Click(label); err != nil {
						t.Fatal(err)
					}
				}
				writeShot(t, tt, "nav-05-panels-collapsed-"+mode.suffix+".png")
				if !tt.HasText(reviewTitle1) || tt.HasText("上下文水位与用量") || tt.HasText("Ctrl+N") {
					t.Errorf("收起两侧面板时应保留任务标题: %q", tt.Texts())
				}
				tt.Close()
			}
			// 窄窗图标栏 + 弹出分组。
			{
				m := navShotModel()
				tt := openShell(t, m, mode.dark, 1100, 760)
				if err := tt.Click("需要我处理（2 项）"); err != nil {
					t.Fatal(err)
				}
				writeShot(t, tt, "nav-03-rail-flyout-"+mode.suffix+".png")
				if !tt.HasText("修复导出 PDF 乱码") {
					t.Errorf("弹出层缺任务: %q", tt.Texts())
				}
				tt.Close()
			}
			// 审阅队列（带预览）。
			{
				m := navShotModel()
				SetReviewPreview(m, "r1-f3", "# 发布清单\n\n| 项 | 结果 |\n| --- | --- |\n| 中文输入 | 通过 |\n| 多屏缩放 | 待复测 |\n\n- 交付物：docs/发布清单.md\n- 变更编号：**18 项**已核对")
				tt := openShell(t, m, mode.dark, 1320, 860)
				if err := tt.Click("审阅队列"); err != nil {
					t.Fatal(err)
				}
				writeShot(t, tt, "nav-04-review-"+mode.suffix+".png")
				if !tt.HasText("第 1 / 2 项") {
					t.Errorf("审阅页缺内容: %q", tt.Texts())
				}
				tt.Close()
			}
		})
	}
}
