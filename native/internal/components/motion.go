package components

import (
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// 动效令牌：目标是「用户无感知地更顺」——短（120–250 ms）、无回弹或极轻回弹、只动必要的属性。
//
// 全部走 MyGo 的 ui.Animate(*ui.Transition)：引擎在绘制帧里推进保留的轨道，不重跑绑定或组件，
// 只在轨道移动时请求帧；窗口不可见（最小化、被遮挡、另一桌面）时不画任何帧，回来后按挂钟时间续上。
// 减少动效（c.Preferences().ReduceMotion / tt.SetReduceMotion）下，Pose / Position / Size（含 Collapse）
// 立即到位，Colors / Opacity / Shadow 仍平滑过渡——即「原地淡入淡出」。本包不使用 OnFrame、Loop 或
// 自绘时钟动画，因此没有需要自己停帧的东西。
//
// 弹簧的 Duration 是周期（SwiftUI 语义）：无回弹弹簧约在 0.75×Duration 走完 95%。
// 下面每个弹簧都按「感知时长」（走完 95% 的时间）选周期。

// 感知时长。
const (
	DurationFast = 120 * time.Millisecond // 悬停颜色、按压
	DurationBase = 180 * time.Millisecond // 出现、状态切换颜色
	DurationSlow = 250 * time.Millisecond // 展开折叠、抽屉
	// DurationExit 是离场时长：离场比入场短，避免「拖尾」。
	DurationExit = 140 * time.Millisecond
)

// 弹簧曲线。
var (
	// SpringFast：悬停/按压的颜色与缩放，约 120 ms 到位，无回弹。
	SpringFast = ui.Animation{Spring: ui.SpringOptions{Duration: 160 * time.Millisecond}}
	// SpringBase：出现、徽标、状态切换，约 180 ms 到位，无回弹。
	SpringBase = ui.Animation{Spring: ui.SpringOptions{Duration: 240 * time.Millisecond}}
	// SpringSlow：展开折叠、抽屉滑入，约 250 ms 到位，极轻回弹（0.05，肉眼几乎不可见，只让收尾更柔）。
	SpringSlow = ui.Animation{Spring: ui.SpringOptions{Duration: 330 * time.Millisecond, Bounce: 0.05}}
)

// 按压缩放：按钮与徽标 0.97，列表行与卡片 0.98（大面积元素缩得更少）。
const (
	PressScale     = 0.97
	PressScaleRow  = 0.98
	AppearOffsetY  = 4  // 出现时自下而上的位移（DIP）
	DrawerOffsetX  = 24 // 抽屉滑入的位移（DIP）
	ChevronOpenDeg = 90 // Expander 箭头展开时的旋转角
)

// 过渡。每个 *ui.Transition 是包级单例：样式比较相同，挂载零开销。
var (
	// TrInteractive：按钮、列表行、徽标、导航项的悬停/按压——颜色、阴影、缩放。
	TrInteractive = &ui.Transition{Animation: SpringFast, Colors: true, Shadow: true, Pose: true}
	// TrStatus：状态切换的颜色过渡（胶囊底色、状态文字、InfoBar 底与描边）。
	TrStatus = &ui.Transition{Animation: ui.Animation{Duration: DurationBase, Ease: ui.EaseOut}, Colors: true}
	// TrAppear：出现/消失——淡入 + 4 DIP 上移；离场更短、只淡出。
	TrAppear = &ui.Transition{
		Animation: SpringBase, Colors: true, Opacity: true, Pose: true, Shadow: true,
		ExitDuration: DurationExit, ExitEase: ui.EaseIn,
	}
	// TrExpand：展开折叠——高度（Collapse）+ 不透明度弹簧。
	TrExpand = &ui.Transition{
		Animation: SpringSlow, Opacity: true, Size: true,
		ExitDuration: DurationExit, ExitEase: ui.EaseInOut,
	}
	// TrDrawer：抽屉——自右滑入 + 淡入。
	TrDrawer = &ui.Transition{
		Animation: SpringSlow, Opacity: true, Pose: true,
		ExitDuration: DurationExit + 20*time.Millisecond, ExitEase: ui.EaseIn,
	}
	// TrFade：遮罩、浮钮的纯淡入淡出。
	TrFade = &ui.Transition{
		Animation: ui.Animation{Duration: DurationBase, Ease: ui.EaseOut}, Opacity: true,
		ExitDuration: DurationExit,
	}
	// TrRotate：Expander 箭头旋转。
	TrRotate = &ui.Transition{Animation: SpringBase, Pose: true}
)

// 动效属性包：组件与视图直接叠加，不各自拼 Transition。
var (
	// MotionInteractive 给可点元素：悬停/按压的颜色与阴影过渡 + 按压缩放 0.97。
	MotionInteractive = s.Of(ui.Animate(TrInteractive), s.Pressed(s.Scale(PressScale)))
	// MotionRow 给列表行、导航项、可点卡片：同上，按压缩放 0.98。
	MotionRow = s.Of(ui.Animate(TrInteractive), s.Pressed(s.Scale(PressScaleRow)))
	// MotionAppear 给 ui.Show / ui.For 里出现与消失的块（提示条、InfoBar、徽标、浮钮）。
	MotionAppear = s.Of(
		ui.Animate(TrAppear),
		s.Enter(s.Opacity(0), s.Y(AppearOffsetY)),
		s.Exit(s.Opacity(0)),
	)
	// MotionExpand 给 Expander 的内容面板：高度收放 + 淡入淡出，推动下方内容。
	MotionExpand = s.Of(
		ui.Animate(TrExpand),
		s.Enter(s.Collapse(true), s.Opacity(0)),
		s.Exit(s.Collapse(true), s.Opacity(0)),
	)
	// MotionDrawer 给右侧抽屉面板。
	MotionDrawer = s.Of(
		ui.Animate(TrDrawer),
		s.Enter(s.Opacity(0), s.X(DrawerOffsetX)),
		s.Exit(s.Opacity(0), s.X(DrawerOffsetX)),
	)
	// MotionFade 给遮罩与浮钮。
	MotionFade = s.Of(ui.Animate(TrFade), s.Enter(s.Opacity(0)), s.Exit(s.Opacity(0)))
	// MotionStatus 给随状态换色的元素。
	MotionStatus = ui.Animate(TrStatus)
)
