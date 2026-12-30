package views

import (
	"fmt"
	"slices"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"agentfusion/native/internal/components"
)

// skillInfoEqual compares two skills field by field (SkillInfo is comparable,
// so slices.Equal would do; this keeps the memo signature explicit).
func skillInfoEqual(a, b SkillInfo) bool {
	return a == b
}

// skillSourceLabel maps the server source to the Chinese tag shown in the list.
func skillSourceLabel(source string) string {
	switch source {
	case "builtin":
		return "内置"
	case "workspace":
		return "工作区"
	default:
		return source
	}
}

// skillProposalStatus returns the Chinese label and tone for a proposal status.
func skillProposalStatus(status string) (string, components.Tone) {
	switch status {
	case "proposed":
		return "待审核", components.TonePending
	case "approved":
		return "已通过", components.ToneDone
	case "adopted":
		return "已采纳", components.ToneDone
	case "rejected":
		return "已拒绝", components.ToneFailed
	case "deferred":
		return "暂缓", components.ToneRunning
	default:
		return status, components.TonePending
	}
}

// settingsSkillsSection 渲染技能分区（GET /api/skills + /api/skills/proposals）。
// 已加载技能只读展示；提案经「通过」后再「采纳」才会写入技能目录，两步都走真实回调。
func settingsSkillsSection(m *Model, a Actions) {
	st := func() SettingsState { return m.Settings.Get() }

	settingsPageTitle("技能", "已加载技能与技能提案；提案经审核后采纳才会写入技能目录。")

	ui.Show(func() bool { return st().SkillsError != "" }, func() {
		inlineMessage(func() string { return st().SkillsError }, components.ToneFailed)
	})
	ui.Show(func() bool { return st().SkillsNotice != "" }, func() {
		inlineMessage(func() string { return st().SkillsNotice }, components.ToneDone)
	})
	ui.Show(func() bool { return st().SkillsBusy }, func() {
		components.Status("正在加载…", components.ToneRunning).Style(components.MotionAppear)
	})

	// ---- 已加载技能 ----
	skillsMemo := ui.NewMemoFunc(func() []SkillInfo { return m.Settings.Get().Skills }, func(a, b []SkillInfo) bool { return slices.EqualFunc(a, b, skillInfoEqual) })
	settingsGroupHeader("已加载技能", func() {
		ui.Text(func() string { return fmt.Sprintf("共 %d 个", len(skillsMemo.Get())) }).
			Style(s.FontSize(components.FontSizeCaption), s.TextColor(components.Text2Color))
		scanBtn := components.SubtleButton("重新扫描", func() {
			if a.OnRefreshSkills != nil {
				a.OnRefreshSkills()
			}
		})
		scanBtn.Disabled(func() bool { return st().SkillsBusy })
	})

	ui.Show(func() bool { return len(skillsMemo.Get()) == 0 }, func() {
		components.EmptyStateCompact(components.IconSkill, "暂无已加载技能", "点「重新扫描」读取内置与工作区技能", nil)
	}, func() {
		ui.Column().Style(components.CardSurface, s.Padding(components.PadRowY, 0), s.MinWidth(0), s.Shrink(0), s.Overflow(s.Clip)).Children(func() {
			ui.For(skillsMemo, func(item SkillInfo) string { return item.Name + "\x00" + item.SourcePath }, func(item SkillInfo) {
				ui.Row().Style(
					components.HRow, s.Width(s.Fill), s.Align(s.Center), s.Gap(components.SpaceM),
					s.Padding(components.PadRowY, components.PadCardX), s.MinHeight(components.ControlHeight+components.PadRowY),
				).Children(func() {
					ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(components.GapTight)).Children(func() {
						components.BodyStrong(item.Name)
						if item.Description != "" {
							components.Caption(item.Description)
						}
						if item.WhenToUse != "" {
							components.Caption("适用：" + item.WhenToUse)
						}
					})
					components.Tag(skillSourceLabel(item.Source))
				})
			})
		})
	})

	// ---- 技能提案 ----
	proposalsMemo := ui.NewMemoFunc(func() []SkillProposal { return m.Settings.Get().SkillProposals }, func(a, b []SkillProposal) bool { return slices.EqualFunc(a, b, skillProposalEqual) })
	settingsGroupHeader("技能提案", func() {
		ui.Text(func() string { return fmt.Sprintf("共 %d 条", len(proposalsMemo.Get())) }).
			Style(s.FontSize(components.FontSizeCaption), s.TextColor(components.Text2Color))
	})

	ui.Show(func() bool { return st().SkillReport != nil }, func() {
		ui.Dynamic(func() {
			r := st().SkillReport
			if r == nil {
				return
			}
			ui.Row().Style(components.HRow, s.Wrap(true), s.Align(s.Center)).Children(func() {
				for _, c := range []struct {
					n    int
					text string
					tone components.Tone
				}{
					{r.Proposed, "待审", components.TonePending},
					{r.Approved, "已通过", components.ToneDone},
					{r.Adopted, "已采纳", components.ToneDone},
					{r.Rejected, "已拒绝", components.ToneFailed},
					{r.Deferred, "暂缓", components.ToneRunning},
				} {
					if c.n > 0 {
						components.Badge(fmt.Sprintf("%s %d", c.text, c.n), c.tone)
					}
				}
			})
		})
	})

	ui.Show(func() bool { return len(proposalsMemo.Get()) == 0 }, func() {
		components.EmptyStateCompact(components.IconSparkle, "暂无技能提案", "", nil)
	}, func() {
		ui.Column().Style(s.Gap(components.SpaceS), s.MinWidth(0)).Children(func() {
			ui.For(proposalsMemo, func(p SkillProposal) string { return p.ID }, func(p SkillProposal) {
				statusLabel, statusTone := skillProposalStatus(p.Status)
				ui.Column().Style(components.CardSurface, s.Padding(components.SpaceM, components.PadCardX), s.Gap(components.SpaceS), s.MinWidth(0), s.Shrink(0)).Children(func() {
					ui.Row().Style(components.HRow, s.MinWidth(0)).Children(func() {
						components.BodyStrong(p.Title)
						components.Badge(statusLabel, statusTone)
						ui.Spacer()
						shown := 0
						for _, tag := range p.Tags {
							if tag == "" {
								continue
							}
							if shown == 3 {
								break
							}
							components.Tag(tag)
							shown++
						}
					})
					if p.Body != "" {
						ui.Text(p.Body).Style(s.FontSize(components.FontSizeCaption), s.LineHeight(components.LineHeightCaption), s.TextColor(components.Text2Color), s.SingleLine(true), s.MinWidth(0)).
							Tooltip(func() string {
								if len([]rune(p.Body)) > 60 {
									return p.Body
								}
								return ""
							})
					}
					switch p.Status {
					case "proposed", "deferred":
						ui.Row().Style(components.HRow, s.Justify(s.End)).Children(func() {
							adopt := components.SubtleButton("通过", func() {
								if a.OnReviewSkillProposal != nil {
									a.OnReviewSkillProposal(p.ID, "adopt")
								}
							})
							adopt.Label("通过 " + p.Title)
							adopt.Disabled(func() bool { return st().SkillsBusy })
							reject := components.SubtleButton("拒绝", func() {
								if a.OnReviewSkillProposal != nil {
									a.OnReviewSkillProposal(p.ID, "reject")
								}
							})
							reject.Label("拒绝 " + p.Title)
							reject.Disabled(func() bool { return st().SkillsBusy })
						})
					case "approved":
						ui.Row().Style(components.HRow, s.Justify(s.End)).Children(func() {
							btn := components.AccentButton("采纳", func() {
								if a.OnAdoptSkillProposal != nil {
									a.OnAdoptSkillProposal(p.ID)
								}
							})
							btn.Label("采纳 " + p.Title)
							btn.Disabled(func() bool { return st().SkillsBusy })
						})
					}
				})
			})
		})
	})
}
