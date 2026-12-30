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

// Stepper 是任务头下的单行步进条（高 StepperHeight = 40 DIP）：n 个阶段等分一行，
// 每段是「节点 + 阶段名/说明 + 连接线」，连接线用 Grow 撑开，不量文字宽度。
//
// phase(i) 读信号：阶段变化时只重绘节点、过渡文字颜色、淡入/淡出连接线的实线层，
// 不重建任何元素。当前节点的浅底光晕是一次性的放大淡入（MotionHalo），没有循环脉动，
// 因此静止时零帧，减少动效时原地淡入。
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
			// 节点：光晕（当前阶段才出现）+ 自绘形状。
			ui.ZStack().Style(s.Width(StepperNode), s.Height(StepperNode), s.Shrink(0)).Children(func() {
				ui.Show(func() bool { return ph.Get().Current }, func() {
					ui.Box().Style(
						s.Width(StepperNode), s.Height(StepperNode), s.Radius(RadiusPill),
						s.Background(func() s.Color { return ToneSoft(ph.Get().Tone) }),
						MotionHalo,
					)
				})
				var node ui.Element
				node = ui.Box().Style(s.Width(StepperNode), s.Height(StepperNode)).Draw(func(p *ui.Painter, r ui.Rect) {
					drawStepperNode(p, r, i, ph.Peek())
				})
				ui.Effect(func() {
					ph.Get()
					node.Repaint()
				})
			})
			ui.Column().Style(s.Gap(0), s.Shrink(1), s.MinWidth(0)).Children(func() {
				ui.Text(func() string { return ph.Get().Name }).Style(
					styleBodyStrong, s.NoWrap(true), MotionStatus,
					s.TextColor(func() s.Color {
						x := ph.Get()
						if x.Tone == TonePending && !x.Current {
							return Text2Color
						}
						return TextColor
					}),
				)
				ui.Text(func() string {
					if m := ph.Get().Meta; m != "" {
						return m
					}
					return "—"
				}).Style(
					styleCaption, s.NoWrap(true), s.SingleLine(true), s.MinWidth(0), MotionStatus,
					s.TextColor(func() s.Color {
						x := ph.Get()
						if x.Current || x.Tone == ToneFailed {
							return ToneText(x.Tone)
						}
						return Text2Color
					}),
				)
			})
			if !last {
				next := ui.NewMemo(func() StepperPhase { return phase(i + 1) })
				// 连接线：底层是静态虚线，上层实线在下一阶段开始后淡入（颜色随状态过渡）。
				ui.ZStack().Style(s.Grow(1), s.Height(RailLine), s.MinWidth(StepperConnectorMin), s.MarginRight(SpaceS), s.Align(s.Stretch)).
					Draw(func(p *ui.Painter, r ui.Rect) {
						y := r.Y + r.H/2
						p.StrokePath((&ui.Path{}).MoveTo(r.X, y).LineTo(r.X+r.W, y).Dash(0, LaneDash, LaneDash), 1.5, StrokeStrongColor)
					}).
					Children(func() {
						ui.Box().Style(
							s.Width(s.Fill), s.Height(RailLine), s.Radius(RadiusPill), MotionFill,
							s.Background(func() s.Color {
								if x := next.Get(); x.Current {
									return ToneLine(x.Tone)
								}
								return ToneLine(ToneDone)
							}),
							s.Opacity(func() float32 {
								x := next.Get()
								if x.Current || x.Tone != TonePending || x.Skipped {
									return 1
								}
								return 0
							}),
						)
					})
			}
		})
}

// drawStepperNode 画步进条节点：完成是实心勾、未开始/跳过是带序号的虚线环，其余（当前、
// 待验收、失败）是缩小一号的状态形状（光晕作底）。
func drawStepperNode(p *ui.Painter, r ui.Rect, i int, x StepperPhase) {
	cx, cy := r.X+r.W/2, r.Y+r.H/2
	g := float32(StepperGlyph)
	switch {
	case x.Tone == ToneDone && !x.Current:
		DrawGlyph(p, ui.Rect{X: cx - g/2, Y: cy - g/2, W: g, H: g}, ToneDone)
	case x.Tone == TonePending && !x.Current:
		rad := g/2 - 0.5
		p.StrokePath((&ui.Path{}).Circle(cx, cy, rad).Dash(0, 2.5, 2.5), 1.4, NeutralColor)
		num := strconv.Itoa(i + 1)
		if x.Skipped {
			num = "–"
		}
		l := p.ShapeText(num, s.Of(s.FontSize(FontSizeMonoSmall-1), s.Font(FontMono)), 0)
		p.Text(l, cx-l.Width/2, cy-l.Height/2, Text2Color)
	default:
		k := g * 0.8
		DrawGlyph(p, ui.Rect{X: cx - k/2, Y: cy - k/2, W: k, H: k}, x.Tone)
	}
}
