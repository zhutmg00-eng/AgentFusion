package views

import (
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
)

// TestShotsPolish 出 ui-polish-2 的全界面对照截图（明暗各一套），覆盖对话 / 会话、新任务、
// 审阅、设置八个分区、产物页、并行卡片与回顾卡。只在设置 AF_SHOTS_DIR 时写文件：
//
//	AF_SHOTS_DIR=/path/to/shots go test -count=1 -run TestShotsPolish ./internal/views/
//
// 文件名 pNN-<界面>-<light|dark>.png。断言只检查每张图的主内容在场，不断言像素。
func TestShotsPolish(t *testing.T) {
	for _, mode := range []struct {
		suffix string
		dark   bool
	}{{"light", false}, {"dark", true}} {
		t.Run(mode.suffix, func(t *testing.T) {
			sfx := "-" + mode.suffix + ".png"
			shot := func(tt *ui.Tester, name string, want ...string) {
				t.Helper()
				writeShot(t, tt, name+sfx)
				for _, w := range want {
					if !tt.HasText(w) {
						t.Errorf("%s 缺少 %q", name, w)
					}
				}
			}

			// 对话：长文阅读（代码块、表格）+ 鼠标聚焦输入盒 + 悬停提示。
			{
				tt := openShell(t, conversationSample(false), mode.dark, 1320, 860)
				shot(tt, "p01-chat-reading", "验证方法")
				if err := tt.Click("补充要求"); err != nil {
					t.Fatal(err)
				}
				tt.Type("再补一条断线重连的用例")
				tt.Advance(time.Second)
				writeShot(t, tt, "p02-chat-focused"+sfx)
				if r, ok := tt.Find("重命名"); ok {
					tt.MoveTo(r.Center())
					tt.Advance(1500 * time.Millisecond)
					img := tt.Image()
					saveImage(t, img, "p03-chat-tooltip"+sfx)
				}
				tt.Close()
			}
			// 会话：运行中 3 子代理 + 审批；展开步骤详情。
			{
				tt := openShell(t, missionModel(3), mode.dark, 1320, 860)
				shot(tt, "p04-session-running", "需要审批 · 写入项目文件")
				scrollTimelineTop(tt)
				if err := tt.Click("本回合步骤"); err == nil {
					tt.Advance(time.Second)
					if err := tt.Click("已思考 12 秒"); err == nil { // ui-rich：思考行改名
						tt.Advance(time.Second)
					}
				}
				scrollTimelineTop(tt)
				shot(tt, "p05-session-steps")
				tt.Close()
			}
			// 并行卡片：全部返回后合并成一行，再展开。
			{
				m := missionModel(3)
				d := missionDetail(3)
				d.State, d.Approvals = StateIdle, nil
				for i := range d.Blocks {
					if d.Blocks[i].Kind == KindSubagent {
						d.Blocks[i].Status = StatusDone
					}
				}
				m.SetDetail(d)
				tt := openShell(t, m, mode.dark, 1320, 860)
				if err := tt.Click("并行执行详情"); err == nil {
					tt.Advance(time.Second)
				}
				shot(tt, "p06-parallel-cards")
				tt.Close()
			}
			// 回顾卡。
			{
				m := conversationSample(true)
				tt := openShellActions(t, m, mode.dark, 1320, 860, Actions{OnRecapJump: func(seq int) { m.JumpToMessage(seq) }})
				shot(tt, "p07-recap", "上次做到哪了")
				tt.Close()
			}
			// 新任务（空白）与带待办。
			{
				tt := openShell(t, emptySample(), mode.dark, 1320, 860)
				shot(tt, "p08-newtask-empty")
				tt.Close()
				m := demoModel(StateRunning)
				m.SetSessions([]SessionSummary{
					{ID: "s1", Title: "迁移设置页到原生视图", State: StateRunning, Approvals: 1, ProjectName: "AgentFusion"},
					{ID: "s3", Title: "整理新版交付清单", State: StateReady, ProjectName: "AgentFusion", UpdatedAt: "14h"},
					{ID: "s4", Title: "复核项目目录权限", State: StateNeedsAttention, ProjectName: "AgentFusion"},
				})
				m.SelectSession("")
				tt = openShell(t, m, mode.dark, 1320, 860)
				if err := tt.Click("等你处理"); err == nil {
					tt.Advance(time.Second)
				}
				shot(tt, "p09-newtask-inbox")
				tt.Close()
			}
			// 新任务工具条带模型下拉（目录来自启动拉取的 SettingsState）。
			{
				m := emptySample()
				m.SetSettings(SettingsState{
					Model: "gpt-x",
					Models: []ModelOption{
						{ID: "gpt-x", Name: "GPT X", Source: "catalog"},
						{ID: "gpt-y", Name: "GPT Y", Source: "catalog"},
						{ID: "deepseek-v4.1-long-name-preview", Name: "DeepSeek V4.1 (Long Name, Preview)", Source: "catalog"},
					},
				}, false)
				tt := openShell(t, m, mode.dark, 1320, 860)
				shot(tt, "p09b-newtask-modelmenu", "GPT X")
				tt.Close()
			}
			// 审阅队列。
			{
				m := navShotModel()
				SetReviewPreview(m, "r1-f3", "# 发布清单\n\n| 项 | 结果 |\n| --- | --- |\n| 中文输入 | 通过 |\n| 多屏缩放 | 待复测 |\n\n- 交付物：docs/发布清单.md")
				tt := openShell(t, m, mode.dark, 1320, 860)
				if err := tt.Click("审阅队列"); err != nil {
					t.Fatal(err)
				}
				shot(tt, "p10-review", "第 1 / 2 项")
				tt.Close()
			}
			// 设置八个分区。
			{
				m := demoModel(StateStopped)
				m.SetSettings(polishSettings(), true)
				for i, sec := range SettingsSections {
					m.OpenSettings(sec.Section)
					tt := openShell(t, m, mode.dark, 1320, 860)
					shot(tt, "p"+itoa(11+i)+"-settings-"+settingsSlug(sec.Section), sec.Label)
					tt.Close()
				}
			}
			// 产物页：有数据、项目页、空态。
			{
				m := emptySample()
				m.Artifacts.SetGroups(polishArtifactGroups())
				m.OpenArtifacts()
				tt := openShellActions(t, m, mode.dark, 1320, 860, Actions{OnOpenArtifactsProject: func(string) {}, OnSelectSession: func(string) {}})
				shot(tt, "p20-artifacts-home", "产物")
				tt.Close()

				m = emptySample()
				m.Artifacts.SetProject(&ArtifactProject{ProjectID: "p1", ProjectName: "AgentFusion", Total: 6, Items: polishArtifactItems()})
				m.OpenArtifactsProject("p1")
				tt = openShellActions(t, m, mode.dark, 1320, 860, Actions{OnSelectSession: func(string) {}})
				shot(tt, "p21-artifacts-project", "AgentFusion")
				tt.Close()

				m = emptySample()
				m.OpenArtifacts()
				tt = openShellActions(t, m, mode.dark, 1320, 860, Actions{})
				shot(tt, "p22-artifacts-empty")
				tt.Close()

				// 全量回填后：按类型分组、搜索无结果、加载中、窄窗。
				m = emptySample()
				m.Artifacts.SetGroups(polishArtifactGroups())
				m.Artifacts.SetAll(polishArtifactAll())
				m.OpenArtifacts()
				tt = openShellActions(t, m, mode.dark, 1320, 860, Actions{OnOpenArtifactsProject: func(string) {}})
				shot(tt, "p23-artifacts-all")
				m.Artifacts.GroupBy.Set(ArtifactsByType)
				tt.Advance(time.Second)
				shot(tt, "p24-artifacts-by-type")
				m.Artifacts.Query.Set("不存在的关键词")
				tt.Advance(time.Second)
				shot(tt, "p25-artifacts-search-empty")
				m.Artifacts.Query.Set("图标")
				tt.Advance(time.Second)
				shot(tt, "p26-artifacts-search")
				tt.Close()
				m.Artifacts.Query.Set("")
				tt = openShellActions(t, m, mode.dark, 1040, 700, Actions{OnOpenArtifactsProject: func(string) {}})
				shot(tt, "p27-artifacts-narrow")
				tt.Close()

				m = emptySample()
				m.OpenArtifacts()
				m.Artifacts.Loading.Set(true)
				tt = openShellActions(t, m, mode.dark, 1320, 860, Actions{})
				shot(tt, "p28-artifacts-loading")
				tt.Close()
			}
			// ui-rich：思考行、耗时分隔线、提问卡、左栏按项目与搜索、新对话首屏标志。
			richShots(t, mode.dark, sfx)
		})
	}
}

// saveImage 原样写一张图（不像 writeShot 那样把指针移开，悬停提示截图用）。
func saveImage(t *testing.T, img image.Image, name string) {
	t.Helper()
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
	if err := png.Encode(f, img); err != nil {
		t.Fatal(err)
	}
}

func settingsSlug(sec SettingsSection) string {
	return [...]string{"model", "approval", "subagents", "skills", "memory", "extensions", "automation", "about"}[sec]
}

func polishSettings() SettingsState {
	return SettingsState{
		Provider: "openai", GatewayURL: "https://api.openai.com/v1", Model: "gpt-x",
		APIKeyConfigured: true, CredentialPersistence: "os", ApprovalMode: "smart",
		Models: []ModelOption{{ID: "gpt-x"}, {ID: "gpt-x-mini"}}, GatewayOK: true,
		Subagents: []SubagentProfile{
			{Name: "worker", Description: "执行多步骤实现任务", Tools: []string{ToolsAll}, Source: "builtin"},
			{Name: "researcher", Description: "深度检索与资料核对", Tools: []string{"read", "grep"}, ReadOnly: true, Model: "gpt-x", ThinkingLevel: "high", Source: "builtin"},
		},
		Skills: []SkillInfo{
			{Name: "pdf-extract", Description: "提取 PDF 文本与表格", WhenToUse: "处理 PDF 附件时", Source: "builtin"},
			{Name: "release-notes", Description: "根据提交记录生成发布说明", Source: "workspace", SourcePath: "skills/release-notes"},
		},
		SkillReport: &SkillReport{Proposed: 1, Adopted: 1},
		SkillProposals: []SkillProposal{
			{ID: "p1", Title: "代码走读助手", Body: "按变更范围逐文件审读并给出风险清单。", Tags: []string{"review", "go"}, Status: "proposed"},
		},
		MemoryEntries: []MemoryEntry{
			{ID: "a0000007", Scope: "global", Content: "用户偏好中文回复", Pinned: true},
			{ID: "b0000008", Scope: "room", Content: "项目使用 Go 1.27"},
		},
		MemoryStats: &MemoryStats{Total: 2, Pinned: 1, ByScope: map[string]int{"global": 1, "room": 1}},
		MCP: &MCPSnapshot{TotalServers: 2, ConnectedServers: 1, TotalTools: 5, Servers: []MCPServer{
			{Name: "filesystem", State: "connected", Source: "global", Enabled: true, Transport: "stdio", ToolCount: 5},
			{Name: "search", State: "error", Source: "project", Enabled: false, Transport: "stdio", LastError: "spawn npx ENOENT"},
		}},
		Plugins: &PluginSnapshot{TotalPlugins: 1, ActivePlugins: 1, TotalTools: 3, TotalHooks: 1, Plugins: []PluginInfo{
			{ID: "notes", Name: "笔记工具", Version: "1.2.0", State: "active", Enabled: true, ToolCount: 3, HookCount: 1},
		}},
		Automation: &AutomationStatus{BrowserAvailable: true, BrowserDriver: "playwright-cli", BrowserSessions: 2, ComputerReason: "驱动未安装"},
		Version:    "0.4.1", Kernel: "node", KernelVersion: "22.19.0", DataRoot: `D:\AgentFusion\data`, WorkspaceRoot: `D:\work\af`,
		Wiring: []ModuleStatus{{Name: "模型连接", OK: true}, {Name: "桌面自动化", OK: false, Detail: "驱动未安装"}},
	}
}

// polishThumb 画一张合成缩略图（渐变 + 色块），给产物页截图用，不读磁盘。
func polishThumb(w, h int, a, b color.RGBA) *ui.Bitmap {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			f := float64(x+y) / float64(w+h)
			img.Set(x, y, color.RGBA{
				uint8(float64(a.R)*(1-f) + float64(b.R)*f),
				uint8(float64(a.G)*(1-f) + float64(b.G)*f),
				uint8(float64(a.B)*(1-f) + float64(b.B)*f), 255,
			})
		}
	}
	for y := h / 3; y < h*2/3; y++ {
		for x := w / 4; x < w/2; x++ {
			img.Set(x, y, color.RGBA{255, 255, 255, 200})
		}
	}
	return ui.NewBitmap(img)
}

func polishArtifactItems() []ArtifactItem {
	return []ArtifactItem{
		{ID: "a1", Title: "应用图标-v3.png", Type: "image", Version: 3, SessionTitle: "设计应用图标", DeliveredAt: "今天 14:20", Thumb: polishThumb(320, 240, color.RGBA{93, 156, 220, 255}, color.RGBA{40, 70, 130, 255})},
		{ID: "a2", Title: "发布说明.md", Type: "document", Version: 2, SessionTitle: "整理 0.4.1 发布说明", DeliveredAt: "今天 11:05",
			Excerpt: "# AgentFusion 0.4.1\n\n恢复原生工作区，加固项目交付。\n\n- 产物页按项目与类型浏览\n- 对话里的代码块与表格改为发丝线\n- 修复断线重连后的重复通知"},
		{ID: "a3", Title: "落地页.html", Type: "code", Version: 1, SessionTitle: "做产品落地页", DeliveredAt: "昨天 18:40",
			Excerpt: "<!doctype html><html><head><title>AgentFusion · 多代理桌面工作台</title><style>body{}</style></head><body><h1>一个对话，调度一组代理</h1><p>把复杂任务拆给子代理并行完成，审批与交付都在一处。</p></body></html>"},
		{ID: "a4", Title: "验收记录.csv", Type: "table", Version: 1, SessionTitle: "整理验收记录", DeliveredAt: "昨天 09:12",
			Excerpt: "项,结果,备注\n中文输入,通过,\n多屏缩放,待复测,150%\n暗色主题,通过,"},
		{ID: "a5", Title: "空状态插画.png", Type: "image", Version: 1, SessionTitle: "设计空状态", DeliveredAt: "12 月 28 日", Thumb: polishThumb(320, 240, color.RGBA{236, 220, 196, 255}, color.RGBA{170, 130, 90, 255})},
		{ID: "a6", Title: "安装包.zip", Type: "archive", Version: 4, SessionTitle: "打包 Windows 版", DeliveredAt: "12 月 26 日"},
	}
}

// polishArtifactAll 是入口回填的全量列表（跨项目，每份带项目）。
func polishArtifactAll() []ArtifactItem {
	items := polishArtifactItems()
	for i := range items {
		items[i].ProjectID, items[i].ProjectName = "p1", "AgentFusion"
	}
	items[3].ProjectID, items[3].ProjectName = "p2", "用户研究"
	items[4].ProjectID, items[4].ProjectName = "p2", "用户研究"
	items[5].ProjectID, items[5].ProjectName = "p3", "发布工程"
	extra := []ArtifactItem{
		{ID: "a7", Title: "go.mod 升级脚本.sh", Type: "code", Version: 1, ProjectID: "p1", ProjectName: "AgentFusion", DeliveredAt: "12 月 24 日", Excerpt: "#!/usr/bin/env bash\nset -euo pipefail\ncd native\ngo get github.com/egoist/mygo@v1.0.0-beta.19\ngo mod tidy\ngo test ./..."},
		{ID: "a8", Title: "访谈结论.pdf", Type: "document", Version: 1, ProjectID: "p2", ProjectName: "用户研究", DeliveredAt: "12 月 22 日"},
	}
	return append(items, extra...)
}

func polishArtifactGroups() []ArtifactGroup {
	items := polishArtifactItems()
	return []ArtifactGroup{
		{ProjectID: "p1", ProjectName: "AgentFusion", Total: 6, Latest: []ArtifactItem{items[0], items[1], items[2]}},
		{ProjectID: "p2", ProjectName: "用户研究", Total: 2, Latest: []ArtifactItem{items[3], items[4]}},
		{ProjectID: "p3", ProjectName: "发布工程", Total: 1, Latest: []ArtifactItem{items[5]}},
	}
}
