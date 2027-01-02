package views

import (
	"slices"
	"strings"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"agentfusion/native/internal/components"
)

// 审批卡（PR8；ui-restraint 克制版）：固定在输入区上方，只在快照里有待裁决请求时出现。
//
//   - 中性浅底卡（WashColor，圆角 12，无描边无阴影），不再是整块琥珀横幅：左侧一个琥珀线框警示图标
//     是全卡唯一的颜色；标题「需要审批 · 工具」常规字重；目标路径等宽灰字、来源与原因是灰色元信息；
//   - 按钮：「查看参数 / 拒绝 / 本会话允许 / 永久允许…」是文字按钮，只有「允许一次」是深色实底
//     （默认操作）；前台接管（OnceOnly）只给「拒绝」与「允许一次」；多条请求时右上角「‹ 1 / N ›」翻页；
//   - 「永久允许…」不弹模态：在操作行就地换成二次确认卡，「取消」在前，「确认永久允许」是红字危险按钮
//     且不默认聚焦；确认状态复用 Model.ApprovalAlwaysConfirm；
//   - 裁决只调用 Actions.OnApproval：视图不移除请求、不假装已执行，409 不重放等都在控制器层。
//
// 动效：整卡出现/消失淡入上移（MotionAppear）；翻页时旧请求淡出收起、新请求自右 8 DIP 淡入；
// 二次确认卡原位淡入上移。减少动效时位移与高度立即到位，只保留淡入淡出。
// askBar 是「等用户回答」条（06-interactive-paradigms.md §1）：模型 ask_user 挂起时
// 出现在审批条上方——问题正文 + 候选项按钮（点选即作答）+ 自由输入 + 回答。
// 与审批条同一形态（WashSurface 浅底卡），一次一条、可翻页。
func askBar(m *Model, a Actions) {
	pending := ui.NewMemoFunc(func() []Ask {
		if d := m.Detail.Get(); d != nil {
			return d.Asks
		}
		return nil
	}, asksEqual)
	// 草稿按问题隔离，翻页不会把上一题的答案提交给下一题。
	drafts := make(map[string]*ui.Signal[string])
	ui.Watch(func() *SessionDetail { return m.Detail.Get() }, func(d, _ *SessionDetail) {
		var asks []Ask
		if d != nil {
			asks = d.Asks
		}
		for id := range drafts {
			if !slices.ContainsFunc(asks, func(q Ask) bool { return q.ID == id }) {
				delete(drafts, id)
			}
		}
	})
	page := ui.NewSignal(0)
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
	current := ui.NewMemoFunc(func() []Ask {
		as := pending.Get()
		if len(as) == 0 {
			return nil
		}
		return as[idx.Get():][:1]
	}, asksEqual)

	ui.Show(func() bool { return len(pending.Get()) > 0 }, func() {
		// 提问卡（参考 Alma 题卡）：粗体问题 + 右上角页码，编号选项行（点选即作答），自由输入，
		// 多题时底部是分页点与「下一题」。白底发丝线框，与浅底的审批卡区分「问你」与「等你批」。
		ui.Column().Label("用户提问").Style(
			s.Background(components.LayerColor), s.BorderWidth(1), s.BorderColor(components.HairlineColor), s.Radius(components.RadiusCard),
			s.Padding(components.WashPadY, components.WashPadX, components.SpaceSPlus, components.WashPadX),
			s.Gap(components.SpaceSPlus), s.Shrink(0), s.MinWidth(0), components.MotionAppear,
		).Children(func() {
			ui.For(current, func(ask Ask) string { return ask.ID }, func(ask Ask) {
				if drafts[ask.ID] == nil {
					drafts[ask.ID] = ui.NewSignal("")
				}
				askPage(drafts[ask.ID], ask, a, func() string {
					if n := len(pending.Get()); n > 1 {
						return itoa(idx.Get()+1) + "/" + itoa(n)
					}
					return ""
				})
			})
			ui.Show(func() bool { return len(pending.Get()) > 1 }, func() {
				ui.Row().Style(components.HRow, s.MinWidth(0)).Children(func() {
					prev := components.IconButton("上一条提问", components.IconChevL, func() {
						page.Set(max(0, idx.Peek()-1))
					})
					prev.Disabled(func() bool { return idx.Get() == 0 })
					ui.Spacer()
					components.PageDots(func() int { return len(pending.Get()) }, idx.Get)
					ui.Spacer()
					next := ui.Button("").Label("下一条提问").OnClick(func() {
						page.Set(min(len(pending.Peek())-1, idx.Peek()+1))
					}).Style(components.ListRow, components.HRow, s.Gap(components.Space2XS), s.Height(components.ControlHeight), s.PaddingX(components.SpaceS)).Children(func() {
						ui.Text("下一题").Style(components.SmallText)
						components.Icon(components.IconChevR, components.IconSm, components.MetaColor)
					})
					next.Disabled(func() bool { return idx.Get() >= len(pending.Get())-1 })
				})
			})
		})
	})
}

// asksEqual 比较两组提问（Ask 含 Options 切片，不能用 slices.Equal）。
func asksEqual(a, b []Ask) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].ID != b[i].ID || a[i].Question != b[i].Question || !slices.Equal(a[i].Options, b[i].Options) {
			return false
		}
	}
	return true
}

// askPage 是一条提问：粗体问题（右上角页码）、编号候选项（点选即作答）、自由输入与回答。
func askPage(draft *ui.Signal[string], ask Ask, a Actions, pager func() string) {
	answer := func(text string) {
		t := strings.TrimSpace(text)
		if t == "" || a.OnAnswerAsk == nil {
			return
		}
		a.OnAnswerAsk(ask.ID, t)
	}
	ui.Column().Style(s.Gap(components.SpaceSPlus), s.MinWidth(0), components.MotionApprovalPage).Children(func() {
		ui.Row().Style(s.Direction(s.Horizontal), s.Align(s.Start), s.Gap(components.SpaceM), s.MinWidth(0)).Children(func() {
			ui.Text(ask.Question).Selectable().Style(components.BodyStrongText, s.Grow(1), s.Basis(0), s.MinWidth(0))
			ui.Show(func() bool { return pager() != "" }, func() {
				ui.Text(pager).Style(components.MetaText, components.NumericText, s.NoWrap(true), s.Shrink(0))
			})
		})
		if len(ask.Options) > 0 {
			ui.Column().Style(s.Gap(components.SpaceXS), s.MinWidth(0)).Children(func() {
				for i, opt := range ask.Options {
					o := opt
					components.OptionRow(i+1, o, "回答："+o, func() { answer(o) })
				}
			})
		}
		ui.Row().Style(components.HRow, s.Gap(components.SpaceS), s.MinWidth(0)).Children(func() {
			placeholder := "输入回答…"
			if len(ask.Options) > 0 {
				placeholder = "或输入其他回答…"
			}
			ui.TextInput(draft).Placeholder(placeholder).OnSubmit(func() { answer(draft.Peek()) }).Label("回答输入").Style(s.Width(s.Fill), s.MinWidth(0))
			okBtn := components.AccentButton("回答", func() { answer(draft.Peek()) })
			okBtn.Disabled(func() bool { return strings.TrimSpace(draft.Get()) == "" })
		})
	})
}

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
		ui.Column().Label("审批请求").Style(
			components.WashSurface, s.Padding(components.WashPadY, components.WashPadX, components.SpaceSPlus, components.WashPadX),
			s.Gap(components.SpaceXSPlus), s.Shrink(0), s.MinWidth(0), components.MotionAppear,
		).Children(func() {
			ui.Row().Style(components.HRow, s.Gap(components.SpaceS), s.MinWidth(0)).Children(func() {
				components.Icon(components.IconWarn, components.IconMd, components.AmberColor)
				ui.Text(title).Tooltip(title).Style(components.BodyMediumText,
					s.SingleLine(true), s.MinWidth(0), s.Shrink(1))
				ui.Spacer()
				ui.Show(func() bool { return len(pending.Get()) > 1 }, func() {
					ui.Row().Style(components.HRow, s.Gap(0), components.MotionAppear).Children(func() {
						prev := components.IconButton("上一条审批", components.IconChevL, func() {
							page.Set(max(0, idx.Peek()-1))
						})
						prev.Disabled(func() bool { return idx.Get() == 0 })
						ui.Text(func() string {
							return itoa(idx.Get()+1) + " / " + itoa(len(pending.Get()))
						}).Style(components.MetaText, s.NoWrap(true), components.NumericText).
							ContentTransition(ui.ContentTransition{Numeric: true, Animation: components.SpringBase})
						next := components.IconButton("下一条审批", components.IconChevR, func() {
							page.Set(min(len(pending.Peek())-1, idx.Peek()+1))
						})
						next.Disabled(func() bool { return idx.Get() >= len(pending.Get())-1 })
					})
				})
			})
			ui.Column().Style(s.MinWidth(0), s.Overflow(s.Clip), s.PaddingLeft(components.IconMd+components.SpaceS)).Children(func() {
				ui.For(current, func(ap Approval) string { return ap.ID }, func(ap Approval) {
					approvalPage(m, ap, a)
				})
			})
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
	ui.Column().Style(s.Gap(components.SpaceXS), s.MinWidth(0), components.MotionApprovalPage).Children(func() {
		ui.Row().Style(components.HRow, s.Gap(components.SpaceS), s.MinWidth(0)).Children(func() {
			if ap.Target != "" {
				components.Mono(ap.Target).Tooltip(ap.Target).Style(s.TextColor(components.Text2Color), s.SingleLine(true), s.MinWidth(0), s.Shrink(1))
			}
			if ap.Source != "" {
				source := func() string {
					id := strings.TrimPrefix(ap.Source, "子代理 ")
					if d := m.Detail.Get(); d != nil && id != "" && id != ap.Source {
						for _, b := range d.Blocks {
							if b.Kind == KindSubagent && b.RunID == id && b.Title != "" {
								return "来源 子代理 " + b.Title
							}
						}
					}
					return "来源 " + ap.Source
				}
				ui.Text(source).Tooltip(ap.Source).Style(components.MetaText, s.SingleLine(true), s.MaxWidth(projectNameWidth), s.Shrink(0))
			}
		})
		if ap.Reason != "" {
			ui.Text("原因："+ap.Reason).Selectable().Style(components.MetaText, s.MinWidth(0))
		}
		if ap.Expires != "" {
			components.Muted(ap.Expires)
		}
		// 操作行：普通按钮与行内二次确认互换。文字按钮在前，唯一的实底主按钮「允许一次」在最右。
		ui.Show(confirming, func() {
			alwaysConfirmCard(m, ap, a)
		}, func() {
			ui.Row().Style(components.HRow, s.Gap(components.SpaceXS), s.Wrap(true), s.Justify(s.End), s.MarginTop(components.SpaceXS),
				s.MarginLeft(-(components.IconMd + components.SpaceS))).Children(func() {
				if ap.Detail != "" {
					components.ButtonOf(components.ButtonSubtle, "查看参数", components.IconEye, func() {
						showDetail.Set(!showDetail.Peek())
					}).Style(s.MarginLeft(-components.SpaceXS))
				}
				ui.Spacer()
				components.SubtleButton("拒绝", decide(DecideDeny))
				if ap.Tool == "browser_read_pages" && !ap.OnceOnly {
					components.SubtleButton("本会话允许", decide(DecideApproveSession))
				} else if !ap.OnceOnly {
					components.SubtleButton("本会话允许", decide(DecideApproveSession))
					components.SubtleButton("永久允许…", func() {
						copied := ap
						m.ApprovalAlwaysConfirm.Set(&copied)
					})
				}
				components.AccentButton("允许一次", decide(DecideApproveOnce)).Style(s.MarginLeft(components.SpaceXS))
			})
		})
		if ap.Detail != "" {
			ui.Show(showDetail.Get, func() {
				components.Mono(ap.Detail).Selectable().Style(
					s.TextColor(components.Text2Color), s.Padding(components.SpaceS, components.SpaceSPlus),
					s.Radius(components.RadiusControl), s.Background(components.CardColor), s.MinWidth(0),
					components.MotionExpand,
				)
			})
		}
	})
}

// alwaysConfirmCard 是「永久允许」的行内二次确认：白底发丝线卡片 + 红色警示图标 + 后果说明，
// 「取消」在前；「确认永久允许」是危险按钮，不默认聚焦。取消不放行任何东西。
func alwaysConfirmCard(m *Model, ap Approval, a Actions) {
	ui.Row().Label("永久允许二次确认").Style(
		components.HRow, s.Align(s.Start), s.Gap(components.SpaceM), s.Wrap(true),
		s.Padding(components.SpaceM, components.SpaceL), s.Radius(components.RadiusControl),
		s.Background(components.CardColor), s.BorderWidth(1), s.BorderColor(components.StrokeColor),
		s.MarginTop(components.SpaceXS), s.MarginLeft(-(components.IconMd + components.SpaceS)), components.MotionAppear,
	).Children(func() {
		components.Icon(components.IconWarn, components.IconMd, components.RedColor).Style(s.MarginTop(components.Space2XS))
		ui.Column().Style(s.Grow(1), s.Basis(0), s.MinWidth(confirmTextMinWidth), s.Gap(components.Space2XS)).Children(func() {
			components.BodyStrong("永久允许「" + approvalTitle(ap) + "」？")
			ui.Text("之后所有会话的同类请求都不再询问，请确认该操作安全可信。").Style(components.MetaText)
		})
		ui.Row().Style(components.HRow, s.Shrink(0), s.AlignSelf(s.Center)).Children(func() {
			components.SubtleButton("取消", func() { m.ApprovalAlwaysConfirm.Set(nil) })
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

// approvalTitle 是审批条上的一行标题：来源 + 工具。
func approvalTitle(ap Approval) string {
	switch {
	case ap.Source != "" && ap.Tool != "":
		return ap.Source + " 请求 " + ap.Tool
	case ap.Tool != "":
		return "请求 " + ap.Tool
	case ap.Source != "":
		return ap.Source + " 请求审批"
	default:
		return "需要审批"
	}
}
