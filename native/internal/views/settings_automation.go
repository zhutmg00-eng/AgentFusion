package views

import (
	"fmt"
	"slices"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"agentfusion/native/internal/components"
)

// automationDriverCards 把 /api/automation/status 展开成两行驱动状态（浏览器、桌面）。
// 状态未加载（nil）时返回空，由分区显示一行说明。
func automationDriverCards(st *AutomationStatus) []AutomationDriverStatus {
	if st == nil {
		return nil
	}
	return []AutomationDriverStatus{
		{Title: "浏览器驱动", Available: st.BrowserAvailable, Driver: st.BrowserDriver, Reason: st.BrowserReason, Sessions: st.BrowserSessions},
		{Title: "桌面驱动", Available: st.ComputerAvailable, Driver: st.ComputerDriver, Reason: st.ComputerReason},
	}
}

// automationDriverDesc 是驱动行的说明：可用时显示活动会话数，不可用时显示原因。
func automationDriverDesc(d AutomationDriverStatus) string {
	if !d.Available {
		if d.Reason != "" {
			return d.Reason
		}
		return "不可用"
	}
	if d.Sessions > 0 {
		return fmt.Sprintf("%d 个活动会话", d.Sessions)
	}
	return "没有活动会话"
}

// automationDriverCard 是一行驱动状态：图标 + 标题/说明 + 右侧「可用 / 不可用」状态与驱动名。
func automationDriverCard(icon components.IconName, d AutomationDriverStatus) ui.Element {
	tone, label := components.ToneFailed, "不可用"
	if d.Available {
		tone, label = components.ToneDone, "可用"
	}
	return components.SettingsCard(icon, d.Title, automationDriverDesc(d), func() {
		components.Status(label, tone)
		if d.Driver != "" {
			components.Tag(d.Driver)
		}
	})
}

// settingsAutomationSection 渲染桌面自动化分区（GET /api/automation/status）。
// 唯一的写操作是紧急停止（POST /api/automation/kill {stopped:true}），走两步确认；
// 清除紧急停止目前没有对应的 Actions 回调，因此已停止状态下只说明恢复方式，不放假按钮。
func settingsAutomationSection(m *Model, a Actions) {
	st := func() SettingsState { return m.Settings.Get() }
	busy := func() bool { return st().AutomationBusy }
	automationMemo := ui.NewMemoFunc(func() *AutomationStatus { return m.Settings.Get().Automation }, func(a, b *AutomationStatus) bool {
		if a == nil || b == nil {
			return a == b
		}
		return *a == *b
	})
	emergencyStopped := func() bool { cur := automationMemo.Get(); return cur != nil && cur.EmergencyStopped }

	settingsPageTitle("桌面自动化", "浏览器与桌面驱动的可用状态；紧急停止会立刻终止全部自动化会话。")

	ui.Show(func() bool { return st().AutomationError != "" }, func() {
		inlineMessage(func() string { return st().AutomationError }, components.ToneFailed)
	})
	ui.Show(func() bool { return st().AutomationNotice != "" }, func() {
		inlineMessage(func() string { return st().AutomationNotice }, components.ToneDone)
	})
	ui.Show(busy, func() {
		components.Status("正在加载…", components.ToneRunning).Style(components.MotionAppear)
	})

	// ---- 驱动状态 ----
	settingsGroupHeader("驱动状态", func() {
		refreshBtn := components.SubtleButton("刷新", func() {
			if a.OnRefreshAutomation != nil {
				a.OnRefreshAutomation()
			}
		})
		refreshBtn.Disabled(busy)
	})

	// 驱动卡从 memo 派生：ui.Show 的分支体不跟踪读取，所以条件与分支体都只读 memo。
	cardsMemo := ui.NewMemoFunc(func() []AutomationDriverStatus { return automationDriverCards(automationMemo.Get()) }, slices.Equal[[]AutomationDriverStatus])
	ui.Show(func() bool { return len(cardsMemo.Get()) == 0 }, func() {
		components.Muted("尚未加载驱动状态。")
	}, func() {
		// ui.For 是列表感知的：卡片读取正确归到 memo，不在 ui.Show 分支体里裸读。
		ui.Column().Style(s.Gap(components.SpaceS), s.MinWidth(0)).Children(func() {
			ui.For(cardsMemo, func(d AutomationDriverStatus) string { return d.Title }, func(d AutomationDriverStatus) {
				icon := components.IconDesktop
				if d.Title == "浏览器驱动" {
					icon = components.IconGlobe
				}
				automationDriverCard(icon, d)
			})
		})
	})

	// ---- 紧急停止 ----
	settingsCardWithBody(components.IconShield, "紧急停止", "立即停止所有浏览器与桌面自动化会话；停止后需要在这里恢复才能再次使用。", func() {
		ui.Show(emergencyStopped, func() {
			components.Badge("已紧急停止", components.ToneFailed).Style(components.MotionAppear)
		})
	}, func() {
		ui.Show(func() bool { return !emergencyStopped() && !m.SettingsAutomationConfirm.Get() }, func() {
			// 醒目危险样式（红字红描边 + 停止图标，ui-polish-2 第 2 轮默认）：紧急时一眼找到，但不是红色实底。
			btn := components.ButtonOf(components.ButtonDangerStrong, "紧急停止全部自动化", components.IconStop, func() {
				m.SettingsAutomationConfirm.Set(true)
			})
			btn.Disabled(busy).Style(s.AlignSelf(s.Start))
		})
		ui.Show(func() bool { return !emergencyStopped() && m.SettingsAutomationConfirm.Get() }, func() {
			ui.Row().Style(components.HRow, s.MinWidth(0), components.MotionAppear).Children(func() {
				components.BodyText("确认要停止全部自动化会话吗？")
				// 二次确认：「取消」在前，「确认停止」是危险按钮（不是蓝色主按钮）。
				components.SubtleButton("取消", func() { m.SettingsAutomationConfirm.Set(false) })
				confirmBtn := components.DangerStrongButton("确认停止", func() {
					m.SettingsAutomationConfirm.Set(false)
					if a.OnAutomationKill != nil {
						a.OnAutomationKill()
					}
				})
				confirmBtn.Disabled(busy)
			})
		})
		ui.Show(emergencyStopped, func() {
			ui.Row().Style(components.HRow, s.Gap(components.SpaceM), s.Align(s.Center), components.MotionAppear).Children(func() {
				components.Caption("已进入紧急停止状态。")
				resumeBtn := components.AccentButton("恢复自动化", func() {
					if a.OnAutomationResume != nil {
						a.OnAutomationResume()
					}
				})
				resumeBtn.Disabled(busy)
			})
		})
	})
}
