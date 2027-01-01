package views

import (
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"agentfusion/native/internal/components"
)

// 表单类视图（会话输入区、设置弹窗、新任务页）的局部令牌。
//
// components 的 theme.go / tone.go / motion.go 在阶段 2 冻结，这里只放「表单 lane」需要、
// 又不属于全局设计系统的尺寸与过渡；全部由已有令牌组合或给出命名，视图里不再出现散落的魔法数。
// 被多个视图共用的表单令牌（内边距、聚焦光环、可选卡过渡）已在 PR11 上移到 components/formkit.go。

// ---------- 尺寸 ----------

const (
	// 设置弹窗：Windows 设置应用的紧凑窗口比例；窗口小于此尺寸时由 MaxWidth/MaxHeight 与对话框自身收缩。
	settingsDialogWidth     = 920
	settingsDialogMaxWidth  = 960
	settingsDialogHeight    = 640
	settingsDialogMaxHeight = 720
	// settingsNavWidth 是设置弹窗左侧分区导航宽（比主左栏 SidebarWidth 窄一档）。
	settingsNavWidth = 204
	// settingsLabelWidth 是「关于」里键值行的键列宽。
	settingsLabelWidth = 110
	// settingsModuleNameWidth 是模块就绪表的模块名列宽（等宽字体）。
	settingsModuleNameWidth = 140
	// settingsControlWidth 是 SettingsCard 右侧输入类控件（网关地址、模型选择）的常规宽度。
	settingsControlWidth = 300

	// 新对话与会话输入框的布局尺寸（DIP）。
	promptMinHeight        = 56
	composerInputMinHeight = 22
	newTaskMaxWidth        = 760
	composerCompactWidth   = 600
	projectNameWidth       = 192
	attachmentMaxWidth     = 232
	inboxMaxHeight         = 176
	// chipHeight 是资料胶囊高度（= 控件高）。
	chipHeight = components.ControlHeight
	// chipIconBox 是胶囊里文件图标的方框边长（比胶囊矮 2 DIP，上下各留 1）。
	chipIconBox = chipHeight - 2
	// ambientWidth 是新对话输入盒后方环境光的宽度（高度见 newtask.go 的 ambientHeight）。
	ambientWidth = 900

	// 通用控件尺寸。
	// compactControlSize 是行内小图标按钮 / 小控件的边长（比标准控件矮一档）。
	compactControlSize = components.ControlHeight - 4
	// iconCompact 是行内小图标按钮里的图标边长（IconSm 与 IconMd 之间）。
	iconCompact = components.IconSm + 2
	// dotRingSize 是图标栏「未开始」虚环的边长（比状态点大 2 DIP，避免虚线发糊）。
	dotRingSize = components.DotSize + 2
	// glyphBaselineNudge 让 14 DIP 状态形状与 14/20 正文首行中线对齐。
	glyphBaselineNudge = 3
	// badgeInset / badgeInsetTop 是图标栏计数角标距图标右上角的内缩。
	badgeInset    = 3
	badgeInsetTop = 1
	// dialogWidth 是确认类弹窗（删除 / 重命名 / 退出）的宽度。
	dialogWidth = 420
	// previewDialogWidth / previewDialogHeight / filePreviewDialogHeight 是产物与文件预览弹窗尺寸。
	previewDialogWidth      = 760
	previewDialogHeight     = 560
	filePreviewDialogHeight = 540
	// confirmTextMinWidth 是行内二次确认卡文字列的最小宽度。
	confirmTextMinWidth = 200

	// 左栏。
	// navSubRowHeight 是左栏「最近会话」标题行里筛选下拉的最小高度（比导航行矮 6 DIP）。
	navSubRowHeight = components.NavRowHeight - 6
	// projectFilterWidth 是项目筛选下拉的固定宽度。MyGo 的 Select 自带 MinWidth(140)
	// （select.go），宽度必须连同 MinWidth 一起钉死，否则下拉会把「最近会话」标题
	// 挤到换行：264 侧栏的内容区约 224，标题 48 + 下拉 110 + 添加按钮 32 + 间距 24，
	// 剩余交给 Spacer（预算见 sidebar.go 标题行）。长项目名在触发器里截断，提示给全名。
	projectFilterWidth = 110
	// modelMenuWidth 是新对话工具条模型下拉的固定宽度（同样要压过 Select 的
	// MinWidth(140)）。预算见 composer.go 工具条：1040 最小窗口下 32+110+170+
	// 130（紧凑强度）+32+间距 仍宽裕；长模型名在触发器里截断，提示给全名。
	modelMenuWidth = 170

	// 设置。
	// settingsShortFieldWidth / settingsPriceFieldWidth 是辅助模型的短字段与单价字段宽度。
	settingsShortFieldWidth = 132
	settingsPriceFieldWidth = 190

	// 审阅与回顾。
	// reviewMaxWidth 是审阅页正文的最大宽度。
	reviewMaxWidth = 920
	// compactSelectMaxWidth 是行内下拉（选择交付物）的最大宽度。
	compactSelectMaxWidth = 160
	// recapMaxHeight 是回顾卡展开后的最大高度（超出滚动）。
	recapMaxHeight = 156
	// recapLabelWidth 是回顾条目左侧区块名列宽。
	recapLabelWidth = 52
	// chipTextMaxWidth 是回顾条目里交付物名的最大宽度。
	chipTextMaxWidth = 160

	// 产物卡。
	// paperMaxLines 是文字预览「纸片」最多显示的行数。
	paperMaxLines = 7

	// brandTileSize 是新对话首屏 Daydream 标志的边长（圆角 = RadiusCard，约为图标自身 22% 圆角）。
	brandTileSize = 56

	// 对话。
	// userBubbleMaxPercent 是用户消息气泡相对会话列的最大宽度（百分比），右对齐。
	userBubbleMaxPercent = 82

	// AF01–AF04 专用布局尺寸。
	draftThumbSize       = 56
	chatImageThumbWidth  = 140
	chatImageThumbHeight = 96
	lightboxDialogWidth  = 720
	lightboxDialogHeight = 540
	diffDialogWidth      = 820
	diffDialogHeight     = 580
	diffLineNumWidth     = 40
	refMenuMaxHeight     = 220
	refRangeInputWidth   = 84
)

// ---------- 动效 ----------

const (
	// dialogEnterScale 是弹窗出现时的起始缩放（Win11 ContentDialog 约 1.05→1 的反向、更克制的 0.96→1）。
	dialogEnterScale = 0.96
	// radioDotEnterScale 是单选圆点出现 / 消失时的缩放端点（减少动效时只淡入淡出）。
	radioDotEnterScale = 0.2
)

var (
	// trCrossFade 是同位两件（发送 / 停止）的交叉淡化：入场 180 ms、离场 140 ms，只动不透明度。
	trCrossFade = &ui.Transition{
		Animation:    ui.Animation{Duration: components.DurationBase, Ease: ui.EaseOut},
		Opacity:      true,
		ExitDuration: components.DurationExit, ExitEase: ui.EaseIn,
	}
	// trDialog 是弹窗出现：缩放 + 淡入（SpringBase）；离场只淡出、更短。
	trDialog = &ui.Transition{
		Animation: components.SpringBase, Opacity: true, Pose: true,
		ExitDuration: components.DurationExit, ExitEase: ui.EaseIn,
	}

	// motionDialog 给弹窗面板：从 0.96 缩放 + 透明淡入；离场原地淡出。减少动效时只淡入淡出。
	motionDialog = s.Of(
		ui.Animate(trDialog),
		s.Enter(s.Opacity(0), s.Scale(dialogEnterScale)),
		s.Exit(s.Opacity(0)),
	)
	// motionCrossFade 给交叉淡化的同位件（在 ui.Show 两支里各用一次）。
	motionCrossFade = s.Of(ui.Animate(trCrossFade), s.Enter(s.Opacity(0)), s.Exit(s.Opacity(0)))
)
