package views

import (
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"agentfusion/native/internal/components"
)

// Shell 在所有页面保留可拖动的顶部区域，系统窗口按钮由 MyGo 绘制。
func Shell(toolbar, content func()) {
	c := ui.Current()
	vibrant := c.Vibrancy()
	bar := c.TitleBar()
	c.Root().Style(s.When(vibrant.Get, s.Background(s.Transparent)))
	ui.Column().Style(
		s.Width(s.Fill), s.Height(s.Fill), s.MinWidth(0), s.MinHeight(0),
		s.Font(components.FontUI), s.FontSize(components.FontSizeBody), s.TextColor(components.TextColor),
		s.Background(components.MicaColor),
		s.When(vibrant.Get, s.Background(s.Transparent)),
	).Children(func() {
		ui.Row().DragWindow().Label("标题栏").Style(
			s.Align(s.Center), s.Shrink(0), s.MinWidth(0), s.Width(s.Fill),
			s.Height(func() s.Length { return s.Px(max(bar.Get().Height, components.TitleBarHeight)) }),
			s.PaddingLeft(func() float32 { return bar.Get().Left }),
			s.PaddingRight(func() float32 { return components.SpaceM + bar.Get().Right }),
		).Children(func() {
			if toolbar != nil {
				toolbar()
			}
		})
		ui.Column().Style(s.Grow(1), s.MinHeight(0), s.MinWidth(0), s.Align(s.Stretch)).Children(content)
	})
}

// panelLayout 只保存本窗口的显示偏好。跨越宽度阈值后重新采用自适应布局。
type panelLayout struct {
	compact         *ui.Signal[bool]
	drawer          *ui.Memo[bool]
	manualInspector *ui.Signal[bool]
	showInspector   *ui.Signal[bool]
}

func newPanelLayout() panelLayout {
	c := ui.Current()
	compact := ui.NewSignal(false)
	ui.Watch(func() bool {
		w := c.Size().Get().Width
		return w > 0 && w < components.NavCompactThreshold
	}, func(auto, _ bool) { compact.Set(auto) })
	drawer := ui.NewMemo(func() bool {
		w := c.Size().Get().Width
		return w < components.DrawerThreshold || (!compact.Get() && w < components.NavCompactThreshold)
	})
	return panelLayout{compact: compact, drawer: drawer, manualInspector: ui.NewSignal(false), showInspector: ui.NewSignal(false)}
}

func (p panelLayout) inspectorVisible(m *Model) bool {
	if p.manualInspector.Get() {
		return p.showInspector.Get()
	}
	d := m.Detail.Get()
	return d == nil || !IsPlainConversation(d) || len(d.Approvals)+len(d.Inputs)+len(d.Deliverables) > 0
}

func (p panelLayout) toolbar(m *Model) {
	ui.Row().Style(s.Width(func() s.Length {
		if p.compact.Get() {
			return s.Px(components.NavCompactWidth)
		}
		return s.Px(components.NavPaneWidth)
	}), s.PaddingLeft(components.SpaceM), s.Shrink(0)).Children(func() {
		components.IconButton("切换侧栏", components.IconSidebar, func() {
			p.compact.Set(!p.compact.Peek())
		}).Tooltip(func() string {
			if p.compact.Get() {
				return "展开侧栏"
			}
			return "收起侧栏"
		})
	})

	rs := reviewFor(m)
	title := func() string {
		if m.ArtifactsOpen() {
			return ""
		}
		if m.Selected.Get() == "" {
			if rs.open.Get() {
				return "审阅队列"
			}
			return ""
		}
		if d := m.Detail.Get(); d != nil && d.Title != "" {
			return d.Title
		}
		return "正在加载任务…"
	}
	// 面包屑「项目 / 任务标题」：项目灰字、标题正文色；状态是小圆点 + 灰字（不再是彩色胶囊）。
	project := func() string {
		if m.Selected.Get() == "" || m.ArtifactsOpen() {
			return ""
		}
		if d := m.Detail.Get(); d != nil {
			return d.ProjectName
		}
		return ""
	}
	ui.Row().Style(components.HRow, s.PaddingX(components.Space2XL), s.Grow(1), s.MinWidth(0)).Children(func() {
		ui.Show(func() bool { return project() != "" }, func() {
			ui.Row().Style(components.HRow, s.Gap(components.SpaceS), s.Shrink(0)).Children(func() {
				ui.Text(project).Tooltip(project).Style(s.FontSize(components.FontSizeBody), s.TextColor(components.MetaColor), s.SingleLine(true), s.MaxWidth(components.NavPaneWidth))
				ui.Text("/").Style(s.FontSize(components.FontSizeBody), s.TextColor(components.MetaColor))
			})
		})
		components.BodyText(title).Tooltip(title).Style(s.SingleLine(true), s.MinWidth(0), s.Shrink(1), s.FontWeight(s.Medium))
		ui.Show(func() bool { return m.Detail.Get() != nil && !m.ArtifactsOpen() }, func() {
			components.DynamicQuietStatus(
				func() string { return m.Detail.Get().StatusLabel() },
				func() components.Tone { return m.Detail.Get().StatusTone() },
			).Style(s.MarginLeft(components.SpaceXS))
		})
	})
	ui.Show(func() bool { return m.Selected.Get() != "" && !m.ArtifactsOpen() }, func() {
		ui.Show(func() bool { return titleBarActions(m) }, func() { sessionEditButtons(m) })
		visible := func() bool {
			if p.drawer.Get() {
				return m.InspectorOpen.Get()
			}
			return p.inspectorVisible(m)
		}
		components.IconButton("检查器", components.IconPanel, func() {
			if p.drawer.Peek() {
				m.ToggleInspector()
			} else {
				p.showInspector.Set(!visible())
				p.manualInspector.Set(true)
			}
		}).Selected(visible).Style(s.Checked(s.Background(s.Transparent)), s.When(visible, s.Hover(s.Background(components.SubtleColor)))).Tooltip(func() string {
			if visible() {
				return "收起检查器"
			}
			return "展开检查器"
		})
	})
}
