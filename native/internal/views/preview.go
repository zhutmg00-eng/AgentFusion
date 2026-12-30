package views

import (
	"context"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"

	"agentfusion/native/internal/components"
)

type Preview struct {
	Text   string
	Notice string
}

// The async owner is scoped to one session and one file revision. Disposing
// it removes the old text immediately, even if a late request ignores cancel.
func loadFilePreview(a Actions, sessionID string, file FileItem, source *ui.Signal[int]) {
	if sessionID == "" || file.ID == "" || file.Status != FileReady {
		components.Muted("暂无预览")
		return
	}
	ui.Loading(func() { components.Muted("正在读取文件…") }, func() {
		result := ui.NewAsync[struct{}](nil, func(ctx context.Context, _ struct{}) (Preview, error) {
			return a.LoadPreview(ctx, sessionID, file.ID), nil
		})
		ui.Dynamic(func() { previewBody(result.Get(), source) })
	})
}

func previewBody(p Preview, source *ui.Signal[int]) {
	if p.Notice != "" {
		components.Muted(p.Notice)
	} else if p.Text == "" {
		components.Muted("暂无预览")
	}
	if p.Text != "" {
		ui.Dynamic(func() {
			if source.Get() == 1 {
				components.Mono(p.Text).Selectable().Style(s.LineHeight(components.LineHeightBody), s.Width(s.Fill))
				return
			}
			markdown.View(p.Text, &reviewMdOptions)
		})
	}
}

// previewDialog shares the review card's renderer with both inspector groups.
func previewDialog(m *Model, a Actions) func(string) {
	open := ui.NewSignal(false)
	var file FileItem
	ui.Watch(m.Selected.Get, func(_, _ string) { open.Set(false) })
	ui.Dialog(open, func(panel ui.Element) {
		panel.Label("文件预览").Style(dialogPanel, s.Width(760), s.Height(540))
		source := ui.NewSignal(0)
		ui.Row().Style(components.HRow).Children(func() {
			components.Icon(components.FileIcon(file.Name), components.IconLg, components.Text2Color)
			components.BodyStrong(file.Name).Style(s.Grow(1), s.MinWidth(0), s.SingleLine(true))
			components.SelectorBar(source, "预览方式", "渲染", "源文")
			components.IconButton("关闭预览", components.IconDismiss, func() { open.Set(false) })
		})
		components.Rule()
		ui.ScrollView().Style(s.Grow(1), s.MinHeight(0), s.Width(s.Fill)).Children(func() {
			ui.Column().Style(s.MinWidth(0), s.Gap(components.SpaceS)).Children(func() {
				loadFilePreview(a, m.Selected.Peek(), file, source)
			})
		})
	})
	return func(id string) {
		if d := m.Detail.Peek(); d != nil {
			for _, files := range [][]FileItem{d.Inputs, d.Deliverables} {
				for _, item := range files {
					if item.ID == id {
						file = item
						open.Set(true)
						return
					}
				}
			}
		}
	}
}
