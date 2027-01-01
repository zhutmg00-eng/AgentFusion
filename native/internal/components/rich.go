package components

// 丰富化小件（ui-rich，2027-01）：参照 Alma 桌面端补上的信息层次——
// 左栏顶部的分段切换、回合耗时分隔线、提问卡的编号选项与分页点。
// 规律与取舍见 docs/UI_RESTRAINT.md §10。都只用已有颜色 / 字阶 / 圆角令牌，静止不请求帧。

import (
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

const (
	// OptionIndexBox 是提问卡选项前的数字方块边长。
	OptionIndexBox = 20
	// OptionRowMinHeight 是提问卡一条选项的最小高度。
	OptionRowMinHeight = 40
	// PageDotSize / PageDotActiveWidth 是分页点的直径与当前页的胶囊宽。
	PageDotSize        = 6
	PageDotActiveWidth = 16
	// PillTabHeight 是左栏分段切换一项的高度。
	PillTabHeight = 26
	// SidebarRowLimit 是左栏一个分组默认显示的行数，其余收进「显示全部」。
	SidebarRowLimit = 5
)

// PillTabs 是左栏顶部的文字分段切换（Alma「收件箱 / Alma / Herdr」的做法）：无外框，
// 选中项是选中行同色的浅灰圆角底 + 中粗字，未选中是次要灰字。键盘与读屏来自 SegmentedBase（单选组）。
func PillTabs(sel *ui.Signal[int], label string, options ...string) ui.Element {
	parts := ui.SegmentedBase(sel)
	parts.Group.Label(label).Style(
		s.Direction(s.Horizontal), s.Align(s.Center), s.Gap(Space2XS), s.Shrink(0),
	).Children(func() {
		for i, opt := range options {
			selected := func() bool { return sel.Get() == i }
			parts.Segment().Label(opt).Style(
				s.Direction(s.Horizontal), s.Align(s.Center), s.Justify(s.Center),
				s.Height(PillTabHeight), s.PaddingX(SpaceSPlus), s.Radius(RadiusSm), s.Cursor(s.CursorPointer),
				s.Background(s.Transparent), s.BorderWidth(0),
				ui.Animate(TrInteractive),
				s.Hover(s.Background(SubtleColor)),
				s.When(selected, s.Background(NavSelectedColor), s.Hover(s.Background(NavSelectedColor))),
			).Children(func() {
				ui.Text(opt).Style(BodyPlainText, s.NoWrap(true), MotionStatus,
					s.TextColor(func() s.Color {
						if selected() {
							return TextColor
						}
						return Text2Color
					}),
					s.When(selected, s.FontWeight(WeightMedium)),
				)
			})
		}
	})
	return parts.Group
}

// DurationDivider 是回合里「过程」与「结论」之间的一条发丝线，中间一行灰字（「耗时 5 分 49 秒」）。
func DurationDivider(label string) ui.Element {
	return ui.Row().Label(label).Style(HRow, s.Gap(SpaceM), s.Width(s.Fill), s.MinWidth(0), s.PaddingY(SpaceXS)).Children(func() {
		ui.Box().Style(s.Height(1), s.Grow(1), s.Basis(0), s.Background(HairlineColor))
		ui.Text(label).Unselectable().Style(MetaText, NumericText, s.NoWrap(true), s.Shrink(0))
		ui.Box().Style(s.Height(1), s.Grow(1), s.Basis(0), s.Background(HairlineColor))
	})
}

// OptionRow 是提问卡的一条候选项：左侧数字方块 + 选项文字，整行是按钮。
// 静止是发丝线框；悬停 / 键盘焦点时边框换正文色、数字方块反白（参考图里「选中有深色描边」）。
func OptionRow(index int, text string, accessName string, onClick func()) ui.Element {
	return ui.Button("").Label(accessName).Tooltip(text).OnClick(onClick).Style(
		s.Direction(s.Horizontal), s.Align(s.Center), s.Justify(s.Start), s.Gap(SpaceSPlus),
		s.Width(s.Fill), s.MinWidth(0), s.MinHeight(OptionRowMinHeight), s.Padding(SpaceXSPlus, SpaceM),
		s.Radius(RadiusControl), s.Background(LayerColor), s.BorderWidth(1), s.BorderColor(HairlineColor),
		s.Cursor(s.CursorPointer), ui.Animate(TrInteractive),
		s.Hover(s.BorderColor(TextColor)),
		s.Focused(s.BorderColor(TextColor)),
		s.Pressed(s.Background(SubtleColor)),
	).Children(func() {
		ui.Box().Style(
			s.Width(OptionIndexBox), s.Height(OptionIndexBox), s.Shrink(0), s.Radius(RadiusXs),
			s.Align(s.Center), s.Justify(s.Center),
			s.BorderWidth(1), s.BorderColor(HairlineColor), s.Background(s.Transparent),
		).Children(func() {
			ui.Text(itoa(index)).Unselectable().Style(MicroText, NumericText, s.TextColor(Text2Color))
		})
		ui.Text(text).Style(BodyPlainText, s.Grow(1), s.MinWidth(0))
	})
}

// PageDots 是分页点：当前页是一段短胶囊，其余是小圆点（纯装饰，页码文字由调用方给出）。
func PageDots(n func() int, cur func() int) ui.Element {
	return ui.Row().Style(HRow, s.Gap(SpaceXS), s.Shrink(0)).Unselectable().Children(func() {
		ui.Dynamic(func() {
			total := n()
			for i := 0; i < total; i++ {
				active := func() bool { return cur() == i }
				ui.Box().Style(
					s.Height(PageDotSize), s.Radius(RadiusPill), ui.Animate(TrInteractive),
					s.Width(func() s.Length {
						if active() {
							return s.Px(PageDotActiveWidth)
						}
						return s.Px(PageDotSize)
					}),
					s.Background(func() s.Color {
						if active() {
							return Text2Color
						}
						return StrokeStrongColor
					}),
				)
			}
		})
	})
}

// itoa 是小整数转字符串（选项序号、计数），避免 components 依赖 strconv 的格式化习惯不一。
func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var b [20]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		b[i] = '-'
	}
	return string(b[i:])
}
