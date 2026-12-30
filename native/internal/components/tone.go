package components

import (
	"math"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// Tone 是六态状态语义，全屏统一（左栏、时间轴、车道、步进条、徽标、检查器同色同形）。
// 每个状态同时给出 颜色 + 形状 + 文字，颜色从来不是唯一线索（MYGO_SCREENS §1，无障碍）：
//
//	未开始 TonePending  灰   虚线环
//	运行中 ToneRunning  强调蓝 环 + 弧 + 圆心
//	需要我 ToneNeedsMe  琥珀  菱形 + 「!」（全屏唯一的暖色，只给需要用户动手的地方）
//	待验收 ToneReview   青   环 + 圆点
//	完成   ToneDone     绿   实心圆 + 勾
//	失败   ToneFailed   红   圆角方块 + ×
//
// 状态色只画状态，主按钮统一使用蓝灰色。
type Tone int

const (
	// TonePending 是未开始、已停止或中性信息：灰色虚线环。
	TonePending Tone = iota
	// ToneRunning 是运行中、连接中：强调蓝。
	ToneRunning
	// ToneNeedsMe 是需要用户处理（等待审批）：琥珀。
	ToneNeedsMe
	// ToneReview 是待验收、交付物：青。
	ToneReview
	// ToneDone 是完成、已验收、已连接：绿。
	ToneDone
	// ToneFailed 是失败、错误、断线：红。
	ToneFailed
)

// Tones 按语义顺序列出六态，供文档、测试与图例使用。
var Tones = []Tone{TonePending, ToneRunning, ToneNeedsMe, ToneReview, ToneDone, ToneFailed}

// Name 是状态的默认文字（无更具体文案时的可访问名与图例）。
func (t Tone) Name() string {
	switch t {
	case ToneRunning:
		return "运行中"
	case ToneNeedsMe:
		return "需要我"
	case ToneReview:
		return "待验收"
	case ToneDone:
		return "完成"
	case ToneFailed:
		return "失败"
	default:
		return "未开始"
	}
}

// ToneColor 返回状态的主色，用于形状、细条与强调文字。
func ToneColor(t Tone) s.Color {
	switch t {
	case ToneRunning:
		return AccentColor
	case ToneNeedsMe:
		return AmberColor
	case ToneReview:
		return TealColor
	case ToneDone:
		return GreenColor
	case ToneFailed:
		return RedColor
	default:
		return NeutralColor
	}
}

// ToneLine 用于装饰性连线和卡片边条。状态文字和图形仍用全强度色。
func ToneLine(t Tone) s.Color { return ToneColor(t).Alpha(0.62) }

// ToneSoft 返回状态的浅底，用于状态胶囊、InfoBar 与行内提示的背景。
func ToneSoft(t Tone) s.Color {
	switch t {
	case ToneRunning:
		return AccentSoftColor
	case ToneNeedsMe:
		return AmberSoftColor
	case ToneReview:
		return TealSoftColor
	case ToneDone:
		return GreenSoftColor
	case ToneFailed:
		return RedSoftColor
	default:
		return NeutralSoftColor
	}
}

// ToneText 返回状态文字色。蓝用 AccentText（不随系统强调色漂移）；其余五态的主色
// 在各自浅底上都 ≥ 4.5:1（见 docs/DESIGN_TOKENS.md 对比度表）。灰态文字用 Text2，
// 比 Neutral 更易读。
func ToneText(t Tone) s.Color {
	switch t {
	case ToneRunning:
		return AccentTextColor
	case TonePending:
		return Text2Color
	default:
		return ToneColor(t)
	}
}

// ToneStroke 返回 InfoBar 等浅底容器的描边色。
func ToneStroke(t Tone) s.Color {
	switch t {
	case ToneNeedsMe:
		return AmberStrokeColor
	case ToneReview:
		return TealStrokeColor
	case ToneDone:
		return GreenStrokeColor
	case ToneFailed:
		return RedStrokeColor
	default:
		return CardStrokeColor
	}
}

// 状态形状的常用边长（DIP）。
const (
	GlyphSm = 10 // 行内、徽标
	GlyphMd = 14 // 列表、导航
	GlyphLg = 18 // InfoBar、步进条节点
)

// DrawGlyph 在矩形 r 里画状态 t 的形状。供自绘件（车道、步进条、分支线）直接调用，
// 保证与 Glyph 完全同形。只画、不读时钟，因此没有动画，ReduceMotion 下无需特殊处理。
func DrawGlyph(p *ui.Painter, r ui.Rect, t Tone) {
	c := ToneColor(t)
	cx, cy := r.X+r.W/2, r.Y+r.H/2
	rad := min(r.W, r.H) / 2
	on := s.Palette.Surface
	switch t {
	case ToneDone:
		p.FillPath((&ui.Path{}).Circle(cx, cy, rad), c)
		k := rad / 7
		p.StrokePath((&ui.Path{}).MoveTo(cx-3.2*k, cy+0.2*k).LineTo(cx-0.8*k, cy+2.6*k).LineTo(cx+3.4*k, cy-2.4*k), max(1.4, rad/4.5), on)
	case ToneRunning:
		p.StrokePath((&ui.Path{}).Circle(cx, cy, rad-1), 1.6, ToneSoft(t))
		arc := &ui.Path{}
		for i := 0; i <= 16; i++ {
			a := -math.Pi/2 + float64(i)/16*math.Pi*1.25
			x, y := cx+float32(math.Cos(a))*(rad-1), cy+float32(math.Sin(a))*(rad-1)
			if i == 0 {
				arc.MoveTo(x, y)
			} else {
				arc.LineTo(x, y)
			}
		}
		p.StrokePath(arc, max(1.6, rad/4), c)
		p.FillPath((&ui.Path{}).Circle(cx, cy, rad*0.32), c)
	case ToneNeedsMe:
		d := rad * 1.05
		p.FillPath((&ui.Path{}).MoveTo(cx, cy-d).LineTo(cx+d, cy).LineTo(cx, cy+d).LineTo(cx-d, cy).Close(), c)
		p.Line(cx, cy-d*0.45, cx, cy+d*0.1, max(1.3, rad/5), on)
		p.FillPath((&ui.Path{}).Circle(cx, cy+d*0.38, max(0.8, rad/7)), on)
	case ToneReview:
		p.StrokePath((&ui.Path{}).Circle(cx, cy, rad-1), max(1.5, rad/5), c)
		p.FillPath((&ui.Path{}).Circle(cx, cy, rad*0.42), c)
	case ToneFailed:
		p.Fill(ui.Rect{X: cx - rad*0.9, Y: cy - rad*0.9, W: rad * 1.8, H: rad * 1.8}, c, rad*0.35)
		k := rad * 0.38
		w := max(1.3, rad/5)
		p.StrokePath((&ui.Path{}).MoveTo(cx-k, cy-k).LineTo(cx+k, cy+k), w, on)
		p.StrokePath((&ui.Path{}).MoveTo(cx+k, cy-k).LineTo(cx-k, cy+k), w, on)
	default:
		p.StrokePath((&ui.Path{}).Circle(cx, cy, rad-1).Dash(0, 2.2, 2.2), 1.4, c)
	}
}

// Glyph 画一个 size DIP 的状态形状。它总是和相邻的状态文字一起出现。
func Glyph(t Tone, size float32) ui.Element {
	return ui.Box().Style(s.Width(size), s.Height(size), s.Shrink(0)).Draw(func(p *ui.Painter, r ui.Rect) {
		DrawGlyph(p, r, t)
	})
}

// DynamicGlyph 是跟随绑定的状态形状：tone 变化时只重绘这个小盒子，不重建、不重新布局。
func DynamicGlyph(tone func() Tone, size float32) ui.Element {
	var box ui.Element
	box = ui.Box().Style(s.Width(size), s.Height(size), s.Shrink(0)).Draw(func(p *ui.Painter, r ui.Rect) {
		DrawGlyph(p, r, tone())
	})
	ui.Effect(func() {
		tone()
		box.Repaint()
	})
	return box
}
