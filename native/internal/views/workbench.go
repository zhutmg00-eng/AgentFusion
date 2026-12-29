package views

import (
	"fmt"
	"slices"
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
	OnSubmit func(text string)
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
	// OnSaveConnection 保存模型连接配置（apiKey==nil 保留现有密钥；"" 清除；非空写入/替换）。
	OnSaveConnection func(provider, gatewayURL string, apiKey *string)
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
	// OnToggleTheme 切换明暗主题。
	OnToggleTheme func()
	// OnOpenFile 打开检查器里的文件预览。
	OnOpenFile func(id string)
	// OnChangeEffort 本轮思考强度变化。
	OnChangeEffort func(e Effort)
	// OnConfirmExit 在退出确认弹层里用户点击「停止并退出」。
	OnConfirmExit func()
	// OnCancelExit 在退出确认弹层里用户取消退出。
	OnCancelExit func()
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
		Font:     components.FontUI,
		FontSize: 15,
		Text:     components.TextColor,
		Strong:   components.TextColor,
		CodeFont: components.FontMono,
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
	return func() { workbench(m, a) }
}

// workbench 按 MYGO_SCREENS §1–§2 的布局拼出三栏：左栏 232、中栏弹性、右栏约 300；
// 窗口窄到中栏不足 600 DIP 时，检查器改成靠右抽屉，由会话头的「检查器」开关。
func workbench(m *Model, a Actions) {
	c := ui.Current()
	// narrow 只在跨过阈值时翻转，窗口缩放的其余帧不重建任何元素。
	narrow := ui.NewMemo(func() bool {
		return c.Size().Get().Width < components.DrawerThreshold
	})

	ui.Row().Style(
		s.Width(s.Fill), s.Height(s.Fill), s.MinWidth(0),
		s.Direction(s.Horizontal), s.Align(s.Stretch),
		s.Background(components.BgColor),
		s.Font(components.FontUI), s.FontSize(14),
		s.TextColor(components.TextColor),
	).Children(func() {
		sidebar(m, a)
		verticalRule()

		ui.ZStack().Style(s.Grow(1), s.MinWidth(0), s.MinHeight(0), s.Align(s.Stretch), s.Justify(s.Start)).Children(func() {
			center(m, a, narrow)
			// 窄屏检查器抽屉：贴在中栏右侧，不占中栏的布局宽度。
			ui.Show(func() bool { return narrow.Get() && m.InspectorOpen.Get() }, func() {
				ui.Column().Style(
					s.Position(s.Absolute), s.Top(0), s.Right(0), s.Bottom(0),
					s.Width(components.InspectorWidth), s.Shrink(0),
				).Children(func() {
					inspectorPanel(m, a, s.Width(s.Fill), s.Height(s.Fill))
				})
			})
		})

		ui.Show(func() bool { return !narrow.Get() }, func() {
			verticalRule()
			inspectorPanel(m, a, s.Width(components.InspectorWidth), s.Height(s.Fill))
		})

		// 原生弹层：设置、删除会话确认、重命名会话、永久审批二次确认、退出确认。
		settingsDialog(m, a)
		deleteSessionAlert(m, a)
		renameSessionDialog(m, a)
		approvalAlwaysAlert(m, a)
		exitConfirmAlert(m, a)
	})
}

// verticalRule 是两栏之间 1 DIP 的竖分隔线。
func verticalRule() {
	ui.Box().Style(s.Width(1), s.Shrink(0), s.Background(components.LineColor))
}

// ---------- 左栏 ----------

// sidebar 是左栏：应用名、项目筛选、新任务、最近会话、审批计数、主题与设置入口。
func sidebar(m *Model, a Actions) {
	shown := ui.NewMemoFunc(func() []SessionSummary {
		ss := m.Sessions.Get()
		pid := m.ProjectID.Get()
		if pid == "" {
			return ss
		}
		out := make([]SessionSummary, 0, len(ss))
		for _, item := range ss {
			if item.ProjectID == pid {
				out = append(out, item)
			}
		}
		return out
	}, slices.Equal[[]SessionSummary])

	// 审批待办跨项目可见：用当前列表汇总，不做网络查询。
	approvals := ui.NewMemo(func() int {
		ss := m.Sessions.Get()
		total := 0
		for _, item := range ss {
			total += item.Approvals
		}
		if d := m.Detail.Get(); d != nil {
			// 当前会话的待办以快照为准，避免列表还没刷新时少算。
			for _, item := range ss {
				if item.ID == d.ID && len(d.Approvals) > item.Approvals {
					total += len(d.Approvals) - item.Approvals
				}
			}
		}
		return total
	})

	ui.Column().Style(components.SidePanel).Children(func() {
		ui.Row().Style(components.HRow).Children(func() {
			ui.Text("AF").Style(
				s.Font(components.FontLatin), s.FontSize(14), s.FontWeight(s.Bold),
				s.Background(components.InkColor), s.TextColor(components.InkTextColor),
				s.Padding(5, 6), s.Radius(5),
			)
			ui.Text("AgentFusion").Style(s.FontSize(18), s.FontWeight(s.Bold), s.TextColor(components.TextColor))
		})

		components.Rule()

		components.SectionLabel("项目")
		ui.SelectNamed(m.ProjectID, func() []string {
			ps := m.Projects.Get()
			out := make([]string, 0, len(ps)+1)
			out = append(out, "")
			for _, p := range ps {
				out = append(out, p.ID)
			}
			return out
		}, func(id string) string {
			if id == "" {
				return "全部项目"
			}
			for _, p := range m.Projects.Peek() {
				if p.ID == id {
					return p.Name
				}
			}
			return id
		}).Label("项目筛选").Style(s.Width(s.Fill))

		newTask := components.PrimaryButton("新任务", func() {
			if a.OnNewTask != nil {
				a.OnNewTask()
			}
		})
		newTask.Style(s.Width(s.Fill), s.Shrink(0))

		// 审批计数：有待办才出现，文字始终跟着数字。
		ui.Show(func() bool { return approvals.Get() > 0 }, func() {
			ui.Row().Style(components.HRow, s.Padding(2, 6)).Children(func() {
				ui.Textf("待审批 %d 项", approvals).Style(s.FontSize(12), s.TextColor(components.AccentColor))
				ui.Spacer()
				ui.Badge(func() string { return fmt.Sprintf("%d", approvals.Get()) }).Style(
					s.Padding(2, 7), s.Radius(components.RadiusSm), s.FontSize(11),
					s.Background(components.ToneSoft(components.ToneRunning)),
					s.TextColor(components.AccentColor),
				)
			})
		})

		components.SectionLabel("最近任务")
		ui.Show(func() bool { return len(shown.Get()) == 0 }, func() {
			components.Muted("还没有最近任务。").Style(s.Padding(4, 6))
		}, func() {
			ui.Column().Style(s.Gap(2), s.MinWidth(0)).Children(func() {
				ui.For(shown, func(item SessionSummary) string { return item.ID }, func(item SessionSummary) {
					sessionRow(m, a, item)
				})
			})
		})

		ui.Spacer()

		components.Rule()
		ui.Row().Style(components.HRow).Children(func() {
			components.FlatButton("切换主题", func() {
				if a.OnToggleTheme != nil {
					a.OnToggleTheme()
				}
			})
			ui.Spacer()
			components.FlatButton("设置", func() {
				openSettingsAction(m, a, SettingsModel)
			})
		})
		// 连接状态：形状 + 文字，断线时是红色方块加文字，不只靠颜色。
		components.DynamicStatus(
			func() string { return m.Conn.Get().Label() },
			func() components.Tone { return m.Conn.Get().Tone() },
		)
	})
}

// sessionRow 是最近会话的一行：点击切换会话，长标题截断而不挤掉状态。
func sessionRow(m *Model, a Actions, item SessionSummary) {
	selected := func() bool { return m.Selected.Get() == item.ID }
	ui.Button("").Label(item.Title).OnClick(func() {
		if m.SelectSession(item.ID) && a.OnSelectSession != nil {
			a.OnSelectSession(item.ID)
		}
	}).Selected(selected).Style(
		s.Direction(s.Vertical),
		s.Align(s.Start), s.Justify(s.Start), s.Gap(4),
		s.Padding(8, 10), s.Radius(5), s.MinWidth(0), s.Width(s.Fill),
		s.Background(s.Transparent), s.BorderWidth(0),
		s.Hover(s.Background(components.HoverColor)),
		s.When(selected, s.Background(components.PressedColor)),
	).Children(func() {
		ui.Text(item.Title).Style(
			s.FontSize(13), s.FontWeight(s.Semibold), s.TextColor(components.TextColor),
			s.SingleLine(true), s.Width(s.Fill),
		)
		ui.Row().Style(components.HRow, s.Gap(6)).Children(func() {
			components.Status(item.State.Label(), item.State.Tone())
			if item.Approvals > 0 {
				ui.Textf("待审批 %d", item.Approvals).Style(s.FontSize(12), s.TextColor(components.AccentColor))
			}
		})
	})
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

func center(m *Model, a Actions, narrow *ui.Memo[bool]) {
	hasSession := ui.NewMemo(func() bool { return m.Selected.Get() != "" })

	ui.Column().Style(
		s.Width(s.Fill), s.Height(s.Fill), s.MinWidth(0),
		s.Padding(14, 20), s.Gap(10),
		s.Align(s.Stretch),
	).Children(func() {
		connectionBanners(m, a)
		ui.Show(hasSession, func() {
			sessionHeader(m, a, narrow)
			components.Rule()
			sessionFeedbackBanners(m)
			timeline(m, a)
			approvalBar(m, a)
			composer(m, a)
		}, func() {
			newTaskPanel(m, a)
		})
	})
}

func sessionFeedbackBanners(m *Model) {
	ui.Show(func() bool { return m.SessionError.Get() != "" }, func() {
		inlineMessage(func() string { return m.SessionError.Get() }, components.ToneDanger)
	})
	ui.Show(func() bool { return m.SessionNotice.Get() != "" }, func() {
		inlineMessage(func() string { return m.SessionNotice.Get() }, components.ToneNeutral)
	})
}

// sessionHeader 是会话头：标题、方式、项目、模型、状态、停止、验收、重命名、删除、检查器开关。
func sessionHeader(m *Model, a Actions, narrow *ui.Memo[bool]) {
	detail := func() *SessionDetail { return m.Detail.Get() }
	title := func() string {
		if d := detail(); d != nil && d.Title != "" {
			return d.Title
		}
		return "未选择任务"
	}
	running := func() bool { return detail().Running() }
	ready := func() bool {
		d := detail()
		return d != nil && d.State == StateReady
	}
	hasDetail := func() bool { return detail() != nil }

	ui.Column().Style(s.Gap(6), s.MinWidth(0), s.Shrink(0)).Children(func() {
		ui.Row().Style(components.HRow).Children(func() {
			ui.Text(title).Style(
				s.FontSize(20), s.FontWeight(s.Bold), s.TextColor(components.TextColor),
				s.Grow(1), s.MinWidth(0), s.SingleLine(true),
			)

			// 状态：形状 + 文字，随会话状态变化。
			components.DynamicStatus(
				func() string {
					if d := detail(); d != nil {
						return d.StatusLabel()
					}
					return ""
				},
				func() components.Tone {
					if d := detail(); d != nil {
						return d.StatusTone()
					}
					return components.ToneMuted
				},
			)

			ui.Show(running, func() {
				components.Button("停止", func() {
					if a.OnStop != nil {
						a.OnStop()
					}
				})
			})
			ui.Show(ready, func() {
				components.PrimaryButton("验收", func() {
					if a.OnAccept != nil {
						a.OnAccept()
					}
				})
			})
			ui.Show(hasDetail, func() {
				components.FlatButton("重命名", func() {
					if d := m.Detail.Peek(); d != nil {
						m.RenameDraft.Set(d.Title)
						m.RenameDialogOpen.Set(true)
					}
				})
				components.FlatButton("删除", func() {
					if m.Detail.Peek() != nil {
						m.DeleteConfirmOpen.Set(true)
					}
				})
			})
			ui.Show(func() bool { return narrow.Get() }, func() {
				components.Button("检查器", func() { m.ToggleInspector() })
			})
		})

		// 方式 / 项目 / 模型 / 更新时间。长内容截断，不挤掉右侧状态。
		ui.Row().Style(components.HRow, s.Gap(10)).Children(func() {
			metaField("方式", func() string { return field(detail(), func(d *SessionDetail) string { return d.Mode }) })
			metaField("项目", func() string { return field(detail(), func(d *SessionDetail) string { return d.ProjectName }) })
			metaField("模型", func() string { return field(detail(), func(d *SessionDetail) string { return d.Model }) })
		})
	})
}

// field 从快照里取一段文字，快照为 nil 时返回空串。
func field(d *SessionDetail, pick func(*SessionDetail) string) string {
	if d == nil {
		return ""
	}
	return pick(d)
}

// metaField 是「标签 + 值」的一小段元信息，值绑定信号并按需截断。
func metaField(label string, value func() string) {
	ui.Row().Style(s.Direction(s.Horizontal), s.Align(s.Center), s.Gap(4), s.MinWidth(0)).Children(func() {
		ui.Text(label).Style(s.FontSize(12), s.TextColor(components.Text3Color))
		ui.Text(value).Style(s.FontSize(12), s.TextColor(components.Text2Color), s.SingleLine(true))
	})
}

// connectionBanners 是断线与模型未配置的提示条：就地呈现，保留输入。
func connectionBanners(m *Model, a Actions) {
	ui.Show(func() bool { return m.Conn.Get() == ConnOffline }, func() {
		banner(
			"与服务断开连接：草稿已保留，恢复后请重新读取。",
			components.ToneDanger, "重试", func() {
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
			components.ToneNeutral, "打开设置", func() {
				openSettingsAction(m, a, SettingsModel)
			})
	})
}

// banner 是就地呈现的提示条：语义色浅底 + 文字 + 一个操作。
func banner(text string, tone components.Tone, action string, onClick func()) {
	ui.Row().Style(
		s.Direction(s.Horizontal), s.Align(s.Center), s.Gap(8),
		s.Background(components.ToneSoft(tone)), s.Padding(8, 10), s.Radius(components.RadiusMd),
		s.Shrink(0),
	).Children(func() {
		components.Dot(tone)
		ui.Text(text).Style(s.FontSize(13), s.TextColor(components.TextColor), s.Grow(1), s.MinWidth(0))
		components.Button(action, onClick)
	})
}

// timeline 是消息时间线：ui.List 虚拟化 + 长回复按顶层块分块（m0-long-markdown.md）。
// 短消息与流式中的最后一条保持「一行一条」，流式落定后自动切为 2–4 KB 块行。
func timeline(m *Model, a Actions) {
	// liveActiveID 只在流式开始/封口时变化，避免每次文本增量触发 rows 重算。
	liveActiveID := ui.NewMemo(func() string {
		l := m.Live.Get()
		if l.Done {
			return ""
		}
		return l.BlockID
	})
	rows := ui.NewMemoFunc(func() []TimelineRow {
		d := m.Detail.Get()
		if d == nil {
			return nil
		}
		return ExpandTimelineRows(d.Blocks, liveActiveID.Get())
	}, timelineRowsEqual)

	ui.Column().Style(s.Grow(1), s.MinHeight(0), s.MinWidth(0)).Children(func() {
		ui.Show(func() bool { return m.Detail.Get() != nil }, func() {
			ui.Show(func() bool { return len(rows.Get()) > 0 }, func() {
				ui.ZStack().Style(s.Grow(1), s.MinHeight(0), s.MinWidth(0), s.Align(s.Stretch), s.Justify(s.Start)).Children(func() {
					var list *ui.ListElement[TimelineRow, string]
					ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill), s.MinHeight(0), s.MinWidth(0)).
						Selectable().
						CopyData(func(parts []ui.SelectedText) transfer.Data {
							return CopyTimelineSelection(rows.Peek(), parts)
						}).
						Children(func() {
							list = ui.List(rows, func(r TimelineRow) string { return r.Key }, func(r TimelineRow, _ ui.ListRow) {
								blockRow(m, r.Block)
							}).FollowEnd().Label("消息时间线").
								RowStyle(s.Padding(0, 4, 12, 4)).
								Style(s.Grow(1), s.MinHeight(0), s.MinWidth(0))
						})
					// 上滚查历史时不抢回位置，在右下角提供「回到最新」入口。
					ui.Show(func() bool { return list != nil && !list.AtEnd() }, func() {
						ui.Row().Style(
							s.Position(s.Absolute), s.Right(12), s.Bottom(12),
						).Children(func() {
							components.Button("回到最新", func() {
								if list != nil {
									list.ScrollToEnd()
								}
							})
						})
					})
				})
			}, func() {
				ui.Column().Style(s.Grow(1), s.Align(s.Center), s.Justify(s.Center), s.Gap(6)).Children(func() {
					ui.Text("这个任务还没有消息").Style(s.FontSize(15), s.FontWeight(s.Semibold), s.TextColor(components.Text2Color))
					components.Muted("在下面写下要求，Enter 发送，Shift+Enter 换行。")
				})
			})
		}, func() {
			ui.Column().Style(s.Grow(1), s.Align(s.Center), s.Justify(s.Center), s.Gap(6)).Children(func() {
				components.Muted("正在加载任务内容…")
			})
		})
	})
}

// blockRow 按块种类渲染一条消息。工具、子代理与思考都是按序的可折叠卡片；
// 正文完成态用 markdown.View（共享选区支持跨块复制），最后一条流式正文用 markdown.Stream。
func blockRow(m *Model, b Block) {
	switch b.Kind {
	case KindText:
		textRow(m, b)
	case KindThinking:
		thinkingRow(b)
	case KindTool:
		toolRow(b)
	case KindSubagent:
		subagentRow(b)
	case KindApproval:
		approvalRecordRow(b)
	}
}

// textRow 渲染正文块：用户要求是一张可选取的纸色卡片，模型正文是 Markdown。
func textRow(m *Model, b Block) {
	if b.User {
		ui.Column().Style(
			s.Background(components.BgColor), s.Radius(components.RadiusMd),
			s.Padding(10, 14), s.Gap(6), s.Shrink(0),
		).Children(func() {
			ui.Text("我的要求").Unselectable().Style(s.FontSize(12), s.TextColor(components.Text3Color))
			ui.Text(b.Body).Selectable().Style(s.FontSize(15), s.TextColor(components.TextColor))
		})
		return
	}
	ui.Column().Style(s.Gap(6), s.MinWidth(0), s.Shrink(0)).Children(func() {
		ui.Show(func() bool {
			live := m.Live.Get()
			return live.BlockID == b.ID && !live.Done
		}, func() {
			// 最后一条流式正文：按字揭示；已结束的回合不再接受增量。
			markdown.Stream(
				func() string { return m.Live.Get().Text },
				func() bool { return m.Live.Get().Done },
				&mdOptions,
			)
		}, func() {
			if b.Body != "" {
				markdown.View(b.Body, &mdChunkOptions)
			}
		})
	})
}

// thinkingRow 是可收起的思考过程；结束后的思考默认折叠，可再展开。
func thinkingRow(b Block) {
	open := ui.NewSignal(false)
	components.Disclosure(open, "思考过程", func() {
		components.Status(b.Status.Label(), b.Status.Tone())
		if lbl := b.ElapsedLabel(); lbl != "" {
			components.Mono(lbl)
		}
	}, func() {
		if b.Body == "" {
			components.Muted("没有可展示的思考内容。")
			return
		}
		ui.Text(b.Body).Selectable().Style(s.FontSize(13), s.TextColor(components.Text2Color))
	})
}

// toolRow 是一次工具调用：工具名与参数摘要在触发器上，详情展开后才创建。
func toolRow(b Block) {
	open := ui.NewSignal(false)
	label := b.Title
	if b.Target != "" {
		label = b.Title + " " + b.Target
	}
	components.Disclosure(open, label, func() {
		components.Status(b.Status.Label(), b.Status.Tone())
		if lbl := b.ElapsedLabel(); lbl != "" {
			components.Mono(lbl)
		}
	}, func() {
		if b.Body == "" {
			components.Muted("暂无详情。")
			return
		}
		ui.Text(b.Body).Selectable().Style(s.FontSize(13), s.TextColor(components.Text2Color))
	})
}

// subagentRow 是一个子代理运行：名称、状态、耗时与模型，结果展开后可见。
func subagentRow(b Block) {
	open := ui.NewSignal(false)
	label := "子代理 " + b.Title
	components.Disclosure(open, label, func() {
		components.Status(b.Status.Label(), b.Status.Tone())
		if b.Model != "" {
			components.Mono(b.Model)
		}
		if lbl := b.ElapsedLabel(); lbl != "" {
			components.Mono(lbl)
		}
	}, func() {
		if b.Target != "" {
			ui.Text(b.Target).Selectable().Style(s.FontSize(13), s.TextColor(components.Text2Color))
		}
		if b.Body != "" {
			ui.Text(b.Body).Selectable().Style(s.FontSize(13), s.TextColor(components.Text2Color))
		}
		if b.Target == "" && b.Body == "" {
			components.Muted("暂无活动。")
		}
	})
}

// approvalRecordRow 是历史里的审批记录：只读呈现，绝不生成可操作的审批按钮
// （普通模型文字不能伪造可操作审批）。
func approvalRecordRow(b Block) {
	ui.Row().Style(
		s.Direction(s.Horizontal), s.Align(s.Start), s.Gap(8),
		s.Background(components.Surface2Color), s.Padding(8, 12),
		s.Radius(components.RadiusSm), s.Shrink(0),
	).Children(func() {
		components.Dot(b.Status.Tone())
		ui.Column().Style(s.Gap(2), s.Grow(1), s.MinWidth(0)).Children(func() {
			ui.Text(func() string {
				if b.Target == "" {
					return "审批记录 · " + b.Title
				}
				return "审批记录 · " + b.Title + " " + b.Target
			}()).Style(s.FontSize(13), s.FontWeight(s.Semibold), s.TextColor(components.Text2Color))
			if b.Decision != "" {
				ui.Text("裁决："+b.Decision).Style(s.FontSize(12), s.TextColor(components.Text3Color))
			}
		})
	})
}

// ---------- 审批条 ----------

// approvalBar 固定在输入区上方，只在模型给出审批数据时显示。
// 批准/拒绝只把决定上抛：服务拒绝时绝不把操作画成已执行。
func approvalBar(m *Model, a Actions) {
	pending := ui.NewMemoFunc(func() []Approval {
		if d := m.Detail.Get(); d != nil {
			return d.Approvals
		}
		return nil
	}, slices.Equal[[]Approval])

	ui.Show(func() bool { return len(pending.Get()) > 0 }, func() {
		ui.Column().Style(
			s.Background(components.AccentSoftColor), s.Padding(10, 12),
			s.Radius(components.RadiusMd), s.Gap(8), s.Shrink(0),
		).Children(func() {
			ui.Row().Style(components.HRow).Children(func() {
				components.DynamicDot(func() components.Tone { return components.ToneRunning })
				ui.Textf("需要审批 · %d 项", ui.NewMemo(func() int { return len(pending.Get()) })).
					Style(s.FontSize(13), s.FontWeight(s.Semibold), s.TextColor(components.AccentColor))
			})
			ui.For(pending, func(ap Approval) string { return ap.ID }, func(ap Approval) {
				approvalCard(m, ap, a)
			})
		})
	})
}

// approvalCard 是一条审批请求：来源、工具、原因、目标、可展开的参数全文与裁决按钮。
// 前台接管（OnceOnly）只显示「拒绝」与「允许一次」；永久允许必须经二次确认。
func approvalCard(m *Model, ap Approval, a Actions) {
	decide := func(d ApprovalDecision) func() {
		return func() {
			if a.OnApproval != nil {
				a.OnApproval(ap.ID, d)
			}
		}
	}
	ui.Column().Style(
		s.Background(components.SurfaceColor), s.Padding(10, 12),
		s.Radius(components.RadiusSm), s.Gap(6), s.Shrink(0),
	).Children(func() {
		ui.Row().Style(components.HRow, s.Wrap(true)).Children(func() {
			ui.Column().Style(s.Gap(2), s.Grow(1), s.MinWidth(0)).Children(func() {
				ui.Text(approvalTitle(ap)).Style(s.FontSize(13), s.FontWeight(s.Semibold), s.TextColor(components.TextColor))
				if ap.Reason != "" {
					ui.Text(ap.Reason).Style(s.FontSize(12), s.TextColor(components.Text2Color))
				}
			})
			components.Button("拒绝", decide(DecideDeny))
			components.PrimaryButton("允许一次", decide(DecideApproveOnce))
			if !ap.OnceOnly {
				components.Button("本会话", decide(DecideApproveSession))
				components.Button("永久", func() {
					copied := ap
					m.ApprovalAlwaysConfirm.Set(&copied)
				})
			}
		})
		if ap.Target != "" {
			ui.Text("目标："+ap.Target).Style(s.FontSize(12), s.TextColor(components.Text2Color))
		}
		if ap.Expires != "" {
			ui.Text(ap.Expires).Style(s.FontSize(12), s.TextColor(components.Text3Color))
		}
		if ap.Detail != "" {
			open := ui.NewSignal(false)
			components.Disclosure(open, "查看参数", nil, func() {
				ui.Text(ap.Detail).Selectable().Style(s.FontSize(12), s.TextColor(components.Text2Color))
			})
		}
	})
}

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
		panel.Label("重命名任务").Style(s.Width(420), s.Padding(18), s.Gap(12))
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
		ui.Text("重命名任务").Style(s.FontSize(16), s.FontWeight(s.Bold), s.TextColor(components.TextColor))
		ui.TextInput(m.RenameDraft).Placeholder("输入新的任务标题").OnSubmit(save).Label("新标题").Style(s.Width(s.Fill)).Focus()
		ui.Row().Style(components.HRow, s.Justify(s.End)).Children(func() {
			components.Button("取消", func() { m.RenameDialogOpen.Set(false) })
			okBtn := components.PrimaryButton("保存标题", save)
			okBtn.Disabled(func() bool { return strings.TrimSpace(m.RenameDraft.Get()) == "" })
		})
	})
}

// approvalAlwaysAlert 是「永久允许」的二次确认弹层（默认聚焦「取消」，Esc 自动关闭并恢复焦点）。
func approvalAlwaysAlert(m *Model, a Actions) {
	ui.DialogFor(m.ApprovalAlwaysConfirm, func(ap *Approval, panel ui.Element) {
		panel.Label("确认永久允许").Style(s.Width(420), s.Padding(18), s.Gap(12))
		ui.Text("确认永久允许？").Style(s.FontSize(16), s.FontWeight(s.Bold), s.TextColor(components.TextColor))
		ui.Text("将把「"+approvalTitle(*ap)+"」加入跨会话永久允许规则。请确认该操作安全可信。").
			Style(s.FontSize(13), s.TextColor(components.Text2Color))
		ui.Row().Style(components.HRow, s.Justify(s.End)).Children(func() {
			components.PrimaryButton("取消", func() {
				m.ApprovalAlwaysConfirm.Set(nil)
			}).Focus()
			confirm := components.Button("确认永久允许", func() {
				id := ap.ID
				m.ApprovalAlwaysConfirm.Set(nil)
				if a.OnApproval != nil {
					a.OnApproval(id, DecideApproveAlways)
				}
			})
			confirm.Style(s.TextColor(components.RedColor), s.BorderColor(components.RedColor))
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

// composer 是底部输入区：TextArea 绑定草稿，思考强度单选，提交提示与发送按钮。
// 运行的回合里发送按钮禁用（禁止重复提交），草稿照常可写。
func composer(m *Model, a Actions) {
	running := ui.NewMemo(func() bool { return m.Detail.Get().Running() })
	canSubmit := ui.NewMemo(func() bool {
		return !running.Get() && strings.TrimSpace(m.Draft.Get()) != ""
	})

	submit := func() {
		if running.Peek() {
			return
		}
		text := strings.TrimSpace(m.Draft.Peek())
		if text == "" {
			return
		}
		if a.OnSubmit != nil {
			a.OnSubmit(text)
		}
	}

	ui.Column().Style(
		s.Background(components.SurfaceColor), s.Radius(components.RadiusLg),
		s.BorderWidth(1), s.BorderColor(components.LineColor),
		s.Padding(8, 10), s.Gap(6), s.Shrink(0),
	).Children(func() {
		var ta *ui.TextAreaElement
		ta = ui.TextArea(m.Draft).Lines(1, 4).Placeholder("补充要求…").OnSubmit(submit)
		ta.Label("补充要求")
		ta.OnTextKey(func(k ui.TextKey) bool {
			// 会话里 Enter 发送、Shift+Enter 换行；组合输入期间不发送（MYGO_SCREENS §1）。
			if k.Key != ui.KeyEnter || k.Mods&ui.Shift != 0 || k.Mods&ui.Ctrl != 0 {
				return false
			}
			if ta != nil && ta.Composing() {
				return false
			}
			submit()
			return true
		})
		ta.Style(
			s.MinHeight(34), s.FontSize(14), s.Padding(5, 4),
			s.Background(components.SurfaceColor), s.TextColor(components.TextColor),
			s.BorderWidth(0), s.Width(s.Fill),
		)

		ui.Row().Style(components.HRow).Children(func() {
			ui.Text("思考强度").Style(s.FontSize(12), s.TextColor(components.Text3Color))
			ui.RadioGroup(func() {
				for _, e := range EffortLevels {
					level := e
					ui.Radio(m.Effort, level, level.String()).Style(s.FontSize(12)).OnChange(func() {
						if a.OnChangeEffort != nil {
							a.OnChangeEffort(level)
						}
					})
				}
			})
			ui.Spacer()
			ui.Show(running, func() {
				ui.Text("运行中，可先写下一条").Style(s.FontSize(12), s.TextColor(components.AccentColor))
			}, func() {
				ui.Text("Enter 发送 · Shift+Enter 换行").Style(s.FontSize(12), s.TextColor(components.Text3Color))
			})
			primary := components.PrimaryButton("发送", submit)
			primary.Disabled(func() bool { return !canSubmit.Get() })
		})
	})
}

// ---------- 右栏：检查器 ----------

// inspectorPanel 是检查器：文件与上下文两个标签页。
func inspectorPanel(m *Model, a Actions, extra ...s.Attr) {
	attrs := append([]s.Attr{
		s.Background(components.SurfaceColor),
		s.Padding(14, 14), s.Gap(10), s.MinWidth(0),
		s.Shrink(0),
	}, extra...)
	ui.Column().Style(attrs...).Children(func() {
		ui.Tabs(m.Inspector, InspectorFiles.String(), InspectorContext.String()).
			Style(s.Shrink(0))
		ui.TabPanels(m.Inspector, filesPane(m, a), contextPane(m)).Style(s.Grow(1), s.MinHeight(0), s.MinWidth(0))
	})
}

// filesPane 分开列出输入资料与交付物；每个文件一行，可点开预览。
func filesPane(m *Model, a Actions) func() {
	return func() {
		inputs := ui.NewMemoFunc(func() []FileItem {
			if d := m.Detail.Get(); d != nil {
				return d.Inputs
			}
			return nil
		}, slices.Equal[[]FileItem])
		deliverables := ui.NewMemoFunc(func() []FileItem {
			if d := m.Detail.Get(); d != nil {
				return d.Deliverables
			}
			return nil
		}, slices.Equal[[]FileItem])

		ui.Column().Style(s.Gap(10), s.MinWidth(0)).Children(func() {
			fileGroup(m, a, "输入资料", inputs, "还没有输入资料。")
			components.Rule()
			fileGroup(m, a, "交付物", deliverables, "文件生成后会显示在这里。")
		})
	}
}

// fileGroup 是一组文件（输入资料或交付物），带计数与空态。
func fileGroup(m *Model, a Actions, title string, items *ui.Memo[[]FileItem], empty string) {
	ui.Column().Style(s.Gap(6), s.MinWidth(0)).Children(func() {
		ui.Textf("%s %d", title, ui.NewMemo(func() int { return len(items.Get()) })).
			Style(s.FontSize(12), s.FontWeight(s.Semibold), s.TextColor(components.Text3Color))
		ui.Show(func() bool { return len(items.Get()) == 0 }, func() {
			components.Muted(empty)
		}, func() {
			ui.Column().Style(s.Gap(2), s.MinWidth(0)).Children(func() {
				ui.For(items, func(f FileItem) string { return f.ID }, func(f FileItem) {
					fileRow(f, a)
				})
			})
		})
	})
}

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
		s.Direction(s.Horizontal), s.Align(s.Center), s.Gap(8),
		s.Padding(7, 8), s.Radius(components.RadiusSm), s.Width(s.Fill), s.MinWidth(0),
		s.Background(s.Transparent), s.BorderWidth(0),
		s.Hover(s.Background(components.HoverColor)),
		s.Justify(s.Start),
	).Children(func() {
		components.Dot(fileTone(f.Status))
		ui.Text(f.Name).Style(s.FontSize(13), s.TextColor(components.TextColor), s.Grow(1), s.MinWidth(0), s.SingleLine(true))
		if size := f.SizeLabel(); size != "" {
			components.Mono(size)
		}
		if st := f.Status.Label(); st != "" {
			ui.Text(st).Style(s.FontSize(12), s.TextColor(components.Text3Color))
		}
	})
}

// fileTone 把文件状态映射成语义色：正常是中性、已移除是灰、损坏是红。
func fileTone(st FileStatus) components.Tone {
	switch st {
	case FileBroken:
		return components.ToneDanger
	case FileMissing:
		return components.ToneMuted
	default:
		return components.ToneNeutral
	}
}

// contextPane 显示上下文水位与用量：还没有数据时不显示成 0。
func contextPane(m *Model) func() {
	return func() {
		usage := ui.NewMemo(func() ContextUsage {
			if d := m.Detail.Get(); d != nil {
				return d.Usage
			}
			return ContextUsage{}
		})
		percent := ui.NewMemo(func() int { return usage.Get().Percent() })

		ui.Column().Style(s.Gap(10), s.MinWidth(0)).Children(func() {
			ui.Show(func() bool { return !usage.Get().HasData }, func() {
				components.Muted("还没有用量数据。").Style(s.Shrink(0))
			}, func() {
				ui.Column().Style(s.Gap(8), s.MinWidth(0)).Children(func() {
					ui.Text(func() string {
						return fmt.Sprintf("上下文占用 · %d%%", percent.Get())
					}).Style(s.FontSize(14), s.FontWeight(s.Semibold), s.TextColor(components.TextColor))
					ui.Meter(func() float64 { return float64(percent.Get()) }, 0, 100, &ui.MeterLevels{
						NormalColor: components.GreenColor,
					}).Label("上下文占用").Style(s.Shrink(0))
					ui.Text(func() string {
						u := usage.Get()
						return fmt.Sprintf("已使用 %s / %s tokens", thousands(u.Used), thousands(u.Limit))
					}).Style(s.FontSize(12), s.TextColor(components.Text2Color))
					components.Rule()
					ui.Text(func() string { return "主代理  " + thousands(usage.Get().Main) + " tokens" }).
						Style(s.FontSize(13), s.TextColor(components.TextColor))
					ui.Text(func() string { return "子代理  " + thousands(usage.Get().Sub) + " tokens" }).
						Style(s.FontSize(13), s.TextColor(components.TextColor))
					ui.Text(func() string {
						if usage.Get().Compacted {
							return "本轮发生过上下文压缩"
						}
						return "本轮未发生上下文压缩"
					}).Style(s.FontSize(12), s.TextColor(components.Text3Color))
				})
			})
		})
	}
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
