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

	// promptMinHeight 是新任务大输入卡里任务描述的最小高度（约 4 行正文）。
	promptMinHeight = 110
	// 为操作栏右侧的开始按钮保留空间。
	formFieldMinWidth = 160
	// composerInputMinHeight 是会话输入区单行时的最小高度（ControlHeight + 发丝余量）。
	composerInputMinHeight = components.ControlHeight + 2
	// newTaskMaxWidth 是新任务主列的阅读宽度上限（对齐 mission-fluent 01-workbench）。
	newTaskMaxWidth = 860
	// inboxWidth 是新任务页右栏「等你处理」的宽度，与检查器同宽。
	inboxWidth = components.InspectorWidth
	// newTaskMainMinWidth 是「等你处理」并排成右栏时新任务主列的最小宽度（见 inboxBeside）。
	newTaskMainMinWidth = 520
	// inboxCardMinWidth 是「等你处理」收进主列时每张卡片换行前的最小宽度。
	inboxCardMinWidth = 220
	// presetCardMinWidth 是任务方式卡片换行前的最小宽度。
	presetCardMinWidth = 120
	// chipHeight 是资料胶囊高度（= 控件高）。
	chipHeight = components.ControlHeight
	// accentEdge 是收件箱卡片左缘状态色条的宽度。
	accentEdge = 3
	// checkMarkSize 是方式卡片右上角选中勾的圆底边长。
	checkMarkSize = 16
)

// ---------- 动效 ----------

const (
	// dialogEnterScale 是弹窗出现时的起始缩放（Win11 ContentDialog 约 1.05→1 的反向、更克制的 0.96→1）。
	dialogEnterScale = 0.96
	// optionSelectedScale 是方式卡片被选中时的轻微放大（选中态的「抬起」，减少动效时不缩放、只换色）。
	optionSelectedScale = 1.015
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
