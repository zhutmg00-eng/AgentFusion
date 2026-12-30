package components

import (
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// 表单小件的共享令牌（PR11 从 views/form_tokens.go 上移：会话输入区、设置弹窗、新任务页都在用）。
// theme.go / tone.go / motion.go 保持冻结，新增令牌集中在本文件，说明见 docs/DESIGN_TOKENS.md §表单。
// 输入盒的聚焦规格（04-light-polish §02）也在这里：近/远两层柔光的几何与 2 DIP 键盘焦点环。

// 内边距与间距：4 基准上的半档组合，命名后视图不再写 SpaceS+2 一类拼接。
const (
	// PadRowY / PadRowX 是紧凑行（资料胶囊、模型行）的内边距。
	PadRowY = SpaceXS
	PadRowX = SpaceS + SpaceXS/2
	// PadOptionY / PadOptionX 是可选卡片（任务方式、审批模式）的内边距。
	PadOptionY = SpaceM
	PadOptionX = SpaceM + SpaceXS/2
	// GapTight 是标题与说明之间的紧凑间距。
	GapTight = SpaceXS / 2
)

// 输入盒聚焦光效（04-light-polish §02）：16 DIP 圆角、1 DIP 描边在 InputSurface；
// 聚焦时叠加两层柔光，近层界定焦点、远层融入背景。鼠标离开但焦点仍在时保持
// （光效挂在 FocusWithin，不挂 Hover）；键盘焦点另有 2 DIP 实线环，光晕仅作辅助。
const (
	// FocusGlowNearBlur / FocusGlowNearSpread 是近层柔光：模糊 8 DIP、外扩 1 DIP。
	FocusGlowNearBlur = 8
	// FocusGlowNearSpread 是近层柔光的外扩（DIP）。
	FocusGlowNearSpread = 1
	// FocusGlowFarBlur / FocusGlowFarSpread 是远层柔光：模糊 28 DIP、外扩 2 DIP。
	FocusGlowFarBlur = 28
	// FocusGlowFarSpread 是远层柔光的外扩（DIP）。
	FocusGlowFarSpread = 2
	// FocusRingWidth 是键盘焦点的实线环宽度（DIP），与 theme.FocusRingWidth 同值：
	// 内置可聚焦控件（按钮、分段）的引擎环、输入盒的 InputFocusRing 都用这一档。
	FocusRingWidth = 2
)

var (
	// TrFocusHalo 是输入卡聚焦过渡：描边颜色与近/远柔光在 180 ms（DurationFocus，区间
	// 180–220 下限）内同步出现；失焦同样过渡回中性描边，不来回闪动。
	TrFocusHalo = &ui.Transition{
		Animation: ui.Animation{Duration: DurationFocus, Ease: ui.EaseOut},
		Colors:    true, Shadow: true,
	}
	// TrOption 是可选卡片：悬停/按压与选中时的颜色、阴影、缩放（SpringBase，比按压略慢，读作「选中」而非「按下」）。
	TrOption = &ui.Transition{Animation: SpringBase, Colors: true, Shadow: true, Pose: true}

	// inputGlowNear 是聚焦近层柔光（8/1）。
	inputGlowNear = s.Shadow(s.BoxShadow{Blur: FocusGlowNearBlur, Spread: FocusGlowNearSpread, Color: FocusGlowNearColor})
	// inputGlowFar 是聚焦远层柔光（28/2）。
	inputGlowFar = s.Shadow(s.BoxShadow{Blur: FocusGlowFarBlur, Spread: FocusGlowFarSpread, Color: FocusGlowFarColor})
	// inputGlowBoth 是近 + 远两层一起（全效档）。
	inputGlowBoth = s.Shadow(
		s.BoxShadow{Blur: FocusGlowNearBlur, Spread: FocusGlowNearSpread, Color: FocusGlowNearColor},
		s.BoxShadow{Blur: FocusGlowFarBlur, Spread: FocusGlowFarSpread, Color: FocusGlowFarColor},
	)
	// keyboardRing 是键盘焦点的 2 DIP 实线环：0 模糊、外扩 2 DIP 的硬边强调色阴影，
	// 不占布局（描边宽度不变、内容不动）。
	keyboardRing = s.Shadow(s.BoxShadow{Spread: FocusRingWidth, Color: AccentColor})

	// FocusHalo 是输入盒聚焦时的外观：描边加深一档 + 近层柔光（远层与降级开关见 InputSurface）。
	FocusHalo = s.Of(s.BorderColor(StrokeStrongColor), inputGlowNear)
)

// InputFocusRing 给输入盒接上键盘焦点的 2 DIP 实线环：仅当 ta 的焦点来自键盘（Tab/读屏）
// 时在输入盒外缘画环；点击聚焦只有描边加深与柔光。必须在 ta 创建之后加到装它的盒上：
//
//	var ta *ui.TextAreaElement
//	box := ui.Column().Style(components.InputSurface, …).Children(func() { ta = ui.TextArea(…) … })
//	box.Style(components.InputFocusRing(ta))
//
// 内部的 Effect 先建立 ta 的焦点信号（首次读到时才创建，引擎在焦点移动时唤醒它的读者），
// 保证下面的 When 在焦点初次到达时就会被重估。高对比模式下环仍在（可辨认的聚焦边界），柔光才关闭。
func InputFocusRing(ta *ui.TextAreaElement) s.Attr {
	if ta != nil {
		ui.Effect(func() { ta.FocusVisible() })
	}
	return s.When(func() bool { return ta != nil && ta.FocusVisible() }, keyboardRing)
}
