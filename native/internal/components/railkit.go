package components

import (
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// 时间轴 / 步进条 / 车道 / 审批翻页的新增令牌（lane-timeline：PR5–PR8）。
// theme.go / tone.go / motion.go 冻结，新增令牌集中放在这里，说明见 docs/DESIGN_TOKENS.md 的补充段（合并时补）。

// 时间轴网格：耗时列 | 轨道列 | 内容。
const (
	// RailRowGap 是时间轴行与行之间的垂直间距（由行自己的底边距给出，轨道线不断）。
	RailRowGap = SpaceS + 2
)

// 步进条。
const (
	// StepperHeight 是任务头下单行步进条的高度。
	StepperHeight = 40
	// StepperConnectorMin 是两个节点之间连接线的最短长度。
	StepperConnectorMin = SpaceS
)

// 并行车道。
const (
	// LaneGap 是车道卡之间的间距。
	LaneGap = SpaceS + 2
	// LaneMax 是同时展开成车道的上限；超出时前 LaneMax-1 条成车道，其余进「+N」卡。
	LaneMax = 3
	// LaneCardMinW 是主行与展开网格的换列基准，三列含间距共 536 DIP。
	LaneCardMinW = 172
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

	// MotionLaneAppear 给新出现的车道卡：淡入 + 上移 4 DIP，离场只淡出。
	MotionLaneAppear = MotionAppear
)
