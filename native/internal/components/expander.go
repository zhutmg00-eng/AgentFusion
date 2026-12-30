package components

import (
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// Chevron 是随 open 旋转的展开箭头：折叠向右、展开向下，旋转 90° 用弹簧过渡（减少动效时直接到位）。
// 形状本身（方向）就能区分两种状态，不依赖颜色。
func Chevron(open *ui.Signal[bool]) ui.Element {
	return Icon(IconChevR, IconSm, Text2Color).Style(
		ui.Animate(TrRotate),
		s.Rotate(func() float32 {
			if open.Get() {
				return ChevronOpenDeg
			}
			return 0
		}),
	)
}

var (
	expanderCard = s.Of(
		CardSurface, s.Gap(0), s.MinWidth(0), s.Shrink(0), s.Overflow(s.Clip),
	)
	expanderCardTrigger = s.Of(
		s.Direction(s.Horizontal), s.Align(s.Center), s.Justify(s.Start), s.Gap(SpaceM),
		s.MinHeight(48), s.Padding(SpaceM, PadCardX-4, SpaceM, PadCardX), s.Width(s.Fill),
		s.Background(s.Transparent), s.BorderWidth(0), s.Radius(0), s.Cursor(s.CursorPointer),
		ui.Animate(TrInteractive),
		s.Hover(s.Background(SubtleColor)),
		s.Pressed(s.Background(SubtlePressedColor)),
	)
	expanderCardPanel = s.Of(
		s.Padding(SpaceM, PadCardX, PadCardY, PadCardX), s.Gap(SpaceS), s.MinWidth(0),
		s.BorderWidth(1, 0, 0, 0), s.BorderColor(DividerColor),
		MotionExpand,
	)
	inlineTrigger = s.Of(
		s.Direction(s.Horizontal), s.Align(s.Center), s.Gap(SpaceS),
		s.Padding(SpaceXSPlus, SpaceSPlus), s.Radius(RadiusSm), s.AlignSelf(s.Start), s.Shrink(0), s.MinWidth(0),
		s.Background(s.Transparent), s.BorderWidth(0), s.Cursor(s.CursorPointer),
		ui.Animate(TrInteractive),
		s.Hover(s.Background(SubtleColor)),
		s.Pressed(s.Background(SubtlePressedColor), s.Scale(PressScaleRow)),
	)
	inlinePanel = s.Of(
		s.Padding(SpaceSPlus, SpaceM+2), s.Gap(SpaceXS), s.Background(SubtleColor), s.Radius(RadiusSm),
		s.MinWidth(0), s.MarginLeft(SpaceSPlus),
		MotionExpand,
	)
)

// Expander 是 Win11 Expander：卡片面、整行触发器（chevron + 标题 + header 摘要），
// 内容面板在展开时创建、折叠时移除，高度与不透明度用弹簧收放并推动下方内容。
//
//   - label 是触发器的可访问名（读屏读作展开控件，可读展开/折叠状态），也是显示的标题；
//   - header 在标题右侧画一行摘要（状态、耗时；用绑定给值），可为 nil；
//   - body 只在展开时创建，折叠时移除，不给虚拟列表行增加常驻节点。
//
// 展开状态由调用方的 *ui.Signal[bool] 持有（切换会话后折叠状态保留）。
func Expander(open *ui.Signal[bool], label string, header func(), body func()) ui.Element {
	return ui.Column().Style(expanderCard).Children(func() {
		parts := ui.CollapsibleBase(open)
		parts.Trigger.Label(label).Style(expanderCardTrigger).Children(func() {
			ui.Text(label).Style(styleBody, s.Grow(1), s.MinWidth(0), s.SingleLine(true))
			if header != nil {
				header()
			}
			Chevron(open)
		})
		parts.Panel(func(panel ui.Element) {
			panel.Style(expanderCardPanel)
			body()
		})
	})
}

// InlineExpander 是时间轴里的轻量折叠行（工具调用、子代理、思考）：Subtle 触发器 + 浅底内容面板，
// 动效与 Expander 相同。参数语义同 Expander。
func InlineExpander(open *ui.Signal[bool], label string, header func(), body func()) ui.Element {
	return ui.Column().Style(s.Gap(SpaceXS), s.MinWidth(0)).Children(func() {
		parts := ui.CollapsibleBase(open)
		parts.Trigger.Label(label).Style(inlineTrigger).Children(func() {
			Chevron(open)
			ui.Text(label).Style(styleBody, s.TextColor(Text2Color), s.FontWeight(s.Semibold), s.SingleLine(true), s.MinWidth(0))
			if header != nil {
				header()
			}
		})
		parts.Panel(func(panel ui.Element) {
			panel.Style(inlinePanel)
			body()
		})
	})
}
