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
//
// 光效（docs/product-update/04-light-polish.md）：光集中在当前操作附近，正文保持安静；
// 颜色、尺寸与时长都在组件层，视图只选择状态。降级与高对比的开关体系见下面的 Effects。

// selectionTint 是文字选区的底色：Alma 蓝原色 #559CDC，叠 26% 透明度。
const selectionTint = "#559CDC"

// ---------- 光效降级（04-light-polish §03） ----------

// EffectsLevel 是光效与动效的降级档次。性能不足时从 EffectsFull 起逐档收紧，
// 依次关闭：大面积环境光 → 远层阴影 → 位移动画；焦点环（2 DIP 实线）与状态点、
// 状态文字在任何档次都保留，关闭光效时布局、焦点和状态仍清楚可辨。
type EffectsLevel int

const (
	// EffectsFull 全效：环境光、远层柔光/阴影与位移动画都在。
	EffectsFull EffectsLevel = iota
	// EffectsNoAmbient 降级第 1 档：关闭大面积环境光（空白新对话页的椭圆光源）。
	EffectsNoAmbient
	// EffectsNoFar 降级第 2 档：再关闭远层阴影（输入盒远层柔光 28 DIP、悬停远影）。
	EffectsNoFar
	// EffectsNoMotion 降级第 3 档：再关闭位移动画（悬停微抬、上移淡入只剩淡入）。
	EffectsNoMotion
)

// EffectsLevels 按降级顺序列出四档，供测试、文档与设置界面使用。
var EffectsLevels = []EffectsLevel{EffectsFull, EffectsNoAmbient, EffectsNoFar, EffectsNoMotion}

// String 是档次名（设置与日志用）。
func (l EffectsLevel) String() string {
	switch l {
	case EffectsNoAmbient:
		return "无环境光"
	case EffectsNoFar:
		return "无远层阴影"
	case EffectsNoMotion:
		return "无位移动画"
	default:
		return "全效"
	}
}

// AmbientLight 报告大面积环境光是否开（第 1 档最先关它）。
func (l EffectsLevel) AmbientLight() bool { return l == EffectsFull }

// FarShadow 报告远层阴影是否开（第 2 档关它）。
func (l EffectsLevel) FarShadow() bool { return l < EffectsNoFar }

// MotionPose 报告位移动画是否开（第 3 档关它；系统「减少动效」由 MyGo 另行直接压掉 Pose）。
func (l EffectsLevel) MotionPose() bool { return l < EffectsNoMotion }

// Effects 是一个窗口的光效配置：降级档次 + 系统偏好（高对比）。
// 视图在 ApplyFluent 后创建一次，或直接用包级 LightEffects；组件层的小件都从它读开关。
// 所有 On 方法都可在 s.When 的条件里直接用（读信号与 Preferences，变化即重估）。
type Effects struct {
	level *ui.Signal[EffectsLevel]
	ctx   *ui.Context // 读 HighContrast；nil 时在绑定求值时取 ui.Current()
}

// NewEffects 创建一个窗口的光效配置；c 为 nil 时高对比从当前窗口偏好读取。
func NewEffects(c *ui.Context) *Effects {
	return &Effects{level: ui.NewSignal(EffectsFull), ctx: c}
}

// SetLevel 设置降级档次（性能不足时逐档加深，改善后可回升）。
func (e *Effects) SetLevel(l EffectsLevel) {
	if e != nil {
		e.level.Set(l)
	}
}

// Level 返回当前档次（不跟踪）。
func (e *Effects) Level() EffectsLevel {
	if e == nil {
		return EffectsFull
	}
	return e.level.Peek()
}

// LevelSignal 暴露档次信号（设置界面绑定用）。
func (e *Effects) LevelSignal() *ui.Signal[EffectsLevel] {
	if e == nil {
		return nil
	}
	return e.level
}

// HighContrastOn 报告系统高对比：关闭一切装饰光（环境光、柔光、高光、状态点柔光、按钮浅影），
// 焦点环与描边改用系统可辨认的前景/边界色（theme.WithPreferences 已加强内置色）。
func (e *Effects) HighContrastOn() bool {
	c := e.ctx
	if c == nil {
		c = ui.Current()
	}
	return c.Preferences().HighContrast
}

// DecorLightOn 报告装饰光是否开：发送按钮顶部高光与浅影、产物卡高光、输入盒近层柔光、
// 状态点柔光。高对比下全关；性能降级不影响它们（它们都很小，不在降级清单里）。
func (e *Effects) DecorLightOn() bool {
	return !e.HighContrastOn()
}

// AmbientLightOn 报告空白新对话页的环境光是否开：全效档且非高对比。
func (e *Effects) AmbientLightOn() bool {
	return e.level.Get().AmbientLight() && !e.HighContrastOn()
}

// FarShadowOn 报告远层阴影（输入盒远层柔光、悬停远影）是否开：第 2 档前且非高对比。
func (e *Effects) FarShadowOn() bool {
	return e.level.Get().FarShadow() && !e.HighContrastOn()
}

// MotionPoseOn 报告位移动画（悬停微抬、新产物上移）是否开：第 3 档前。
// 减少动态效果时连最终的偏移和缩放也不应用。
func (e *Effects) MotionPoseOn() bool {
	c := e.ctx
	if c == nil {
		c = ui.Current()
	}
	return e.level.Get().MotionPose() && !c.Preferences().ReduceMotion
}

// LightEffects 是包级默认配置：组件层小件（InputSurface、RoundButton、ArtifactCard、
// AmbientLight）都读它。单窗口应用直接 SetLevel 即可；要按窗口配置时，在视图里
// 创建自己的 NewEffects(c) 并把它赋给本变量（小件读的是变量指向的实例，替换即生效）。
var LightEffects = NewEffects(nil)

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
	NavRowPadX = SpaceSPlus
	// QuietGap 是「小圆点 + 灰字」之间的间距。
	QuietGap = 6
	// WashPadY / WashPadX 是浅底块（子代理行、审批卡）的内边距。
	WashPadY = SpaceM
	WashPadX = SpaceL - 2
	// StepperDot 是步进条节点直径（单色）。
	StepperDot = 14
	// SendButtonSize 是圆形发送 / 停止按钮的直径。
	SendButtonSize = ControlHeight
	// DotGlowSpread 是运行中状态点的外侧柔光宽度（DIP，区间 4–6 的下限）。
	DotGlowSpread = 4
	// GlossWidth 是顶部细高光的宽度（DIP）：发送按钮与产物卡共用同一方向（光源从上方略偏左照入）。
	GlossWidth = 1
	// CardHoverLift 是产物卡悬停时的上移（DIP，随降级第 3 档关闭）。
	CardHoverLift = 2
)

// 光源方向（04-light-polish §02）：从上方略偏左的位置照入，边缘高光保持同一方向——
// 高光都落在顶缘，环境光中心也偏左这一侧。
const (
	// LightBiasX 是光源中心的水平偏移（椭圆宽的比例，负 = 偏左）。
	LightBiasX = -0.08
)

var (
	// WashColor 是极浅分组底（用户气泡、子代理行、审批卡）：浅色 #F1F1F3、深色 #2C2C30；无描边、无阴影。
	WashColor = pair(func(p palette) string { return p.Wash })
	// NavSelectedColor 是左栏 / 列表的选中底：浅色 #E8E8EB、深色 #323237（实色，元信息灰字在上面仍 ≥ 4.5:1）。
	NavSelectedColor = pair(func(p palette) string { return p.NavSelected })
	// MetaColor 是与正文同字号的元信息灰（面包屑项目名、图标）：同字号只降颜色。
	// 12 号元信息用 MetaText（Text2），不用这一档（§13.4）。
	MetaColor = Text3Color

	// WashSurface 是浅底分组块：WashColor + 圆角 12，没有描边与阴影。
	WashSurface = s.Of(s.Background(WashColor), s.BorderWidth(0), s.Radius(RadiusCard))
	// HairlineColor 是对话与浮层里的低对比细描边（浅 #E6E6E9 / 深 #333337）：代码块、
	// 表格、输入盒静止态、浮层提示。只做「看得出边界」，不做框。
	HairlineColor = pair(func(p palette) string { return p.Hairline })
	// InputEdgeColor 是鼠标聚焦输入盒时的描边（浅 #C3D3E4 / 深 #3D5168）：只比发丝线深一点、
	// 带一点主色。可辨认的焦点边界由键盘环（主色 2 DIP，≥ 3:1）承担，鼠标聚焦不画深色框。
	InputEdgeColor = pair(func(p palette) string { return p.InputEdge })
	// FailedTextColor 是列表与状态件里「异常 / 失败」的柔和红字（浅 #A14949 / 深 #D68E8E）：
	// 与失败点 #BC6B6B 同色相，加深到在 Layer / Mica / Wash / 选中行上都 ≥ 4.5:1。其余状态仍是灰字。
	FailedTextColor = pair(func(p palette) string { return p.FailedText })
	// DangerEdgeColor 是醒目危险按钮（ButtonDangerStrong）的 1 DIP 红描边（浅 #C98A8A / 深 #8A5459）。
	DangerEdgeColor = pair(func(p palette) string { return p.DangerEdge })
	// InputSurface 是输入盒（04-light-polish §02）：内容层色 + 1 DIP 控件线 + 圆角 16。
	// 聚焦时描边加深一档，并同步叠上柔光（近层 8 DIP 模糊 1 DIP 外扩；远层 28 DIP 模糊
	// 2 DIP 外扩随降级第 2 档关闭）；光挂在 FocusWithin 上，鼠标离开但焦点仍在时保持。
	// 键盘焦点环由 InputFocusRing(ta) 接线；失焦同样 180 ms 过渡回中性，不来回闪动。
	// 高对比下柔光全关，只留加深的描边（系统可辨认边界）。
	InputSurface = s.Of(
		s.Background(LayerColor), s.BorderWidth(1), s.BorderColor(HairlineColor), s.Radius(RadiusInput),
		ui.Animate(TrFocusHalo),
		s.FocusWithin(s.BorderColor(InputEdgeColor)), s.When(LightEffects.HighContrastOn, s.FocusWithin(s.BorderColor(AccentColor))),
		s.When(LightEffects.DecorLightOn, s.FocusWithin(inputGlowNear)),
		s.When(LightEffects.FarShadowOn, s.FocusWithin(inputGlowBoth)),
	)
	// RowSelected 叠在 ListRow 上表示选中：灰色圆角底，没有竖条（覆盖 .Selected 自带的强调色外观）。
	RowSelected = s.Of(
		s.Background(NavSelectedColor), s.Hover(s.Background(NavSelectedColor)),
		s.Checked(s.Background(NavSelectedColor), s.TextColor(TextColor)),
	)
	// TooltipLook 是全窗口提示气泡的外观：卡片底 + 正文色 + 发丝线 + 浮层阴影，取代
	// 引擎默认的近黑反色块（悬停图标按钮时满屏冒黑框）。由 ApplyFluent 装到窗口上。
	TooltipLook = s.Of(
		s.Radius(RadiusSm), s.Background(CardColor), s.TextColor(TextColor),
		s.BorderWidth(1), s.BorderColor(HairlineColor), ShadowFlyout,
	)
	// MetaText 是 12/18 元信息灰字（= CaptionText）。降了一级字号，颜色就只到 Text2，
	// 不再叠最浅的 Text3（DESIGN_TOKENS §13.4「不同时降两级」）。
	MetaText = CaptionText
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

// dotGlow 是运行中状态点的外侧柔光：从圆心线性衰减到透明，半径在绘制时按点的尺寸定。
var dotGlow = ui.RadialGradient{Stops: []ui.GradientStop{
	{Color: DotRunningColor.Alpha(DotGlowAlpha), At: 0},
	{Color: s.Transparent, At: 1},
}}

// DotGlowAlpha 是状态点柔光在圆心处的不透明度（先取克制的一档）。
const DotGlowAlpha = 0.2

// drawDotGlow 在状态点矩形 r 的外侧画运行中的柔光（DotGlowSpread DIP）。高对比下不画。
func drawDotGlow(p *ui.Painter, r ui.Rect) {
	if p.Preferences().HighContrast {
		return
	}
	cx, cy := r.X+r.W/2, r.Y+r.H/2
	rad := min(r.W, r.H)/2 + DotGlowSpread
	g := dotGlow
	g.Radius = rad
	p.FillPathRadialGradient((&ui.Path{}).Circle(cx, cy, rad), g)
}

// drawDotShape 在矩形 r 中央画状态小圆点的形状：未开始是虚环、运行中是环 + 圆心、
// 其余是实心点。形状区分三类（虚环 / 环 / 实心），颜色只是点缀；柔光由调用方叠加。
func drawDotShape(p *ui.Painter, r ui.Rect, t Tone) {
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

// DrawDot 在矩形 r 中央画状态小圆点：未开始是虚环、运行中是环 + 圆心（外侧带柔光）、
// 其余是实心点。旁边总有灰色状态文字（QuietStatus / MetaText）。长时间运行不循环动画，
// 柔光是静态的一层；高对比模式不画柔光。
func DrawDot(p *ui.Painter, r ui.Rect, t Tone) {
	if t == ToneRunning {
		drawDotGlow(p, r)
	}
	drawDotShape(p, r, t)
}

// QuietDot 用于侧栏和工具记录，不画外发光。
func QuietDot(t Tone, size float32) ui.Element {
	return ui.Box().Style(s.Width(size), s.Height(size), s.Shrink(0)).Draw(func(p *ui.Painter, r ui.Rect) { drawDotShape(p, r, t) })
}

// StatusDot 是 size DIP 的状态小圆点（固定状态）。
func StatusDot(t Tone, size float32) ui.Element {
	return ui.Box().Style(s.Width(size), s.Height(size), s.Shrink(0)).Draw(func(p *ui.Painter, r ui.Rect) {
		DrawDot(p, r, t)
	})
}

// DynamicStatusDot 是跟随绑定的小圆点：tone 变化时只重绘这个盒子，不重建、不重新布局。
// 运行中的柔光单独一层：开始工作 150 ms 淡入（DurationWorkState），完成、失败和停止
// 立即取消运行光（TrWorkState 的负 ExitDuration）；静止后是一颗不动画的状态点。
func DynamicStatusDot(tone func() Tone, size float32) ui.Element {
	var box ui.Element
	box = ui.Box().Style(s.Width(size), s.Height(size), s.Shrink(0)).Children(func() {
		ui.Show(func() bool { return tone() == ToneRunning }, func() {
			ui.Box().Style(
				s.Position(s.Absolute), s.Insets(0), MotionWorkState, s.Overflow(s.Visible),
			).Draw(func(p *ui.Painter, r ui.Rect) {
				drawDotGlow(p, r)
			}).IgnoreInput(true)
		})
	}).Draw(func(p *ui.Painter, r ui.Rect) {
		drawDotShape(p, r, tone())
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
		ui.Text(label).Style(MetaText, s.NoWrap(true), s.When(tone == ToneFailed, s.TextColor(FailedTextColor)))
	})
}

// DynamicQuietStatus 是跟随绑定的「小圆点 + 灰字」。
func DynamicQuietStatus(label func() string, tone func() Tone) ui.Element {
	return ui.Row().Style(HRow, s.Gap(QuietGap), s.Shrink(0)).Children(func() {
		DynamicStatusDot(tone, DotSize)
		ui.Text(label).Style(MetaText, s.NoWrap(true), MotionStatus,
			s.When(func() bool { return tone() == ToneFailed }, s.TextColor(FailedTextColor)))
	})
}

// MetaCount 是灰字计数（替代彩色 CountBadge）：0 时由调用方的 ui.Show 隐藏。
func MetaCount(count func() int) ui.Element {
	return ui.Text(func() string { return strconv.Itoa(count()) }).Style(MetaText, s.NoWrap(true), NumericText).
		ContentTransition(ui.ContentTransition{Numeric: true, Animation: SpringBase})
}

// RoundButton 是 32 DIP 圆形图标按钮（发送）。accent 为真时是强调蓝的垂直渐变实底
// （浅色 #387FBE→#2D6CA8 配白箭头，深色 #84BFF1→#5CA3E3 配 #0E1A26 箭头），
// 顶缘一条 1 DIP 细高光，静止带浅影；按下阴影变浅、缩至 0.97（≈90 ms，不引起重排）；
// 禁用移除高光与阴影（28% 不透明）。高对比下去掉高光与浅影，只留渐变与箭头。
// accent 为假时是透明底灰图标（次级动作）。label 是可访问名与提示。
func RoundButton(label string, icon IconName, accent bool, onClick func()) ui.Element {
	b := ui.Button("").Label(label).Tooltip(label).OnClick(onClick).Style(
		s.Width(SendButtonSize), s.Height(SendButtonSize), s.Radius(RadiusPill), s.Padding(0),
		s.Align(s.Center), s.Justify(s.Center), s.Shrink(0), s.BorderWidth(0), s.Cursor(s.CursorPointer),
		ui.Animate(TrPress),
		s.Disabled(s.Opacity(0.28), s.Cursor(s.CursorNotAllowed)),
		s.When(LightEffects.MotionPoseOn, s.Pressed(s.Scale(PressScale))),
	)
	tint := Text2Color
	if accent {
		b.Style(
			ui.GradientFill(SendGradient),
			s.Hover(ui.GradientFill(SendGradientHover)),
			// 顶部细高光 + 静止浅影 / 按下变浅，都属装饰光：高对比与禁用态移除。
			s.When(LightEffects.DecorLightOn, s.Of(
				s.BorderWidth(GlossWidth, 0, 0, 0), s.BorderColor(GlossColor),
				s.Shadow(sendRestShadow),
				s.Pressed(s.Shadow(sendPressShadow)),
			)),
			s.Disabled(s.BorderColor(s.Transparent), s.Shadow(s.BoxShadow{Color: s.Transparent})),
		)
		tint = SendIconColor
	} else {
		b.Style(s.Background(s.Transparent), s.Hover(s.Background(SubtleColor)))
	}
	return b.Children(func() {
		Icon(icon, IconMd, tint)
	})
}

// sendRestShadow / sendPressShadow 是发送按钮的浅影：静止一档，按下变浅（04-light-polish §02）。
var (
	sendRestShadow  = s.BoxShadow{Y: 2, Blur: 10, Color: shadowNearColor}
	sendPressShadow = s.BoxShadow{Y: 1, Blur: 5, Color: shadowNearColor.Alpha(0.5)}
)

// ---------- 环境光（空白新对话页，04-light-polish §02） ----------

// 环境光椭圆的默认尺寸（DIP）：文档区间 宽 600–900、高 280–440 的下限。
const (
	AmbientWidth  = 600
	AmbientHeight = 280
)

// ambientGlow 是椭圆的径向核心：中心（略偏左，光源方向）最亮，按圆衰减；
// 椭圆形状由横竖两个线性淡出遮罩交集出来，保证近缘完全透明。
var ambientGlow = ui.RadialGradient{
	Center: ui.Point{X: 0.5 + LightBiasX, Y: 0.5},
	Stops: []ui.GradientStop{
		{Color: AmbientLightColor, At: 0},
		{Color: AmbientLightColor.Alpha(0.75), At: 0.45},
		{Color: s.Transparent, At: 1},
	},
}

// ambientFadeH / ambientFadeV 是椭圆的水平 / 垂直淡出遮罩（两端透明）。
var (
	ambientFadeH = ui.LinearGradient{Angle: 90, Stops: []ui.GradientStop{
		{Color: s.Transparent, At: 0}, {Color: MaskOpaqueColor, At: 0.35}, {Color: MaskOpaqueColor, At: 0.65}, {Color: s.Transparent, At: 1},
	}}
	ambientFadeV = ui.LinearGradient{Angle: 180, Stops: []ui.GradientStop{
		{Color: s.Transparent, At: 0}, {Color: MaskOpaqueColor, At: 0.35}, {Color: MaskOpaqueColor, At: 0.65}, {Color: s.Transparent, At: 1},
	}}
)

// AmbientLightOptions 配置环境光。
type AmbientLightOptions struct {
	// Width / Height 是椭圆宽高（DIP）；0 取 AmbientWidth / AmbientHeight。
	Width, Height float32
	// ContentWidth 返回内容区宽度（DIP）：窄于椭圆宽度时椭圆等比缩小（窄窗口随内容区缩放）。
	// 可为 nil（不缩放）。
	ContentWidth func() float32
	// On 报告光源是否点亮；nil 用 LightEffects.AmbientLightOn（降级第 1 档关闭、高对比关闭）。
	On func() bool
}

// AmbientLight 返回空白新对话页的环境光元素：以输入框上沿为中心的椭圆径向渐变，
// 近缘透明、越远越暗。视图把它放进 ZStack 的底层，绝对定位、水平居中于输入框，
// 元素中心对准输入框上沿；发送首条消息后由视图淡出并移除（MotionFade），
// 避免亮斑跟随消息滚动。
//
// 元素经 Cache() 位图化：只有尺寸（窗口 / 内容区变化）、主题（明暗）、缩放或开关变化
// 才重画光源层（Tester Stats().Layers 可观测）；流式文字更新不触碰它，
// 不触发整页光源重算。长时间静止零重绘。
func AmbientLight(o AmbientLightOptions) ui.Element {
	w, h := o.Width, o.Height
	if w <= 0 {
		w = AmbientWidth
	}
	if h <= 0 {
		h = AmbientHeight
	}
	on := o.On
	if on == nil {
		on = LightEffects.AmbientLightOn
	}
	// 窄窗口随内容区等比缩放（不小于 40%，太小了光就没有意义，直接交给 On 关掉）。
	fit := func() float32 {
		if o.ContentWidth == nil {
			return 1
		}
		return min(1, max(0.4, o.ContentWidth()/w))
	}
	el := ui.Box().Style(
		s.Width(func() float32 { return w * fit() }),
		s.Height(func() float32 { return h * fit() }),
		s.Shrink(0),
		s.When(on, ui.GradientFill(ambientGlow)),
	)
	el.Mask(
		ui.Mask{Image: ambientFadeH, Composite: ui.MaskIntersect},
		ui.Mask{Image: ambientFadeV},
	)
	return el.Cache().IgnoreInput(true)
}

// ---------- 产物卡（04-light-polish §02：顶部高光 + 浅底分层 + 悬停微抬） ----------

// 产物卡悬停的托起影：近层常在（降级第 2 档后只剩它），远层随降级关闭。
var (
	cardLiftNear = s.BoxShadow{Y: 2, Blur: 4, Color: shadowNearColor}
	cardLiftFar  = s.BoxShadow{Y: 6, Blur: 18, Color: shadowFarColor}
)

var (
	// ArtifactSurface 是产物卡的面：浅底分层（WashColor）+ 顶部 1 DIP 细高光 + 圆角 12，
	// 静止无投影。高对比下高光换成四周强描边（归属与布局仍清楚可辨）。
	ArtifactSurface = s.Of(
		s.Background(WashColor), s.Radius(RadiusCard),
		s.BorderWidth(GlossWidth, 0, 0, 0), s.BorderColor(s.Transparent),
		s.When(LightEffects.DecorLightOn, s.BorderColor(GlossColor)),
		s.When(LightEffects.HighContrastOn, s.BorderWidth(1), s.BorderColor(StrokeStrongColor)),
	)
	// ArtifactCard 是可点产物卡：悬停微抬 2 DIP、阴影托起（近层常在、远层随降级第 2 档关闭、
	// 高对比不投影不位移），按下缩到 0.98。首次出现用 MotionArtifact（淡入 + 上移 4 DIP，
	// 180 ms）；历史回放与滚动复用不重播——视图按产物 ID 只在首次出现时挂 Enter。
	ArtifactCard = s.Of(
		ArtifactSurface,
		ui.Animate(TrInteractive),
		s.Hover(s.Background(CardHoverColor)),
		s.Pressed(s.Background(CardPressedColor)), s.When(LightEffects.MotionPoseOn, s.Pressed(s.Scale(PressScaleRow))),
		s.When(LightEffects.DecorLightOn, s.Hover(s.Shadow(cardLiftNear))),
		s.When(LightEffects.FarShadowOn, s.Hover(s.Shadow(cardLiftNear, cardLiftFar))),
		s.When(LightEffects.MotionPoseOn, s.Hover(s.Y(-CardHoverLift))),
	)
)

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
				s.When(LightEffects.MotionPoseOn, s.Pressed(s.Scale(PressScale))),
			).Children(func() {
				ui.Text(opt).Style(styleBody, s.NoWrap(true), MotionStatus,
					s.TextColor(func() s.Color {
						if selected() {
							return AccentTextColor
						}
						return MetaColor
					}),
					s.When(selected, s.FontWeight(WeightMedium)),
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
