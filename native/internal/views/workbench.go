package views

import (
	"context"
	"fmt"
	"strings"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/transfer"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"

	"agentfusion/native/internal/components"
)

// Actions 是视图上抛给入口的动作回调。
//
// 视图不在内部假装任何决定已经生效：提交、停止、验收、审批裁决、设置保存、
// 删除与重命名都只调用这里，由入口发请求、等服务确认、再更新 Model。
// 没有接线时（回调为 nil）点击什么都不发生，界面也不会自己改状态。
type Actions struct {
	// OnSubmit 提交追问（或在未提供 OnCreateTask 时提交新任务）。
	// 只有服务端受理成功后，调用方才 ClearDraft。
	OnSubmit func(text, markdown string)
	// OnSubmitScoped 是带只读范围的提交（01-natural-dialog.md §02「用户对权限有最终控制」）：
	// scope ∈ {ReadOnlyOff, ReadOnlyTurn, ReadOnlySession}，wire 值 "" / "turn" / "session"。
	OnSubmitScoped func(text, markdown string, scope ReadOnlyScope)
	// OnSetReadOnly 在既有会话中直接切换/关闭「会话只读」（PATCH /api/sessions/:id）。
	OnSetReadOnly func(scope ReadOnlyScope)
	// OnCreateTask 提交新任务表单（含预设、项目、标题、资料条、思考强度）。
	OnCreateTask func(req NewTaskSubmit)
	// OnPickAttachments 打开系统文件对话框选择并校验参考资料。
	OnPickAttachments func()
	// OnStop 停止当前回合（需要从快照取得 turn_id，由入口决定）。
	OnStop func()
	// OnAccept 验收当前会话。
	OnAccept func()
	// OnDeleteSession 确认删除某个会话（DELETE /api/sessions/:id）。
	OnDeleteSession func(id string)
	// OnRenameSession 重命名某个会话（PATCH /api/sessions/:id {title}）。
	OnRenameSession func(id, title string)
	// OnApproval 上报一条审批裁决：请求 ID 与决定。
	OnApproval func(id string, d ApprovalDecision)
	// OnNewTask 开始新任务。
	OnNewTask func()
	// OnSelectSession 切换到某个会话（模型已切好，入口去拉最新快照）。
	OnSelectSession func(id string)
	// OnSelectProject 项目筛选变化（模型已改好，入口可按需刷新）。
	OnSelectProject func(id string)
	// OnRefresh 重试连接或重新拉取快照。
	OnRefresh func()
	// OnOpenSettings 打开设置（默认打开模型连接区）。
	OnOpenSettings func()
	// OnOpenSettingsSection 打开设置并定位到指定区。
	OnOpenSettingsSection func(sec SettingsSection)
	// OnSelectSettingsSection 在设置弹窗内切换分区（模型已切好，入口按需预取该区数据）。
	OnSelectSettingsSection func(sec SettingsSection)
	// OnSaveConnection 保存模型连接配置（apiKey==nil 保留现有密钥；"" 清除；非空写入/替换）。
	OnSaveConnection func(provider, gatewayURL string, apiKey *string)
	// OnSaveAuxSettings 保存辅助模型配置（PUT /api/settings {aux:...}，BUG-05）。
	OnSaveAuxSettings func(req AuxSettingsSubmit)
	// OnSelectModel 设置默认模型（PUT /api/settings {model}）。
	OnSelectModel func(modelID string)
	// OnRefreshModels 刷新模型目录（POST /api/models/refresh + GET /api/models）。
	OnRefreshModels func()
	// OnVerifyModel 显式验证手动模型 ID（POST /api/models/verify）。
	OnVerifyModel func(modelID string)
	// OnSetApprovalMode 切换审批模式（PUT /api/approval/mode）。
	OnSetApprovalMode func(mode string)
	// OnCheckUpdate 显式检查版本更新（GET /api/update/status）。
	OnCheckUpdate func()

	// Subagents
	OnRefreshSubagents func() // GET /api/agents
	// Skills
	OnRefreshSkills       func()                    // GET /api/skills + /api/skills/proposals
	OnReviewSkillProposal func(id, decision string) // POST /api/skills/proposals/:id/review {decision}
	OnAdoptSkillProposal  func(id string)           // POST /api/skills/proposals/:id/adopt
	// Memory
	OnRefreshMemory func()                                       // GET /api/memory
	OnSearchMemory  func(query string)                           // GET /api/memory/search?q=
	OnAddMemory     func(content string, pinned bool)            // POST /api/memory
	OnUpdateMemory  func(id string, content string, pinned bool) // PUT /api/memory/:id
	OnDeleteMemory  func(id string)                              // DELETE /api/memory/:id
	// Extensions
	OnRefreshExtensions func()                           // GET /api/mcp + GET /api/plugins
	OnReloadMCP         func()                           // POST /api/mcp/reload
	OnReloadPlugins     func()                           // POST /api/plugins/reload
	OnAddMCPServer      func(name, command, args string) // POST /api/mcp/servers
	OnRemoveMCPServer   func(name string)                // DELETE /api/mcp/servers/:name
	OnToggleMCPServer   func(name string, enable bool)   // POST /api/mcp/servers/:name/(connect|disconnect)
	OnInstallPlugin     func(sourceDir string)           // POST /api/plugins/install
	OnRemovePlugin      func(id string)                  // DELETE /api/plugins/:id
	// Automation
	OnRefreshAutomation func() // GET /api/automation/status?refresh=1
	OnAutomationKill    func() // POST /api/automation/kill {stopped:true}
	OnAutomationResume  func() // POST /api/automation/kill {stopped:false} 清除紧急停止
	// OnToggleTheme 切换明暗主题。
	OnToggleTheme func()
	// OnOpenFile 打开检查器里的文件预览。
	OnOpenFile func(id string)
	// LoadPreview 由 MyGo 异步调用，切换文件或关闭预览时取消请求。
	LoadPreview func(ctx context.Context, sessionID, fileID string) Preview
	// OnChangeEffort 本轮思考强度变化。
	OnChangeEffort func(e Effort)
	// OnConfirmExit 在退出确认弹层里用户点击「停止并退出」。
	OnConfirmExit func()
	// OnCancelExit 在退出确认弹层里用户取消退出。
	OnCancelExit func()

	// 产物页（Wave 2 / BUG-04 接线）。
	// OnOpenArtifacts 在用户点左栏「产物」后调用（入口拉首页分组；页面已切好）。
	OnOpenArtifacts func()
	// OnOpenArtifactsProject 点击项目分组进入项目产物页（入口拉项目分页）。
	OnOpenArtifactsProject func(projectID string)
	// OnLoadMoreArtifacts 项目页加载下一页。
	OnLoadMoreArtifacts func(projectID string)
	// OnOpenArtifact 打开一份成果的预览（入口从产物预览端点填版本列表、内容与来源会话）。
	OnOpenArtifact func(id string)
	// OnSelectArtifactVersion 在产物预览对话框里切换到指定历史版本。
	OnSelectArtifactVersion func(artifactID string, version int)
	// OnRemoveArtifact 从项目产物移除（DELETE /api/artifacts/:id）。
	OnRemoveArtifact func(id string)
	// LoadArtifactThumb 读取并解码一份图片类成果的缩略图；没有位图时返回 nil。
	LoadArtifactThumb func(id string) *ui.Bitmap
	// LoadArtifactExcerpt 读取一份文档 / 网页 / 代码 / 表格类成果开头的原文（卡片首屏预览）；
	// 读不到或是二进制时返回空串。
	LoadArtifactExcerpt func(id string) string
	// PostToMain 把缩略图回填投回主线程（入口注入 ui.Context.Post；nil 时同步执行）。
	PostToMain func(fn func())

	// 会话回顾 / 复盘（Wave 2 接线）。
	// OnRecapJump 按依据定位原消息（seq）。
	OnRecapJump func(seq int)
	// OnRecapJumpArtifact 打开依据引用的产物。
	OnRecapJumpArtifact func(artifactID string)
	// OnReflectionConfirm / OnReflectionDismiss 确认或驳回一条复盘候选。
	OnReflectionConfirm func(id string)
	OnReflectionDismiss func(id string)
}

// post 把 fn 投回主线程（缩略图回填用）。入口未注入时同步执行。
func (a Actions) post(fn func()) {
	if a.PostToMain != nil {
		a.PostToMain(fn)
		return
	}
	fn()
}

// mdOptions 是流式消息正文的 Markdown 选项，所有会话与窗口共用一份。
//
// 安全默认（DEV_CONVENTIONS §2.3、MYGO_SCREENS §3）：
//   - 不设 HTML：原始 HTML 块只显示为文本，模型不能靠 HTML 伪造界面或藏内容；
//   - 不设 LoadImage：不自动加载远程图片，也不从磁盘读路径，图片只显示描述；
//   - 不设 OnLink：沿用 MyGo 默认——只把 http/https/mailto 交给系统浏览器，
//     相对路径与 javascript: 等链接不触发任何动作，也不把任何请求头带给外部程序。
var mdOptions = markdown.Options{
	PreserveLineBreaks: true,
	Theme: &markdown.Theme{
		Font:           components.FontUI,
		FontSize:       components.FontSizeReading,
		LineHeight:     components.LineHeightReading,
		Text:           components.TextColor,
		Muted:          components.MetaColor,
		Strong:         components.TextColor,
		Link:           components.AccentTextColor,
		LinkUnderline:  true,
		CodeFont:       components.FontMono,
		Code:           components.CodeTextColor,
		CodeBackground: components.InlineCodeBgColor,
		// 代码块与表格：浅底 + 发丝线，不画深色框（ui-polish-2）。表头只比正文底深半档，
		// 引用竖条与分隔线同一档发丝色。
		CodeBlockBackground: components.CodeBgColor,
		CodeBlockBorder:     components.HairlineColor,
		CodeBlockRadius:     components.RadiusCard - 2,
		TableBorder:         components.HairlineColor,
		TableHeader:         components.CodeBgColor,
		QuoteBar:            components.HairlineColor,
		Rule:                components.DividerColor,
	},
	// 按字揭示：中文按字推进，淡入 150 ms；减少动效时 MyGo 自动关掉淡入。
	Reveal: &markdown.Reveal{
		Unit:    markdown.ByCharacter,
		Fade:    150 * time.Millisecond,
		CatchUp: 90 * time.Millisecond,
	},
}

// mdChunkOptions 是完成态（含分块）正文的 Markdown 选项：启用 ShareSelection，
// 与时间线外层 Selectable().CopyData(...) 配合支持跨块选择与源文复制。
var mdChunkOptions = markdown.Options{
	PreserveLineBreaks: true,
	ShareSelection:     true,
	Theme:              mdOptions.Theme,
	Reveal:             mdOptions.Reveal,
}

// Workbench 返回工作台视图函数，交给窗口：
//
//	mygo.NewWindow(mygo.WindowOptions{Content: ui.View(views.Workbench(m, a))})
//
// 视图体只运行一次；所有变化都绑定到 Model 的信号上。
func Workbench(m *Model, a Actions) func() {
	return func() {
		panels := newPanelLayout()
		ui.Watch(func() string { return m.Selected.Get() }, func(_, _ string) { panels.manualInspector.Set(false) })
		Shell(func() { panels.toolbar(m) }, func() { workbench(m, a, panels) })
	}
}

func workbench(m *Model, a Actions, panels panelLayout) {
	// 左栏直接画在窗口底（Mica / 回退色）上；中栏与检查器装在内容 Layer 里：
	// Layer 面色、四角圆角 12、发丝描边——Win11 NavigationView 的版式（外壳见 shell.go）。
	ui.Row().Style(
		s.Width(s.Fill), s.Height(s.Fill), s.MinWidth(0),
		s.Direction(s.Horizontal), s.Align(s.Stretch),
		s.Background(s.Transparent),
		s.Font(components.FontUI), s.FontSize(components.FontSizeBody),
		s.TextColor(components.TextColor),
	).Children(func() {
		if a.LoadPreview != nil && a.OnOpenFile == nil {
			a.OnOpenFile = previewDialog(m, a)
		}
		navPane(m, a, panels.compact)

		ui.Row().Style(
			s.Grow(1), s.MinWidth(0), s.MinHeight(0), s.Direction(s.Horizontal), s.Align(s.Stretch),
			s.Background(components.LayerColor), s.Radius(components.RadiusCard),
			s.Margin(0, components.SpaceS, components.SpaceS, 0),
			s.BorderWidth(1), s.BorderColor(components.DividerColor), s.Overflow(s.Clip),
		).Children(func() {
			mainLayer(m, a, panels)
		})

		// 原生弹层：设置、产物预览、删除会话确认、重命名会话、退出确认（永久审批改为行内确认，见 approval.go）。
		settingsDialog(m, a)
		artifactPreviewDialog(m, a)
		deleteSessionAlert(m, a)
		renameSessionDialog(m, a)
		exitConfirmAlert(m, a)
	})
}

// mainLayer 是内容 Layer 里的中栏 + 检查器（宽屏右栏 / 窄屏抽屉）。
//
// 检查器只在选中了任务时出现：新任务页没有任务上下文（没有文件、用量与任务信息），
// 新对话用完整中栏，待办在输入框下方。
func mainLayer(m *Model, a Actions, panels panelLayout) {
	hasSession := ui.NewMemo(func() bool { return m.Selected.Get() != "" && !m.ArtifactsOpen() })
	{
		ui.ZStack().Style(s.Grow(1), s.MinWidth(0), s.MinHeight(0), s.Align(s.Stretch), s.Justify(s.Start)).Children(func() {
			centerOrPage(m, a, panels.compact)
			// 窄屏检查器抽屉：贴在中栏右侧，不占中栏的布局宽度；自右滑入、淡入（减少动效时原地淡入）。
			// 标题栏开关始终可达，抽屉内也提供关闭入口。
			components.Drawer(func() bool { return hasSession.Get() && panels.drawer.Get() && m.InspectorOpen.Get() }, components.DrawerOptions{
				Width: components.InspectorWidth, Label: "检查器抽屉",
			}, func() {
				ui.ZStack().Style(s.Width(s.Fill), s.Height(s.Fill), s.Align(s.Stretch), s.Justify(s.Start)).Children(func() {
					inspector(m, a, s.Width(s.Fill), s.Height(s.Fill), s.Background(s.Transparent))
					ui.Row().Style(s.Position(s.Absolute), s.Top(components.SpaceM), s.Right(components.SpaceS)).Children(func() {
						components.IconButton("关闭检查器", components.IconDismiss, func() { m.ToggleInspector() })
					})
				})
			})
		})

		ui.Show(func() bool { return hasSession.Get() && !panels.drawer.Get() && panels.inspectorVisible(m) }, func() {
			verticalRule()
			inspector(m, a, s.Width(components.InspectorWidth), s.Height(s.Fill))
		})
	}
}

// verticalRule 是两栏之间 1 DIP 的竖分隔线。
func verticalRule() {
	components.VRule()
}

// openSettingsAction opens Settings via callback (so controller refreshes data)
// or directly on the model in isolated view tests.
func openSettingsAction(m *Model, a Actions, sec SettingsSection) {
	if a.OnOpenSettingsSection != nil {
		a.OnOpenSettingsSection(sec)
		return
	}
	if a.OnOpenSettings != nil {
		a.OnOpenSettings()
		return
	}
	m.OpenSettings(sec)
}

// ---------- 中栏 ----------

func center(m *Model, a Actions, compact *ui.Signal[bool]) {
	hasSession := ui.NewMemo(func() bool { return m.Selected.Get() != "" })

	ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill), s.Align(s.Center)).Children(func() {
		ui.Column().Style(
			s.Width(s.Fill), s.Height(s.Fill), s.MinWidth(0),
			s.Padding(components.SpaceM, components.Space2XL, components.SpaceL, components.Space2XL), s.Gap(components.SpaceM),
			s.MaxWidth(920), s.AlignSelf(s.Center),
			s.Align(s.Stretch),
		).Children(func() {
			connectionBanners(m, a)
			projectUnavailableBanner(m)
			ui.Show(hasSession, func() {
				ui.Show(func() bool { return !titleBarActions(m) }, func() {
					sessionHeader(m, a)
					components.Rule()
				})
				sessionFeedbackBanners(m, a)
				chatTimeline(m, a)
				sessionRecapCard(m, a) // 会话回顾：最近消息与输入框之间（审批与失败提示在下方审批条之前优先）
				approvalBar(m, a)
				composer(m, a)
			}, func() {
				newTaskPanel(m, a)
			})
		})
	})
}

func sessionFeedbackBanners(m *Model, a Actions) {
	reflectionPrompt(m, a)
	ui.Show(func() bool { return m.SessionError.Get() != "" }, func() {
		inlineMessage(func() string { return m.SessionError.Get() }, components.ToneFailed)
	})
	ui.Show(func() bool { return m.SessionNotice.Get() != "" }, func() {
		inlineMessage(func() string { return m.SessionNotice.Get() }, components.TonePending)
	})
}

// Plain chats can place their only actions next to the inspector in the title bar.
func titleBarActions(m *Model) bool {
	d := m.Detail.Get()
	return d != nil && d.State == StateIdle && serverReadOnlyLabel(d.ReadOnly) == "" && len(d.Approvals) == 0 && IsPlainConversation(d)
}

func sessionEditButtons(m *Model) {
	rename := func() {
		if d := m.Detail.Peek(); d != nil {
			m.RenameDraft.Set(d.Title)
			m.RenameDialogOpen.Set(true)
		}
	}
	remove := func() {
		if m.Detail.Peek() != nil {
			m.DeleteConfirmOpen.Set(true)
		}
	}
	c := ui.Current()
	ui.Show(func() bool { return c.Size().Get().Width < components.NavCompactThreshold }, func() {
		ui.Button("").Label("更多会话操作").Tooltip("更多会话操作").Style(components.ListRow, s.Width(components.ControlHeight), s.Height(components.ControlHeight), s.Padding(0), s.Justify(s.Center)).PopoverMenuButton(func(menu *ui.Menu) {
			menu.Item("重命名").OnClick(rename)
			menu.Item("删除").OnClick(remove)
		}).Children(func() { components.Icon(components.IconMore, components.IconMd, components.Text2Color) })
	}, func() {
		components.IconButton("重命名", components.IconRename, rename).Tooltip("重命名")
		components.IconButton("删除", components.IconTrash, remove).Tooltip("删除")
	})
}

// sessionHeader 保留进度、有效权限和任务操作。普通问答直接进入正文。
func sessionHeader(m *Model, a Actions) {
	stages := ui.NewSignal(false)
	ui.Watch(func() string { return m.Selected.Get() }, func(_, _ string) { stages.Set(false) })
	showStages := func() bool {
		d := m.Detail.Get()
		return d != nil && d.Mode != "" && !IsPlainConversation(d) && d.State != StateIdle
	}
	detail := func() *SessionDetail { return m.Detail.Get() }
	running := func() bool { return detail().Running() }
	ready := func() bool {
		d := detail()
		return d != nil && d.State == StateReady
	}
	hasDetail := func() bool { return detail() != nil }

	ui.Column().Style(s.Gap(components.SpaceXS), s.MinWidth(0), s.Shrink(0)).Children(func() {
		ui.Row().Style(components.HRow, s.Gap(components.SpaceXS)).Children(func() {
			ui.Show(showStages, func() {
				ui.Button("").Label("任务进度").Tooltip("展开或收起任务阶段").OnClick(func() { stages.Set(!stages.Peek()) }).Style(components.ListRow, components.HRow, s.PaddingX(components.SpaceS), s.Height(components.ControlHeight)).Children(func() {
					ui.Text("任务进度").Style(components.MetaText)
					components.Chevron(stages)
				})
			})
			sessionReadOnlyMarker(m) // 顶部状态统一反映服务端已生效只读策略（预设 / 会话 / 本轮）
			ui.Spacer()
			ui.Show(ready, func() {
				components.ButtonOf(components.ButtonAccent, "验收", components.IconCheck, func() {
					if a.OnAccept != nil {
						a.OnAccept()
					}
				}).Style(components.MotionAppear, s.MarginRight(components.SpaceXS))
			})
			ui.Show(running, func() {
				components.IconButton("停止", components.IconStop, func() {
					if a.OnStop != nil {
						a.OnStop()
					}
				}).Tooltip("停止").Style(components.MotionAppear)
			})
			ui.Show(hasDetail, func() {
				sessionEditButtons(m)
			})
		})
		// 已有任务进度可按需展开，默认把空间留给对话。
		ui.Show(func() bool { return showStages() && stages.Get() }, func() {
			taskStepper(m) // 六阶段步进条（timeline.go）
		})
	})
}

// IsPlainConversation 报告一个会话是否自始至终只有对话（用户消息 + 助手正文，
// 没有思考、工具、子代理或审批块）。纯函数，供步进条与时间轴共用。
func IsPlainConversation(d *SessionDetail) bool {
	if d == nil || len(d.Blocks) == 0 {
		return false
	}
	for _, b := range d.Blocks {
		if b.Kind != KindText {
			return false
		}
	}
	return true
}

func taskMetadata(m *Model) {
	ui.Row().Style(components.HRow, s.Gap(components.SpaceL), s.MinWidth(0), s.Shrink(1)).Children(func() {
		metaField("方式", func() string { return field(m.Detail.Get(), func(d *SessionDetail) string { return d.Mode }) })
	})
}

// field 从快照里取一段文字，快照为 nil 时返回空串。
func field(d *SessionDetail, pick func(*SessionDetail) string) string {
	if d == nil {
		return ""
	}
	return pick(d)
}

// metaField 是「标签 + 值」的一小段元信息（同一档灰，值不加深），值绑定信号并按需截断。
func metaField(label string, value func() string) {
	ui.Row().Style(s.Direction(s.Horizontal), s.Align(s.Center), s.Gap(4), s.MinWidth(0)).Children(func() {
		ui.Text(label).Style(components.MetaText)
		ui.Text(value).Style(components.MetaText, s.SingleLine(true))
	})
}

// connectionBanners 是断线与模型未配置的提示条：就地呈现，保留输入。
func connectionBanners(m *Model, a Actions) {
	ui.Show(func() bool { return m.Conn.Get() == ConnOffline }, func() {
		banner(
			"与服务断开连接：草稿已保留，恢复后请重新读取。",
			components.ToneFailed, "重试", func() {
				if a.OnRefresh != nil {
					a.OnRefresh()
				}
			})
	})
	ui.Show(func() bool { return m.Conn.Get() == ConnDegraded }, func() {
		banner(
			"重连中，部分实时内容可能缺失；完成后请刷新。",
			components.ToneRunning, "重试", func() {
				if a.OnRefresh != nil {
					a.OnRefresh()
				}
			})
	})
	ui.Show(func() bool { return !m.ModelReady.Get() }, func() {
		banner(
			"尚未配置模型：历史仍可阅读，配置后才能发起任务。",
			components.TonePending, "打开设置", func() {
				openSettingsAction(m, a, SettingsModel)
			})
	})
}

// banner 是就地呈现的单行 InfoBar：状态浅底 + 形状 + 文字 + 一个操作；出现/消失淡入淡出。
func banner(text string, tone components.Tone, action string, onClick func()) {
	components.InfoBar(tone, text, components.InfoBarParts{
		Inline:  true,
		Actions: func() { components.Button(action, onClick) },
	})
}

// ---------- 时间轴：见 timeline.go ----------

// ---------- 自然对话时间轴（01-natural-dialog.md §03，Lane C） ----------

// chatRowKind 是自然时间轴的一行种类。
type chatRowKind int

const (
	chatParallel chatRowKind = iota // 同一并行调用的子代理
	chatUser                        // 用户消息（浅底块）
	chatFold                        // 本回合已完成步骤合并行「已执行 N 个步骤」
	chatStep                        // 进行中 / 失败 / 停止的步骤（当前动作，展开可见证据）
	chatText                        // 助手正文（分块 Markdown；普通问答直接排版，无结论卡头）
)

// chatRow 是自然时间轴虚拟列表的一行。
type chatRow struct {
	Key     string
	Kind    chatRowKind
	Row     TimelineRow // chatUser / chatText：分块行（跨块复制沿用 chunks.go）
	Block   Block       // chatStep：步骤块
	Steps   int         // chatFold：合并的已完成步骤数
	Digest  string      // chatFold：步骤摘要（读取 2 · 运行 1）
	FoldKey string      // chatFold：展开状态键（会话/回合）
	Turn    int         // 所属回合序号（0 起）
}

func chatRowsEqual(a, b []chatRow) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		x, y := a[i], b[i]
		if x.Key != y.Key || x.Kind != y.Kind || x.Turn != y.Turn || x.Steps != y.Steps ||
			x.Digest != y.Digest || x.FoldKey != y.FoldKey || !x.Row.Equal(y.Row) || x.Block != y.Block {
			return false
		}
	}
	return true
}

// BuildChatRows 把会话块按「回合」投影成自然时间轴的行（纯函数，便于测试）。
//
//   - 一条用户消息开启一个回合；回合内的块都属于它（开头没有用户消息的块归回合 -1）。
//   - 已完成（Done）的步骤合并成一个 chatFold 行「已执行 N 个步骤」，放在用户消息之后、
//     其余内容之前（单个完成步骤不值得折叠，照常显示为步骤行）；展开可见每个步骤的证据。
//   - 未完成的步骤（运行中 / 等待 / 失败 / 停止）逐行显示——「展开当前动作」。
//   - 助手正文按块排版：普通问答没有步骤也没有结论卡头，直接是正文。
//
// open(foldKey) 返回某个合并行是否被用户展开：展开时在合并行之后插回每个已完成
// 步骤的行（与旧时间轴折叠阶段同一套做法——步骤是列表里的独立行，按 open 插入，
// 01-natural-dialog.md §03「完成步骤合并为已执行 N 个步骤，可查看证据」）。
func BuildChatRows(d *SessionDetail, liveID string, open func(key string) bool) []chatRow {
	if d == nil || len(d.Blocks) == 0 {
		return nil
	}
	rows := ExpandTimelineRows(d.Blocks, liveID)
	byBlock := map[string][]TimelineRow{}
	for _, r := range rows {
		byBlock[r.SourceBlockID] = append(byBlock[r.SourceBlockID], r)
	}
	var out []chatRow
	turn := -1
	parallel := make(map[string]int)
	for _, b := range d.Blocks {
		if b.Kind == KindSubagent && b.ParallelID != "" {
			parallel[b.ParallelID]++
		}
	}
	seen := map[string]bool{}
	var foldPart int
	doneIdx := []int{} // 本回合已完成步骤的块下标
	flushFold := func() {
		if len(doneIdx) < 2 {
			// 单个完成步骤不折叠：按原顺序作为步骤行输出。
			for _, bi := range doneIdx {
				b := d.Blocks[bi]
				if rs := byBlock[b.ID]; len(rs) > 0 {
					out = append(out, chatRow{Key: rs[0].Key, Kind: chatStep, Block: b, Row: rs[0], Turn: turn})
				}
			}
			doneIdx = doneIdx[:0]
			return
		}
		key := d.ID + "/turn/" + itoa(turn)
		if foldPart > 0 {
			key += "/" + d.Blocks[doneIdx[0]].ID
		}
		foldPart++
		out = append(out, chatRow{
			Key: "fold:" + key, Kind: chatFold, Turn: turn,
			Steps:   len(doneIdx),
			Digest:  StepDigest(d.Blocks, doneIdx),
			FoldKey: key,
		})
		if open != nil && open(key) {
			// 展开时把合并的步骤按原顺序插回合并行之后，证据（输入摘要与结果）随行可见。
			for _, bi := range doneIdx {
				b := d.Blocks[bi]
				if rs := byBlock[b.ID]; len(rs) > 0 {
					out = append(out, chatRow{Key: rs[0].Key, Kind: chatStep, Block: b, Row: rs[0], Turn: turn})
				} else {
					out = append(out, chatRow{Key: b.ID, Kind: chatStep, Block: b, Turn: turn})
				}
			}
		}
		doneIdx = doneIdx[:0]
	}
	for i, b := range d.Blocks {
		switch {
		case b.Kind == KindSubagent && parallel[b.ParallelID] > 1:
			if seen[b.ParallelID] {
				continue
			}
			seen[b.ParallelID] = true
			flushFold()
			out = append(out, chatRow{Key: "parallel:" + b.ParallelID, Kind: chatParallel, FoldKey: b.ParallelID, Turn: turn})
		case b.Kind == KindText && b.User:
			flushFold()
			turn++
			foldPart = 0
			if rs := byBlock[b.ID]; len(rs) > 0 {
				out = append(out, chatRow{Key: rs[0].Key, Kind: chatUser, Row: rs[0], Turn: turn})
			}
		case b.Kind == KindText:
			for _, r := range byBlock[b.ID] {
				out = append(out, chatRow{Key: r.Key, Kind: chatText, Row: r, Turn: turn})
			}
		default:
			if b.Status == StatusDone {
				doneIdx = append(doneIdx, i)
				continue
			}
			flushFold() // 未完成步骤出现在合并行之后：先结算已完成部分
			if rs := byBlock[b.ID]; len(rs) > 0 {
				out = append(out, chatRow{Key: rs[0].Key, Kind: chatStep, Block: b, Row: rs[0], Turn: turn})
			} else {
				out = append(out, chatRow{Key: b.ID, Kind: chatStep, Block: b, Turn: turn})
			}
		}
	}
	flushFold()

	return out
}

// chatTimeline 是自然对话时间轴：按回合组织，普通问答直接是正文，
// 多步执行合并已完成步骤、展开当前动作；审批卡仍在输入区上方（approval.go）。
func chatTimeline(m *Model, a Actions) {
	_ = a
	folds := &foldSet{m: map[string]*ui.Signal[bool]{}}
	liveActiveID := ui.NewMemo(func() string {
		l := m.Live.Get()
		if l.Done {
			return ""
		}
		return l.BlockID
	})
	items := ui.NewMemoFunc(func() []chatRow {
		return BuildChatRows(m.Detail.Get(), liveActiveID.Get(), func(k string) bool { return folds.get(k).Get() })
	}, chatRowsEqual)
	rows := ui.NewMemoFunc(func() []TimelineRow {
		its := items.Get()
		out := make([]TimelineRow, len(its))
		for i, it := range its {
			if it.Kind == chatUser || it.Kind == chatText || it.Kind == chatStep {
				out[i] = it.Row
			}
		}
		return out
	}, timelineRowsEqual)
	var list *ui.ListElement[chatRow, string]
	// The controller passes a persisted message sequence. Resolve it in the actual virtual list.
	m.jumpToMessage = func(seq int) bool {
		if list == nil {
			return false
		}
		rows := items.Peek()
		if seq <= 0 {
			for i := len(rows) - 1; i >= 0; i-- {
				if rows[i].Kind == chatText {
					list.ScrollTo(i, s.Start)
					return true
				}
			}
			return false
		}
		prefix := "m" + itoa(seq) + ":"
		for i, row := range rows {
			if strings.HasPrefix(row.Row.SourceBlockID, prefix) {
				list.ScrollTo(i, s.Start)
				return true
			}
		}
		return false
	}
	ui.OnCleanup(func() { m.jumpToMessage = nil })
	hold := func() {
		if list != nil {
			list.ScrollBy(-1)
		}
	}
	ui.Column().Style(s.Grow(1), s.MinHeight(0), s.MinWidth(0)).Children(func() {
		ui.Show(func() bool { return m.Detail.Get() != nil }, func() {
			ui.Show(func() bool { return len(items.Get()) > 0 }, func() {
				ui.ZStack().Style(s.Grow(1), s.MinHeight(0), s.MinWidth(0), s.Align(s.Stretch), s.Justify(s.Start)).Children(func() {
					ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill), s.MinHeight(0), s.MinWidth(0)).
						Selectable().
						CopyData(func(parts []ui.SelectedText) transfer.Data {
							return CopyTimelineSelection(rows.Peek(), parts)
						}).
						Children(func() {
							list = ui.List(items, func(r chatRow) string { return r.Key }, func(r chatRow, _ ui.ListRow) {
								chatRowView(m, r, folds, hold)
							}).FollowEnd().Label("消息时间线").
								RowStyle(s.Padding(0, components.SpaceS, 0, components.SpaceS)).
								Style(s.Grow(1), s.MinHeight(0), s.MinWidth(0))
						})
					ui.Show(func() bool { return list != nil && !list.AtEnd() }, func() {
						ui.Row().Style(
							s.Position(s.Absolute), s.Right(components.SpaceM), s.Bottom(components.SpaceM),
							components.MotionAppear,
						).Children(func() {
							components.ButtonOf(components.ButtonStandard, "回到最新", components.IconChevD, func() {
								if list != nil {
									list.ScrollToEnd()
								}
							}).Style(s.Background(components.CardColor), s.Radius(components.RadiusPill), components.ShadowFlyout)
						})
					})
				})
			}, func() {
				ui.Column().Style(s.Grow(1), s.Align(s.Center), s.Justify(s.Center), s.Gap(6)).Children(func() {
					components.BodyStrong("这个对话还没有消息").Style(s.TextColor(components.Text2Color))
					components.Muted("在下面写下要求，Enter 发送，Shift+Enter 换行。")
				})
			})
		}, func() {
			ui.Column().Style(s.Grow(1), s.Align(s.Center), s.Justify(s.Center), s.Gap(6)).Children(func() {
				components.Muted("正在加载对话内容…")
			})
		})
	})
}

// chatRowView 渲染自然时间轴的一行。
func chatRowView(m *Model, r chatRow, folds *foldSet, hold func()) {
	switch r.Kind {
	case chatParallel:
		parallelCards(m, r.FoldKey, folds, hold)
	case chatUser:
		components.RailRow(components.RailOpts{Gap: components.SpaceM}, func() {
			ui.Column().Style(
				components.WashSurface,
				s.Padding(components.WashPadY, components.WashPadX), s.Gap(components.SpaceXS), s.Shrink(0),
			).Children(func() {
				ui.Text("我的要求").Unselectable().Style(components.MetaText)
				ui.Text(r.Row.Block.Body).Selectable().Style(s.FontSize(components.FontSizeReading), s.LineHeight(components.LineHeightReading), s.TextColor(components.TextColor))
			})
		})
	case chatFold:
		open := folds.get(r.FoldKey)
		steps, digest := itoa(r.Steps), r.Digest
		components.FoldRow(open, "本回合步骤", func() string {
			if open.Get() {
				return "已执行 " + steps + " 个步骤 · 收起"
			}
			if digest == "" {
				return "已执行 " + steps + " 个步骤"
			}
			return "已执行 " + steps + " 个步骤 · " + digest
		}, hold)
	case chatStep:
		chatStepRow(r, hold)
	case chatText:
		chatTextRow(m, r)
	}
}

// chatStepRow 是一行步骤（当前动作或未完成步骤）：复用 timeline.go 的动词图标与
// 步骤行组件，单击展开输入摘要与结果（证据）。
func chatStepRow(r chatRow, hold func()) {
	b := r.Block
	verb := StepVerb(b)
	p := components.StepProps{
		Icon: verbIcons[verb], Tone: b.Status.Tone(), Time: b.ElapsedLabel(),
		Head: true, Tail: true, OnExpand: hold,
	}
	if b.Status != StatusDone {
		p.Status = b.Status.Label()
	}
	switch b.Kind {
	case KindThinking:
		p.Label, p.Target, p.Italic = "思考过程", firstLine(b.Body, 48), true
	case KindApproval:
		p.Label = "审批记录 · " + b.Title
		p.Target = b.Target
		p.Status = ""
	case KindSubagent:
		p.Label = "委派 " + b.Title
		if b.Target != "" {
			p.Label = "委派 " + b.Title + " · " + firstLine(b.Target, 32)
		}
	default:
		p.Label = b.Title
		if b.Target != "" {
			p.Label = b.Title + " " + b.Target
		}
	}
	open := ui.NewSignal(false)
	components.StepRow(open, p, func() {
		switch {
		case b.Kind == KindApproval && b.Decision != "":
			components.StepDetailText("裁决：" + b.Decision)
		case b.Body == "":
			components.Muted("暂无详情。")
		default:
			components.StepDetailText(b.Body)
		}
	})
}

// chatTextRow 是助手正文：直接排版（普通问答没有「主代理结论」卡头）；
// 最后一条流式正文按字揭示，封口后切为完成态。多步回合的正文同样是正文。
func chatTextRow(m *Model, r chatRow) {
	srcID := r.Row.SourceBlockID
	live := func() bool {
		l := m.Live.Get()
		return l.BlockID == srcID && !l.Done
	}
	components.RailRow(components.RailOpts{Gap: components.SpaceM}, func() {
		ui.Column().Style(s.Gap(6), s.MinWidth(0), s.Shrink(0)).Children(func() {
			ui.Show(live, func() {
				markdown.Stream(
					func() string { return m.Live.Get().Text },
					func() bool { return m.Live.Get().Done },
					&mdOptions,
				)
			}, func() {
				if r.Row.Block.Body != "" {
					markdown.View(r.Row.Block.Body, &mdChunkOptions)
				}
			})
		})
	})
}

// ---------- 审批条：见 approval.go ----------

// deleteSessionAlert 是删除会话的原生确认弹层（默认聚焦「取消」，不默认聚焦危险选项）。
func deleteSessionAlert(m *Model, a Actions) {
	ui.AlertDialog(
		m.DeleteConfirmOpen,
		func() string {
			if d := m.Detail.Get(); d != nil && d.Title != "" {
				return "删除任务「" + d.Title + "」？"
			}
			return "删除当前任务？"
		},
		"删除后将永久移除该会话的全部消息、任务文件记录和子代理运行记录，且无法撤销。",
		ui.AlertButton{Label: "取消"},
		ui.AlertButton{
			Label:       "删除会话",
			Destructive: true,
			OnClick: func() {
				if d := m.Detail.Peek(); d != nil && a.OnDeleteSession != nil {
					a.OnDeleteSession(d.ID)
				}
			},
		},
	)
}

// renameSessionDialog 是重命名会话的原生弹层（Esc 关闭并归还焦点）。
func renameSessionDialog(m *Model, a Actions) {
	ui.Dialog(m.RenameDialogOpen, func(panel ui.Element) {
		panel.Label("重命名任务").Style(dialogPanel)
		save := func() {
			title := strings.TrimSpace(m.RenameDraft.Peek())
			if title == "" {
				return
			}
			d := m.Detail.Peek()
			m.RenameDialogOpen.Set(false)
			if d != nil && a.OnRenameSession != nil {
				a.OnRenameSession(d.ID, title)
			}
		}
		components.Subtitle("重命名任务")
		ui.TextInput(m.RenameDraft).Placeholder("输入新的任务标题").OnSubmit(save).Label("新标题").Style(s.Width(s.Fill)).Focus()
		ui.Row().Style(components.HRow, s.Justify(s.End)).Children(func() {
			components.Button("取消", func() { m.RenameDialogOpen.Set(false) })
			okBtn := components.AccentButton("保存标题", save)
			okBtn.Disabled(func() bool { return strings.TrimSpace(m.RenameDraft.Get()) == "" })
		})
	})
}

// exitConfirmAlert 是运行中任务退出时的原生确认弹层。
func exitConfirmAlert(m *Model, a Actions) {
	ui.AlertDialog(
		m.ExitConfirmOpen,
		"确认退出 AgentFusion？",
		"还有任务在运行或等待审批，退出会停止当前执行并保留草稿与已有内容。",
		ui.AlertButton{
			Label: "取消",
			OnClick: func() {
				if a.OnCancelExit != nil {
					a.OnCancelExit()
				}
			},
		},
		ui.AlertButton{
			Label:       "停止并退出",
			Destructive: true,
			OnClick: func() {
				if a.OnConfirmExit != nil {
					a.OnConfirmExit()
				}
			},
		},
	)
}

// dialogPanel 是原生弹层面板：圆角 16、对话框阴影、宽 420，出现时由 MyGo Dialog 自带的淡入。
var dialogPanel = s.Of(
	s.Width(420), s.Padding(components.Space2XL), s.Gap(components.SpaceM),
	s.Radius(components.RadiusOverlay), s.Background(components.CardColor), components.ShadowDialog,
)

// approvalTitle 是审批条上的一行标题：来源 + 工具。
func approvalTitle(ap Approval) string {
	switch {
	case ap.Source != "" && ap.Tool != "":
		return ap.Source + " 请求 " + ap.Tool
	case ap.Tool != "":
		return "请求 " + ap.Tool
	case ap.Source != "":
		return ap.Source + " 请求审批"
	default:
		return "需要审批"
	}
}

// ---------- 输入区 ----------

// composer 是底部输入区，实现见 composer.go（sessionComposer）。
func composer(m *Model, a Actions) {
	sessionComposer(m, a)
}

// ---------- 右栏：检查器 ----------

// fileRow 是检查器里的一行文件：名称、大小与状态，点击打开预览。
func fileRow(f FileItem, a Actions) {
	label := f.Name
	if st := f.Status.Label(); st != "" {
		label = f.Name + "（" + st + "）"
	}
	ui.Button("").Label(label).OnClick(func() {
		if a.OnOpenFile != nil {
			a.OnOpenFile(f.ID)
		}
	}).Style(
		components.ListRow,
		s.Direction(s.Horizontal), s.Align(s.Center), s.Gap(components.SpaceS+2),
		s.Padding(components.SpaceS, components.SpaceS+2), s.Width(s.Fill), s.MinWidth(0),
		s.Justify(s.Start),
	).Children(func() {
		if f.Status == FileReady {
			tint := components.Text2Color
			if f.Role == FileDeliverable {
				tint = components.TealColor // 交付物用「待验收」的青
			}
			components.Icon(components.FileIcon(f.Name), components.IconMd, tint)
		} else {
			components.Glyph(fileTone(f.Status), components.GlyphMd)
		}
		ui.Text(f.Name).Style(s.FontSize(components.FontSizeBody), s.TextColor(components.TextColor), s.Grow(1), s.MinWidth(0), s.SingleLine(true))
		if size := f.SizeLabel(); size != "" {
			components.Mono(size)
		}
		if st := f.Status.Label(); st != "" {
			components.Caption(st)
		}
	})
}

// fileTone 把异常文件状态映射成六态：已移除是灰虚线环、损坏是红（正常文件画文档图标，不画状态）。
func fileTone(st FileStatus) components.Tone {
	if st == FileBroken {
		return components.ToneFailed
	}
	return components.TonePending
}

// thousands 把 token 计数写成 30,720 这样的千分位文本。
func thousands(n int) string {
	if n <= 0 {
		return "0"
	}
	var parts []string
	for n > 0 {
		chunk := n % 1000
		n /= 1000
		if n > 0 {
			parts = append([]string{fmt.Sprintf("%03d", chunk)}, parts...)
		} else {
			parts = append([]string{fmt.Sprintf("%d", chunk)}, parts...)
		}
	}
	return strings.Join(parts, ",")
}

// centerOrPage 是中栏：审阅队列 / 产物页打开时显示对应页面，否则是会话 / 新对话面板。
// 产物页优先于审阅队列（两者都由左栏入口切换，入口互斥）。
func centerOrPage(m *Model, a Actions, compact *ui.Signal[bool]) {
	rs := reviewFor(m)
	ui.Show(func() bool { return m.ArtifactsOpen() }, func() {
		artifactsCenter(m, a)
	}, func() {
		ui.Show(rs.open.Get, func() {
			reviewPage(m, a, rs)
		}, func() {
			center(m, a, compact)
		})
	})
}
