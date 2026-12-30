package views

import (
	"fmt"
	"slices"
	"strings"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"agentfusion/native/internal/components"
)

// subagentToolsSummary 是档案右侧的工具范围一行：「继承主代理工具」或「工具 N 个：a、b、c」（超长截断）。
func subagentToolsSummary(tools []string) string {
	if len(tools) == 1 && tools[0] == ToolsAll {
		return "继承主代理工具"
	}
	if len(tools) == 0 {
		return "继承主代理工具"
	}
	summary := fmt.Sprintf("工具 %d 个：%s", len(tools), strings.Join(tools, "、"))
	if r := []rune(summary); len(r) > 60 {
		return string(r[:59]) + "…"
	}
	return summary
}

// subagentModelLine 是档案右侧的模型一行：「跟随默认模型」或模型 ID，可带「 · 思考 强度」。
func subagentModelLine(p SubagentProfile) string {
	model := p.Model
	if model == "" {
		model = "跟随默认模型"
	}
	if p.ThinkingLevel != "" {
		return model + " · 思考 " + p.ThinkingLevel
	}
	return model
}

// subagentSourceLabel 把服务端来源映射为中文标签；未知来源原样显示。
func subagentSourceLabel(source string) string {
	switch source {
	case "builtin":
		return "内置"
	case "user":
		return "用户"
	case "project":
		return "项目"
	default:
		return source
	}
}

// subagentProfileListEqual compares two profile lists (nil and empty equal).
func subagentProfileListEqual(a, b []SubagentProfile) bool {
	return slices.EqualFunc(a, b, subagentProfileEqual)
}

// settingsSubagentsSection 渲染子代理分区（GET /api/agents）。档案只读展示：
// 工具范围、只读标记、模型与思考强度都来自服务端，这里不放任何开关。
func settingsSubagentsSection(m *Model, a Actions) {
	st := func() SettingsState { return m.Settings.Get() }

	settingsPageTitle("子代理", "主代理可委派的子代理档案；自定义档案放在项目 .fusion/agents 目录，重新打开设置即可加载。")

	ui.Show(func() bool { return st().SubagentsError != "" }, func() {
		inlineMessage(func() string { return st().SubagentsError }, components.ToneFailed)
	})

	profilesMemo := ui.NewMemoFunc(func() []SubagentProfile { return m.Settings.Get().Subagents }, subagentProfileListEqual)

	settingsGroupHeader("子代理档案", func() {
		ui.Text(func() string { return fmt.Sprintf("共 %d 个", len(profilesMemo.Get())) }).
			Style(s.FontSize(components.FontSizeCaption), s.TextColor(components.Text2Color))
		refreshBtn := components.SubtleButton("刷新", func() {
			if a.OnRefreshSubagents != nil {
				a.OnRefreshSubagents()
			}
		})
		refreshBtn.Tooltip("重新读取内置与 .fusion/agents 下的档案")
	})

	ui.Show(func() bool { return len(profilesMemo.Get()) == 0 }, func() {
		components.EmptyStateCompact(components.IconBranch, "没有可用的子代理档案", "内置与 .fusion/agents 下的档案会出现在这里", nil)
	}, func() {
		// 与模型目录同一张卡：行内左「名称 + 标签 / 说明」，右「工具范围 / 模型」（右对齐、等宽）。
		ui.Column().Style(components.CardSurface, s.Padding(components.PadRowY, components.PadRowX), s.Gap(components.SpaceXS), s.MinWidth(0), s.Shrink(0)).Children(func() {
			ui.For(profilesMemo, func(p SubagentProfile) string { return p.Name }, func(p SubagentProfile) {
				ui.Row().Style(
					components.HRow, s.Gap(components.SpaceL), s.Align(s.Start), s.Width(s.Fill), s.MinWidth(0),
					s.Padding(components.PadRowY, components.PadRowX),
				).Children(func() {
					ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(components.GapTight)).Children(func() {
						ui.Row().Style(components.HRow, s.Gap(components.SpaceS)).Children(func() {
							components.BodyStrong(p.Name)
							components.Tag(subagentSourceLabel(p.Source))
							if p.ReadOnly {
								components.Badge("只读", components.ToneRunning)
							}
						})
						if p.Description != "" {
							ui.Text(p.Description).Style(
								s.FontSize(components.FontSizeCaption), s.LineHeight(components.LineHeightCaption),
								s.TextColor(components.Text2Color), s.SingleLine(true), s.MinWidth(0),
							).TooltipTruncated()
						}
					})
					ui.Column().Style(s.Shrink(0), s.Gap(components.GapTight), s.Align(s.End)).Children(func() {
						ui.Text(subagentToolsSummary(p.Tools)).Style(
							s.FontSize(components.FontSizeCaption), s.LineHeight(components.LineHeightCaption),
							s.TextColor(components.Text2Color), s.SingleLine(true),
						).TooltipTruncated()
						ui.Text(subagentModelLine(p)).Style(
							s.Font(components.FontMono), s.FontSize(components.FontSizeMonoSmall), s.LineHeight(components.LineHeightCompact),
							s.TextColor(components.Text2Color), s.SingleLine(true),
						)
					})
				})
			})
		})
	})

	settingsGroupHeader("说明", nil)
	components.SettingsCard(components.IconBranch, "委派方式", "主代理通过 subagent 工具按名称委派；子代理的写入与运行请求沿用「审批」里的模式。", nil)
}
