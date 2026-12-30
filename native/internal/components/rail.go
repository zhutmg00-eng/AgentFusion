package components

import (
	"strconv"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// 时间轴的行件（PR6）：每一行都是「耗时列 | 轨道列 | 内容」三格，轨道竖线在行与行之间连续
// （行间距由内容列的底边距给出，不用列表行间隙），所以它们可以直接作为虚拟列表的行。
//
// 这些件都按值渲染：状态变化时由列表按键重建这一行（行很小），不在行内存信号。

// RailOpts 配置一行时间轴。
type RailOpts struct {
	// Time 是左列文字（步骤耗时），右对齐等宽。
	Time string
	// Node 为真时在轨道上画该行的状态形状。
	Node bool
	Tone Tone
	// Head 为真表示整条轨道的第一行：竖线从节点（或行中线）开始。
	Head bool
	// Tail 为真表示最后一行：竖线到节点（或行中线）为止。
	Tail bool
	// Gap 是内容列底边距；0 用 RailRowGap，负数表示 0（结论卡分段相接时）。
	Gap float32
}

func (o RailOpts) gap() float32 {
	switch {
	case o.Gap < 0:
		return 0
	case o.Gap == 0:
		return RailRowGap
	default:
		return o.Gap
	}
}

var (
	railRowStyle  = s.Of(s.Direction(s.Horizontal), s.Align(s.Stretch), s.Gap(0), s.MinWidth(0), s.Shrink(0))
	railTimeStyle = s.Of(s.Width(RailTimeW), s.Shrink(0), s.Align(s.End), s.PaddingTop(SpaceS+1), s.PaddingRight(SpaceXS))
	railTimeText  = s.Of(styleMonoSmall, s.TextColor(Text3Color), s.TextAlign(s.End))
	railGutter    = s.Of(s.Width(RailGutterW), s.Shrink(0))
)

// drawRailLine 画轨道竖线（可截掉首/尾半段）。
func drawRailLine(p *ui.Painter, r ui.Rect, head, tail bool, mid float32) {
	cx := r.X + r.W/2
	y0, y1 := r.Y, r.Y+r.H
	if head {
		y0 = r.Y + mid
	}
	if tail {
		y1 = r.Y + mid
	}
	if y1 > y0 {
		p.Line(cx, y0, cx, y1, RailLine, DividerColor)
	}
}

// RailRow 画一行时间轴，content 填内容列。
func RailRow(o RailOpts, content func()) ui.Element {
	return ui.Row().Style(railRowStyle).Children(func() {
		ui.Column().Style(railTimeStyle).Children(func() {
			if o.Time != "" {
				ui.Text(o.Time).Unselectable().Style(railTimeText)
			}
		})
		ui.Box().Style(railGutter).Draw(func(p *ui.Painter, r ui.Rect) {
			drawRailLine(p, r, o.Head, o.Tail, RailNodeTop)
			if o.Node {
				cx := r.X + r.W/2
				cy := r.Y + RailNodeTop
				p.FillPath((&ui.Path{}).Circle(cx, cy, RailNode/2+2), LayerColor)
				DrawGlyph(p, ui.Rect{X: cx - RailNode/2, Y: cy - RailNode/2, W: RailNode, H: RailNode}, o.Tone)
			}
		})
		ui.Column().Style(s.Grow(1), s.Basis(0), s.MinWidth(0), s.PaddingLeft(RailContentPad), s.PaddingBottom(o.gap()), s.Gap(SpaceXS)).
			Children(content)
	})
}

// PhaseHead 是阶段标题行：轨道上一个状态色描边的圆角编号方块，右侧「阶段 N · 名称」与说明。
func PhaseHead(num int, name, meta string, tone Tone, current, head bool) ui.Element {
	return ui.Row().Label("阶段 "+strconv.Itoa(num)+" "+name).Style(railRowStyle, s.MinHeight(ControlHeight), s.MarginTop(func() float32 {
		if head {
			return 0
		}
		return SpaceXS
	}())).Children(func() {
		ui.Box().Style(s.Width(RailTimeW), s.Shrink(0))
		ui.Box().Style(railGutter).Draw(func(p *ui.Painter, r ui.Rect) {
			mid := float32(ControlHeight) / 2
			drawRailLine(p, r, head, false, mid)
			cx := r.X + r.W/2
			sq := ui.Rect{X: cx - RailPhaseSquare/2, Y: r.Y + mid - RailPhaseSquare/2, W: RailPhaseSquare, H: RailPhaseSquare}
			p.Fill(sq, LayerColor, RadiusSm)
			p.Fill(sq, ToneSoft(tone), RadiusSm)
			p.Border(sq, ToneColor(tone), 1.5, RadiusSm)
			l := p.ShapeText(strconv.Itoa(num), s.Of(s.FontSize(FontSizeMonoSmall), s.Font(FontMono), s.FontWeight(s.Bold)), 0)
			p.Text(l, cx-l.Width/2, sq.Y+(sq.H-l.Height)/2, ToneText(tone))
		})
		ui.Row().Style(HRow, s.Grow(1), s.MinWidth(0), s.PaddingLeft(RailContentPad)).Children(func() {
			ui.Text("阶段 "+strconv.Itoa(num)+" · "+name).Unselectable().Style(styleBodyStrong, s.NoWrap(true))
			if meta != "" {
				c := Text2Color
				if current {
					c = ToneText(tone)
				}
				ui.Text(meta).Unselectable().Style(styleCaption, s.TextColor(c), s.SingleLine(true), s.MinWidth(0))
			}
		})
	})
}

var foldTrigger = s.Of(
	s.Direction(s.Horizontal), s.Align(s.Center), s.Gap(SpaceS), s.AlignSelf(s.Start),
	s.Padding(SpaceXS+1, SpaceS+2), s.Radius(RadiusSm), s.MinWidth(0),
	s.Background(SubtleColor), s.BorderWidth(0), s.Cursor(s.CursorPointer),
	ui.Animate(TrInteractive),
	s.Hover(s.Background(CardHoverColor)),
	s.Pressed(s.Background(SubtlePressedColor), s.Scale(PressScaleRow)),
)

// FoldRow 是已完成阶段的折叠行：「N 个步骤 · 读取 2 · 思考 1」，点击展开 / 收起该阶段的步骤
// （步骤本身是列表里的独立行，由调用方按 open 插入）。读屏看到的是一个可展开的折叠控件。
func FoldRow(open *ui.Signal[bool], label string, summary func() string, onExpand func()) ui.Element {
	return RailRow(RailOpts{}, func() {
		watchExpand(open, onExpand)
		parts := ui.CollapsibleBase(open)
		parts.Trigger.Label(label).Style(foldTrigger).Children(func() {
			Chevron(open)
			ui.Text(summary).Unselectable().Style(styleCaption, s.SingleLine(true), s.MinWidth(0))
		})
	})
}

// StepProps 是一个步骤行（工具调用、思考、审批记录）的展示数据。
type StepProps struct {
	// Label 是可访问名，也是显示的标题（例如「运行 python check_release.py」）。
	Label string
	// Target 是标题后的弱色摘要（参数、目标、思考首句）。
	Target string
	// Italic 让 Target 用斜体（思考摘要）。
	Italic bool
	Icon   IconName
	Tone   Tone
	// Status 是非完成态时显示的状态文字（进行中、失败…）；完成态留空。
	Status string
	// Time 是左列耗时。
	Time string
	Head bool
	Tail bool
	// Reveal 为真时整行淡入（刚展开的折叠阶段）。
	Reveal bool
	// OnExpand 在详情展开时调用：跟随最新输出的列表据此暂停跟随，
	// 免得展开撑高内容时底部被钉住、刚点的行被推出视野。
	OnExpand func()
}

var (
	stepTrigger = s.Of(
		s.Direction(s.Horizontal), s.Align(s.Center), s.Justify(s.Start), s.Gap(SpaceS),
		s.MinHeight(RailStepH), s.Padding(0, SpaceS), s.Radius(RadiusSm), s.Width(s.Fill), s.MinWidth(0),
		s.Background(s.Transparent), s.BorderWidth(0), s.Cursor(s.CursorPointer),
		ui.Animate(TrInteractive),
		s.Hover(s.Background(SubtleColor)),
		s.Pressed(s.Background(SubtlePressedColor), s.Scale(PressScaleRow)),
	)
	stepPanel = s.Of(
		s.Padding(SpaceS, SpaceM-2), s.Radius(RadiusControl), s.Background(CodeBgColor),
		s.MarginLeft(SpaceS+IconMd+SpaceS), s.MarginTop(2), s.MinWidth(0), s.Gap(SpaceXS),
		MotionExpand,
	)
)

// StepRow 是一行步骤：图标 + 标题 + 摘要 + 箭头，单击展开详情（detail 只在展开时创建）。
func StepRow(open *ui.Signal[bool], p StepProps, detail func()) ui.Element {
	row := RailRow(RailOpts{Time: p.Time, Node: true, Tone: p.Tone, Head: p.Head, Tail: p.Tail, Gap: SpaceXS}, func() {
		parts := ui.CollapsibleBase(open)
		parts.Trigger.Label(p.Label).Style(stepTrigger).Children(func() {
			Icon(p.Icon, IconMd, Text2Color)
			ui.Text(p.Label).Unselectable().Style(styleBody, s.Shrink(0), s.MaxLines(1), s.MinWidth(0))
			if p.Target != "" {
				t := ui.Text(p.Target).Unselectable()
				if p.Italic {
					t.Style(styleBody, s.TextColor(Text2Color), s.Italic(true))
				} else {
					t.Style(styleMono, s.TextColor(Text2Color))
				}
				t.Style(s.SingleLine(true), s.Grow(1), s.Basis(0), s.MinWidth(0))
			} else {
				ui.Spacer()
			}
			if p.Status != "" {
				Status(p.Status, p.Tone)
			}
			Chevron(open)
		})
		parts.Panel(func(panel ui.Element) {
			panel.Style(stepPanel)
			detail()
			if p.OnExpand != nil {
				p.OnExpand()
			}
		})
	})
	if p.Reveal {
		row.Style(MotionAppear)
	}
	return row
}

// StepDetailText 是步骤详情里的一段可选取文字（代码等宽、弱色）。
func StepDetailText(text string) ui.Element {
	return ui.Text(text).Selectable().Style(s.Font(FontMono), s.FontSize(FontSizeMono), s.LineHeight(1.5), s.TextColor(Text2Color), s.MinWidth(0))
}

// ConclusionCard 是主代理在一个阶段的结论卡：卡片面 + 左缘阶段色条，header 画「主代理结论 · 阶段」，
// body 画 Markdown。长结论被分块成多行时，first/last 控制圆角与上下边，几块拼成一张卡。
func ConclusionCard(tone Tone, first, last, tail bool, header, body func()) ui.Element {
	gap := float32(-1)
	if last {
		gap = RailRowGap
	}
	return RailRow(RailOpts{Gap: gap, Tail: tail && last}, func() {
		var rt, rb float32
		var bt, bb float32
		var pt, pb float32
		if first {
			rt, bt, pt = RadiusCard, 1, SpaceS+2
		}
		if last {
			rb, bb, pb = RadiusCard, 1, SpaceS+2
		}
		card := ui.Column().Style(
			s.Position(s.Relative), s.Background(CardColor), s.BorderColor(CardStrokeColor),
			s.BorderWidth(bt, 1, bb, 1), s.Radius(rt, rt, rb, rb), s.Overflow(s.Clip),
			s.Padding(pt, SpaceM+2, pb, PadCardX), s.Gap(SpaceXS), s.MinWidth(0), s.Shrink(0),
		)
		if first && last {
			card.Style(ShadowCard)
		}
		card.Children(func() {
			ui.Box().Style(s.Position(s.Absolute), s.Left(0), s.Top(0), s.Bottom(0), s.Width(RailBarW), s.Background(ToneLine(tone)))
			if first && header != nil {
				ui.Row().Style(HRow, s.Gap(SpaceXS+2)).Children(header)
			}
			body()
		})
	})
}

// ConclusionHeader 是结论卡头：「主代理结论」（状态色半粗）+「· 阶段」。
func ConclusionHeader(title, phase string, tone Tone) {
	ui.Text(title).Unselectable().Style(styleCaptionStrong, s.TextColor(ToneText(tone)))
	if phase != "" {
		ui.Text("· " + phase).Unselectable().Style(styleCaption)
	}
}

// watchExpand 在 open 由假变真时调用 fn（挂载时已展开不算），用于让跟随列表暂停跟随。
func watchExpand(open *ui.Signal[bool], fn func()) {
	if fn == nil {
		return
	}
	prev := open.Peek()
	ui.Effect(func() {
		v := open.Get()
		if v && !prev {
			fn()
		}
		prev = v
	})
}
