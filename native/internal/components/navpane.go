package components

// 导航窗格令牌（PR4 新增）。theme.go 冻结，导航相关的新尺寸集中在本文件。
const (
	// NavPaneWidth 是展开态左栏（NavigationView Left）的宽度。
	NavPaneWidth = 264
	// NavCompactWidth 是紧凑态图标栏（NavigationView LeftCompact）的宽度。
	NavCompactWidth = 56
	// NavCompactThreshold 是左栏收成图标栏的窗口宽度：窗口窄于它时用 56 DIP 图标栏。
	// 取 NavPaneWidth + MinCenterWidth + InspectorWidth 再留出约 16 DIP 余量，
	// 保证展开态下中栏总是不少于 MinCenterWidth（≥1180 时检查器仍是右栏）。
	NavCompactThreshold = 1180
	// NavTaskRowHeight 是两行任务项（标题 + 状态说明）的最小高度。
	NavTaskRowHeight = 48
	// NavCompactItemSize 是图标栏里每个按钮的边长。
	NavCompactItemSize = 40
)
