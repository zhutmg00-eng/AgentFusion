package components

import (
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// 时间轴 / 步进条 / 车道 / 审批翻页的新增令牌（lane-timeline：PR5–PR8）。
// theme.go / tone.go / motion.go 冻结，新增令牌集中放在这里，说明见 docs/DESIGN_TOKENS.md 的补充段（合并时补）。

// 时间轴网格：耗时列 | 轨道列 | 内容。
const (
	// RailTimeW 是左侧耗时列宽（DIP）：步骤耗时右对齐、等宽数字。
	RailTimeW = 60
	// RailGutterW 是轨道列宽：竖线 + 节点。
	RailGutterW = 28
	// RailLine 是轨道竖线与连接线的线宽。
	RailLine = 2
	// RailNode 是轨道上步骤节点的直径（状态形状）。
	RailNode = GlyphSm
	// RailNodeTop 是节点圆心距行顶的距离（与 32 DIP 行的文字中线对齐）。
	RailNodeTop = 16
	// RailPhaseSquare 是阶段头上的圆角编号方块边长。
	RailPhaseSquare = 20
	// RailContentPad 是内容列与轨道之间的间距。
	RailContentPad = SpaceS
	// RailRowGap 是时间轴行与行之间的垂直间距（由行自己的底边距给出，轨道线不断）。
	RailRowGap = SpaceS + 2
	// RailStepH 是步骤行（可点工具/思考行）的最小高度。
	RailStepH = ControlHeight
	// RailBarW 是结论卡左缘、车道卡顶缘的状态色条粗细。
	RailBarW = 3
)

// 步进条。
const (
	// StepperHeight 是任务头下单行步进条的高度。
	StepperHeight = 40
	// StepperNode 是步进条节点（含当前阶段的浅底光晕）的边长。
	StepperNode = 22
	// StepperGlyph 是节点内的状态形状边长。
	StepperGlyph = GlyphLg
	// StepperConnectorMin 是两个节点之间连接线的最短长度。
	StepperConnectorMin = SpaceS
)

// 并行车道。
const (
	// LaneForkH 是分叉 / 汇合两段贝塞尔线的高度。
	LaneForkH = 28
	// LaneGap 是车道卡之间的间距。
	LaneGap = SpaceS + 2
	// LaneMax 是同时展开成车道的上限；超出时前 LaneMax-1 条成车道，其余进「+N」卡。
	LaneMax = 3
	// LaneLineW / LaneLineThinW 是车道分支线与「+N」细线束的线宽。
	LaneLineW     = 2
	LaneLineThinW = 1.4
	// LaneBundleStep 是「+N」细线束里相邻细线的间距。
	LaneBundleStep = 5
	// LaneDash / LaneDashGap 是未返回分支与主干等待段的虚线节奏。
	LaneDash    = 4
	LaneDashGap = 3
	// LaneCardMinW 是主行与展开网格的换列基准，三列含间距共 536 DIP。
	LaneCardMinW = 172
	// LaneJoinDot 是分叉点圆点半径。
	LaneJoinDot = 3.5
)

var (
	// trApprovalPage：审批翻页——新请求自右淡入，旧请求淡出并收起高度。
	trApprovalPage = &ui.Transition{
		Animation: SpringBase, Opacity: true, Pose: true, Size: true,
		ExitDuration: DurationExit, ExitEase: ui.EaseIn,
	}
	// MotionApprovalPage 给审批 InfoBar 里按请求 ID 定键的一页。
	MotionApprovalPage = s.Of(
		ui.Animate(trApprovalPage),
		s.Enter(s.Opacity(0), s.X(SpaceS)),
		s.Exit(s.Opacity(0), s.Collapse(true)),
	)

	// trHalo：步进条当前节点的浅底光晕——一次性放大淡入（不是循环脉动，静止时零帧）。
	trHalo = &ui.Transition{
		Animation: SpringSlow, Opacity: true, Pose: true, Colors: true,
		ExitDuration: DurationExit, ExitEase: ui.EaseIn,
	}
	// MotionHalo 给 ui.Show 里出现的光晕：从 0.4 倍放大到原位并淡入，离场淡出。
	MotionHalo = s.Of(
		ui.Animate(trHalo),
		s.Enter(s.Opacity(0), s.Scale(0.4)),
		s.Exit(s.Opacity(0)),
	)

	// trFill：连接线 / 状态色条的「填充」——不透明度与颜色在 250 ms 内过渡。
	trFill = &ui.Transition{Animation: SpringSlow, Opacity: true, Colors: true}
	// MotionFill 给随状态出现的实线与色条（opacity 绑定 0/1）。
	MotionFill = ui.Animate(trFill)

	// MotionLaneAppear 给新出现的车道卡：淡入 + 上移 4 DIP，离场只淡出。
	MotionLaneAppear = MotionAppear
)
