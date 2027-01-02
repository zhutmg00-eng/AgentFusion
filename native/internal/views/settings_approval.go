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
	{Key: "assist", Title: "自动审批（推荐）", Desc: "工作区内的读写直接放行；其他操作交给独立审批模型判断，它拿不准时再问你。"},
	{Key: "smart", Title: "智能审批（smart）", Desc: "只读检索、常规构建和工作区内编辑直接放行，其他操作按规则确认。"},
	{Key: "ask", Title: "逐项确认（ask）", Desc: "基础读取以外的操作逐项确认，适合高敏项目。"},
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

	settingsPageTitle("审批")

	ui.Show(func() bool { return st().ApprovalError != "" }, func() {
		inlineMessage(func() string { return st().ApprovalError }, components.ToneFailed)
	})
	ui.Show(func() bool { return st().ApprovalNotice != "" }, func() {
		inlineMessage(func() string { return st().ApprovalNotice }, components.ToneDone)
	})

	choices := func() []string {
		state := st()
		ids := []string{""}
		for _, opt := range state.Models {
			if opt.ID != "" {
				ids = append(ids, opt.ID)
			}
		}
		return ids
	}
	settingsGroupHeader("审批模式", func() {
		ui.Show(func() bool { return st().SavingApproval }, func() {
			components.Status("正在保存…", components.ToneRunning).Style(components.MotionAppear)
		})
		// 「当前：…」与选中卡上的「已生效」重复，ui-rich 删去。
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
	// 自动审批：审批模型（默认用辅助模型，没有就用当前对话模型，单独调用、不带对话）。
	ui.Show(func() bool { return st().ApprovalMode == "assist" }, func() {
		ui.Column().Style(s.Gap(components.SpaceS), s.MinWidth(0), s.PaddingTop(components.SpaceS)).Children(func() {
			ui.Row().Style(components.HRow, s.Gap(components.SpaceS), s.MinWidth(0)).Children(func() {
				ui.SelectNamed(m.SettingsReviewer, choices, func(id string) string {
					if id == "" {
						return "默认（辅助模型，否则当前模型）"
					}
					return id
				}).Label("审批模型").Style(s.MaxWidth(settingsControlWidth), s.MinWidth(0))
				components.Button("使用此审批模型", func() {
					if a.OnSetApprovalMode != nil {
						a.OnSetApprovalMode("assist")
					}
				}).Disabled(func() bool { return st().SavingApproval || m.SettingsReviewer.Get() == st().ApprovalReviewerSetting })
			})
			components.Caption(func() string {
				if st().ReviewUnavailable {
					return "审批模型不可用，当前转人工。请在模型设置里连接模型，或换一个审批模型。"
				}
				return "当前由 " + st().ApprovalReviewer + " 审批。它只收到操作摘要，不含对话内容，按模型用量计费。"
			})
			components.Caption("前台桌面接管始终问你；删除、联网提交、登录这类操作审批模型会转给你确认。")
		})
	})
	// ui-rich：删掉只有说明文字的「说明」分组（子代理审批沿用本页模式、永久授权下一阶段接入），
	// 那是给开发者看的交代，不是用户要操作的设置。
}

func ApprovalModeLabel(mode string) string {
	switch mode {
	case "assist":
		return "自动审批"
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
