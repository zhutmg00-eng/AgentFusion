package views

import (
	"slices"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"agentfusion/native/internal/components"
)

// 审批 InfoBar（PR8）：固定在输入区上方，只在快照里有待裁决请求时出现。
//
//   - 琥珀「需要我」InfoBar：菱形 + 「需要审批 · 工具」+ 目标 + 来源 + 「1 / N」翻页；
//   - 按钮顺序：拒绝 / 本会话允许 / 永久允许… / 允许一次（强调色，即默认操作）；
//     前台接管（OnceOnly）只给「拒绝」与「允许一次」；
//   - 「永久允许…」不再弹模态：在操作行就地换成红描边的二次确认卡，「取消」在前，
//     「确认永久允许」是危险按钮且不默认聚焦；确认状态复用 Model.ApprovalAlwaysConfirm；
//   - 裁决只调用 Actions.OnApproval：视图不移除请求、不假装已执行，409 不重放等都在控制器层。
//
// 动效：整条出现/消失淡入上移（MotionAppear）；翻页时旧请求淡出收起、新请求自右 8 DIP 淡入；
// 二次确认卡原位淡入上移（MotionAppear，不收放高度：按钮立即可点）。减少动效时位移与高度立即到位，只保留淡入淡出。
func approvalBar(m *Model, a Actions) {
	pending := ui.NewMemoFunc(func() []Approval {
		if d := m.Detail.Get(); d != nil {
			return d.Approvals
		}
		return nil
	}, slices.Equal[[]Approval])
	page := ui.NewSignal(0)
	// idx 把翻页下标夹在 [0, N) 里：裁决后请求被服务端移除时自动落到仍存在的一条。
	idx := ui.NewMemo(func() int {
		n := len(pending.Get())
		i := page.Get()
		if i >= n {
			i = n - 1
		}
		if i < 0 {
			i = 0
		}
		return i
	})
	current := ui.NewMemoFunc(func() []Approval {
		ps := pending.Get()
		if len(ps) == 0 {
			return nil
		}
		return ps[idx.Get():][:1]
	}, slices.Equal[[]Approval])
	title := func() string {
		if c := current.Get(); len(c) > 0 && c[0].Tool != "" {
			return "需要审批 · " + c[0].Tool
		}
		return "需要审批"
	}

	ui.Show(func() bool { return len(pending.Get()) > 0 }, func() {
		components.InfoBar(components.ToneNeedsMe, title, components.InfoBarParts{
			Label: "审批请求",
			Trailing: func() {
				ui.Spacer()
				ui.Show(func() bool { return len(pending.Get()) > 1 }, func() {
					ui.Row().Style(components.HRow, s.Gap(components.SpaceXS), components.MotionAppear).Children(func() {
						prev := components.IconButton("上一条审批", components.IconChevL, func() {
							page.Set(max(0, idx.Peek()-1))
						})
						prev.Disabled(func() bool { return idx.Get() == 0 })
						ui.Text(func() string {
							return itoa(idx.Get()+1) + " / " + itoa(len(pending.Get()))
						}).Style(s.FontSize(components.FontSizeCaption), s.TextColor(components.Text2Color), s.NoWrap(true),
							s.Font(components.FontMono)).
							ContentTransition(ui.ContentTransition{Numeric: true, Animation: components.SpringBase})
						next := components.IconButton("下一条审批", components.IconChevR, func() {
							page.Set(min(len(pending.Peek())-1, idx.Peek()+1))
						})
						next.Disabled(func() bool { return idx.Get() >= len(pending.Get())-1 })
					})
				})
			},
			Message: func() {
				ui.Column().Style(s.MinWidth(0), s.Overflow(s.Clip)).Children(func() {
					ui.For(current, func(ap Approval) string { return ap.ID }, func(ap Approval) {
						approvalPage(m, ap, a)
					})
				})
			},
		})
	})
}

// approvalPage 是一条请求：来源、原因、目标、期限、参数全文与裁决操作。
func approvalPage(m *Model, ap Approval, a Actions) {
	decide := func(d ApprovalDecision) func() {
		return func() {
			if a.OnApproval != nil {
				a.OnApproval(ap.ID, d)
			}
		}
	}
	confirming := func() bool {
		c := m.ApprovalAlwaysConfirm.Get()
		return c != nil && c.ID == ap.ID
	}
	showDetail := ui.NewSignal(false)
	ui.Column().Style(s.Gap(components.SpaceS), s.MinWidth(0), components.MotionApprovalPage).Children(func() {
		ui.Row().Style(components.HRow, s.Gap(components.SpaceS+2), s.MinWidth(0)).Children(func() {
			if ap.Target != "" {
				components.Mono(ap.Target).Style(s.TextColor(components.TextColor), s.FontWeight(s.Semibold), s.SingleLine(true), s.MinWidth(0))
			}
			if ap.Source != "" {
				components.Caption("来源 "+ap.Source).Style(s.NoWrap(true), s.Shrink(0))
			}
		})
		if ap.Reason != "" {
			components.InfoMessage("原因："+ap.Reason).Style(s.TextColor(components.Text2Color), s.FontSize(components.FontSizeCaption))
		}
		if ap.Expires != "" {
			components.Muted(ap.Expires)
		}
		// 操作行：普通按钮与行内二次确认互换。
		ui.Show(confirming, func() {
			alwaysConfirmCard(m, ap, a)
		}, func() {
			ui.Row().Style(components.HRow, s.Wrap(true), s.Justify(s.End), s.MarginTop(components.SpaceXS)).Children(func() {
				if ap.Detail != "" {
					components.ButtonOf(components.ButtonSubtle, "查看参数", components.IconEye, func() {
						showDetail.Set(!showDetail.Peek())
					})
				}
				ui.Spacer()
				components.Button("拒绝", decide(DecideDeny))
				if !ap.OnceOnly {
					components.Button("本会话允许", decide(DecideApproveSession))
					components.Button("永久允许…", func() {
						copied := ap
						m.ApprovalAlwaysConfirm.Set(&copied)
					})
				}
				components.AccentButton("允许一次", decide(DecideApproveOnce))
			})
		})
		if ap.Detail != "" {
			ui.Show(showDetail.Get, func() {
				components.Mono(ap.Detail).Selectable().Style(
					s.TextColor(components.Text2Color), s.Padding(components.SpaceS, components.SpaceM-2),
					s.Radius(components.RadiusControl), s.Background(components.CardColor), s.MinWidth(0),
					components.MotionExpand,
				)
			})
		}
	})
}

// alwaysConfirmCard 是「永久允许」的行内二次确认：红描边卡片 + 警示图标 + 后果说明，
// 「取消」在前；「确认永久允许」是危险按钮，不默认聚焦。取消不放行任何东西。
func alwaysConfirmCard(m *Model, ap Approval, a Actions) {
	ui.Row().Label("永久允许二次确认").Style(
		components.HRow, s.Align(s.Start), s.Gap(components.SpaceM), s.Wrap(true),
		s.Padding(components.SpaceM, components.SpaceL), s.Radius(components.RadiusControl),
		s.Background(components.CardColor), s.BorderWidth(1), s.BorderColor(components.RedColor),
		s.MarginTop(components.SpaceXS), components.MotionAppear,
	).Children(func() {
		components.Icon(components.IconWarn, components.IconLg, components.RedColor).Style(s.MarginTop(1))
		ui.Column().Style(s.Grow(1), s.Basis(0), s.MinWidth(200), s.Gap(2)).Children(func() {
			components.BodyStrong("永久允许「" + approvalTitle(ap) + "」？")
			components.Caption("之后所有会话的同类请求都不再询问，请确认该操作安全可信。")
		})
		ui.Row().Style(components.HRow, s.Shrink(0), s.AlignSelf(s.Center)).Children(func() {
			components.Button("取消", func() { m.ApprovalAlwaysConfirm.Set(nil) })
			components.DangerButton("确认永久允许", func() {
				id := ap.ID
				m.ApprovalAlwaysConfirm.Set(nil)
				if a.OnApproval != nil {
					a.OnApproval(id, DecideApproveAlways)
				}
			})
		})
	})
}
