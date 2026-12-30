package components

// Win11 Fluent 小件库：字阶、按钮三型（+ 危险确认）、状态件与徽标、细进度条、卡片、列表行、
// 设置卡片行、分段控件、SelectorBar、抽屉。全部基于 MyGo 内置元素与 Painter，不依赖第三方库。
// 颜色、间距、圆角、动效只取本包令牌（docs/DESIGN_TOKENS.md）。

import (
	"fmt"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// ---------- 字阶 ----------

func textStyle(size, lh float32, tint s.Color, w s.Weight) s.Attr {
	return s.Of(s.FontSize(size), s.LineHeight(lh), s.TextColor(tint), s.FontWeight(w))
}

var (
	styleCaption       = textStyle(FontSizeCaption, LineHeightCaption, Text2Color, s.Regular)
	styleCaptionStrong = textStyle(FontSizeCaption, LineHeightCaption, Text2Color, s.Semibold)
	styleBody          = textStyle(FontSizeBody, LineHeightBody, TextColor, s.Regular)
	styleBodyStrong    = textStyle(FontSizeBody, LineHeightBody, TextColor, s.Semibold)
	styleBodyLarge     = textStyle(FontSizeBodyLarge, LineHeightBodyLarge, TextColor, s.Semibold)
	styleSubtitle      = textStyle(FontSizeSubtitle, LineHeightSubtitle, TextColor, s.Semibold)
	styleTitle         = textStyle(FontSizeTitle, LineHeightTitle, TextColor, s.Semibold)
	styleMono          = s.Of(s.Font(FontMono), s.FontSize(FontSizeMono), s.LineHeight(1.4), s.TextColor(Text3Color))
	styleMonoSmall     = s.Of(s.Font(FontMono), s.FontSize(FontSizeMonoSmall), s.LineHeight(1.3), s.TextColor(Text3Color), s.NoWrap(true))
)

// 字阶属性包：给 ui.Text 直接叠加（文字是信号或需要再叠属性时用），取值与同名函数一致。
var (
	TitleText      = styleTitle      // 28/36 半粗：页面大标题
	SubtitleText   = styleSubtitle   // 20/28 半粗：子页面标题、设置分区标题
	BodyLargeText  = styleBodyLarge  // 18/24 半粗：卡片标题
	BodyStrongText = styleBodyStrong // 14/20 半粗：名字、强调正文
	BodyPlainText  = styleBody       // 14/20 常规：正文、列表
)

// Caption 是 12/16 次要文字。
func Caption[V ui.StringValue](text V) ui.Element { return ui.Text(text).Style(styleCaption) }

// CaptionStrong 是 12/16 半粗次要文字。
func CaptionStrong[V ui.StringValue](text V) ui.Element {
	return ui.Text(text).Style(styleCaptionStrong)
}

// BodyText 是 14/20 正文（不可选取；要选取用 Body）。
func BodyText[V ui.StringValue](text V) ui.Element { return ui.Text(text).Style(styleBody) }

// BodyStrong 是 14/20 半粗正文。
func BodyStrong[V ui.StringValue](text V) ui.Element { return ui.Text(text).Style(styleBodyStrong) }

// BodyLarge 是 18/24 半粗（卡片标题、检查器标题）。
func BodyLarge[V ui.StringValue](text V) ui.Element { return ui.Text(text).Style(styleBodyLarge) }

// Subtitle 是 20/28 半粗（任务标题、设置分区标题）。
func Subtitle[V ui.StringValue](text V) ui.Element { return ui.Text(text).Style(styleSubtitle) }

// Title 是 28/36 半粗（工作台、设置页大标题）。
func Title[V ui.StringValue](text V) ui.Element { return ui.Text(text).Style(styleTitle) }

// SectionLabel 是小节标题：12/16、半粗、弱色。
func SectionLabel(text string) ui.Element {
	return ui.Text(text).Style(styleCaptionStrong, s.TextColor(Text3Color))
}

// Body 是一段正文文字：14/20、主色、可选取复制。
func Body(text string) ui.Element { return ui.Text(text).Selectable().Style(styleBody) }

// Muted 是次要说明文字：12/16、弱色。
func Muted(text string) ui.Element { return ui.Text(text).Style(styleCaption, s.TextColor(Text3Color)) }

// Mono 是等宽文字（耗时、模型 ID、计数），避免数字宽度跳动。
func Mono[V ui.StringValue](text V) ui.Element { return ui.Text(text).Style(styleMono) }

// MonoSmall 是 11 号等宽（时间戳、模型名），不换行。
func MonoSmall[V ui.StringValue](text V) ui.Element { return ui.Text(text).Style(styleMonoSmall) }

// Rule 是 1 DIP 的横分隔线。
func Rule() ui.Element {
	return ui.Box().Style(s.Height(1), s.Shrink(0), s.Background(DividerColor))
}

// VRule 是 1 DIP 的竖分隔线。
func VRule() ui.Element {
	return ui.Box().Style(s.Width(1), s.Shrink(0), s.Background(DividerColor))
}

// ---------- 按钮 ----------

// ButtonKind 是 Fluent 按钮的外观。
type ButtonKind int

const (
	// ButtonStandard：控件填充 + 描边，次级操作。
	ButtonStandard ButtonKind = iota
	// ButtonAccent：蓝灰色实底，全屏统一的主按钮颜色。
	ButtonAccent
	// ButtonSubtle：透明底，悬停才出现 Subtle 底；工具行、标题栏、行内操作。
	ButtonSubtle
	// ButtonDanger：标准按钮外观 + 红字红描边；只用于「确认永久允许」「清除密钥」这类不可轻点的确认。
	ButtonDanger
)

var (
	buttonBase = s.Of(
		s.Direction(s.Horizontal), s.Align(s.Center), s.Justify(s.Center),
		s.MinHeight(ControlHeight), s.PaddingX(SpaceM), s.PaddingY(0), s.Gap(SpaceS),
		s.Radius(RadiusControl), s.Shrink(0), s.Cursor(s.CursorPointer),
		ui.Animate(TrInteractive),
		s.Disabled(s.Opacity(0.42), s.Cursor(s.CursorNotAllowed)),
	)
	buttonStandard = s.Of(buttonBase,
		s.Background(ControlFillColor), s.BorderWidth(1), s.BorderColor(StrokeColor),
		s.Hover(s.Background(CardHoverColor)),
		s.Pressed(s.Background(CardPressedColor), s.Scale(PressScale)),
	)
	buttonAccent = s.Of(buttonBase,
		s.Background(AccentColor), s.BorderWidth(0),
		s.Hover(s.Background(AccentHoverColor)),
		s.Pressed(s.Background(AccentPressedColor), s.Scale(PressScale)),
	)
	buttonSubtle = s.Of(buttonBase,
		s.PaddingX(SpaceS+2), s.Background(s.Transparent), s.BorderWidth(0),
		s.Hover(s.Background(SubtleColor)),
		s.Pressed(s.Background(SubtlePressedColor), s.Scale(PressScale)),
	)
	buttonDanger = s.Of(buttonBase,
		s.Background(ControlFillColor), s.BorderWidth(1), s.BorderColor(RedColor),
		s.Hover(s.Background(RedSoftColor)),
		s.Pressed(s.Background(RedSoftColor), s.Scale(PressScale)),
	)
	iconButtonStyle = s.Of(buttonBase,
		s.Width(ControlHeight), s.PaddingX(0), s.Background(s.Transparent), s.BorderWidth(0),
		s.Hover(s.Background(SubtleColor)),
		s.Pressed(s.Background(SubtlePressedColor), s.Scale(PressScale)),
	)
)

func buttonLook(kind ButtonKind) (s.Attr, s.Color) {
	switch kind {
	case ButtonAccent:
		return buttonAccent, OnAccentColor
	case ButtonSubtle:
		return buttonSubtle, TextColor
	case ButtonDanger:
		return buttonDanger, RedColor
	default:
		return buttonStandard, TextColor
	}
}

// ButtonOf 是通用 Fluent 按钮：高 32、圆角 8、可带前置图标。label 同时是可访问名，必须是具体文字。
// 悬停/按下有颜色过渡，按下时轻微缩到 0.97（减少动效时只换色不缩放）。
func ButtonOf(kind ButtonKind, label string, icon IconName, onClick func()) ui.Element {
	look, tint := buttonLook(kind)
	return ui.Button("").Label(label).OnClick(onClick).Style(look).Children(func() {
		if icon != "" {
			Icon(icon, IconMd, tint)
		}
		if label != "" {
			ui.Text(label).Style(styleBody, s.TextColor(tint), s.NoWrap(true))
		}
	})
}

// Button 是标准按钮（次级操作）。
func Button(label string, onClick func()) ui.Element {
	return ButtonOf(ButtonStandard, label, "", onClick)
}

// AccentButton 是强调色主按钮。运行中的禁用在调用方用 Disabled 绑定。
func AccentButton(label string, onClick func()) ui.Element {
	return ButtonOf(ButtonAccent, label, "", onClick)
}

// SubtleButton 是无边框的行内操作（工具行、检查器、左栏底部）。
func SubtleButton(label string, onClick func()) ui.Element {
	return ButtonOf(ButtonSubtle, label, "", onClick)
}

// DangerButton 是危险确认按钮（红字红描边，不是红实底；调用方不要让它默认聚焦）。
func DangerButton(label string, onClick func()) ui.Element {
	return ButtonOf(ButtonDanger, label, "", onClick)
}

// IconButton 是 32×32 的方形图标按钮；label 是可访问名（读屏读它，图标只是装饰）。
func IconButton(label string, icon IconName, onClick func()) ui.Element {
	return ui.Button("").Label(label).OnClick(onClick).Style(iconButtonStyle).Children(func() {
		Icon(icon, IconMd, Text2Color)
	})
}

func ThemeSwitchButton(onClick func()) ui.Element {
	return ui.Button("").Label("切换主题").OnClick(onClick).Style(iconButtonStyle).Children(ThemeSwitchIcon)
}

// ---------- 状态件与徽标 ----------

// Dot 画一个行内尺寸的六态状态形状。它总是和相邻的状态文字一起出现。
func Dot(tone Tone) ui.Element { return Glyph(tone, GlyphSm) }

// DynamicDot 是跟随绑定的状态形状：tone 变化时只重绘这个小盒子。
func DynamicDot(tone func() Tone) ui.Element { return DynamicGlyph(tone, GlyphSm) }

// Status 是「形状 + 文字」的行内状态件：文字始终可见，屏幕阅读器读到的也是文字。
func Status(label string, tone Tone) ui.Element {
	return ui.Row().Style(HRow, s.Gap(6), s.Shrink(0)).Children(func() {
		Glyph(tone, GlyphSm)
		ui.Text(label).Style(styleCaption, s.TextColor(ToneText(tone)), s.NoWrap(true))
	})
}

// DynamicStatus 是跟随绑定的行内状态件：label 与 tone 一起变，文字颜色有过渡。
func DynamicStatus(label func() string, tone func() Tone) ui.Element {
	return ui.Row().Style(HRow, s.Gap(6), s.Shrink(0)).Children(func() {
		DynamicGlyph(tone, GlyphSm)
		ui.Text(label).Style(styleCaption, s.NoWrap(true), MotionStatus,
			s.TextColor(func() s.Color { return ToneText(tone()) }))
	})
}

var pillBase = s.Of(
	s.Direction(s.Horizontal), s.Align(s.Center), s.Gap(6), s.Padding(2, 10, 2, 7),
	s.Radius(RadiusPill), s.Shrink(0), MotionStatus,
)

// StatusBadge 是状态胶囊：浅底 + 形状 + 半粗文字（Fluent InfoBadge 的扩展版）。
func StatusBadge(label string, tone Tone) ui.Element {
	return ui.Row().Style(pillBase, s.Background(ToneSoft(tone))).Children(func() {
		Glyph(tone, GlyphSm)
		ui.Text(label).Style(styleCaptionStrong, s.TextColor(ToneText(tone)), s.NoWrap(true))
	})
}

// DynamicStatusBadge 是跟随绑定的状态胶囊：状态切换时底色与文字颜色平滑过渡，形状原地重绘。
func DynamicStatusBadge(label func() string, tone func() Tone) ui.Element {
	return ui.Row().Style(pillBase, s.Background(func() s.Color { return ToneSoft(tone()) })).Children(func() {
		DynamicGlyph(tone, GlyphSm)
		ui.Text(label).Style(styleCaptionStrong, s.NoWrap(true), MotionStatus,
			s.TextColor(func() s.Color { return ToneText(tone()) }))
	})
}

// Badge 是带语义浅底的文字胶囊（无形状；用于「当前默认」「已生效」这类标签）。
func Badge(text string, tone Tone) ui.Element {
	return ui.Badge(text).Style(
		s.Padding(2, 9), s.Radius(RadiusPill), s.FontSize(FontSizeMonoSmall), s.FontWeight(s.Semibold),
		s.Background(ToneSoft(tone)), s.TextColor(ToneText(tone)), MotionStatus,
	)
}

// Tag 是中性小标签（方式、项目、「本地」）。
func Tag(text string) ui.Element {
	return ui.Text(text).Style(styleCaption, s.Background(SubtleColor), s.Padding(2, 8),
		s.Radius(RadiusPill), s.NoWrap(true), s.Shrink(0))
}

// CountBadge 是跟随信号的计数徽标（InfoBadge）。strong 为真时用浅底和状态色描边，
// 否则灰底。数字变化时逐位滚动（减少动效时交叉淡化）；出现/消失由调用方的 ui.Show 配 MotionAppear。
func CountBadge(count func() int, tone Tone, strong bool) ui.Element {
	b := ui.Text(func() string { return fmt.Sprintf("%d", count()) }).Style(
		s.FontSize(FontSizeMonoSmall), s.LineHeight(1), s.FontWeight(s.Semibold),
		s.MinWidth(18), s.Height(18), s.PaddingX(6), s.Radius(RadiusPill),
		s.TextAlign(s.Center), s.Align(s.Center), s.Justify(s.Center), s.Shrink(0), s.NoWrap(true),
		MotionStatus,
	).ContentTransition(ui.ContentTransition{Numeric: true, Animation: SpringBase})
	if strong {
		b.Style(s.Background(ToneSoft(tone)), s.TextColor(ToneText(tone)), s.BorderWidth(1), s.BorderColor(ToneStroke(tone)))
	} else {
		b.Style(s.Background(SubtleColor), s.TextColor(Text2Color))
	}
	return b
}

// ---------- 细进度条 ----------

// ProgressBar 是 Win11 细进度条：3 DIP 胶囊、淡轨道、状态色填充；值 0–1，变化时弹簧推进
// （减少动效时直接到位）。label 是可访问名。不支持「未知进度」——那种无限动画会持续请求帧。
func ProgressBar(value func() float64, tone Tone, label string) ui.Element {
	shown := ui.AnimateTo(func() float32 { return float32(max(0, min(1, value()))) }, SpringSlow)
	return ui.ProgressBar(func() float64 { return float64(shown.Get()) }).Label(label).Style(
		s.Height(3), s.Radius(RadiusPill), s.Background(NeutralColor.Alpha(0.25)),
		s.TextColor(ToneColor(tone)), s.Width(s.Fill),
	)
}

// ---------- 卡片与列表行 ----------

var (
	// CardInteractive 是可点卡片：悬停托起（阴影加深 + 面色变浅），按下缩到 0.98。
	CardInteractive = s.Of(CardSurface,
		ui.Animate(TrInteractive),
		s.Hover(s.Background(CardHoverColor), ShadowCardHover),
		s.Pressed(s.Background(CardPressedColor), s.Scale(PressScaleRow)),
	)
	// ListRow 是列表行 / 导航项：透明底，悬停 Subtle，按下缩到 0.98。
	ListRow = s.Of(
		s.Padding(SpaceS, SpaceM), s.Radius(RadiusRow), s.Background(s.Transparent), s.BorderWidth(0),
		s.Cursor(s.CursorPointer),
		ui.Animate(TrInteractive),
		s.Hover(s.Background(SubtleColor)),
		s.Pressed(s.Background(SubtlePressedColor), s.Scale(PressScaleRow)),
	)
	// ListRowSelected 叠在 ListRow 上表示选中（配合 s.When）。同时覆盖 .Selected(...) 自带的
	// 强调色选择外观（s.Checked）。ui-restraint：选中是灰色圆角底（NavSelectedColor），不再配竖条。
	ListRowSelected = RowSelected
	// SelectedAccent 是可选卡片（任务方式、审批模式）的选中外观。ui-restraint：中灰描边 + 极浅底，
	// 不再用深色描边压住整张卡；选中靠卡内的勾与字重区分。
	SelectedAccent = s.Of(
		s.BorderColor(Text3Color), s.Background(WashColor), s.Hover(s.Background(WashColor)),
		s.Checked(s.Background(WashColor), s.BorderColor(Text3Color), s.TextColor(TextColor)),
	)
)

// Card 是一张柔和阴影卡片（圆角 12、内边距 16×20、间距 12）。
func Card(children func()) ui.Element {
	return ui.Column().Style(CardSurface, s.Padding(PadCardY, PadCardX), s.Gap(SpaceM), s.MinWidth(0)).Children(children)
}

// Panel 是无边框的内容块（检查器与左栏的分组），只有间距。
func Panel(children func()) ui.Element {
	return ui.Column().Style(s.Gap(SpaceS), s.MinWidth(0)).Children(children)
}

// selectionMatch 是选中指示条的共享身份：同一 key 的指示条在行之间滑动。
type selectionMatch struct{ key any }

// SelectionIndicator 是 NavigationView 的 3×16 强调色竖条，画在行的左缘（行需 s.Position 相对定位，
// 本元素是绝对定位）。同一个 key 的指示条在选中行变化时从旧行滑到新行（Match 共享元素）；
// 减少动效时直接出现在新行。
func SelectionIndicator(key any, selected func() bool) {
	tr := &ui.Transition{Animation: SpringBase, Match: selectionMatch{key}, Pose: true, Opacity: true, Position: true}
	ui.Show(selected, func() {
		ui.Box().Style(
			s.Position(s.Absolute), s.Left(0), s.Top(s.Percent(50)), s.Y(-8),
			s.Width(3), s.Height(16), s.Radius(RadiusXs), s.Background(AccentColor),
			ui.Animate(tr), s.Enter(s.Opacity(0), s.ScaleY(0.4)), s.Exit(s.Opacity(0)),
		)
	})
}

// ---------- 设置卡片行 ----------

// SettingsCard 是 Windows 设置应用的一行：图标 + 标题/说明 + 右侧控件，最小高 64。
func SettingsCard(icon IconName, header, desc string, trailing func()) ui.Element {
	return ui.Row().Style(CardSurface, HRow, s.Gap(SpaceL), s.Padding(SpaceM, PadCardX), s.MinHeight(64)).Children(func() {
		if icon != "" {
			Icon(icon, IconLg, TextColor)
		}
		ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(2)).Children(func() {
			BodyText(header)
			if desc != "" {
				Caption(desc)
			}
		})
		if trailing != nil {
			ui.Row().Style(HRow, s.Shrink(0)).Children(trailing)
		}
	})
}

// ---------- 分段控件与 SelectorBar ----------

type segmentMatch struct{ sel *ui.Signal[int] }

// Segmented 是胶囊分段控件（键盘、单选组角色来自 ui.SegmentedBase）。选中底是一块白色小卡片，
// 在分段之间滑动（Match 共享元素）；减少动效时直接到位。label 是整组的可访问名。
func Segmented(sel *ui.Signal[int], label string, options ...string) ui.Element {
	parts := ui.SegmentedBase(sel)
	tr := &ui.Transition{Animation: SpringBase, Match: segmentMatch{sel}, Pose: true, Position: true, Size: true, Opacity: true}
	parts.Group.Label(label).Style(
		s.Direction(s.Horizontal), s.Align(s.Center), s.Gap(2), s.Padding(3),
		s.Radius(RadiusPill), s.Background(SubtleColor), s.Shrink(0),
	).Children(func() {
		for i, opt := range options {
			selected := func() bool { return sel.Get() == i }
			parts.Segment().Label(opt).Style(
				s.Position(s.Relative), s.Direction(s.Horizontal), s.Align(s.Center), s.Justify(s.Center),
				s.Height(ControlHeight-6), s.PaddingX(SpaceM+2), s.Radius(RadiusPill), s.Cursor(s.CursorPointer),
				s.Background(s.Transparent), s.BorderWidth(0),
				ui.Animate(TrInteractive),
				s.Hover(s.Background(SubtleColor)),
				s.Pressed(s.Scale(PressScale)),
				s.When(selected, s.Hover(s.Background(s.Transparent))),
			).Children(func() {
				ui.Show(selected, func() {
					ui.Box().Style(s.Position(s.Absolute), s.Insets(0), s.Radius(RadiusPill),
						s.Background(CardColor), ShadowCard, ui.Animate(tr))
				})
				ui.Text(opt).Style(styleBody, s.NoWrap(true), MotionStatus, s.TextColor(func() s.Color {
					if selected() {
						return AccentTextColor
					}
					return Text2Color
				}))
			})
		}
	})
	return parts.Group
}

type selectorMatch struct{ sel *ui.Signal[int] }

// SelectorBar 是设置页顶部的标签条：选中项文字加粗，下方 3×16 强调色短条在项之间滑动。
func SelectorBar(sel *ui.Signal[int], label string, options ...string) ui.Element {
	parts := ui.SegmentedBase(sel)
	tr := &ui.Transition{Animation: SpringBase, Match: selectorMatch{sel}, Pose: true, Position: true, Opacity: true}
	parts.Group.Label(label).Style(s.Direction(s.Horizontal), s.Align(s.End), s.Gap(SpaceXS), s.Shrink(0)).Children(func() {
		for i, opt := range options {
			selected := func() bool { return sel.Get() == i }
			parts.Segment().Label(opt).Style(
				s.Direction(s.Vertical), s.Align(s.Center), s.Gap(SpaceXS), s.Padding(6, SpaceM, 0, SpaceM), s.Height(40),
				s.Radius(RadiusControl), s.Background(s.Transparent), s.BorderWidth(0), s.Cursor(s.CursorPointer),
				ui.Animate(TrInteractive),
				s.Hover(s.Background(SubtleColor)),
				s.Pressed(s.Background(SubtlePressedColor), s.Scale(PressScale)),
			).Children(func() {
				ui.Text(opt).Style(styleBody, s.NoWrap(true), MotionStatus,
					s.TextColor(func() s.Color {
						if selected() {
							return TextColor
						}
						return Text2Color
					}),
					s.When(selected, s.FontWeight(s.Semibold)),
				)
				ui.Box().Style(s.Width(16), s.Height(3)).Children(func() {
					ui.Show(selected, func() {
						ui.Box().Style(s.Width(16), s.Height(3), s.Radius(RadiusXs), s.Background(AccentColor), ui.Animate(tr))
					})
				})
			})
		}
	})
	return parts.Group
}

// ---------- 抽屉 ----------

// DrawerOptions 配置右侧抽屉。
type DrawerOptions struct {
	// Width 是抽屉宽度（DIP）。
	Width float32
	// Top 是抽屉上缘距容器顶边的距离（例如标题栏下方）。
	Top float32
	// Smoke 为真时在抽屉后面铺一层 Smoke 遮罩，点击遮罩调用 OnDismiss。
	Smoke bool
	// OnDismiss 由遮罩点击触发（Smoke 为假时不用）。
	OnDismiss func()
	// Label 是抽屉的可访问名。
	Label string
}

// Drawer 在所在的 ZStack/相对容器右侧显示一个抽屉：自右 24 DIP 滑入并淡入（减少动效时原地淡入），
// 左侧圆角 16、ShadowDrawer。open 为假时滑出离场。
func Drawer(open func() bool, o DrawerOptions, content func()) {
	ui.Show(open, func() {
		if o.Smoke {
			ui.Box().Style(s.Position(s.Absolute), s.Insets(0), s.Top(o.Top), s.Background(SmokeColor), MotionFade).
				OnClick(func() {
					if o.OnDismiss != nil {
						o.OnDismiss()
					}
				})
		}
		panel := ui.Column().Style(
			s.Position(s.Absolute), s.Top(o.Top), s.Right(0), s.Bottom(0), s.Width(o.Width), s.Shrink(0),
			s.Background(LayerAltColor), s.BorderWidth(1, 0, 1, 1), s.BorderColor(CardStrokeColor),
			s.Radius(RadiusOverlay, 0, 0, RadiusOverlay), ShadowDrawer, s.Overflow(s.Clip),
			MotionDrawer,
		)
		if o.Label != "" {
			panel.Label(o.Label)
		}
		panel.Children(content)
	})
}
