// 工作台模态：删除 / 重命名会话、退出确认。

package views

import (
	"strings"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"agentfusion/native/internal/components"
)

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
	s.Width(dialogWidth), s.Padding(components.Space2XL), s.Gap(components.SpaceM),
	s.Radius(components.RadiusOverlay), s.Background(components.CardColor), components.ShadowDialog,
)
