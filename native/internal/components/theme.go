// Package components 提供 AgentFusion 原生界面的 Fluent 主题令牌、字体常量与 Win11 风格小件。
//
// 本包只依赖标准库与 MyGo（github.com/egoist/mygo v1.0.0-beta.18），
// 不 import internal/{host,client,state,protocol}，不做文件、网络与进程 I/O：
// 视图层只吃纯 Go 数据模型，外部实现从入口注入（DEV_CONVENTIONS §2.2）。
//
// 令牌的权威说明见 docs/DESIGN_TOKENS.md：视图代码只引用这里导出的颜色、间距、圆角、
// 字阶、阴影与动效令牌，不写 hex、不写散落的魔法数。
package components

import (
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// ---------- 间距（4 DIP 基准） ----------

// Space 是 4 DIP 间距基准；其余间距令牌都是它的整数倍。
const (
	Space    = 4
	SpaceXS  = 4
	SpaceS   = 8
	SpaceM   = 12
	SpaceL   = 16
	SpaceXL  = 20
	Space2XL = 24
	Space3XL = 32
	Space4XL = 40
)

// 半档间距：只用于行内紧排（图标与字、标题与说明、紧凑行左右内边距），不用于区块之间。
const (
	// Space2XS 是标题与说明、计数与名字之间的发丝间距。
	Space2XS = 2
	// SpaceXSPlus 是图标与文字、点与字的行内间距（= QuietGap）。
	SpaceXSPlus = 6
	// SpaceSPlus 是列表行、浅底块内的紧凑间距（= NavRowPadX）。
	SpaceSPlus = 10
)

// 卡片与面板的内边距：比 Win11 默认（12/16）略松，给中文正文留呼吸感。
const (
	PadCardY  = 16
	PadCardX  = 20
	PadPanelY = 16
	PadPanelX = 16
	PadPageY  = 20
	PadPageX  = 28
)

// ---------- 圆角 ----------

// 圆角令牌：整体比 Win11 默认（4/8）放大一档，读起来更圆润。
const (
	RadiusXs      = 4   // 指示条、细进度条两端、选中竖条
	RadiusSm      = 6   // 行内小件：工具行、列表行、标签
	RadiusControl = 8   // 按钮、输入框、选择器、InfoBar（也是 ui.Theme.Radius）
	RadiusCard    = 12  // 卡片、Expander、输入卡、内容 Layer 左上角
	RadiusOverlay = 16  // 弹层、对话框、抽屉
	RadiusPill    = 999 // 徽标、计数、分段控件、状态胶囊
)

// ---------- 尺寸 ----------

const (
	TitleBarHeight = 42 // 自绘工具栏，实际高度至少容纳系统窗口按钮
	ControlHeight  = 32 // 标准控件高度
	NavItemHeight  = 36 // 导航项最小高度
	// CaptionButtonsWidth 是 Windows 系统标题按钮（最小化/最大化/关闭）的保留宽度；
	// 真机以 ui.Context.TitleBar().Right 为准，这里只在读不到时兜底。
	CaptionButtonsWidth = 138
)

// 左栏与检查器的宽度，以及中栏的最小宽度：中栏不足 MinCenterWidth 时检查器改为抽屉。
const (
	SidebarWidth   = 232
	InspectorWidth = 300
	MinCenterWidth = 600
	// DrawerThreshold 是检查器从右栏改成抽屉的窗口宽度：
	// 左栏 + 中栏（含最小宽度）+ 检查器 + 两条 1 DIP 分隔线。
	DrawerThreshold = SidebarWidth + MinCenterWidth + InspectorWidth + 2
)

// ---------- 字阶（Win11 type ramp） ----------

const (
	FontSizeCaption   = 12
	FontSizeBody      = 14
	FontSizeBodyLarge = 18
	FontSizeSubtitle  = 20
	FontSizeTitle     = 28
	FontSizeMono      = 12
	FontSizeMonoSmall = 11
	// FontSizeReading 是 Markdown 正文的阅读字号（比界面正文大一号，长文更易读）。
	FontSizeReading = 15
	// FontSizeSmall 是比正文小一号的辅助字（工具条分段、卡片纸面正文）。
	FontSizeSmall = 13

	LineHeightCaption   = 16.0 / 12
	LineHeightBody      = 20.0 / 14
	LineHeightBodyLarge = 24.0 / 18
	LineHeightSubtitle  = 28.0 / 20
	LineHeightTitle     = 36.0 / 28
	LineHeightReading   = 1.7
	// LineHeightCompact / LineHeightSnug / LineHeightPaper 是多行说明、标题与纸面预览的行高。
	LineHeightCompact = 1.3
	LineHeightSnug    = 1.4
	LineHeightPaper   = 1.5
)

// ---------- 颜色 ----------

// MaskOpaqueColor 是遮罩渐变的「可见」端：遮罩只读 alpha，颜色本身不会显示（环境光的横竖淡出）。
var MaskOpaqueColor = s.Hex("#000000")

// 主色参照 Alma 的柔和蓝 #559CDC（用户决定，2026-12-30）。#559CDC 上白字只有 2.9:1，
// 所以浅色主按钮加深到 #3478B8（白字 4.6:1）；暗色用亮一档的 #6AAEEA 配深蓝黑字（7.4:1）。
const (
	accentLight = "#3478B8"
	accentDark  = "#6AAEEA"
)

// palette 是 Fluent 一套外观的色值：Fluent 2 / WinUI 3 Common Theme Resources 在 Mica 底上的
// 不透明近似。真机窗口底层是系统 Mica（WindowOptions.Vibrancy = VibrancyMica），Layer/Card
// 叠在上面；截图、Win10 与 Linux 回退时用这里的不透明色。
type palette struct {
	Mica, Layer, LayerAlt, Card, CardHover, CardPressed string
	ControlStroke, ControlStrokeStrong, CardStroke      string
	Divider, Subtle, SubtlePressed, ControlFill, Smoke  string
	CodeBg, CodeText, InlineCodeBg                      string
	Text, Text2, Text3                                  string
	AccentHover, AccentPressed, AccentOn, AccentText    string
	Amber, AmberSoft, AmberStroke                       string
	Teal, TealSoft, TealStroke                          string
	Green, GreenSoft, GreenStroke                       string
	Red, RedSoft, RedStroke                             string
	Neutral, NeutralSoft                                string
	Shadow1, Shadow2                                    string // 柔和阴影两层（近、远）
	Wash, NavSelected                                   string // 克制版：极浅分组底、左栏选中底（restraint.go）
	// 克制版状态小圆点（8 DIP，旁边总有灰字）：与 Alma 蓝同明度的低饱和一组，白/深底上都 ≥ 3:1。
	DotRunning, DotNeedsMe, DotReview, DotDone, DotFailed string
	// 光效（docs/product-update/04-light-polish.md §02）：环境光源与聚焦近/远光都自带叠加
	// 不透明度（hex 的 alpha 通道，按文档区间下限取值）；发送按钮是垂直渐变 + 箭头色；
	// Gloss 是按钮与产物卡顶缘的 1 DIP 细高光。
	Ambient, GlowNear, GlowFar    string
	SendTop, SendBottom, SendIcon string
	Gloss                         string
	// 发丝线（ui-polish-2）：对话里代码块、表格、输入盒、浮层提示的低对比细描边；
	// InputEdge 是鼠标聚焦输入盒时的描边（带一点主色，远低于键盘环的对比）。
	Hairline, InputEdge string
	// FailedText 是列表里「异常 / 失败」的状态文字（#BC6B6B 同色相加深到 4.5:1，ui-polish-2 第 2 轮默认）；
	// DangerEdge 是醒目危险按钮（紧急停止）的红描边。
	FailedText, DangerEdge string
}

var light = palette{
	Mica: "#F4F4F6", Layer: "#FFFFFF", LayerAlt: "#FFFFFF", Card: "#FFFFFF", CardHover: "#F6F6F8", CardPressed: "#EFEFF1",
	ControlStroke: "#E7E7EA", ControlStrokeStrong: "#CDCDD2", CardStroke: "#1C1C2812",
	Divider: "#ECECEF", Subtle: "#1C1C320A", SubtlePressed: "#1C1C3210", ControlFill: "#FFFFFF", Smoke: "#0000004D",
	CodeBg: "#F7F7F9", CodeText: "#2B2B30", InlineCodeBg: "#EBEBED",
	Text: "#1F1F22", Text2: "#545458", Text3: "#68686D",
	AccentHover: "#2D6FAD", AccentPressed: "#2A67A2", AccentOn: "#FFFFFF", AccentText: "#2A67A2",
	Amber: "#856344", AmberSoft: "#FAF6EF", AmberStroke: "#E8DFCF",
	Teal: "#496E75", TealSoft: "#EEF4F6", TealStroke: "#D3E1E5",
	Green: "#52715C", GreenSoft: "#EFF5F1", GreenStroke: "#D5E3D9",
	Red: "#985963", RedSoft: "#FAF0F1", RedStroke: "#EAD6D9",
	Neutral: "#8E8E93", NeutralSoft: "#F1F1F3",
	Shadow1: "#1C1C280A", Shadow2: "#1C1C280D",
	Wash: "#F1F1F3", NavSelected: "#E8E8EB",
	DotRunning: "#4587C8", DotNeedsMe: "#A27F48", DotReview: "#6B7F96", DotDone: "#618F70", DotFailed: "#BC6B6B",
	// 光效（04-light-polish §02 层次表）：环境光源 #82B8E8 @5%（区间 5–8% 下限）、
	// 聚焦近/远光 10% / 5%（强调色叠加）；发送按钮 #387FBE→#2D6CA8 配白箭头；
	// 顶部细高光 35% 白（#FFFFFFB8 更亮一档会压过渐变，先取下限）。
	Ambient: "#82B8E80D", GlowNear: "#3478B81A", GlowFar: "#3478B80D",
	SendTop: "#387FBE", SendBottom: "#2D6CA8", SendIcon: "#FFFFFF",
	Gloss:    "#FFFFFF59",
	Hairline: "#E6E6E9", InputEdge: "#C3D3E4",
	FailedText: "#A14949", DangerEdge: "#C98A8A",
}

var dark = palette{
	Mica: "#1C1C1F", Layer: "#242427", LayerAlt: "#242427", Card: "#2A2A2E", CardHover: "#303034", CardPressed: "#27272A",
	ControlStroke: "#3A3A3F", ControlStrokeStrong: "#4A4A50", CardStroke: "#FFFFFF14",
	Divider: "#323236", Subtle: "#FFFFFF0D", SubtlePressed: "#FFFFFF08", ControlFill: "#FFFFFF0F", Smoke: "#0000004D",
	CodeBg: "#2A2A2E", CodeText: "#DDDDE2", InlineCodeBg: "#FFFFFF14",
	Text: "#EDEDF0", Text2: "#B4B4BA", Text3: "#9A9AA0",
	AccentHover: "#7DB8EE", AccentPressed: "#5CA3E3", AccentOn: "#0E1A26", AccentText: "#7DB8EE",
	Amber: "#D9BE98", AmberSoft: "#3A3733", AmberStroke: "#5A5145",
	Teal: "#A5C9CF", TealSoft: "#2B383E", TealStroke: "#43585E",
	Green: "#AFCBB7", GreenSoft: "#2F3A37", GreenStroke: "#485C51",
	Red: "#E4ADB6", RedSoft: "#3F3238", RedStroke: "#644B54",
	Neutral: "#8E8E93", NeutralSoft: "#323236",
	Shadow1: "#00000033", Shadow2: "#00000052",
	Wash: "#2C2C30", NavSelected: "#323237",
	DotRunning: "#6AAEEA", DotNeedsMe: "#C9A774", DotReview: "#9DB0C6", DotDone: "#8DB89A", DotFailed: "#D68E8E",
	// 深色（04-light-polish §02）：压低大面积背景亮度、提亮局部边缘。环境光源 #568FCA @6%
	// （区间 6–10% 下限）、聚焦近/远光 13% / 7%；发送按钮 #84BFF1→#5CA3E3 配 #0E1A26 深箭头
	// （在渐变最弱端 #5CA3E3 上 ≥ 3:1，见 theme_test）；高光 25% 白。
	Ambient: "#568FCA0F", GlowNear: "#6AAEEA21", GlowFar: "#6AAEEA12",
	SendTop: "#84BFF1", SendBottom: "#5CA3E3", SendIcon: "#0E1A26",
	Gloss:    "#FFFFFF40",
	Hairline: "#333337", InputEdge: "#3D5168",
	FailedText: "#D68E8E", DangerEdge: "#8A5459",
}

// theme 把一套明色或暗色的色值装成 ui.Theme，供 ui.Context.SetThemes 整包覆盖。
func (p palette) theme(isDark bool) *ui.Theme {
	accent := accentLight
	if isDark {
		accent = accentDark
	}
	return &ui.Theme{
		Dark:              isDark,
		Background:        s.Hex(p.Mica),
		Surface:           s.Hex(p.Card),
		SurfaceHover:      s.Hex(p.CardHover),
		SurfacePressed:    s.Hex(p.CardPressed),
		Border:            s.Hex(p.ControlStroke),
		BorderStrong:      s.Hex(p.ControlStrokeStrong),
		Text:              s.Hex(p.Text),
		TextMuted:         s.Hex(p.Text2),
		Accent:            s.Hex(accent),
		AccentHover:       s.Hex(p.AccentHover),
		AccentPressed:     s.Hex(p.AccentPressed),
		AccentText:        s.Hex(p.AccentOn),
		Danger:            s.Hex(p.Red),
		Warning:           s.Hex(p.Amber),
		Success:           s.Hex(p.Green),
		Selection:         s.Hex(selectionTint).Alpha(0.26),
		Focus:             s.Hex(accent),
		FocusRingWidth:    2,
		FocusRingOffset:   1,
		Scrollbar:         s.Hex(p.Neutral),
		ScrollbarWidth:    6,
		Inverse:           s.Hex(p.Text),
		InverseText:       s.Hex(p.Mica),
		MenuHighlight:     s.Hex(p.Layer),
		MenuHighlightText: s.Hex(p.Text),
		Radius:            RadiusControl,
		FontSize:          FontSizeBody,
		Font:              FontUI,
		Spacing:           Space,
	}
}

// FluentLight 返回 Fluent 明色主题。
func FluentLight() *ui.Theme { return light.theme(false) }

// FluentDark 返回 Fluent 暗色主题。
func FluentDark() *ui.Theme { return dark.theme(true) }

// FluentThemes 返回 (light, dark) 一对，配合 ui.Context.SetThemes 使用。
func FluentThemes() (light, dark *ui.Theme) { return FluentLight(), FluentDark() }

// ThemeMode 是用户的明暗选择：跟随系统，或手动锁定明/暗。
type ThemeMode int

const (
	ThemeSystem ThemeMode = iota
	ThemeLight
	ThemeDark
)

// Themer 把 Fluent 主题装到一个窗口上，并按 ThemeMode 与系统偏好保持同步。
type Themer struct {
	mode   *ui.Signal[ThemeMode]
	follow bool
}

// ApplyFluent 在视图里调用一次，把 Fluent 双主题装到窗口上。
//
// follow 为真时，高对比与文字缩放跟随系统（Theme.WithPreferences，偏好变化实时生效）；
// 截图与视图测试传 false，保持截图可复现。返回的 Themer 用来手动切换明暗。
func ApplyFluent(c *ui.Context, follow bool) *Themer {
	t := &Themer{mode: ui.NewSignal(ThemeSystem), follow: follow}
	if c == nil {
		return t
	}
	c.SetTooltipStyle(TooltipLook)
	ui.Effect(func() {
		mode := t.mode.Get()
		l, d := FluentThemes()
		if follow {
			p := c.Preferences()
			// 保留系统无障碍设置，避免高饱和系统色覆盖应用配色。
			p.Accent = s.Color{}
			l, d = l.WithPreferences(p), d.WithPreferences(p)
		}
		switch mode {
		case ThemeLight:
			c.SetTheme(l)
		case ThemeDark:
			c.SetTheme(d)
		default:
			c.SetThemes(l, d)
		}
	})
	return t
}

// SetMode 切换明暗模式（ThemeSystem 恢复跟随系统）。
func (t *Themer) SetMode(m ThemeMode) {
	if t != nil {
		t.mode.Set(m)
	}
}

// SetDark 手动锁定为明色或暗色。
func (t *Themer) SetDark(isDark bool) {
	if isDark {
		t.SetMode(ThemeDark)
	} else {
		t.SetMode(ThemeLight)
	}
}

// Mode 返回当前模式（不跟踪）。
func (t *Themer) Mode() ThemeMode {
	if t == nil {
		return ThemeSystem
	}
	return t.mode.Peek()
}

// pair 生成在明暗主题下各自取值的自适应颜色对（绘制阶段解析，不产生绑定）。
func pair(f func(palette) string) s.Color { return s.LightDark(s.Hex(f(light)), s.Hex(f(dark))) }

// 语义色。内置令牌走 s.Palette（跟随 SetThemes），扩展令牌走 s.LightDark。
// 视图代码只用这些名字，不写 hex。
var (
	// 面
	MicaColor        = s.Palette.Background // 窗口底、标题栏、导航（真机为系统 Mica）
	LayerColor       = pair(func(p palette) string { return p.Layer })
	LayerAltColor    = pair(func(p palette) string { return p.LayerAlt })
	CardColor        = s.Palette.Surface
	CardHoverColor   = s.Palette.SurfaceHover
	CardPressedColor = s.Palette.SurfacePressed
	SmokeColor       = pair(func(p palette) string { return p.Smoke })

	// 线
	StrokeColor       = s.Palette.Border // 控件描边
	StrokeStrongColor = s.Palette.BorderStrong
	CardStrokeColor   = pair(func(p palette) string { return p.CardStroke }) // 卡片发丝描边（配合柔和阴影）
	DividerColor      = pair(func(p palette) string { return p.Divider })

	// 叠加
	SubtleColor        = pair(func(p palette) string { return p.Subtle }) // 悬停、选中、计数底
	SubtlePressedColor = pair(func(p palette) string { return p.SubtlePressed })
	ControlFillColor   = pair(func(p palette) string { return p.ControlFill })

	// 文字
	TextColor  = s.Palette.Text
	Text2Color = s.Palette.TextMuted
	Text3Color = pair(func(p palette) string { return p.Text3 })

	// 代码
	CodeBgColor       = pair(func(p palette) string { return p.CodeBg })
	CodeTextColor     = pair(func(p palette) string { return p.CodeText })
	InlineCodeBgColor = pair(func(p palette) string { return p.InlineCodeBg })

	// 强调色 = 运行中 + 主按钮
	AccentColor        = s.Palette.Accent
	AccentHoverColor   = s.Palette.AccentHover
	AccentPressedColor = s.Palette.AccentPressed
	OnAccentColor      = s.Palette.AccentText
	AccentSoftColor    = s.Palette.Accent.Alpha(0.09)
	// AccentTextColor 是浅底上的强调文字（链接、运行中状态文字、分段选中字）。用 Alma 蓝的深/浅一档，
	// 保证在强调色浅底上达到 4.5:1。
	AccentTextColor = pair(func(p palette) string { return p.AccentText })

	// 状态色（见 tone.go）
	AmberColor       = pair(func(p palette) string { return p.Amber })
	AmberSoftColor   = pair(func(p palette) string { return p.AmberSoft })
	AmberStrokeColor = pair(func(p palette) string { return p.AmberStroke })
	TealColor        = pair(func(p palette) string { return p.Teal })
	TealSoftColor    = pair(func(p palette) string { return p.TealSoft })
	TealStrokeColor  = pair(func(p palette) string { return p.TealStroke })
	GreenColor       = pair(func(p palette) string { return p.Green })
	GreenSoftColor   = pair(func(p palette) string { return p.GreenSoft })
	GreenStrokeColor = pair(func(p palette) string { return p.GreenStroke })
	RedColor         = pair(func(p palette) string { return p.Red })
	RedSoftColor     = pair(func(p palette) string { return p.RedSoft })
	RedStrokeColor   = pair(func(p palette) string { return p.RedStroke })
	NeutralColor     = pair(func(p palette) string { return p.Neutral })
	NeutralSoftColor = pair(func(p palette) string { return p.NeutralSoft })
	shadowNearColor  = pair(func(p palette) string { return p.Shadow1 })
	shadowFarColor   = pair(func(p palette) string { return p.Shadow2 })
)

// ---------- 光效与界面质感（docs/product-update/04-light-polish.md） ----------
//
// 层次表沿用 §1 的冷中性灰阶与 Alma 蓝主色，这里只补「光」：空白新对话页的环境光源、
// 当前输入框的聚焦近/远柔光、发送按钮的垂直渐变与箭头、按钮和产物卡顶缘的 1 DIP 细高光。
// 光源方向统一从上方略偏左照入（见 restraint.go 的 LightBiasX），边缘高光都落在顶缘。
// 所有叠加透明度都按文档区间的下限取值，真机截图后再调强度。

var (
	// AmbientLightColor 是空白新对话页的环境光源（仅此一处）：浅 #82B8E8 @5%、深 #568FCA @6%。
	AmbientLightColor = pair(func(p palette) string { return p.Ambient })
	// FocusGlowNearColor / FocusGlowFarColor 是当前输入框聚焦时叠加的近/远柔光色
	// （强调色 @浅 10%/5%、深 13%/7%）；几何（模糊与外扩）见 formkit.go。
	FocusGlowNearColor = pair(func(p palette) string { return p.GlowNear })
	FocusGlowFarColor  = pair(func(p palette) string { return p.GlowFar })
	// SendButtonTopColor / SendButtonBottomColor 是发送按钮渐变的两端（顶部略亮）。
	SendButtonTopColor    = pair(func(p palette) string { return p.SendTop })
	SendButtonBottomColor = pair(func(p palette) string { return p.SendBottom })
	// SendIconColor 是发送按钮上的箭头：浅色白、深色 #0E1A26（都只在深色档换）。
	SendIconColor = pair(func(p palette) string { return p.SendIcon })
	// GlossColor 是 1 DIP 顶部细高光（发送按钮、产物卡共用同一方向）。
	GlossColor = pair(func(p palette) string { return p.Gloss })
)

// 发送按钮的渐变：自上而下从 SendButtonTopColor 过渡到 SendButtonBottomColor。
// 渐变是包级单例（MyGo 按值比较样式，见 ui.Gradient 文档）。
var (
	SendGradient = ui.LinearGradient{
		From: SendButtonTopColor, To: SendButtonBottomColor, Angle: 180,
	}
	// SendGradientHover 是悬停档：两端各向白靠 7%，读作「可以按下」而不是换色。
	SendGradientHover = ui.LinearGradient{
		From:  SendButtonTopColor.Mix(s.Hex("#FFFFFF"), 0.07),
		To:    SendButtonBottomColor.Mix(s.Hex("#FFFFFF"), 0.07),
		Angle: 180,
	}
)

// ---------- 阴影（分层，代替生硬描边） ----------

// 阴影令牌：两层（近处清晰 + 远处柔和），颜色随明暗自适应。
var (
	// ShadowCard 是静止卡片。ui-restraint：静止卡片不再投影（分组靠留白与浅底），
	// 保留令牌名，只剩一层 0 模糊的透明阴影，免得各处改调用。
	ShadowCard = s.Shadow(s.BoxShadow{Color: s.Transparent})
	// ShadowCardHover 是可点卡片悬停：阴影加深一点，配合颜色过渡表达「可按」。
	ShadowCardHover = s.Shadow(
		s.BoxShadow{Y: 2, Blur: 4, Color: shadowNearColor},
		s.BoxShadow{Y: 6, Blur: 18, Color: shadowFarColor},
	)
	// ShadowFlyout 是浮层、弹出菜单、浮钮。
	ShadowFlyout = s.Shadow(
		s.BoxShadow{Y: 2, Blur: 6, Color: shadowNearColor},
		s.BoxShadow{Y: 8, Blur: 24, Color: shadowFarColor},
	)
	// ShadowDrawer 是右侧抽屉（阴影投向左侧）。
	ShadowDrawer = s.Shadow(
		s.BoxShadow{X: -2, Blur: 6, Color: shadowNearColor},
		s.BoxShadow{X: -10, Blur: 32, Color: shadowFarColor},
	)
	// ShadowDialog 是模态对话框。
	ShadowDialog = s.Shadow(
		s.BoxShadow{Y: 4, Blur: 12, Color: shadowNearColor},
		s.BoxShadow{Y: 24, Blur: 56, Color: shadowFarColor},
	)
)

// 常用属性包，多个组件共享，避免每处重复解码。
var (
	// HRow 是横向居中、间距 8 的一行。
	HRow = s.Of(s.Direction(s.Horizontal), s.Align(s.Center), s.Gap(SpaceS))
	// CardSurface 是对象卡片的面：Card 填充 + 发丝描边 + 圆角 12，静止不投影（ui-restraint）。
	CardSurface = s.Of(
		s.Background(CardColor),
		s.BorderWidth(1),
		s.BorderColor(CardStrokeColor),
		s.Radius(RadiusCard),
		ShadowCard,
	)
)
