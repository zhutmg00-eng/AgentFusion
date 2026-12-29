package main

import (
	"math"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"
)

var streamOptions = markdown.Options{
	Theme:  &markdown.Theme{Font: "Fusion Sans SC", FontSize: 15, Text: ink, Strong: ink},
	Reveal: &markdown.Reveal{Unit: markdown.ByCharacter, Fade: 260 * time.Millisecond, CatchUp: 90 * time.Millisecond},
}

func traceRow(tool, arg, elapsed, detail string) {
	open := ui.NewSignal(false)
	ui.Column().Children(func() {
		ui.Button("").Label(tool+" "+arg).OnClick(func() { open.Set(!open.Get()) }).Style(
			s.Padding(5, 6), s.Background(s.Transparent), s.BorderWidth(0), s.Gap(9), s.Radius(4),
			s.Hover(s.Background(hover)), s.Justify(s.Start),
		).Children(func() {
			ui.Box().Style(s.Width(5), s.Height(5), s.Radius(3), s.Background(muted.Alpha(.65)))
			icon("check", 13, green)
			label(tool, 13, secondary, true)
			ui.Text(arg).Style(s.FontSize(13), s.TextColor(muted), s.Grow(1), s.MinWidth(0), s.NoWrap(true), s.Ellipsis("…"))
			ui.Text(elapsed).Style(s.Font("IBM Plex Sans"), s.FontSize(12), s.TextColor(muted))
			ui.Dynamic(func() {
				if open.Get() {
					icon("chevronDown", 12, muted)
				} else {
					icon("chevronRight", 12, muted)
				}
			})
		})
		ui.Show(open.Get, func() {
			ui.Text(detail).Selectable().Style(s.Background(soft), s.Padding(8, 16), s.FontSize(13), s.TextColor(secondary), s.Radius(4))
		})
	})
}

func (d *demo) transcript() {
	ui.Column().Style(s.Padding(14, 16), s.Background(paper), s.Radius(6), s.Gap(6)).Children(func() {
		label("我的要求    10:24", 12, muted, false)
		ui.Text(request).Selectable().Style(s.FontSize(15), s.TextColor(ink))
	})
	ui.Row().Style(hrow).Children(func() {
		icon("automation", 16, orange)
		label("主代理", 14, ink, true)
		label("协作执行    /    10:25", 12, muted, false)
	})
	ui.Column().Style(s.Gap(3)).Draw(func(p *ui.Painter, r ui.Rect) {
		p.Line(r.X+8, r.Y+15, r.X+8, r.Y+r.H-16, 1, line)
	}).Children(func() {
		traceRow("读取", "验收记录.md", "18 ms", "读取验收表中的 20 条记录，检查版本与平台。")
		traceRow("读取", "变更列表.csv", "23 ms", "按变更编号关联记录，匹配到 20 项。")
		traceRow("运行", "python check_release.py", "462 ms", "检查完成，输出 release.json。没有遗漏的变更编号。")
		traceRow("核对", "release.json", "9 ms", "18 项已通过，2 项待复测。")
	})
	ui.Column().Style(frame, s.Padding(10, 14), s.Gap(8)).Children(func() {
		ui.Row().Style(hrow).Children(func() {
			icon("subagent", 16, secondary)
			label("审查子代理", 14, ink, true)
			label("已完成", 12, green, false)
			ui.Spacer()
			ui.Dynamic(func() {
				name, arrow := "展开", "chevronRight"
				if d.details.Get() {
					name, arrow = "收起", "chevronDown"
				}
				flat(name, arrow, secondary, func() { d.details.Set(!d.details.Get()) })
			})
		})
		ui.Show(d.details.Get, func() {
			label("01    多屏缩放      窗口跨屏后检查文字与按钮对齐", 13, secondary, false)
			label("02    中文输入      候选词确认时避免误发消息", 13, secondary, false)
		})
	})
	ui.Show(func() bool { return d.state.Get() == running && d.body.Get() == "" }, func() {
		label("正在整理复测项…", 14, muted, false)
	})
	markdown.Stream(d.body, func() bool { return d.state.Get() != running }, &streamOptions)
}

var haloStops = []ui.GradientStop{
	{At: 0, Color: s.Transparent}, {At: 8.0 / 360, Color: orange.Alpha(0)},
	{At: 26.0 / 360, Color: color("halo")}, {At: 34.0 / 360, Color: color("halo-strong")},
	{At: 42.0 / 360, Color: color("halo")}, {At: 60.0 / 360, Color: orange.Alpha(0)},
	{At: 1, Color: s.Transparent},
}
var glow = color("halo-glow")

// The one-pixel rim is drawn behind the opaque input. Its clock never changes layout.
func drawRim(p *ui.Painter, r ui.Rect, active bool) {
	p.Fill(r, colorLine, 8)
	if !active {
		return
	}
	if p.ReduceMotion() {
		p.Border(r, orange.Alpha(.55), 1, 8)
		return
	}
	ms := p.Now().UnixMilli()
	pulse := .75 - .25*math.Cos(float64(ms%3600)*2*math.Pi/3600)
	p.Shadow(r, 8, 0, 0, 11, 1, glow.Alpha(float32(pulse)))
	p.FillConicGradient(r, ui.ConicGradient{Stops: haloStops, Angle: float32(ms%5600) * 360 / 5600}, 8)
	p.AnimationFrameRate(30)
}

var colorLine = color("line-strong")

func (d *demo) composer() {
	hidden := d.ctx.WindowHidden()
	var box ui.Element
	ui.Column().Ref(&box).Style(s.Padding(1), s.Shrink(0)).Draw(func(p *ui.Painter, r ui.Rect) {
		drawRim(p, r, d.state.Peek() == running && !hidden.Peek())
	}).Children(func() {
		ui.Column().Style(s.Background(white), s.Radius(7), s.Padding(8, 12), s.Gap(6)).Children(func() {
			ui.TextArea(d.draft).Lines(1, 3).Label("补充要求").Placeholder("补充要求…").Style(
				s.MinHeight(30), s.FontSize(14), s.Padding(5, 3), s.TextColor(ink), s.Background(white), s.BorderWidth(0))
			ui.Row().Style(hrow).Children(func() {
				icon("edit", 14, muted)
				label("草稿仅供演示，不会发送", 12, muted, false)
				ui.Spacer()
				ui.Show(func() bool { return d.state.Get() == running }, func() {
					flat("停止", "stop", orange, func() { d.abortReplay(); d.state.Set(stopped) })
				}, func() {
					label("协作执行", 12, muted, false)
				})
			})
		})
	})
	ui.Effect(func() {
		d.state.Get()
		hidden.Get()
		box.Repaint()
	})
}
