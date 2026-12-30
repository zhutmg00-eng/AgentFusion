package views

import (
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"agentfusion/native/internal/components"
)

// settingsDialog renders the native Settings modal (ui.Dialog handles Escape
// dismissal and restores focus to the trigger button automatically).
//
// 版式对照 mission-fluent 04-settings / 04b-settings-approval（Windows 设置应用）：
// 左侧分区导航（8 区，选中竖条滑动），右侧分区标题 + 分组小标题 + SettingsCard 行。
// 弹窗出现时从 0.96 缩放并淡入（motionDialog）；切换分区时内容原地淡入上移、旧区淡出。
func settingsDialog(m *Model, a Actions) {
	ui.Dialog(m.SettingsOpen, func(panel ui.Element) {
		panel.Label("设置").Style(
			s.Width(settingsDialogWidth), s.MaxWidth(settingsDialogMaxWidth), s.Height(settingsDialogHeight), s.MaxHeight(settingsDialogMaxHeight),
			s.Padding(0), s.Background(components.LayerColor),
			s.Radius(components.RadiusOverlay), s.BorderWidth(1), s.BorderColor(components.CardStrokeColor),
			components.ShadowDialog, s.Overflow(s.Clip),
			motionDialog,
		)

		ui.Row().Style(s.Width(s.Fill), s.Height(s.Fill), s.MinWidth(0), s.MinHeight(0), s.Align(s.Stretch)).Children(func() {
			// 左：标题 + 分区导航，画在 Mica 色上（与主窗口左栏同层级）。
			ui.Column().Style(
				s.Width(settingsNavWidth), s.Shrink(0), s.Background(components.MicaColor),
				s.Padding(components.SpaceXL, components.PadRowX, components.SpaceM, components.PadRowX), s.Gap(components.SpaceM),
			).Children(func() {
				ui.Row().Style(components.HRow, s.PaddingLeft(components.PadOptionX-components.PadRowX+components.SpaceXS)).Children(func() {
					components.Icon(components.IconSettings, components.IconLg, components.TextColor)
					components.Subtitle("设置")
				})
				settingsSidebar(m, a)
			})

			// 右：分区内容（可滚动），右上角关闭。
			ui.Column().Style(s.Grow(1), s.MinWidth(0), s.MinHeight(0)).Children(func() {
				ui.Row().Style(components.HRow, s.Shrink(0), s.Padding(components.SpaceM, components.SpaceM, 0, components.PadPageX)).Children(func() {
					ui.Spacer()
					components.IconButton("关闭", components.IconDismiss, func() { m.CloseSettings() })
				})
				ui.ScrollView().Style(s.Grow(1), s.MinWidth(0), s.MinHeight(0)).Children(func() {
					ui.ZStack().Style(s.Width(s.Fill), s.MinWidth(0), s.Align(s.Stretch), s.Justify(s.Start)).Children(func() {
						for _, item := range SettingsSections {
							sec := item
							ui.Show(func() bool { return m.SettingsSection.Get() == sec.Section }, func() {
								ui.Column().Style(
									s.Padding(0, components.PadPageX, components.Space3XL, components.PadPageX),
									s.Gap(components.SpaceS), s.MinWidth(0), s.Width(s.Fill),
									components.MotionAppear,
								).Children(func() {
									switch sec.Section {
									case SettingsModel:
										settingsModelSection(m, a)
									case SettingsApproval:
										settingsApprovalSection(m, a)
									case SettingsSubagents:
										settingsSubagentsSection(m, a)
									case SettingsSkills:
										settingsSkillsSection(m, a)
									case SettingsMemory:
										settingsMemorySection(m, a)
									case SettingsExtensions:
										settingsExtensionsSection(m, a)
									case SettingsAutomation:
										settingsAutomationSection(m, a)
									case SettingsAbout:
										settingsAboutSection(m, a)
									default:
										settingsNextStageSection(sec)
									}
								})
							})
						}
					})
				})
			})
		})
	})
}

// settingsSectionIcon 是分区导航与占位卡片的图标（装饰；可访问名是分区名）。
func settingsSectionIcon(sec SettingsSection) components.IconName {
	switch sec {
	case SettingsModel:
		return components.IconCloud
	case SettingsApproval:
		return components.IconShield
	case SettingsSubagents:
		return components.IconBranch
	case SettingsSkills:
		return components.IconSkill
	case SettingsMemory:
		return components.IconMemory
	case SettingsExtensions:
		return components.IconExtension
	case SettingsAutomation:
		return components.IconAutomation
	case SettingsAbout:
		return components.IconInfo
	default:
		return components.IconSettings
	}
}

// settingsSidebar 是左侧分区导航。点击分区只切换选中项并通知入口
// （OnSelectSettingsSection，由入口按需预取该区数据）；导航本身不发请求。
func settingsSidebar(m *Model, a Actions) {
	ui.Column().Style(s.Gap(components.GapTight), s.MinWidth(0)).Children(func() {
		for _, item := range SettingsSections {
			sec := item
			selected := func() bool { return m.SettingsSection.Get() == sec.Section }
			ui.Button("").Label(sec.Label).Selected(selected).OnClick(func() {
				m.SettingsSection.Set(sec.Section)
				if a.OnSelectSettingsSection != nil {
					a.OnSelectSettingsSection(sec.Section)
				}
			}).Style(
				components.ListRow,
				s.Position(s.Relative), s.Direction(s.Horizontal), s.Align(s.Center), s.Justify(s.Start), s.Gap(components.SpaceM),
				s.MinHeight(components.NavItemHeight), s.Padding(0, components.PadRowX, 0, components.PadOptionX), s.Width(s.Fill),
				s.When(selected, components.ListRowSelected),
			).Children(func() {
				tint := components.TextColor
				if !sec.Active {
					tint = components.Text3Color
				}
				components.NavigationIcon(settingsSectionIcon(sec.Section), selected, tint)
				ui.Text(sec.Label).Style(
					s.FontSize(components.FontSizeBody), s.TextColor(tint), s.Grow(1), s.SingleLine(true), s.MinWidth(0),
					s.When(selected, s.FontWeight(s.Semibold)),
				)
				if !sec.Active {
					components.Tag("下阶段").Style(s.FontSize(components.FontSizeMonoSmall), s.TextColor(components.Text3Color))
				}
			})
		}
	})
}

// settingsPageTitle 是分区大标题 + 一句说明。
func settingsPageTitle(title, desc string) {
	ui.Column().Style(s.Gap(components.SpaceXS), s.PaddingBottom(components.SpaceS)).Children(func() {
		components.Subtitle(title)
		if desc != "" {
			ui.Text(desc).Style(s.FontSize(components.FontSizeBody), s.LineHeight(components.LineHeightBody), s.TextColor(components.Text2Color))
		}
	})
}

// settingsGroupHeader 是 Windows 设置的分组小标题（BodyStrong），可带右侧操作。
func settingsGroupHeader(title string, trailing func()) {
	ui.Row().Style(components.HRow, s.PaddingTop(components.SpaceL), s.PaddingBottom(components.GapTight), s.MinHeight(components.ControlHeight+components.SpaceL)).Children(func() {
		components.BodyStrong(title)
		if trailing != nil {
			ui.Spacer()
			trailing()
		}
	})
}

// settingsCardWithBody 是常开的 SettingsCard：上面是标准设置行（图标 + 标题/说明 + 右侧小件），
// 下面用分隔线隔出一块内容区（输入、列表、按钮）。与 Expander 同面同圆角，但内容常驻：
// 只写密钥和模型目录必须一眼可见，不藏在折叠里。
func settingsCardWithBody(icon components.IconName, header, desc string, trailing func(), body func()) {
	ui.Column().Style(components.CardSurface, s.Gap(0), s.MinWidth(0), s.Shrink(0), s.Overflow(s.Clip)).Children(func() {
		ui.Row().Style(components.HRow, s.Gap(components.SpaceL), s.Padding(components.SpaceM, components.PadCardX), s.MinHeight(components.SettingsCardMinHeight)).Children(func() {
			components.Icon(icon, components.IconLg, components.TextColor)
			ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(components.GapTight)).Children(func() {
				components.BodyText(header)
				if desc != "" {
					components.Caption(desc)
				}
			})
			if trailing != nil {
				ui.Row().Style(components.HRow, s.Shrink(0)).Children(trailing)
			}
		})
		ui.Column().Style(
			s.Padding(components.SpaceM, components.PadCardX, components.PadCardY, components.PadCardX+components.IconLg+components.SpaceL),
			s.Gap(components.SpaceS), s.MinWidth(0),
			s.BorderWidth(1, 0, 0, 0), s.BorderColor(components.DividerColor),
		).Children(body)
	})
}

// settingsNextStageSection 是尚未接通后端的分区：只说明状态与计划，不放任何假开关。
// 五个已接通后端的分区各自有 settingsXSection 渲染器；在它们的真实界面落地之前，
// 这些渲染器暂时回落到这里，因此界面上不会出现任何假数据或假开关。
func settingsNextStageSection(sec SettingsSectionItem) {
	settingsPageTitle(sec.Label, "")
	components.SettingsCard(settingsSectionIcon(sec.Section), sec.Label, sec.Summary, func() {
		components.Status("下一阶段", components.TonePending)
	})
	components.Muted("本阶段只交付真实接通后端的设置项（模型连接、审批、关于），不放置假开关。")
}

// inlineMessage 是就地呈现的结果/错误：浅灰底 + 状态形状 + 文字（ui-polish-2 去掉状态色浅底与描边，
// 颜色只留在形状上），出现时淡入上移。
func inlineMessage(text func() string, tone components.Tone) {
	ui.Row().Style(
		s.Direction(s.Horizontal), s.Align(s.Start), s.Gap(components.PadRowX),
		s.Background(components.WashColor), s.BorderWidth(0),
		s.Padding(components.PadRowX, components.PadOptionX),
		s.Radius(components.RadiusControl), s.Shrink(0), components.MotionAppear,
	).Children(func() {
		components.Glyph(tone, components.GlyphMd).Style(s.MarginTop(glyphBaselineNudge))
		ui.Text(text).Selectable().Style(s.FontSize(components.FontSizeBody), s.LineHeight(components.LineHeightBody),
			s.TextColor(components.TextColor), s.Grow(1), s.MinWidth(0))
	})
}
