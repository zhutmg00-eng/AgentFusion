package views

import (
	"slices"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"agentfusion/native/internal/components"
)

// 会话回顾卡片（docs/product-update/03-aux-model.md §03）：进入会话时由入口调
// GET /api/sessions/:id/recap（这就是「真实打开」事件），show=true 时在最近消息与
// 输入框之间渲染。视图只呈现入口给的数据，不自己判断是否该展示。

// RecapSection 是一个区块的种类。
type RecapSection int

const (
	// RecapDone 是已完成（有证据：消息序号或产物引用）。
	RecapDone RecapSection = iota
	// RecapPending 是待确认。
	RecapPending
	// RecapNext 是下一步（区分用户安排与建议）。
	RecapNext
)

// String 是区块标题。
func (r RecapSection) String() string {
	switch r {
	case RecapDone:
		return "已完成"
	case RecapPending:
		return "待确认"
	default:
		return "下一步"
	}
}

// RecapItem 是回顾里的一个条目。
type RecapItem struct {
	Text string
	// Ref 是依据的消息序号（0 = 没有）；点击时定位到这条消息。
	Ref int
	// ArtifactName / ArtifactID 是引用的产物（可空）；点击时打开该产物预览。
	ArtifactID   string
	ArtifactName string
	// User 为真表示是用户明确安排的后续任务，假是标记清楚的建议。
	User bool
}

// Recap 是一份已生成的回顾。
type Recap struct {
	ID          string
	Sections    [3][]RecapItem
	GeneratedAt string
	CoveredSeq  int
	// Stale 为真：回顾落后于最新消息，显示「截至上次整理」。
	Stale bool
	// Fallback 为 "last_reply" 时没有有效摘要，只提供「查看上次回复」入口。
	Fallback string
	// NextStepDraft 是「填入下一步」写入输入框的文本。
	NextStepDraft string
}

// Visible 报告是否可以展开回顾卡片（至少一个区块有条目）。
func (r *Recap) Visible() bool {
	if r == nil {
		return false
	}
	// 没有有效摘要的 fallback 回顾（03-aux-model §03「直接打开原会话，提供『查看上次回复』」）
	// 也要可见：它只渲染一个「查看上次回复」入口。
	if r.Fallback == "last_reply" {
		return true
	}
	for _, s := range r.Sections {
		if len(s) > 0 {
			return true
		}
	}
	return false
}

// hasSections 报告回顾是否有任一非空区块。
func (r *Recap) hasSections() bool {
	for _, sec := range r.Sections {
		if len(sec) > 0 {
			return true
		}
	}
	return false
}

// recapItemsEqual 比较三个区块。
func recapItemsEqual(a, b [3][]RecapItem) bool {
	for i := range a {
		if !slices.Equal(a[i], b[i]) {
			return false
		}
	}
	return true
}

// ReflectionCandidate 是一条待确认的复盘候选（设置开启复盘时出现）。
type ReflectionCandidate struct {
	ID       string
	Title    string
	Problem  string
	Evidence []string
	Advice   string
}

// sessionRecapCard 是回顾卡片：一行灰字「上次整理 · 截至 <时间>」+ 最多三条区块卡 + 「填入下一步」。
// 审批与失败提示优先于回顾（approvalBar 在输入区上方，由 center 里的顺序保证）。
func sessionRecapCard(m *Model, a Actions) {
	// 用 Get 订阅 Recap；换了一份回顾（ID / Stale / Fallback 变化）时用 DynamicOn 重建整棵子树，
	// 回调内用 Peek() 读当前值（满足 mygo vet 静态检查且避免闭包捕获旧值）。
	ui.Show(func() bool {
		d := m.Detail.Get()
		return d != nil && !d.Running() && len(d.Approvals) == 0 && m.Recap.Get().Visible()
	}, func() {
		ui.DynamicOn(func() string {
			r := m.Recap.Get()
			if r == nil {
				return ""
			}
			stale := "0"
			if r.Stale {
				stale = "1"
			}
			return r.ID + "|" + stale + "|" + r.Fallback + "|" + r.NextStepDraft
		}, func(string) {
			r := m.Recap.Peek()
			if r == nil {
				return
			}
			recapCardBody(m, a, r)
		})
	})
}

// recapCardBody 渲染一份回顾的卡片内容（由 sessionRecapCard 按 ID 重建时调用）。
func recapCardBody(m *Model, a Actions, r *Recap) {
	// fallback（没有有效摘要）：不展开卡片，只给一个「查看上次回复」入口
	//（03-aux-model §03「没有有效摘要时直接打开原会话，提供『查看上次回复』」）。
	if r.Fallback == "last_reply" && !r.hasSections() {
		ui.Row().Style(components.HRow, s.PaddingX(components.SpaceL), components.MotionAppear).Children(func() {
			components.SubtleButton("查看上次回复", func() {
				if a.OnRecapJump != nil {
					a.OnRecapJump(0)
				}
			})
		})
		return
	}
	collapsed := ui.NewSignal(false)
	ui.Column().Style(components.WashSurface, s.Padding(components.SpaceM, components.SpaceXL), s.Gap(components.SpaceS), s.Shrink(0), s.MinWidth(0), components.MotionAppear).Label("会话回顾").Children(func() {
		ui.Row().Style(components.HRow).Children(func() {
			ui.Text("上次做到哪了").Style(s.FontSize(components.FontSizeBodyLarge), s.FontWeight(s.Bold), s.TextColor(components.TextColor))
			if r.Stale {
				components.Muted("截至上次整理")
			}
			ui.Spacer()
			if r.GeneratedAt != "" {
				ui.Text(r.GeneratedAt).Style(components.MetaText)
			}
			ui.Show(collapsed, func() {
				components.IconButton("展开回顾", components.IconChevD, func() { collapsed.Set(false) }).Tooltip("展开回顾")
			}, func() {
				components.IconButton("收起", components.IconChevU, func() { collapsed.Set(true); m.recapDismissed[r.ID] = true }).Tooltip("收起回顾")
			})
		})
		ui.Show(func() bool { return !collapsed.Get() }, func() {
			ui.ScrollView().Style(s.MaxHeight(156), s.Width(s.Fill), s.MinHeight(0)).Children(func() {
				ui.Column().Style(s.Gap(components.SpaceXS), s.MinWidth(0)).Children(func() {
					for sec, items := range r.Sections {
						for _, item := range items {
							if item.Text != "" {
								recapItemRow(a, RecapSection(sec), item)
							}
						}
					}
				})
			})
			if r.NextStepDraft == "" {
				return
			}
			ui.Row().Style(components.HRow, s.MinWidth(0)).Children(func() {
				ui.Show(func() bool { return m.TrimmedDraft() == "" && m.Markdown.Get() == "" }, func() {
					components.Caption("仅供回顾，发送消息后继续工作")
					ui.Spacer()
					components.SubtleButton("填入下一步", func() { m.FillDraft(r.NextStepDraft) }).Tooltip("填入输入框，不发送")
				}, func() {
					components.Muted("输入框已有内容")
					ui.Spacer()
					components.SubtleButton("追加", func() { m.AppendDraft(r.NextStepDraft) })
					components.SubtleButton("取消", func() { m.DismissRecap() })
				})
			})
		})
	})
}

func recapItemRow(a Actions, sec RecapSection, item RecapItem) {
	ui.Row().Style(s.Direction(s.Horizontal), s.Align(s.Start), s.Gap(components.SpaceM), s.MinWidth(0), s.PaddingY(components.SpaceXS)).Children(func() {
		ui.Text(sec.String()).Style(s.FontSize(components.FontSizeBody), s.FontWeight(s.Bold), s.Width(52), s.Shrink(0), s.TextColor(components.TextColor), s.LineHeight(components.LineHeightReading))
		text := item.Text
		if sec == RecapNext && !item.User {
			text = "建议：" + text
		}
		jump := func() {
			if item.ArtifactID != "" && a.OnRecapJumpArtifact != nil {
				a.OnRecapJumpArtifact(item.ArtifactID)
			} else if item.Ref > 0 && a.OnRecapJump != nil {
				a.OnRecapJump(item.Ref)
			}
		}
		linked := (item.ArtifactID != "" && a.OnRecapJumpArtifact != nil) || (item.Ref > 0 && a.OnRecapJump != nil)
		body := func() {
			ui.Text(text).Style(s.FontSize(components.FontSizeReading), s.LineHeight(components.LineHeightReading), s.TextColor(components.TextColor), s.MinWidth(0), s.Grow(1), s.Basis(0))
			if item.ArtifactName != "" {
				ui.Text(item.ArtifactName).Tooltip(item.ArtifactName).Style(components.MetaText, s.SingleLine(true), s.MaxWidth(160))
			}
			if linked {
				ui.Text("查看依据").Style(components.MetaText, s.TextColor(components.AccentTextColor), s.Shrink(0))
			}
		}
		style := s.Of(components.HRow, s.Grow(1), s.Basis(0), s.MinWidth(0), s.Padding(0), s.Gap(components.SpaceS))
		if linked {
			ui.Button("").Label(item.Text).Tooltip("查看依据 · "+item.Text).OnClick(jump).Style(components.ListRow, style).Children(body)
		} else {
			ui.Row().Style(style).Children(body)
		}
	})
}

// reflectionPrompt 是复盘候选的通知式提示（设置开启复盘时）：一条候选 + 确认 / 驳回。
// 不遮挡输入区，出现在会话反馈条的位置。
func reflectionPrompt(m *Model, a Actions) {
	ui.Show(func() bool { return len(m.ReflectionCandidates.Get()) > 0 }, func() {
		c := m.ReflectionCandidates.Peek()[0]
		ui.Row().Style(
			components.HRow, s.Gap(components.SpaceM), s.MinWidth(0), s.Shrink(0),
			s.Padding(components.SpaceS, components.SpaceL), components.WashSurface, components.MotionAppear,
		).Label("复盘候选").Children(func() {
			ui.Column().Style(s.Gap(2), s.Grow(1), s.MinWidth(0)).Children(func() {
				components.BodyStrong("任务复盘 · " + c.Title)
				if c.Problem != "" {
					ui.Text(c.Problem).Style(components.MetaText, s.MaxLines(2))
				}
			})
			components.AccentButton("确认", func() {
				m.ResolveReflectionCandidate(c.ID)
				if a.OnReflectionConfirm != nil {
					a.OnReflectionConfirm(c.ID)
				}
			})
			components.SubtleButton("驳回", func() {
				m.ResolveReflectionCandidate(c.ID)
				if a.OnReflectionDismiss != nil {
					a.OnReflectionDismiss(c.ID)
				}
			})
		})
	})
}

// reflectionCandidatesEqual 逐字段比较候选列表（Evidence 用 slices.Equal）。
func reflectionCandidatesEqual(a, b []ReflectionCandidate) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].ID != b[i].ID || a[i].Title != b[i].Title || a[i].Problem != b[i].Problem || a[i].Advice != b[i].Advice || !slices.Equal(a[i].Evidence, b[i].Evidence) {
			return false
		}
	}
	return true
}
