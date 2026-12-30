// 设置 · 关于分区。

package views

import (
	"fmt"
	"slices"
	"strings"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"agentfusion/native/internal/components"
)

func settingsAboutSection(m *Model, a Actions) {
	st := func() SettingsState { return m.Settings.Get() }

	ui.Row().Style(components.HRow, s.Gap(components.SpaceM)).Children(func() {
		components.AppMark(components.Space4XL)
		settingsPageTitle("关于 AgentFusion", "版本、内核、目录与模块就绪状态。更新只在你点「检查更新」时查询。")
	})

	settingsGroupHeader("版本与目录", nil)
	ui.Column().Style(components.CardSurface, s.Padding(components.PadCardY, components.PadCardX), s.Gap(components.SpaceS), s.MinWidth(0)).Children(func() {
		aboutRow("应用版本", func() string { return nonEmptyOrDash(st().Version) })
		aboutRow("内核", func() string {
			cur := st()
			if cur.Kernel == "" {
				return "—"
			}
			// Avoid duplicate version numbers if kernel already carries the version string.
			if cur.KernelVersion != "" && !strings.Contains(cur.Kernel, cur.KernelVersion) && cur.KernelVersion != cur.Version {
				return cur.Kernel + " (" + cur.KernelVersion + ")"
			}
			return cur.Kernel
		})
		aboutRow("数据根目录", func() string { return nonEmptyOrDash(st().DataRoot) })
		aboutRow("默认工作区", func() string { return nonEmptyOrDash(st().WorkspaceRoot) })
	})

	// 显式检查更新（从不自动弹出）。
	settingsCardWithBody(components.IconRefresh, "版本更新", "仅在手动点击时查询官方发布页，不会自动弹窗或后台下载。", func() {
		btn := components.Button("检查更新", func() {
			if a.OnCheckUpdate != nil {
				a.OnCheckUpdate()
			}
		})
		btn.Disabled(func() bool { return st().CheckingUpdate })
	}, func() {
		ui.Text(func() string {
			cur := st()
			if cur.CheckingUpdate {
				return "正在检查公开发布版本…"
			}
			if cur.UpdateError != "" {
				return "检查失败：" + cur.UpdateError
			}
			if !cur.UpdateChecked {
				return "尚未检查。"
			}
			switch cur.UpdateStatus {
			case "current":
				return "当前已是最新版本。"
			case "available":
				return fmt.Sprintf("发现新版本 %s，可前往官方发布页下载。", cur.LatestVersion)
			case "unsupported":
				return "当前构建版本不支持自动比对更新。"
			default:
				return "暂时无法获取发布版本信息。"
			}
		}).Style(s.FontSize(components.FontSizeBody), s.TextColor(components.Text2Color), components.MotionStatus)
		ui.Show(func() bool { return st().UpdateChecked && st().ReleaseURL != "" }, func() {
			ui.Dynamic(func() {
				if u := st().ReleaseURL; u != "" {
					ui.Link("打开发布页", u).Style(s.FontSize(components.FontSizeBody))
				}
			})
		})
	})

	settingsGroupHeader("模块就绪状态", nil)
	ui.Column().Style(components.CardSurface, s.Padding(components.PadCardY, components.PadCardX), s.Gap(components.SpaceS), s.MinWidth(0)).Children(func() {
		wiringMemo := ui.NewMemoFunc(func() []ModuleStatus { return m.Settings.Get().Wiring }, slices.Equal[[]ModuleStatus])
		ui.Show(func() bool { return len(wiringMemo.Get()) == 0 }, func() {
			components.Muted("尚未加载模块状态（/api/health）。")
		}, func() {
			ui.Column().Style(s.Gap(components.SpaceXS), s.MinWidth(0)).Children(func() {
				ui.For(wiringMemo, func(ms ModuleStatus) string { return ms.Name }, func(ms ModuleStatus) {
					ui.Row().Style(components.HRow).Children(func() {
						tone := components.ToneDone
						lbl := "就绪"
						if !ms.OK {
							tone = components.ToneFailed
							lbl = "异常"
						}
						ui.Text(ms.Name).Style(s.Font(components.FontMono), s.FontSize(components.FontSizeCaption), s.TextColor(components.TextColor), s.Width(settingsModuleNameWidth))
						components.Status(lbl, tone)
						if ms.Detail != "" {
							ui.Text(ms.Detail).Style(s.FontSize(components.FontSizeCaption), s.TextColor(components.Text2Color))
						}
					})
				})
			})
		})

		errorsMemo := ui.NewMemoFunc(func() []string { return m.Settings.Get().Errors }, slices.Equal[[]string])
		ui.Show(func() bool { return len(errorsMemo.Get()) > 0 }, func() {
			components.Rule()
			components.SectionLabel("模块错误")
			ui.Column().Style(s.Gap(components.SpaceXS), s.MinWidth(0)).Children(func() {
				ui.For(errorsMemo, func(e string) string { return e }, func(e string) {
					ui.Text(e).Selectable().Style(s.FontSize(components.FontSizeCaption), s.TextColor(components.FailedTextColor))
				})
			})
		})
	})
}

func aboutRow(label string, value func() string) {
	ui.Row().Style(components.HRow, s.Align(s.Start)).Children(func() {
		ui.Text(label).Style(s.FontSize(components.FontSizeBody), s.TextColor(components.Text3Color), s.Width(settingsLabelWidth), s.Shrink(0))
		ui.Text(value).Selectable().Style(s.Font(components.FontMono), s.FontSize(components.FontSizeBody), s.TextColor(components.TextColor), s.Grow(1), s.MinWidth(0))
	})
}

func nonEmptyOrDash(v string) string {
	if strings.TrimSpace(v) == "" {
		return "—"
	}
	return v
}
