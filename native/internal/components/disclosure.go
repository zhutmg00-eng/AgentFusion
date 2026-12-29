package components

import (
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// chevronSize 是展开指示的边长（DIP）。
const chevronSize = 14

// Chevron 画一个随 open 变化的展开指示：向右=折叠、向下=展开。
// 只用 Painter 画两条线，不引入图标资源；形状本身也能区分两种状态，
// 因此不依赖颜色或旋转角度之外的线索。
func Chevron(open *ui.Signal[bool]) ui.Element {
	var box ui.Element
	box = ui.Box().Style(s.Width(chevronSize), s.Height(chevronSize), s.Shrink(0)).Draw(func(p *ui.Painter, r ui.Rect) {
		cx, cy, d := r.X+r.W/2, r.Y+r.H/2, r.W/6
		var path ui.Path
		if open.Peek() {
			path.MoveTo(cx-2*d, cy-d/2).LineTo(cx, cy+d).LineTo(cx+2*d, cy-d/2)
		} else {
			path.MoveTo(cx-d/2, cy-2*d).LineTo(cx+d, cy).LineTo(cx-d/2, cy+2*d)
		}
		p.StrokePath(&path, 1.5, Text3Color)
	})
	// 绘制阶段才读时钟/信号：open 变化时只重绘这个盒子，不重建、不重新布局。
	ui.Effect(func() {
		open.Get()
		box.Repaint()
	})
	return box
}

// Disclosure 是带边框的可折叠卡片，用于工具、子代理与思考块：
//
//   - label 是触发器的可访问名称（辅助技术读作展开控件，可读取展开/折叠状态）；
//   - summary 在标签后面画一行摘要（工具参数、耗时，用绑定给值）；
//   - body 只在展开时创建，折叠时移除，因此不会给虚拟列表行增加常驻节点。
//
// 展开状态由调用方的 *ui.Signal[bool] 持有；折叠/展开的 200 ms 动效由 MyGo
// 按 ReduceMotion 自动关掉，本组件不自绘动画。
func Disclosure(open *ui.Signal[bool], label string, summary func(), body func()) ui.Element {
	return ui.Column().Style(s.Gap(4), s.MinWidth(0)).Children(func() {
		parts := ui.CollapsibleBase(open)
		parts.Trigger.Label(label).Style(
			s.Padding(5, 8),
			s.Radius(RadiusSm),
			s.AlignSelf(s.Start),
			s.NoShrink(true),
			s.Background(s.Transparent),
			s.BorderWidth(0),
			s.Hover(s.Background(HoverColor)),
		).Children(func() {
			Chevron(open)
			ui.Text(label).Style(s.FontSize(13), s.TextColor(Text2Color), s.FontWeight(s.Semibold), s.NoWrap(true))
			if summary != nil {
				summary()
			}
		})
		parts.Panel(func(panel ui.Element) {
			panel.Style(s.Padding(8, 12), s.Gap(4), s.Background(Surface2Color), s.Radius(RadiusSm), s.MinWidth(0))
			body()
		})
	})
}
