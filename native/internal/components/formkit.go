package components

import (
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// 表单小件的共享令牌（PR11 从 views/form_tokens.go 上移：会话输入区、设置弹窗、新任务页都在用）。
// theme.go / tone.go / motion.go 保持冻结，新增令牌集中在本文件，说明见 docs/DESIGN_TOKENS.md §表单。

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
	// FocusHaloSpread 是输入卡聚焦光环的外扩宽度（DIP）。
	FocusHaloSpread = 3
)

var (
	// TrFocusHalo 是输入卡聚焦光环：描边颜色与外扩阴影一起在 180 ms 内柔和过渡。
	TrFocusHalo = &ui.Transition{
		Animation: ui.Animation{Duration: DurationBase, Ease: ui.EaseOut},
		Colors:    true, Shadow: true,
	}
	// TrOption 是可选卡片：悬停/按压与选中时的颜色、阴影、缩放（SpringBase，比按压略慢，读作「选中」而非「按下」）。
	TrOption = &ui.Transition{Animation: SpringBase, Colors: true, Shadow: true, Pose: true}

	// FocusHalo 是输入卡聚焦时的强调光环：强调色描边 + 外扩 3 DIP 的半透明强调色阴影，叠在卡片柔和阴影之上。
	FocusHalo = s.Of(
		s.BorderColor(AccentColor),
		s.Shadow(
			s.BoxShadow{Spread: FocusHaloSpread, Color: AccentColor.Alpha(0.18)},
			s.BoxShadow{Y: 2, Blur: 8, Color: AccentColor.Alpha(0.10)},
		),
	)
)
