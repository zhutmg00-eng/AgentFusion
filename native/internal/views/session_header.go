// 会话头、顶栏操作、连接与反馈提示条。

package views

import (
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"agentfusion/native/internal/components"
)

func sessionFeedbackBanners(m *Model, a Actions) {
	reflectionPrompt(m, a)
	ui.Show(func() bool { d := m.Detail.Get(); return d != nil && d.Stopping }, func() {
		inlineMessage(func() string { return "正在停止本轮，等待主代理和子代理退出…" }, components.TonePending)
	})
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
	ui.Row().Style(s.Direction(s.Horizontal), s.Align(s.Center), s.Gap(components.SpaceXS), s.MinWidth(0)).Children(func() {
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
