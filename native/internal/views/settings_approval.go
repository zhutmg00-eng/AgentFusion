// 设置 · 审批分区。

package views

import (
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"agentfusion/native/internal/components"
)

type approvalModeOption struct {
	Key   string
	Title string
	Desc  string
}

var approvalModeOptions = []approvalModeOption{
	{Key: "smart", Title: "智能审批（smart）", Desc: "只读检索与低风险操作自动放行，文件修改、命令执行和外部动作需要确认。"},
	{Key: "ask", Title: "逐项确认（ask）", Desc: "所有工具调用在执行前都弹出审批，适合高敏项目与严格审计。"},
	{Key: "yolo", Title: "自动放行（yolo）", Desc: "常规工具自动放行以减少打断；硬阻断规则与前台桌面接管仍受服务端保护。"},
}

// radioMark 是可选卡片左侧的单选圆：选中时强调色实心 + 白点（缩放出现），未选中是描边空心圆。
// 形状本身区分选中与否，不只靠颜色。
func radioMark(selected func() bool) {
	ui.Box().Style(
		s.Width(components.IconLg), s.Height(components.IconLg), s.Radius(components.RadiusPill), s.Shrink(0),
		s.Align(s.Center), s.Justify(s.Center), s.BorderWidth(1),
		components.MotionStatus,
		s.Background(func() s.Color {
			if selected() {
				return components.AccentColor
			}
			return components.ControlFillColor
		}),
		s.BorderColor(func() s.Color {
			if selected() {
				return components.AccentColor
			}
			return components.StrokeStrongColor
		}),
	).Children(func() {
		ui.Show(selected, func() {
			ui.Box().Style(s.Width(components.SpaceS), s.Height(components.SpaceS), s.Radius(components.RadiusPill), s.Background(components.OnAccentColor),
				ui.Animate(components.TrOption), s.Enter(s.Scale(radioDotEnterScale), s.Opacity(0)), s.Exit(s.Scale(radioDotEnterScale), s.Opacity(0)))
		})
	})
}

func settingsApprovalSection(m *Model, a Actions) {
	st := func() SettingsState { return m.Settings.Get() }

	settingsPageTitle("审批", "决定工具调用何时停下来等你确认。以服务端返回为准，硬阻断与前台接管由服务端强制执行。")

	ui.Show(func() bool { return st().ApprovalError != "" }, func() {
		inlineMessage(func() string { return st().ApprovalError }, components.ToneFailed)
	})
	ui.Show(func() bool { return st().ApprovalNotice != "" }, func() {
		inlineMessage(func() string { return st().ApprovalNotice }, components.ToneDone)
	})

	settingsGroupHeader("审批模式", func() {
		ui.Show(func() bool { return st().SavingApproval }, func() {
			components.Status("正在保存…", components.ToneRunning).Style(components.MotionAppear)
		})
		ui.Text(func() string { return "当前：" + approvalModeLabel(st().ApprovalMode) }).
			Style(s.FontSize(components.FontSizeCaption), s.TextColor(components.Text2Color))
	})

	ui.Column().Style(s.Gap(components.SpaceS), s.MinWidth(0)).Children(func() {
		for _, opt := range approvalModeOptions {
			mode := opt
			selected := func() bool { return st().ApprovalMode == mode.Key }
			ui.Button("").Label(mode.Title).Selected(selected).OnClick(func() {
				if a.OnSetApprovalMode != nil && m.Settings.Peek().ApprovalMode != mode.Key {
					a.OnSetApprovalMode(mode.Key)
				}
			}).Disabled(func() bool { return st().SavingApproval }).Style(
				components.CardInteractive, ui.Animate(components.TrOption),
				s.Direction(s.Horizontal), s.Align(s.Center), s.Justify(s.Start), s.Gap(components.SpaceL),
				s.Padding(components.PadOptionY, components.PadCardX), s.Width(s.Fill), s.MinHeight(components.SettingsCardMinHeight),
				s.When(selected, components.SelectedAccent),
			).Children(func() {
				radioMark(selected)
				ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(components.GapTight), s.Align(s.Start)).Children(func() {
					ui.Row().Style(components.HRow).Children(func() {
						components.BodyStrong(mode.Title)
						ui.Show(selected, func() {
							components.Badge("已生效", components.ToneDone).Style(components.MotionAppear)
						})
					})
					components.Caption(mode.Desc)
				})
			})
		}
	})

	settingsGroupHeader("说明", nil)
	components.SettingsCard(components.IconBranch, "子代理审批", "子代理的写入、运行请求以「来源 子代理」出现在同一审批条，沿用这里的模式。", nil)
	components.SettingsCard(components.IconLock, "永久授权与审计记录", "按项目撤销永久授权、查看审计记录将在下一阶段接入，本页不放假开关。", func() {
		components.Status("下一阶段", components.TonePending)
	})
}

func approvalModeLabel(mode string) string {
	switch mode {
	case "ask":
		return "逐项确认（ask）"
	case "yolo":
		return "自动放行（yolo）"
	case "smart":
		return "智能审批（smart）"
	default:
		if mode == "" {
			return "未加载"
		}
		return mode
	}
}
