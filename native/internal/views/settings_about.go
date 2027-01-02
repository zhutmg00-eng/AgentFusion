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
		settingsPageTitle("关于 AgentFusion")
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
		ui.Show(func() bool { return st().ModelTransport != "" }, func() {
			aboutRow("模型请求", func() string {
				switch st().ModelTransport {
				case "go":
					return "Go"
				case "node":
					return "Node.js"
				default:
					return "—"
				}
			})
		})
		ui.Show(func() bool { return st().CatalogTransport != "" }, func() {
			aboutRow("模型目录", func() string {
				switch st().CatalogTransport {
				case "go":
					return "Go"
				case "node":
					return "Node.js"
				default:
					return "—"
				}
			})
		})
		ui.Show(func() bool { return st().SessionCompute != "" }, func() {
			aboutRow("会话计算", func() string {
				switch st().SessionCompute {
				case "go-native-v1":
					return "Go（进程内服务与会话存储）"
				case "go-session-v2":
					return "Go（第二阶段会话决策）"
				case "go-stable-v1":
					return "Go（四项决策）"
				case "go-pure-v1":
					return "Go（扩展试用）"
				case "node":
					return "Node.js"
				default:
					return "未识别"
				}
			})
			ui.Show(func() bool { return st().SessionCompute == "go-stable-v1" }, func() {
				ui.Text("Go 负责回合决策、工具分批、审批答复判定和子任务分派校验。").Style(components.CaptionText)
			})
			ui.Show(func() bool {
				return st().SessionCompute == "go-session-v2" || st().SessionCompute == "go-pure-v1" || st().SessionCompute == "go-stable-v1"
			}, func() {
				ui.Text("会话写入仍由 Node.js 负责。").Style(components.CaptionText)
				ui.Text("仅回退会话计算：退出后用 --session-compute=node 启动。").Selectable().Style(components.CaptionText)
			})
		})
		ui.Show(func() bool { return st().SessionCompute == "go-session-v2" }, func() {
			ui.Text("会话决策由 Go 承接；工具授权和数据写入仍由原宿主复核。").Style(components.CaptionText)
		})
		aboutRow("数据根目录", func() string { return nonEmptyOrDash(st().DataRoot) })
		aboutRow("默认工作区", func() string { return nonEmptyOrDash(st().WorkspaceRoot) })
	})

	// 显式检查更新（从不自动弹出）。
	settingsCardWithBody(components.IconRefresh, "版本更新", "只在手动检查时查询", func() {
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
		}).Style(components.BodySecondaryText, components.MotionStatus)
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
						ui.Text(ms.Name).Style(components.MonoText, s.TextColor(components.TextColor), s.Width(settingsModuleNameWidth))
						components.Status(lbl, tone)
						if ms.Detail != "" {
							ui.Text(ms.Detail).Style(components.CaptionText)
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
					ui.Text(e).Selectable().Style(components.CaptionText, s.TextColor(components.FailedTextColor))
				})
			})
		})
	})
}

func aboutRow(label string, value func() string) {
	ui.Row().Style(components.HRow, s.Align(s.Start)).Children(func() {
		ui.Text(label).Style(components.BodyPlainText, s.TextColor(components.Text3Color), s.Width(settingsLabelWidth), s.Shrink(0))
		ui.Text(value).Selectable().Style(components.BodyPlainText, s.Font(components.FontMono), s.Grow(1), s.MinWidth(0))
	})
}

func nonEmptyOrDash(v string) string {
	if strings.TrimSpace(v) == "" {
		return "—"
	}
	return v
}
