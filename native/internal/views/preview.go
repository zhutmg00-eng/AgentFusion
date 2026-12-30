package views

import (
	"context"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"

	"agentfusion/native/internal/components"
)

// Preview 是一次文件预览的结果。Version 与 SessionTitle 由装配方从产物端点
// 填入（02/03：打开产物进入预览时「标题旁显示 v2」）；普通会话文件留空，
// 视图按空值隐藏，不显示占位。
type Preview struct {
	Text         string
	Notice       string
	Version      string
	SessionTitle string
}

// previewAsync 挂起一次预览读取。异步 owner 跟随创建它的组件：换文件或
// 关闭预览即取消，迟到结果不落到旧内容上。
func previewAsync(a Actions, sessionID string, file FileItem) *ui.Async[Preview] {
	return ui.NewAsync[struct{}](nil, func(ctx context.Context, _ struct{}) (Preview, error) {
		return a.LoadPreview(ctx, sessionID, file.ID), nil
	})
}

// loadFilePreview 在既有 Dynamic 里挂一次预览（审阅卡路径）：占位「正在读取」
// 之后交给共享的 previewBody。
func loadFilePreview(a Actions, sessionID string, file FileItem, source *ui.Signal[int]) {
	if sessionID == "" || file.ID == "" || file.Status != FileReady {
		components.EmptyStateCompact(components.IconDoc, "暂无预览", "", nil)
		return
	}
	ui.Loading(func() { components.EmptyStateCompact(components.IconDoc, "正在读取文件…", "", nil) }, func() {
		result := previewAsync(a, sessionID, file)
		ui.Dynamic(func() { previewBody(result.Get(), source) })
	})
}

func previewBody(p Preview, source *ui.Signal[int]) {
	// 版本显示（02/03）：预览正文顶部的灰色版本行。对话框路径的版本已显示在
	// 标题旁，调用方把 Version 清空避免重复；审阅卡路径保留这一行。
	if p.Version != "" {
		components.Caption("版本 " + p.Version).Style(s.TextColor(components.Text2Color))
	}
	if p.Notice != "" {
		components.Muted(p.Notice)
	} else if p.Text == "" {
		components.EmptyStateCompact(components.IconDoc, "暂无预览", "", nil)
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

// ArtifactVersionItem 描述产物预览对话框里的一个可选历史版本。
type ArtifactVersionItem struct {
	Version   int
	Note      string
	CreatedAt string
	Size      int64
}

// ArtifactPreviewState 是产物预览弹窗的纯数据模型（BUG-04）：
// 支持按版本切换历史内容、回退提示、以及跳回来源会话，零模型调用。
type ArtifactPreviewState struct {
	ArtifactID      string
	Title           string
	Type            string
	SessionID       string
	SessionTitle    string
	SelectedVersion int
	CurrentVersion  int
	Versions        []ArtifactVersionItem
	Text            string
	Notice          string
	Binary          bool
	Truncated       bool
	Fallback        bool
	Loading         bool
	Error           string
}

// artifactPreviewDialog 是产物页与回顾引用的成果预览对话框（支持指定历史版本与来源会话跳转）。
func artifactPreviewDialog(m *Model, a Actions) {
	ui.Dialog(m.ArtifactPreviewOpen, func(panel ui.Element) {
		panel.Label("产物预览").Style(dialogPanel, s.Width(previewDialogWidth), s.Height(previewDialogHeight))
		source := ui.NewSignal(0)
		ui.Dynamic(func() {
			p := m.ArtifactPreview.Get()
			if p == nil {
				components.EmptyStateCompact(components.IconDoc, "未选择成果", "", nil)
				return
			}
			ui.Row().Style(components.HRow).Children(func() {
				components.Icon(components.FileIcon(p.Title), components.IconLg, components.Text2Color)
				components.BodyStrong(p.Title).Tooltip(p.Title).Style(s.Grow(1), s.MinWidth(0), s.SingleLine(true))
				if p.SelectedVersion > 0 {
					verText := "版本 v" + itoa(p.SelectedVersion)
					if p.Fallback {
						verText += "（上一版）"
					}
					components.Caption(verText).Style(s.TextColor(components.Text2Color), s.Shrink(0), s.NoWrap(true))
				}
				components.SelectorBar(source, "预览方式", "渲染", "源文")
				if a.OnSelectSession != nil && p.SessionID != "" {
					sid := p.SessionID
					components.SubtleButton("来源会话", func() {
						m.CloseArtifactPreview()
						m.CloseArtifacts()
						m.SelectSession(sid)
						a.OnSelectSession(sid)
					})
				}
				components.IconButton("关闭产物预览", components.IconDismiss, func() { m.CloseArtifactPreview() })
			})
			if len(p.Versions) > 1 && a.OnSelectArtifactVersion != nil {
				ui.Row().Style(components.HRow, s.Gap(components.SpaceXS), s.MinWidth(0)).Children(func() {
					components.Caption("版本：")
					if len(p.Versions) > 8 {
						ui.PopoverMenuButton("v"+itoa(p.SelectedVersion), func(menu *ui.Menu) {
							for _, v := range p.Versions {
								menu.Item("v" + itoa(v.Version)).Radio(v.Version == p.SelectedVersion).OnClick(func() {
									if v.Version != p.SelectedVersion {
										a.OnSelectArtifactVersion(p.ArtifactID, v.Version)
									}
								})
							}
						}).Label("选择产物版本")
						return
					}
					for _, v := range p.Versions {
						ver := v.Version
						artID := p.ArtifactID
						label := "v" + itoa(ver)
						if ver == p.SelectedVersion {
							components.Badge(label, components.ToneRunning)
						} else {
							components.SubtleButton(label, func() {
								a.OnSelectArtifactVersion(artID, ver)
							})
						}
					}
				})
			}
			components.Rule()
			ui.ScrollView().Style(s.Grow(1), s.MinHeight(0), s.Width(s.Fill)).Children(func() {
				ui.Column().Style(s.MinWidth(0), s.Gap(components.SpaceS)).Children(func() {
					switch {
					case p.Loading:
						components.EmptyStateCompact(components.IconDoc, "正在读取产物…", "", nil)
					case p.Error != "":
						components.EmptyStateCompact(components.IconWarn, "没能读取产物", p.Error, nil)
					default:
						previewBody(Preview{Text: p.Text, Notice: p.Notice}, source)
					}
				})
			})
		})
	})
}

// previewDialog shares the review card's renderer with both inspector groups.
func previewDialog(m *Model, a Actions) func(string) {
	open := ui.NewSignal(false)
	var file FileItem
	ui.Watch(m.Selected.Get, func(_, _ string) { open.Set(false) })
	ui.Dialog(open, func(panel ui.Element) {
		panel.Label("文件预览").Style(dialogPanel, s.Width(previewDialogWidth), s.Height(filePreviewDialogHeight))
		source := ui.NewSignal(0)
		sessionID := m.Selected.Peek()
		// 异步 owner 在对话框体里建一次：标题行的版本标签与正文共用同一结果。
		var result *ui.Async[Preview]
		if sessionID != "" && file.ID != "" && file.Status == FileReady && a.LoadPreview != nil {
			result = previewAsync(a, sessionID, file)
		}
		ui.Row().Style(components.HRow).Children(func() {
			components.Icon(components.FileIcon(file.Name), components.IconLg, components.Text2Color)
			components.BodyStrong(file.Name).Style(s.Grow(1), s.MinWidth(0), s.SingleLine(true))
			// 版本显示：标题旁的灰色版本标签（02/03 步骤 1「标题旁显示 v2」）。
			if result != nil {
				ui.Dynamic(func() {
					if v := result.Get().Version; v != "" {
						components.Caption("版本 "+v).Style(
							s.TextColor(components.Text2Color), s.Shrink(0), s.NoWrap(true),
						)
					}
				})
			}
			components.SelectorBar(source, "预览方式", "渲染", "源文")
			// 来源会话入口：从预览回到产生这份文件的会话（产物页与检查器共用）。
			if a.OnSelectSession != nil && sessionID != "" {
				components.SubtleButton("来源会话", func() {
					open.Set(false)
					a.OnSelectSession(sessionID)
				})
			}
			components.IconButton("关闭预览", components.IconDismiss, func() { open.Set(false) })
		})
		components.Rule()
		ui.ScrollView().Style(s.Grow(1), s.MinHeight(0), s.Width(s.Fill)).Children(func() {
			ui.Column().Style(s.MinWidth(0), s.Gap(components.SpaceS)).Children(func() {
				if result == nil {
					components.EmptyStateCompact(components.IconDoc, "暂无预览", "", nil)
					return
				}
				ui.Loading(func() { components.EmptyStateCompact(components.IconDoc, "正在读取文件…", "", nil) }, func() {
					// 版本已显示在标题旁（上面的 Dynamic），正文不再重复一行。
					ui.Dynamic(func() {
						p := result.Get()
						p.Version = ""
						previewBody(p, source)
					})
				})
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
