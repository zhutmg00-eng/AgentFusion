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
	// DurationTextFade / DurationTextCatchUp 是流式正文逐字淡入与追赶的时长（Markdown 自带，§6.4）。
	DurationTextFade    = 150 * time.Millisecond
	DurationTextCatchUp = 90 * time.Millisecond
)

// 光效与质感（docs/product-update/04-light-polish.md §03）的动作时长：全部按文档区间下限
// 制作第一版，行为与结束条件在该文档里有逐条说明——动效只解释状态变化，静止时不请求帧。
const (
	// DurationFocus 输入框聚焦（180–220 ms）：描边与柔光同步出现，失焦回中性描边，禁止来回闪动。
	DurationFocus = 180 * time.Millisecond
	// DurationPress 发送按钮按压（90–130 ms）：按下缩至 0.97，释放还原；尺寸变化不引起重排。
	DurationPress = 90 * time.Millisecond
	// DurationWorkState 开始或结束工作（150–180 ms）：只在状态切换时改变运行光亮度；
	// 完成、失败和停止立即取消运行光（TrWorkState 的负 ExitDuration）。
	DurationWorkState = 150 * time.Millisecond
	// DurationArtifact 展示新产物（180–220 ms）：首次出现时淡入并上移 4 DIP；
	// 历史回放、滚动复用时不重播（由视图按产物 ID 只在首次出现时挂 Enter）。
	DurationArtifact = 180 * time.Millisecond
	// DurationPreview 打开预览（220–280 ms）：右栏短距离滑入并淡入；关闭后焦点回到来源卡片。
	DurationPreview = 220 * time.Millisecond
)

// 弹簧曲线。
var (
	// SpringFast：悬停/按压的颜色与缩放，约 120 ms 到位，无回弹。
	SpringFast = ui.Animation{Spring: ui.SpringOptions{Duration: 160 * time.Millisecond}}
	// SpringBase：出现、徽标、状态切换，约 180 ms 到位，无回弹。
	SpringBase = ui.Animation{Spring: ui.SpringOptions{Duration: 240 * time.Millisecond}}
	// SpringSlow：展开折叠、抽屉滑入，约 250 ms 到位，极轻回弹（0.05，肉眼几乎不可见，只让收尾更柔）。
	SpringSlow = ui.Animation{Spring: ui.SpringOptions{Duration: 330 * time.Millisecond, Bounce: 0.05}}
	// SpringPress：发送按钮按压（周期 120 ms ≈ 感知 90 ms，区间 90–130 下限），无回弹。
	SpringPress = ui.Animation{Spring: ui.SpringOptions{Duration: 120 * time.Millisecond}}
	// SpringPreview：打开预览的滑入（周期 300 ms ≈ 感知 225 ms，区间 220–280 内），无回弹。
	SpringPreview = ui.Animation{Spring: ui.SpringOptions{Duration: 300 * time.Millisecond}}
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
	// TrPress：发送按钮按压（≈90 ms）：颜色、阴影与缩放一起过渡；按下缩到 0.97、阴影变浅。
	TrPress = &ui.Transition{Animation: SpringPress, Colors: true, Shadow: true, Pose: true}
	// TrWorkState：开始/结束工作（150 ms）：只在状态切换时改变运行光亮度。负 ExitDuration
	// 让完成、失败和停止立即取消运行光，不留蓝色残影。
	TrWorkState = &ui.Transition{
		Animation: ui.Animation{Duration: DurationWorkState, Ease: ui.EaseOut},
		Opacity:   true, ExitDuration: -1,
	}
	// TrArtifact：新产物首次出现（180 ms）：淡入 + 上移 4 DIP；离场 140 ms 只淡出。
	// 历史回放、滚动复用不重播——视图用 ui.Show 按产物 ID 只在首次出现时挂 Enter。
	TrArtifact = &ui.Transition{
		Animation: ui.Animation{Duration: DurationArtifact, Ease: ui.EaseOut},
		Opacity:   true, Pose: true,
		ExitDuration: DurationExit, ExitEase: ui.EaseIn,
	}
	// TrPreview：打开预览（≈220 ms）：右栏短距离滑入并淡入；关闭 160 ms。
	TrPreview = &ui.Transition{
		Animation: SpringPreview, Opacity: true, Pose: true,
		ExitDuration: 160 * time.Millisecond, ExitEase: ui.EaseIn,
	}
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
	// MotionPress 给发送按钮：按压的颜色、阴影与缩放（≈90 ms，按下缩到 0.97）。
	MotionPress = s.Of(ui.Animate(TrPress), s.Pressed(s.Scale(PressScale)))
	// MotionWorkState 给运行光（状态点柔光）：开始工作 150 ms 淡入，完成/失败/停止立即消失。
	// 长时间运行不循环动画，静止后就是一颗静态状态点（保留状态文字）。
	MotionWorkState = s.Of(ui.Animate(TrWorkState), s.Enter(s.Opacity(0)))
	// MotionArtifact 给首次出现的新产物卡：淡入 + 上移 4 DIP（180 ms），离场只淡出。
	// 与 MotionAppear 同规格；单独命名以固定「新产物」的验收口径——历史回放、滚动复用
	// 不重播，由视图按产物 ID 只在首次出现时挂 Enter（ui.Show(首次, …)）。
	MotionArtifact = MotionAppear
	// MotionPreview 给预览右栏：自右短距离滑入并淡入（≈220 ms），关闭 160 ms 只淡出。
	// 关闭后焦点回到来源卡片由视图接线。
	MotionPreview = s.Of(
		ui.Animate(TrPreview),
		s.Enter(s.Opacity(0), s.X(DrawerOffsetX)),
		s.Exit(s.Opacity(0)),
	)
)
