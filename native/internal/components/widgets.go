package components

import (
	"fmt"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// Tone 是状态的语义色。所有状态同时给出文字与形状，颜色不是唯一线索
// （MYGO_SCREENS §1，无障碍要求）。
type Tone int

const (
	// ToneNeutral 用于中性信息与本轮无关的静态说明。
	ToneNeutral Tone = iota
	// ToneRunning 是橙：等待与运行中。
	ToneRunning
	// ToneSuccess 是绿：交付完成与已验收。
	ToneSuccess
	// ToneDanger 是红：错误、拒绝与失败。
	ToneDanger
	// ToneMuted 是灰：已停止、次要说明。
	ToneMuted
)

// ToneColor 返回语义色，用于文字、边框与形状。
func ToneColor(t Tone) s.Color {
	switch t {
	case ToneRunning:
		return AccentColor
	case ToneSuccess:
		return GreenColor
	case ToneDanger:
		return RedColor
	case ToneMuted:
		return Text3Color
	default:
		return Text2Color
	}
}

// ToneSoft 返回语义色的浅底，用于徽标与审批条的背景。
func ToneSoft(t Tone) s.Color {
	switch t {
	case ToneRunning:
		return AccentSoftColor
	case ToneSuccess:
		return GreenSoftColor
	case ToneDanger:
		return RedSoftColor
	case ToneMuted:
		return Surface2Color
	default:
		return Surface2Color
	}
}

// shape 是状态形状：实心圆=已结束、空心环=进行中/等待、方块=错误。
type shape int

const (
	shapeDisc shape = iota
	shapeRing
	shapeSquare
)

// shapeOf 把语义色映射成形状，保证不仅靠颜色区分状态。
func shapeOf(t Tone) shape {
	switch t {
	case ToneRunning:
		return shapeRing
	case ToneDanger:
		return shapeSquare
	default:
		return shapeDisc
	}
}

// dotSize 是状态标记的边长（DIP）。形状画在盒子内，不参与布局之外的绘制。
const dotSize = 8

// drawDot 在盒子里画标记。tint 与形状都由语义色决定。
func drawDot(p *ui.Painter, r ui.Rect, tone Tone) {
	tint := ToneColor(tone)
	switch shapeOf(tone) {
	case shapeRing:
		p.Border(r, tint, 2, dotSize/2)
	case shapeSquare:
		p.Fill(r, tint, 1)
	default:
		p.Fill(r, tint, dotSize/2)
	}
}

// Dot 画一个 8 DIP 的状态标记。形状随语义变化：空心环=等待/运行、实心圆=终态、
// 方块=错误。它总是和相邻的状态文字一起出现。
//
// 这里没有任何自绘动画，因此在 ReduceMotion 下无需另作处理；面板展开的动效由
// MyGo 的折叠控件自己按 ReduceMotion 关闭（见 Disclosure）。
func Dot(tone Tone) ui.Element {
	return ui.Box().Style(s.Width(dotSize), s.Height(dotSize), s.Shrink(0)).Draw(func(p *ui.Painter, r ui.Rect) {
		drawDot(p, r, tone)
	})
}

// DynamicDot 是跟随绑定的状态标记：tone 变化时只重绘这个小盒子，
// 不重建元素、不重新布局。
func DynamicDot(tone func() Tone) ui.Element {
	var box ui.Element
	box = ui.Box().Style(s.Width(dotSize), s.Height(dotSize), s.Shrink(0)).Draw(func(p *ui.Painter, r ui.Rect) {
		drawDot(p, r, tone())
	})
	ui.Effect(func() {
		tone()
		box.Repaint()
	})
	return box
}

// Status 是「形状 + 文字」的状态件：文字始终可见，屏幕阅读器读到的也是文字。
func Status(label string, tone Tone) ui.Element {
	return ui.Row().Style(s.Direction(s.Horizontal), s.Align(s.Center), s.Gap(6)).Children(func() {
		Dot(tone)
		ui.Text(label).Style(s.FontSize(12), s.TextColor(ToneColor(tone)))
	})
}

// DynamicStatus 是跟随绑定的状态件：label 与 tone 一起变，形状与文字同步更新。
func DynamicStatus(label func() string, tone func() Tone) ui.Element {
	return ui.Row().Style(s.Direction(s.Horizontal), s.Align(s.Center), s.Gap(6), s.Shrink(0)).Children(func() {
		DynamicDot(tone)
		ui.Text(label).Style(s.FontSize(12), s.TextColor(func() s.Color { return ToneColor(tone()) }))
	})
}

// Badge 是带语义底色的胶囊徽标，文案始终存在。
func Badge(text string, tone Tone) ui.Element {
	return ui.Badge(text).Style(
		s.Padding(2, 7),
		s.Radius(RadiusSm),
		s.FontSize(11),
		s.FontWeight(s.Semibold),
		s.Background(ToneSoft(tone)),
		s.TextColor(ToneColor(tone)),
	)
}

// CountBadge 是跟随信号的计数徽标（例如审批待办）。
func CountBadge(count func() int, tone Tone) ui.Element {
	return ui.Badge(func() string { return fmt.Sprintf("%d", count()) }).Style(
		s.Padding(2, 7),
		s.Radius(RadiusSm),
		s.FontSize(11),
		s.FontWeight(s.Semibold),
		s.Background(ToneSoft(tone)),
		s.TextColor(ToneColor(tone)),
	)
}

// SectionLabel 是小节标题：12 DIP、半粗、次要色。
func SectionLabel(text string) ui.Element {
	return ui.Text(text).Style(s.FontSize(12), s.TextColor(Text3Color), s.FontWeight(s.Semibold))
}

// Body 是一段正文文字：14 DIP、主色、可选取复制。
func Body(text string) ui.Element {
	return ui.Text(text).Selectable().Style(s.FontSize(14), s.TextColor(TextColor))
}

// Muted 是次要说明文字：13 DIP。
func Muted(text string) ui.Element {
	return ui.Text(text).Style(s.FontSize(13), s.TextColor(Text3Color))
}

// Mono 是等宽文字（耗时、模型 ID、计数），避免数字宽度跳动。
func Mono(text string) ui.Element {
	return ui.Text(text).Style(s.Font(FontMono), s.FontSize(12), s.TextColor(Text3Color))
}

// Rule 是 1 DIP 的分隔线。
func Rule() ui.Element { return ui.Box().Style(s.Height(1), s.Background(LineColor)) }

// Button 是 Paper 的次级操作按钮：白底、细边、圆角 6。
func Button(label string, onClick func()) ui.Element {
	return ui.Button(label).Style(
		s.Radius(RadiusMd),
		s.Padding(7, 12),
		s.FontSize(13),
		s.Background(SurfaceColor),
		s.TextColor(TextColor),
		s.BorderWidth(1),
		s.BorderColor(LineColor),
		s.Hover(s.Background(Surface2Color)),
	).OnClick(onClick)
}

// PrimaryButton 是墨色主操作按钮。运行中的禁用在调用方用 Disabled 绑定。
func PrimaryButton(label string, onClick func()) ui.Element {
	return ui.Button(label).Style(
		s.Radius(RadiusMd),
		s.Padding(7, 12),
		s.FontSize(13),
		s.FontWeight(s.Semibold),
		s.Background(InkColor),
		s.TextColor(InkTextColor),
		s.BorderWidth(1),
		s.BorderColor(InkColor),
		s.Hover(s.Background(InkHoverColor)),
	).OnClick(onClick)
}

// FlatButton 是无边框的行内操作（工具行、检查器、侧栏底部）。它的 Label 就是它的文案，
// 因此必须给具体文字，调用方不要留空。
func FlatButton(label string, onClick func()) ui.Element {
	return ui.Button("").Label(label).OnClick(onClick).Style(
		s.Padding(6, 8),
		s.Gap(6),
		s.Radius(RadiusSm),
		s.BorderWidth(0),
		s.Background(s.Transparent),
		s.Hover(s.Background(HoverColor)),
	).Children(func() {
		ui.Text(label).Style(s.FontSize(13), s.TextColor(Text2Color))
	})
}

// Card 是一张 1 DIP 描边的白色卡片，返回它的元素供追加内容或样式。
func Card(children func()) ui.Element {
	return ui.Column().Style(Frame, s.Padding(12, 14), s.Gap(8)).Children(children)
}

// Panel 是无边框的内容块（检查器与侧栏的分组），只有间距。
func Panel(children func()) ui.Element {
	return ui.Column().Style(s.Gap(8), s.MinWidth(0)).Children(children)
}
