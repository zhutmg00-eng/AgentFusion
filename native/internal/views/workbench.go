// 工作台骨架：左栏 + 内容 Layer（中栏 / 检查器）与中栏页面切换。
// 会话头见 session_header.go，对话时间轴见 chat_timeline.go，弹窗见 dialogs.go，
// 视图回调见 actions.go，Markdown 选项见 markdown_options.go。

package views

import (
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"agentfusion/native/internal/components"
)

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
		navPane(m, a, panels.compact, panels.search)

		ui.Row().Style(
			s.Grow(1), s.MinWidth(0), s.MinHeight(0), s.Direction(s.Horizontal), s.Align(s.Stretch),
			s.Background(components.LayerColor), s.Radius(components.RadiusCard),
			s.Margin(0, components.SpaceS, components.SpaceS, 0),
			s.BorderWidth(1), s.BorderColor(components.DividerColor), s.Overflow(s.Clip),
		).Children(func() {
			mainLayer(m, a, panels)
		})

		// 原生弹层：设置、产物预览、删除会话确认、重命名会话、退出确认、图片/视觉/引用/差异弹窗。
		settingsDialog(m, a)
		artifactPreviewDialog(m, a)
		deleteSessionAlert(m, a)
		renameSessionDialog(m, a)
		exitConfirmAlert(m, a)
		afDialogs(m, a)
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
			components.Drawer(func() bool { return hasSession.Get() && panels.drawer.Get() && m.SwarmOpen() }, components.DrawerOptions{
				Width: SwarmPaneWidth, Label: "Swarm 看板抽屉",
			}, func() {
				swarmPane(m, a, s.Width(s.Fill), s.Height(s.Fill), s.Background(s.Transparent))
			})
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

		// Swarm 看板打开时占用右栏（比检查器宽）；窄屏时以抽屉出现。
		ui.Show(func() bool { return hasSession.Get() && !panels.drawer.Get() && m.SwarmOpen() }, func() {
			verticalRule()
			swarmPane(m, a, s.Width(SwarmPaneWidth), s.Height(s.Fill))
		}, func() {
			ui.Show(func() bool { return hasSession.Get() && !panels.drawer.Get() && panels.inspectorVisible(m) }, func() {
				verticalRule()
				inspector(m, a, s.Width(components.InspectorWidth), s.Height(s.Fill))
			})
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
			s.MaxWidth(reviewMaxWidth), s.AlignSelf(s.Center),
			s.Align(s.Stretch),
		).Children(func() {
			connectionBanners(m, a)
			projectUnavailableBanner(m)
			workbenchFeedbackBanner(m)
			ui.Show(hasSession, func() {
				// 会话列限宽到阅读宽度（正文列 = ReadingMaxWidth，DESIGN_TOKENS §13.5）：宽窗口两侧留白，
				// 不把行拉长；页头、审批条与输入区跟正文同宽，左右边缘对齐。新对话面板不受此限。
				ui.Column().Style(
					s.Width(s.Fill), s.Grow(1), s.MinHeight(0), s.MinWidth(0), s.Gap(components.SpaceM),
					s.MaxWidth(components.ConversationMaxWidth), s.AlignSelf(s.Center), s.Align(s.Stretch),
				).Children(func() {
					ui.Show(func() bool { return !titleBarActions(m) }, func() {
						sessionHeader(m, a)
						components.Rule()
					})
					sessionFeedbackBanners(m, a)
					chatTimeline(m, a)
					swarmStrip(m, a)       // Swarm 概览：成员、状态与「打开看板」（docs/SWARM.md）
					sessionRecapCard(m, a) // 会话回顾：最近消息与输入框之间（审批与失败提示在下方审批条之前优先）
					askBar(m, a)           // 等用户回答（06-interactive-paradigms.md §1）：模型在等，置于审批条上方
					approvalBar(m, a)
					liveActivityStrip(m) // 运行中实时流程条：当前步骤、阶段、字节进度与跳秒耗时
					composer(m, a)
				})
			}, func() {
				newTaskPanel(m, a)
			})
		})
	})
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
