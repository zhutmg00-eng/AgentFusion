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
	// 用 Get 订阅 Recap；换了一份回顾（ID 不同）时用 DynamicOn 按 ID 重建整棵子树，
	// 否则闭包会继续捕获上一份回顾的 r（区块、NextStepDraft、fallback 全是旧值）。
	ui.Show(func() bool { return m.Recap.Get().Visible() }, func() {
		ui.DynamicOn(func() string {
			if r := m.Recap.Get(); r != nil {
				return r.ID
			}
			return ""
		}, func(string) {
			r := m.Recap.Get()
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
	ui.Column().Style(
		components.WashSurface, s.Padding(components.SpaceM, components.SpaceL), s.Gap(components.SpaceS),
		s.Shrink(0), s.MinWidth(0), components.MotionAppear,
	).Label("会话回顾").Children(func() {
		ui.Row().Style(components.HRow, s.Gap(components.SpaceS), s.MinWidth(0)).Children(func() {
			components.QuietStatus("上次整理", components.TonePending)
			if r.Stale {
				components.Muted("截至上次整理")
			}
			ui.Spacer()
			components.SubtleButton("收起", func() { m.DismissRecap() })
		})
		for _, sec := range []RecapSection{RecapDone, RecapPending, RecapNext} {
			for i, item := range r.Sections[sec] {
				if i >= 3 {
					break
				}
				recapItemRow(m, a, sec, item)
			}
		}
		if r.NextStepDraft != "" {
			// 渲染期不能有副作用：按草稿是否为空切换按钮，真正的写入只在点击时发生
			//（01-natural-dialog §03「填入下一步只写入输入框」）。两个分支都是独立
			// 的 Row，让 ui.Show 直接订阅 Draft，用户输入后按钮组才会随之切换。
			ui.Show(func() bool { return m.TrimmedDraft() == "" }, func() {
				ui.Row().Style(components.HRow, s.Gap(components.SpaceS)).Children(func() {
					components.SubtleButton("填入下一步", func() { m.FillDraft(m.Recap.Peek().NextStepDraft) })
				})
			}, func() {
				// 已有草稿：提供追加或取消，不覆盖用户已写的内容。
				ui.Row().Style(components.HRow, s.Gap(components.SpaceS)).Children(func() {
					components.Muted("输入框已有内容")
					components.SubtleButton("追加", func() { m.AppendDraft(m.Recap.Peek().NextStepDraft) })
					components.SubtleButton("取消", func() { m.DismissRecap() })
				})
			})
			return
		}
	})
}

// recapItemRow 是一个区块条目：区块标签（灰字）+ 正文；有依据时可点击定位原消息或产物。
func recapItemRow(m *Model, a Actions, sec RecapSection, item RecapItem) {
	label := sec.String()
	if sec == RecapNext && item.User {
		label = "你安排的下一步"
	}
	onClick := func() {
		switch {
		case item.ArtifactID != "" && a.OnRecapJumpArtifact != nil:
			a.OnRecapJumpArtifact(item.ArtifactID)
		case item.Ref > 0 && a.OnRecapJump != nil:
			a.OnRecapJump(item.Ref)
		}
	}
	clickable := (item.ArtifactID != "" && a.OnRecapJumpArtifact != nil) || (item.Ref > 0 && a.OnRecapJump != nil)
	text := components.BodyText(item.Text)
	if !clickable {
		ui.Row().Style(components.HRow, s.Gap(components.SpaceS), s.MinWidth(0)).Children(func() {
			ui.Text(label).Style(components.MetaText, s.Shrink(0))
			text.Style(s.MinWidth(0))
		})
		return
	}
	ui.Button("").Label(item.Text).OnClick(onClick).Style(
		components.ListRow, s.Direction(s.Horizontal), s.Align(s.Start), s.Gap(components.SpaceS),
		s.Padding(0, components.SpaceS), s.Width(s.Fill), s.MinWidth(0), s.Radius(components.RadiusRow),
	).Children(func() {
		ui.Text(label).Style(components.MetaText, s.Shrink(0))
		ui.Column().Style(s.Gap(2), s.Grow(1), s.MinWidth(0)).Children(func() {
			ui.Text(item.Text).Style(s.FontSize(components.FontSizeBody), s.LineHeight(components.LineHeightBody), s.TextColor(components.TextColor), s.MinWidth(0))
			if item.ArtifactName != "" {
				ui.Text(item.ArtifactName).Style(components.MetaText, s.SingleLine(true))
			}
		})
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
