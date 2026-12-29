// Package components 提供 AgentFusion 原生界面的 Paper 主题、字体常量与工作台复用的小件。
//
// 本包只依赖标准库与 MyGo（github.com/egoist/mygo v1.0.0-beta.18），
// 不 import internal/{host,client,state,protocol}，不做文件、网络与进程 I/O：
// 视图层只吃纯 Go 数据模型，外部实现从入口注入（DEV_CONVENTIONS §2.2）。
package components

import (
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// 4 DIP 间距基准与圆角（MYGO_SCREENS §1）。
const (
	Space    = 4 // 间距基准
	RadiusSm = 4 // 行内小件
	RadiusMd = 6 // 卡片、审批条、代码块
	RadiusLg = 8 // 输入区
)

// 左栏与检查器的宽度，以及中栏的最小宽度：中栏不足 MinCenter 时检查器改为抽屉。
const (
	SidebarWidth   = 232
	InspectorWidth = 300
	MinCenterWidth = 600
	// DrawerThreshold 是检查器从右栏改成抽屉的窗口宽度：
	// 左栏 + 中栏（含最小宽度）+ 检查器 + 两条 1 DIP 分隔线。
	DrawerThreshold = SidebarWidth + MinCenterWidth + InspectorWidth + 2
)

// palette 是 Paper 一套外观的色值。取自 docs/mygo-prototype/paper.json
// （由 docs/mygo-prototype/sync-design.mjs 从 web/refine.css 生成），
// 在这里以编译期常量固定：运行时不读 CSS，也不做主题推导。
type palette struct {
	Bg, Side, Surface, Surface2, Surface3       string
	Line, LineStrong                            string
	Text, Text2, Text3                          string
	Accent, AccentHover, AccentText, AccentSoft string
	Ink, InkHover, InkText                      string
	Green, GreenSoft                            string
	Amber, AmberSoft                            string
	Red, RedSoft                                string
	CodeBg, CodeText, InlineCodeBg              string
}

// light 是 Paper 明色：暖灰背景、白内容、墨色主操作。
var light = palette{
	Bg: "#f6f6f4", Side: "#f1f1ee", Surface: "#ffffff", Surface2: "#f5f5f2", Surface3: "#e9e9e5",
	Line: "#e4e3de", LineStrong: "#d2d1cb",
	Text: "#1b1b1a", Text2: "#4c4c4a", Text3: "#6e6e6a",
	Accent: "#c2410c", AccentHover: "#9a3412", AccentText: "#ffffff", AccentSoft: "#fbeee6",
	Ink: "#1d1d1f", InkHover: "#343437", InkText: "#ffffff",
	Green: "#2f7a4f", GreenSoft: "#e7f1ea",
	Amber: "#9c5a08", AmberSoft: "#f9f0dc",
	Red: "#b3261e", RedSoft: "#f9e8e5",
	CodeBg: "#f7f7f5", CodeText: "#232323", InlineCodeBg: "#1818160f",
}

// dark 是 Paper 暗色：同一套语义，底色反转。
var dark = palette{
	Bg: "#121211", Side: "#151514", Surface: "#1a1a19", Surface2: "#20201f", Surface3: "#2a2a28",
	Line: "#2a2a28", LineStrong: "#3b3b38",
	Text: "#ececea", Text2: "#b6b6b2", Text3: "#85857f",
	Accent: "#e28150", AccentHover: "#ee9666", AccentText: "#1a0e08", AccentSoft: "#e2815021",
	Ink: "#ececea", InkHover: "#ffffff", InkText: "#131312",
	Green: "#6fcf97", GreenSoft: "#6fcf9721",
	Amber: "#ecb35a", AmberSoft: "#ecb35a21",
	Red: "#f08a80", RedSoft: "#f08a8024",
	CodeBg: "#0f0f0e", CodeText: "#e3e3df", InlineCodeBg: "#f4f4f017",
}

// theme 把一套明色或暗色的色值装成 ui.Theme，供 ui.Context.SetThemes 整包覆盖。
func (p palette) theme(isDark bool) *ui.Theme {
	return &ui.Theme{
		Dark:            isDark,
		Background:      s.Hex(p.Bg),
		Surface:         s.Hex(p.Surface),
		SurfaceHover:    s.Hex(p.Surface2),
		SurfacePressed:  s.Hex(p.Surface3),
		Border:          s.Hex(p.Line),
		BorderStrong:    s.Hex(p.LineStrong),
		Text:            s.Hex(p.Text),
		TextMuted:       s.Hex(p.Text3),
		Accent:          s.Hex(p.Accent),
		AccentHover:     s.Hex(p.AccentHover),
		AccentPressed:   s.Hex(p.AccentHover),
		AccentText:      s.Hex(p.AccentText),
		Danger:          s.Hex(p.Red),
		Warning:         s.Hex(p.Amber),
		Success:         s.Hex(p.Green),
		Selection:       s.Hex(p.Accent).Alpha(0.22),
		Focus:           s.Hex(p.Accent),
		Scrollbar:       s.Hex(p.Text3),
		ScrollbarWidth:  6,
		Inverse:         s.Hex(p.Ink),
		InverseText:     s.Hex(p.InkText),
		Radius:          RadiusMd,
		FontSize:        14,
		Font:            FontUI,
		Spacing:         Space,
		FocusRingWidth:  2,
		FocusRingOffset: 1,
	}
}

// PaperLight 返回 Paper 明色主题。
func PaperLight() *ui.Theme { return light.theme(false) }

// PaperDark 返回 Paper 暗色主题。
func PaperDark() *ui.Theme { return dark.theme(true) }

// PaperThemes 返回 (light, dark) 一对，配合 ui.Context.SetThemes 使用。
func PaperThemes() (light, dark *ui.Theme) { return PaperLight(), PaperDark() }

// ApplyPaper 把 Paper 双主题装到窗口上：窗口跟随系统的明暗设置。
// 由入口在创建窗口前（或视图第一次运行时）调用一次；视图本身不读 CSS。
func ApplyPaper(c *ui.Context) {
	if c == nil {
		return
	}
	l, d := PaperThemes()
	c.SetThemes(l, d)
}

// pair 生成在明暗主题下各自取值的自适应颜色对（绘制阶段解析，不产生绑定）。
func pair(l, d string) s.Color { return s.LightDark(s.Hex(l), s.Hex(d)) }

// 组件层共享的自适应颜色。色值来自 paper.json，语义见 MYGO_SCREENS §1：
// 暖灰背景、白色内容、墨色主操作，橙=等待/运行，绿=交付，红=错误。
var (
	BgColor         = pair(light.Bg, dark.Bg)
	SideColor       = pair(light.Side, dark.Side)
	SurfaceColor    = pair(light.Surface, dark.Surface)
	Surface2Color   = pair(light.Surface2, dark.Surface2)
	Surface3Color   = pair(light.Surface3, dark.Surface3)
	LineColor       = pair(light.Line, dark.Line)
	LineStrongColor = pair(light.LineStrong, dark.LineStrong)
	TextColor       = pair(light.Text, dark.Text)
	Text2Color      = pair(light.Text2, dark.Text2)
	Text3Color      = pair(light.Text3, dark.Text3)
	AccentColor     = pair(light.Accent, dark.Accent)
	AccentSoftColor = pair(light.AccentSoft, dark.AccentSoft)
	AccentTextColor = pair(light.AccentText, dark.AccentText)
	InkColor        = pair(light.Ink, dark.Ink)
	InkHoverColor   = pair(light.InkHover, dark.InkHover)
	InkTextColor    = pair(light.InkText, dark.InkText)
	GreenColor      = pair(light.Green, dark.Green)
	GreenSoftColor  = pair(light.GreenSoft, dark.GreenSoft)
	AmberColor      = pair(light.Amber, dark.Amber)
	AmberSoftColor  = pair(light.AmberSoft, dark.AmberSoft)
	RedColor        = pair(light.Red, dark.Red)
	RedSoftColor    = pair(light.RedSoft, dark.RedSoft)
	CodeBgColor     = pair(light.CodeBg, dark.CodeBg)
	CodeTextColor   = pair(light.CodeText, dark.CodeText)
	// HoverColor 是行悬停的叠加底色，PressedColor 是按下与选中的底色。
	HoverColor   = pair("#1818160b", "#f4f4f00e")
	PressedColor = pair("#18181613", "#f4f4f017")
)

// 常用属性包，多个组件共享，避免每处重复解码。
var (
	// HRow 是横向居中、间距 8 的一行。
	HRow = s.Of(s.Direction(s.Horizontal), s.Align(s.Center), s.Gap(8))
	// Frame 是 1 DIP 描边的白色卡片。
	Frame = s.Of(
		s.BorderWidth(1),
		s.BorderColor(LineColor),
		s.Radius(RadiusMd),
		s.Background(SurfaceColor),
	)
	// Sidebar = s.Of(...) 风格的常用片段。
	SidePanel = s.Of(
		s.Width(SidebarWidth),
		s.Shrink(0),
		s.Background(SideColor),
		s.Padding(16, 12),
		s.Gap(12),
	)
)
