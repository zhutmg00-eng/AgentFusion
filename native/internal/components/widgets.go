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
//
// 数值与属性包定义在 typography.go；这里的小写别名只给本文件的函数与旧调用方用。

var (
	styleCaption       = CaptionText
	styleCaptionStrong = CaptionStrongText
	styleBody          = BodyPlainText
	styleBodyStrong    = BodyStrongText
	styleBodyLarge     = HeadingText
	styleSubtitle      = SubtitleText
	styleTitle         = TitleText
	styleMono          = MonoText
	styleMonoSmall     = MonoSmallText
)

// Caption 是 12/18 次要文字（Text2）。
func Caption[V ui.StringValue](text V) ui.Element { return ui.Text(text).Style(styleCaption) }

// CaptionStrong 是 12/18 半粗次要文字。
func CaptionStrong[V ui.StringValue](text V) ui.Element {
	return ui.Text(text).Style(styleCaptionStrong)
}

// BodyText 是 14/22 正文（不可选取；要选取用 Body）。
func BodyText[V ui.StringValue](text V) ui.Element { return ui.Text(text).Style(styleBody) }

// BodyStrong 是 14/22 半粗正文。
func BodyStrong[V ui.StringValue](text V) ui.Element { return ui.Text(text).Style(styleBodyStrong) }

// BodyLarge 是 16/24 半粗（卡片标题，= Heading）。
func BodyLarge[V ui.StringValue](text V) ui.Element { return ui.Text(text).Style(styleBodyLarge) }

// Subtitle 是 18/26 半粗（设置分区标题）。
func Subtitle[V ui.StringValue](text V) ui.Element { return ui.Text(text).Style(styleSubtitle) }

// Title 是 22/30 半粗、字距 −0.2（页面标题）。
func Title[V ui.StringValue](text V) ui.Element { return ui.Text(text).Style(styleTitle) }

// SectionLabel 是小节标题：12/18、半粗、Text2（降字号就不再降到 Text3，§13.4）。
func SectionLabel(text string) ui.Element {
	return ui.Text(text).Style(styleCaptionStrong)
}

// Body 是一段正文文字：14/22、主色、可选取复制。
func Body(text string) ui.Element { return ui.Text(text).Selectable().Style(styleBody) }

// Muted 是次要说明文字：12/18、Text2。
func Muted(text string) ui.Element { return ui.Text(text).Style(styleCaption) }

// Mono 是等宽文字（耗时、模型 ID、计数），避免数字宽度跳动。
func Mono[V ui.StringValue](text V) ui.Element { return ui.Text(text).Style(styleMono) }

// Numeric 是元信息里的数字（文件大小、耗时、计数）：12/18 Text2、Inter 等宽数字 tnum、不换行。
// 数字不再用等宽字体——tnum 已经让数字等宽，字形与周围的 Inter / 中文保持同一家族（§13.4）。
func Numeric[V ui.StringValue](text V) ui.Element {
	return ui.Text(text).Style(MetaText, NumericText, s.NoWrap(true), s.Shrink(0))
}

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
	// ButtonDanger：红字文字按钮（悬停浅红底，无描边）；用于「确认永久允许」「清除密钥」「删除」这类不可轻点的操作。
	ButtonDanger
	// ButtonDangerStrong：醒目危险按钮——红字 + 1 DIP 红描边（DangerEdgeColor），悬停浅红底。
	// 全应用只给「紧急停止全部自动化」这类需要在紧急时一眼找到的操作（ui-polish-2 第 2 轮默认，可逆）。
	ButtonDangerStrong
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
		s.PaddingX(SpaceSPlus), s.Background(s.Transparent), s.BorderWidth(0),
		s.Hover(s.Background(SubtleColor)),
		s.Pressed(s.Background(SubtlePressedColor), s.Scale(PressScale)),
	)
	// ui-polish-2：危险按钮去掉红描边，静止只是红字（与文字按钮同重量），悬停铺一层浅红底。
	// 不可轻点靠文案与二次确认，不靠一圈红框。
	buttonDanger = s.Of(buttonBase,
		s.PaddingX(SpaceSPlus), s.Background(s.Transparent), s.BorderWidth(0),
		s.Hover(s.Background(RedSoftColor)),
		s.Pressed(s.Background(RedSoftColor), s.Scale(PressScale)),
	)
	buttonDangerStrong = s.Of(buttonBase,
		s.Background(ControlFillColor), s.BorderWidth(1), s.BorderColor(DangerEdgeColor),
		s.Hover(s.Background(RedSoftColor), s.BorderColor(RedColor)),
		s.Pressed(s.Background(RedSoftColor), s.BorderColor(RedColor), s.Scale(PressScale)),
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
	case ButtonDangerStrong:
		return buttonDangerStrong, RedColor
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

// DangerButton 是危险操作按钮（红字、悬停浅红底，不是红实底也没有红框；调用方不要让它默认聚焦）。
func DangerButton(label string, onClick func()) ui.Element {
	return ButtonOf(ButtonDanger, label, "", onClick)
}

// DangerStrongButton 是醒目危险按钮（红字红描边）：只给紧急停止这类要在紧急时一眼找到的操作。
func DangerStrongButton(label string, onClick func()) ui.Element {
	return ButtonOf(ButtonDangerStrong, label, "", onClick)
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

// Status 是「状态点 + 文字」的行内状态件：文字始终可见，屏幕阅读器读到的也是文字。
// ui-polish-2 起与 QuietStatus 同一外观（8 DIP 点 + 灰字）：设置页、扩展、关于里的状态不再
// 各自用彩色形状与彩色文字；颜色只留在点上，文字统一元信息灰。
func Status(label string, tone Tone) ui.Element { return QuietStatus(label, tone) }

// StatusBadge 是状态标识。ui-polish-2 起与 QuietStatus 同一外观：8 DIP 状态点 + 灰字，
// 不再画浅底胶囊（UI_RESTRAINT §2「状态色只是点缀」）；保留函数名给现有调用方。
func StatusBadge(label string, tone Tone) ui.Element { return QuietStatus(label, tone) }

// DynamicStatusBadge 是跟随绑定的状态胶囊：状态切换时底色与文字颜色平滑过渡，形状原地重绘。
func DynamicStatusBadge(label func() string, tone func() Tone) ui.Element {
	return DynamicQuietStatus(label, tone)
}

// Badge 是小标签（「当前默认」「已生效」「置顶」）。ui-polish-2：统一为中性浅灰底 + 次要字，
// 只有失败 / 需要我仍用状态文字色（真正要用户注意的才着色）。
func Badge(text string, tone Tone) ui.Element {
	tint := Text2Color
	if tone == ToneFailed || tone == ToneNeedsMe {
		tint = ToneText(tone)
	}
	// 不用 ui.Badge：它把字号压到父级 −2（10 DIP），且裁切加不到内层文字上。这里直接排一段 12 号字，
	// LabelTrim 裁到表意字框，上下内边距即可见留白。
	return ui.Text(text).Style(
		styleCaption, LabelTrim, s.Padding(badgePadY, SpaceS), s.Radius(RadiusSm),
		s.Background(SubtleColor), s.TextColor(tint), s.NoWrap(true), s.Shrink(0), MotionStatus,
	)
}

// Tag 是中性小标签（方式、项目、「本地」）。
func Tag(text string) ui.Element {
	return ui.Text(text).Style(styleCaption, LabelTrim, s.Background(SubtleColor), s.Padding(LabelPadY, SpaceS),
		s.Radius(RadiusPill), s.NoWrap(true), s.Shrink(0))
}

// CountBadge 是跟随信号的计数徽标（InfoBadge）。strong 为真时用浅底和状态色描边，
// 否则灰底。数字变化时逐位滚动（减少动效时交叉淡化）；出现/消失由调用方的 ui.Show 配 MotionAppear。
func CountBadge(count func() int, tone Tone, strong bool) ui.Element {
	b := ui.Text(func() string { return fmt.Sprintf("%d", count()) }).Style(
		s.FontSize(FontSizeMicro), s.LineHeight(1), s.FontWeight(WeightStrong), NumericText, DigitTrim,
		s.MinWidth(countBadgeSize), s.PaddingY(countBadgePadY), s.PaddingX(SpaceXSPlus), s.Radius(RadiusPill),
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
	// ui-polish-2：描边从中灰 Text3 换成带一点主色的浅色焦点细边（InputEdgeColor），不再读成深色框。
	SelectedAccent = s.Of(
		s.BorderColor(InputEdgeColor), s.Background(WashColor), s.Hover(s.Background(WashColor)),
		s.Checked(s.Background(WashColor), s.BorderColor(InputEdgeColor), s.TextColor(TextColor)),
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

// ---------- 设置卡片行 ----------

// SettingsCard 是 Windows 设置应用的一行：图标 + 标题/说明 + 右侧控件，最小高 64。
func SettingsCard(icon IconName, header, desc string, trailing func()) ui.Element {
	return ui.Row().Style(CardSurface, HRow, s.Gap(SpaceL), s.Padding(SpaceM, PadCardX), s.MinHeight(SettingsCardMinHeight)).Children(func() {
		if icon != "" {
			Icon(icon, IconLg, TextColor)
		}
		ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(Space2XS)).Children(func() {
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
		s.Direction(s.Horizontal), s.Align(s.Center), s.Gap(Space2XS), s.Padding(3),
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
				s.Direction(s.Vertical), s.Align(s.Center), s.Gap(SpaceXS), s.Padding(SpaceXSPlus, SpaceM, 0, SpaceM), s.Height(40),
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
					s.When(selected, s.FontWeight(WeightMedium)),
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
