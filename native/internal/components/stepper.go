package components

import (
	"strconv"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// StepperPhase 是步进条上一个阶段的展示数据。
type StepperPhase struct {
	Name string
	// Meta 是阶段名下的一行说明（用时、进度、状态文字）；空时显示「—」。
	Meta string
	Tone Tone
	// Current 是当前阶段：节点带浅底光晕，说明文字用状态色。
	Current bool
	// Skipped 是已越过但没有内容的阶段：画成未开始的虚线环。
	Skipped bool
	// Label 是该阶段的可访问名（例如「阶段 3 委派：需要我 · 1/3 返回」）。
	Label string
}

// Stepper 是任务头下的单行步进条（高 StepperHeight）：n 个阶段等分一行，每段是「节点 + 阶段名/说明 +
// 连接线」。ui-restraint 克制版：单色——完成是灰色实心勾、当前是深色环 + 圆心、未开始是浅灰环与序号，
// 只有失败用红色；当前阶段靠名字半粗与正文色强调；连接线是 1 DIP 灰实线；没有光晕、没有虚线。
//
// phase(i) 读信号：阶段变化时只重绘节点、过渡文字颜色，不重建任何元素；没有任何循环动画，静止时零帧。
func Stepper(n int, label string, phase func(i int) StepperPhase) ui.Element {
	return ui.Row().Label(label).Style(
		s.Direction(s.Horizontal), s.Align(s.Center), s.Gap(0), s.Width(s.Fill),
		s.Height(StepperHeight), s.Shrink(0), s.MinWidth(0),
	).Children(func() {
		for i := 0; i < n; i++ {
			stepperSegment(i, i == n-1, phase)
		}
	})
}

func stepperSegment(i int, last bool, phase func(int) StepperPhase) {
	ph := ui.NewMemo(func() StepperPhase { return phase(i) })
	ui.Row().Style(s.Direction(s.Horizontal), s.Align(s.Center), s.Grow(1), s.Basis(0), s.Gap(SpaceS), s.MinWidth(0)).
		Children(func() {
			var node ui.Element
			node = ui.Box().Style(s.Width(StepperDot), s.Height(StepperDot), s.Shrink(0)).Draw(func(p *ui.Painter, r ui.Rect) {
				drawStepperNode(p, r, i, ph.Peek())
			})
			ui.Effect(func() {
				ph.Get()
				node.Repaint()
			})
			ui.Column().Style(s.Gap(0), s.Shrink(1), s.MinWidth(0)).Children(func() {
				ui.Text(func() string { return ph.Get().Name }).Style(
					styleBody, s.NoWrap(true), MotionStatus,
					s.FontWeight(func() s.Weight {
						if ph.Get().Current {
							return s.Semibold
						}
						return s.Regular
					}),
					s.TextColor(func() s.Color {
						x := ph.Get()
						switch {
						case x.Current:
							return TextColor
						case x.Tone == TonePending:
							return MetaColor
						default:
							return Text2Color
						}
					}),
				)
				ui.Text(func() string {
					if m := ph.Get().Meta; m != "" {
						return m
					}
					return "—"
				}).Style(
					MetaText, s.NoWrap(true), s.SingleLine(true), s.MinWidth(0), MotionStatus,
					s.TextColor(func() s.Color {
						x := ph.Get()
						switch {
						case x.Tone == ToneFailed:
							return ToneText(ToneFailed)
						case x.Current:
							return Text2Color
						default:
							return MetaColor
						}
					}),
				)
			})
			if !last {
				ui.Box().Style(s.Grow(1), s.Height(1), s.MinWidth(StepperConnectorMin), s.MarginRight(SpaceS), s.Background(DividerColor))
			}
		})
}

// drawStepperNode 画步进条节点（单色）：完成是灰色实心勾，失败是红色实心 ×，当前是深色环 + 圆心，
// 未开始 / 跳过是浅灰环与序号（跳过画「–」）。
func drawStepperNode(p *ui.Painter, r ui.Rect, i int, x StepperPhase) {
	cx, cy := r.X+r.W/2, r.Y+r.H/2
	rad := min(r.W, r.H) / 2
	switch {
	case x.Tone == ToneFailed:
		p.FillPath((&ui.Path{}).Circle(cx, cy, rad), RedColor)
		k := rad * 0.36
		p.StrokePath((&ui.Path{}).MoveTo(cx-k, cy-k).LineTo(cx+k, cy+k), 1.4, s.Palette.Surface)
		p.StrokePath((&ui.Path{}).MoveTo(cx+k, cy-k).LineTo(cx-k, cy+k), 1.4, s.Palette.Surface)
	case x.Current:
		p.StrokePath((&ui.Path{}).Circle(cx, cy, rad-0.75), 1.5, TextColor)
		p.FillPath((&ui.Path{}).Circle(cx, cy, rad*0.36), TextColor)
	case x.Tone == TonePending:
		p.StrokePath((&ui.Path{}).Circle(cx, cy, rad-0.6), 1.1, StrokeStrongColor)
		num := strconv.Itoa(i + 1)
		if x.Skipped {
			num = "–"
		}
		l := p.ShapeText(num, s.Of(s.FontSize(FontSizeMonoSmall-2), s.Font(FontLatin)), 0)
		p.Text(l, cx-l.Width/2, cy-l.Height/2, MetaColor)
	default:
		p.FillPath((&ui.Path{}).Circle(cx, cy, rad), NeutralColor)
		drawCheck(p, cx, cy, rad, s.Palette.Surface)
	}
}
