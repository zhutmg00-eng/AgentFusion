package components

import (
	"strconv"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// 时间轴的行件（PR6；ui-restraint 克制版）：不再有「耗时列 | 轨道列」网格、竖线与节点，
// 每一行就是占满中栏的一块内容，行间距由内容的底边距给出，所以它们可以直接作为虚拟列表的行。
// 过程信息（折叠行、步骤）是一行灰字，阶段头是灰色小字 + 细分隔线，主代理结论直接排版成正文。
//
// 这些件都按值渲染：状态变化时由列表按键重建这一行（行很小），不在行内存信号。

// RailOpts 配置一行时间轴。
type RailOpts struct {
	// Time 是步骤耗时（克制版画在行尾，由 StepRow 处理；RailRow 本身忽略）。
	Time string
	// Node / Tone 是旧网格的轨道节点（克制版不画，保留字段以免调用方改动）。
	Node bool
	Tone Tone
	// Head / Tail 是整条时间轴的首行 / 末行（克制版没有轨道竖线，只用于首行不加上边距）。
	Head bool
	Tail bool
	// Gap 是内容底边距；0 用 RailRowGap，负数表示 0（结论正文分段相接时）。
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

// RailRow 画一行时间轴，content 填内容。
func RailRow(o RailOpts, content func()) ui.Element {
	return ui.Column().Style(s.Width(s.Fill), s.MinWidth(0), s.Shrink(0), s.PaddingBottom(o.gap()), s.Gap(SpaceXS)).
		Children(content)
}

// PhaseHead 是阶段标题行：「阶段 3 · 委派」灰色小字 + 当前阶段的小圆点与说明 + 一条细分隔线。
// 没有编号方块；当前阶段只靠字重与小圆点区分。
func PhaseHead(num int, name, meta string, tone Tone, current, head bool) ui.Element {
	top := float32(SpaceL)
	if head {
		top = SpaceXS
	}
	return ui.Row().Label("阶段 "+strconv.Itoa(num)+" "+name).Style(
		HRow, s.Gap(SpaceS), s.MinWidth(0), s.Shrink(0), s.MinHeight(ControlHeight-4),
		s.MarginTop(top), s.PaddingBottom(SpaceXS),
	).Children(func() {
		title := ui.Text("阶段 "+strconv.Itoa(num)+" · "+name).Unselectable().Style(MetaText, s.NoWrap(true))
		if current {
			title.Style(s.TextColor(Text2Color), s.FontWeight(s.Semibold))
		}
		if meta != "" {
			ui.Row().Style(HRow, s.Gap(QuietGap), s.MinWidth(0), s.Shrink(1)).Children(func() {
				if current {
					StatusDot(tone, DotSize)
				}
				ui.Text(meta).Unselectable().Style(MetaText, s.SingleLine(true), s.MinWidth(0))
			})
		}
		ui.Box().Style(s.Height(1), s.Grow(1), s.MinWidth(SpaceL), s.Background(DividerColor))
	})
}

var foldTrigger = s.Of(
	s.Direction(s.Horizontal), s.Align(s.Center), s.Gap(SpaceXS+2), s.AlignSelf(s.Start),
	s.MinHeight(ControlHeight-4), s.Padding(0, SpaceS), s.MarginLeft(-SpaceS), s.Radius(RadiusRow), s.MinWidth(0),
	s.Background(s.Transparent), s.BorderWidth(0), s.Cursor(s.CursorPointer),
	ui.Animate(TrInteractive),
	s.Hover(s.Background(SubtleColor)),
	s.Pressed(s.Background(SubtlePressedColor)),
)

// FoldRow 是已完成阶段的折叠行：一行灰字「N 个步骤 · 读取 2 · 思考 1 ›」，点击展开 / 收起该阶段的步骤
// （步骤本身是列表里的独立行，由调用方按 open 插入）。读屏看到的是一个可展开的折叠控件。
func FoldRow(open *ui.Signal[bool], label string, summary func() string, onExpand func()) ui.Element {
	return RailRow(RailOpts{Gap: SpaceXS}, func() {
		watchExpand(open, onExpand)
		parts := ui.CollapsibleBase(open)
		parts.Trigger.Label(label).Style(foldTrigger).Children(func() {
			Icon(IconWrench, IconSm+2, MetaColor)
			ui.Text(summary).Unselectable().Style(MetaText, s.FontSize(FontSizeBody-1), s.SingleLine(true), s.MinWidth(0))
			Chevron(open)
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
	// Time 是步骤耗时（行尾灰色等宽）。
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
		s.MinHeight(ControlHeight-4), s.Padding(0, SpaceS), s.MarginLeft(-SpaceS), s.Radius(RadiusRow), s.Width(s.Fill), s.MinWidth(0),
		s.Background(s.Transparent), s.BorderWidth(0), s.Cursor(s.CursorPointer),
		ui.Animate(TrInteractive),
		s.Hover(s.Background(SubtleColor)),
		s.Pressed(s.Background(SubtlePressedColor)),
	)
	stepPanel = s.Of(
		s.Padding(SpaceS, SpaceM-2), s.Radius(RadiusControl), s.Background(CodeBgColor),
		s.MarginLeft(IconSm+2+SpaceS), s.MarginTop(2), s.MinWidth(0), s.Gap(SpaceXS),
		MotionExpand,
	)
	stepLabel = s.Of(MetaText, s.FontSize(FontSizeBody-1), s.LineHeight(LineHeightBody), s.TextColor(Text2Color))
)

// StepRow 是一行步骤：单色图标 + 灰色动作 + 更浅的目标 + 行尾状态 / 耗时 + 箭头，单击展开详情
// （detail 只在展开时创建）。
func StepRow(open *ui.Signal[bool], p StepProps, detail func()) ui.Element {
	row := RailRow(RailOpts{Gap: 2}, func() {
		parts := ui.CollapsibleBase(open)
		parts.Trigger.Label(p.Label).Style(stepTrigger).Children(func() {
			Icon(p.Icon, IconSm+2, MetaColor)
			ui.Text(p.Label).Tooltip(p.Label).Unselectable().Style(stepLabel, s.Shrink(1), s.SingleLine(true), s.MinWidth(0))
			if p.Target != "" {
				t := ui.Text(p.Target).Tooltip(p.Target).Unselectable()
				if p.Italic {
					t.Style(stepLabel, s.TextColor(MetaColor), s.Italic(true))
				} else {
					t.Style(styleMono, s.TextColor(MetaColor))
				}
				t.Style(s.SingleLine(true), s.Grow(1), s.Basis(0), s.MinWidth(0))
			} else {
				ui.Spacer()
			}
			if p.Status != "" {
				QuietDot(p.Tone, DotSize)
				ui.Text(p.Status).Unselectable().Style(MetaText, s.Shrink(0))
			}
			if p.Time != "" {
				ui.Text(p.Time).Unselectable().Style(styleMonoSmall, s.TextColor(MetaColor))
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

// ConclusionCard 是主代理在一个阶段的结论：克制版没有卡片外框与彩色竖条，正文直接排版
// （和助手回复正文一样），首块上方是一行灰色「主代理结论 · 阶段」。长结论被分块成多行时，
// first/last 控制上下留白，几块读起来是一段。tone 只留给调用方的 header 使用。
func ConclusionCard(tone Tone, first, last, tail bool, header, body func()) ui.Element {
	_ = tone
	gap := float32(-1)
	if last {
		gap = RailRowGap + SpaceXS
	}
	return RailRow(RailOpts{Gap: gap, Tail: tail && last}, func() {
		col := ui.Column().Style(s.Gap(SpaceXS), s.MinWidth(0), s.Shrink(0))
		if first {
			col.Style(s.PaddingTop(SpaceS))
		}
		col.Children(func() {
			if first && header != nil {
				ui.Row().Style(HRow, s.Gap(QuietGap)).Children(header)
			}
			body()
		})
	})
}

// ConclusionHeader 是结论上方的一行灰字：「主代理结论 · 阶段」；运行中前面一个小圆点。
func ConclusionHeader(title, phase string, tone Tone) {
	if tone == ToneRunning {
		StatusDot(ToneRunning, DotSize)
	}
	if phase != "" {
		title += " · " + phase
	}
	ui.Text(title).Unselectable().Style(MetaText)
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
