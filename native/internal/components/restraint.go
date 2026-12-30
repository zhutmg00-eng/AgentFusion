package components

import (
	"strconv"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// 克制版令牌与小件（ui-restraint，说明见 docs/UI_RESTRAINT.md 与 DESIGN_TOKENS.md §10）。
//
// 规则：层级靠字重与灰阶；分组靠留白与极浅底（WashColor），不靠描边和投影；
// 状态色只出现在 8 DIP 小圆点上，旁边永远有灰字；主色是 Alma 柔和蓝（用户决定），只给默认操作、
// 焦点、选中下划线、链接与分段选中字。灰阶偏冷中性（侧栏 #F4F4F6 / 内容 #FFFFFF）。

// selectionTint 是文字选区的底色：Alma 蓝原色 #559CDC，叠 26% 透明度。
const selectionTint = "#559CDC"

// 尺寸。
const (
	// RadiusInput 是输入盒（会话输入、新任务大输入）的圆角。
	RadiusInput = 16
	// RadiusRow 是左栏行、步骤行、文字按钮的悬停 / 选中底圆角。
	RadiusRow = RadiusControl
	// DotSize 是状态小圆点直径。
	DotSize = 8
	// NavRowHeight 是左栏单行（入口与任务）的高度。
	NavRowHeight = 32
	// NavRowPadX 是左栏行的左右内边距。
	NavRowPadX = SpaceS + 2
	// QuietGap 是「小圆点 + 灰字」之间的间距。
	QuietGap = 6
	// WashPadY / WashPadX 是浅底块（子代理行、审批卡）的内边距。
	WashPadY = SpaceM
	WashPadX = SpaceL - 2
	// StepperDot 是步进条节点直径（单色）。
	StepperDot = 14
	// SendButtonSize 是圆形发送 / 停止按钮的直径。
	SendButtonSize = ControlHeight
)

var (
	// WashColor 是极浅分组底（用户气泡、子代理行、审批卡）：浅色 #F1F1F3、深色 #2C2C30；无描边、无阴影。
	WashColor = pair(func(p palette) string { return p.Wash })
	// NavSelectedColor 是左栏 / 列表的选中底：浅色 #E8E8EB、深色 #323237（实色，元信息灰字在上面仍 ≥ 4.5:1）。
	NavSelectedColor = pair(func(p palette) string { return p.NavSelected })
	// MetaColor 是元信息（时间、耗时、模型、计数、状态说明）唯一的一档灰。
	MetaColor = Text3Color

	// WashSurface 是浅底分组块：WashColor + 圆角 12，没有描边与阴影。
	WashSurface = s.Of(s.Background(WashColor), s.BorderWidth(0), s.Radius(RadiusCard))
	// InputSurface 是输入盒：卡片色 + 1 DIP 控件线 + 圆角 16，没有阴影；聚焦只加深描边。
	InputSurface = s.Of(
		s.Background(CardColor), s.BorderWidth(1), s.BorderColor(StrokeColor), s.Radius(RadiusInput),
		ui.Animate(TrFocusHalo), s.FocusWithin(s.BorderColor(StrokeStrongColor)),
	)
	// RowSelected 叠在 ListRow 上表示选中：灰色圆角底，没有竖条（覆盖 .Selected 自带的强调色外观）。
	RowSelected = s.Of(
		s.Background(NavSelectedColor), s.Hover(s.Background(NavSelectedColor)),
		s.Checked(s.Background(NavSelectedColor), s.TextColor(TextColor)),
	)
	// MetaText 是 12 号元信息灰字。
	MetaText = s.Of(s.FontSize(FontSizeCaption), s.LineHeight(LineHeightCaption), s.TextColor(MetaColor), s.FontWeight(s.Regular))
)

// 状态小圆点色：运行中是 Alma 蓝，其余是同明度的低饱和琥珀 / 石板蓝（待验收，避免与完成绿撞色）/ 绿 / 红（DESIGN_TOKENS §10）。
var (
	DotRunningColor = pair(func(p palette) string { return p.DotRunning })
	DotNeedsMeColor = pair(func(p palette) string { return p.DotNeedsMe })
	DotReviewColor  = pair(func(p palette) string { return p.DotReview })
	DotDoneColor    = pair(func(p palette) string { return p.DotDone })
	DotFailedColor  = pair(func(p palette) string { return p.DotFailed })
)

// dotColor 是小圆点的颜色：未开始是中性灰，其余五态各用一支低饱和点缀色。
func dotColor(t Tone) s.Color {
	switch t {
	case ToneRunning:
		return DotRunningColor
	case ToneNeedsMe:
		return DotNeedsMeColor
	case ToneReview:
		return DotReviewColor
	case ToneDone:
		return DotDoneColor
	case ToneFailed:
		return DotFailedColor
	default:
		return NeutralColor
	}
}

// DrawDot 在矩形 r 中央画状态小圆点：未开始是虚环、运行中是环 + 圆心、其余是实心点。
// 形状仍区分三类（虚环 / 环 / 实心），颜色只是点缀。
func DrawDot(p *ui.Painter, r ui.Rect, t Tone) {
	cx, cy := r.X+r.W/2, r.Y+r.H/2
	rad := min(r.W, r.H) / 2
	c := dotColor(t)
	switch t {
	case TonePending:
		p.StrokePath((&ui.Path{}).Circle(cx, cy, rad-0.75).Dash(0, 1.6, 1.4), 1.2, c)
	case ToneRunning:
		p.StrokePath((&ui.Path{}).Circle(cx, cy, rad-0.75), 1.3, c)
		p.FillPath((&ui.Path{}).Circle(cx, cy, rad*0.38), c)
	default:
		p.FillPath((&ui.Path{}).Circle(cx, cy, rad*0.82), c)
	}
}

// StatusDot 是 size DIP 的状态小圆点（固定状态）。它总和灰色状态文字或分组标题一起出现。
func StatusDot(t Tone, size float32) ui.Element {
	return ui.Box().Style(s.Width(size), s.Height(size), s.Shrink(0)).Draw(func(p *ui.Painter, r ui.Rect) {
		DrawDot(p, r, t)
	})
}

// DynamicStatusDot 是跟随绑定的小圆点：tone 变化时只重绘。
func DynamicStatusDot(tone func() Tone, size float32) ui.Element {
	var box ui.Element
	box = ui.Box().Style(s.Width(size), s.Height(size), s.Shrink(0)).Draw(func(p *ui.Painter, r ui.Rect) {
		DrawDot(p, r, tone())
	})
	ui.Effect(func() {
		tone()
		box.Repaint()
	})
	return box
}

// QuietStatus 是「小圆点 + 灰字」的行内状态（替代彩色状态胶囊）。
func QuietStatus(label string, tone Tone) ui.Element {
	return ui.Row().Style(HRow, s.Gap(QuietGap), s.Shrink(0)).Children(func() {
		StatusDot(tone, DotSize)
		ui.Text(label).Style(MetaText, s.NoWrap(true))
	})
}

// DynamicQuietStatus 是跟随绑定的「小圆点 + 灰字」。
func DynamicQuietStatus(label func() string, tone func() Tone) ui.Element {
	return ui.Row().Style(HRow, s.Gap(QuietGap), s.Shrink(0)).Children(func() {
		DynamicStatusDot(tone, DotSize)
		ui.Text(label).Style(MetaText, s.NoWrap(true))
	})
}

// MetaCount 是灰字计数（替代彩色 CountBadge）：0 时由调用方的 ui.Show 隐藏。
func MetaCount(count func() int) ui.Element {
	return ui.Text(func() string { return strconv.Itoa(count()) }).Style(MetaText, s.NoWrap(true), s.Font(FontLatin)).
		ContentTransition(ui.ContentTransition{Numeric: true, Animation: SpringBase})
}

// SectionHeading 是「灰色小字 + 细分隔线」的分段标题（时间轴阶段头）。
func SectionHeading(text string, children func()) ui.Element {
	return ui.Row().Style(HRow, s.Gap(SpaceS), s.MinWidth(0)).Children(func() {
		ui.Text(text).Unselectable().Style(MetaText, s.NoWrap(true))
		if children != nil {
			children()
		}
		ui.Box().Style(s.Height(1), s.Grow(1), s.MinWidth(SpaceL), s.Background(DividerColor))
	})
}

// RoundButton 是 32 DIP 圆形图标按钮（发送）：accent 为真时是强调蓝实底，否则透明底灰图标。
// label 是可访问名与提示。
func RoundButton(label string, icon IconName, accent bool, onClick func()) ui.Element {
	b := ui.Button("").Label(label).Tooltip(label).OnClick(onClick).Style(
		s.Width(SendButtonSize), s.Height(SendButtonSize), s.Radius(RadiusPill), s.Padding(0),
		s.Align(s.Center), s.Justify(s.Center), s.Shrink(0), s.BorderWidth(0), s.Cursor(s.CursorPointer),
		ui.Animate(TrInteractive),
		s.Disabled(s.Opacity(0.28), s.Cursor(s.CursorNotAllowed)),
		s.Pressed(s.Scale(PressScale)),
	)
	tint := Text2Color
	if accent {
		b.Style(s.Background(AccentColor), s.Hover(s.Background(AccentHoverColor)), s.Pressed(s.Background(AccentPressedColor)))
		tint = OnAccentColor
	} else {
		b.Style(s.Background(s.Transparent), s.Hover(s.Background(SubtleColor)))
	}
	return b.Children(func() {
		Icon(icon, IconMd, tint)
	})
}

type textSegmentMatch struct{ sel *ui.Signal[int] }

// TextSegmented 是无底色的文字分段（思考强度「默认 低 中 高」）：未选中灰字，选中是强调蓝半粗，
// 下面一条 2 DIP 的短下划线在项之间滑动（减少动效时直接到位）。键盘与单选组角色来自 ui.SegmentedBase。
func TextSegmented(sel *ui.Signal[int], label string, options ...string) ui.Element {
	parts := ui.SegmentedBase(sel)
	tr := &ui.Transition{Animation: SpringBase, Match: textSegmentMatch{sel}, Pose: true, Position: true, Size: true, Opacity: true}
	parts.Group.Label(label).Style(
		s.Direction(s.Horizontal), s.Align(s.Center), s.Gap(0), s.Shrink(0),
	).Children(func() {
		for i, opt := range options {
			selected := func() bool { return sel.Get() == i }
			parts.Segment().Label(opt).Style(
				s.Position(s.Relative), s.Direction(s.Horizontal), s.Align(s.Center), s.Justify(s.Center),
				s.Height(ControlHeight-4), s.PaddingX(SpaceS), s.Radius(RadiusControl), s.Cursor(s.CursorPointer),
				s.Background(s.Transparent), s.BorderWidth(0),
				ui.Animate(TrInteractive),
				s.Hover(s.Background(SubtleColor)),
				s.Pressed(s.Scale(PressScale)),
			).Children(func() {
				ui.Text(opt).Style(styleBody, s.NoWrap(true), MotionStatus,
					s.TextColor(func() s.Color {
						if selected() {
							return AccentTextColor
						}
						return MetaColor
					}),
					s.When(selected, s.FontWeight(s.Semibold)),
				)
				ui.Show(selected, func() {
					ui.Box().Style(s.Position(s.Absolute), s.Left(SpaceS), s.Right(SpaceS), s.Bottom(1), s.Height(2),
						s.Radius(RadiusXs), s.Background(AccentColor), ui.Animate(tr))
				})
			})
		}
	})
	return parts.Group
}

// ---------- 自绘小件共用 ----------

// drawCheck 在圆心 (cx, cy)、半径 rad 的圆里画一个勾（步进条完成节点）。
func drawCheck(p *ui.Painter, cx, cy, rad float32, c s.Color) {
	k := rad / 7
	p.StrokePath((&ui.Path{}).MoveTo(cx-3.2*k, cy+0.2*k).LineTo(cx-0.8*k, cy+2.6*k).LineTo(cx+3.4*k, cy-2.4*k), max(1.3, rad/4.5), c)
}
