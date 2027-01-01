// AF03（检查器「改动」页与逐行对比弹窗）与 AF04（Goal 验收清单与证据卡片）。

package views

import (
	"fmt"
	"strings"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"agentfusion/native/internal/components"
)

/* ------------------------------------------- AF03: Inspector Changes Page */

func inspectorChangesPage(m *Model, a Actions) func() {
	return func() {
		inspectorScroll(func() {
			ui.Dynamic(func() {
				d := m.Detail.Get()
				if d == nil || len(d.TurnChanges) == 0 {
					inspectorCard("本轮项目改动", components.IconEdit, components.Text2Color, nil, func() {
						components.Muted("本会话尚无已记录的回合改动")
					})
					return
				}
				latest := d.TurnChanges[0]

				// Anti-false-negative warning banner when capture is incomplete or unavailable
				if latest.CaptureStatus != "complete" || len(latest.Warnings) > 0 {
					ui.Column().Label("改动记录完整性提示").Style(
						s.Background(components.AmberSoftColor), s.BorderWidth(1), s.BorderColor(components.AmberStrokeColor),
						s.Radius(components.RadiusCard), s.Padding(components.SpaceM), s.Gap(components.SpaceXS),
					).Children(func() {
						ui.Row().Style(components.HRow, s.Gap(components.SpaceXS)).Children(func() {
							components.Icon(components.IconWarn, components.IconSm, components.AmberColor)
							ui.Text("改动记录不完整，请核查").Style(components.BodyStrongText)
						})
						for _, w := range latest.Warnings {
							ui.Text(w).Style(components.CaptionText)
						}
					})
				}

				if latest.SummaryState == "incomplete" {
					inspectorCard("本轮项目改动", components.IconWarn, components.AmberColor, nil, func() {
						ui.Text("本次捕获不完整，无法确认是否没有改动。").Style(components.BodySecondaryText)
					})
					return
				}
				if latest.SummaryState == "no_changes" {
					inspectorCard("本轮项目改动", components.IconEdit, components.Text2Color, nil, func() {
						components.Muted("本轮没有检测到项目文件改动")
					})
					return
				}

				var controlled []TurnChangeItem
				var unattributed []TurnChangeItem
				for _, e := range latest.Entries {
					if e.Attribution == "unattributed" {
						unattributed = append(unattributed, e)
					} else {
						controlled = append(controlled, e)
					}
				}

				inspectorCard("本轮受控改动", components.IconEdit, components.Text2Color, func() int { return len(controlled) }, func() {
					if len(controlled) == 0 {
						components.Muted("无受控工具写入改动")
						return
					}
					ui.Column().Style(s.Gap(components.Space2XS), s.MinWidth(0), s.MarginX(-components.SpaceS)).Children(func() {
						for _, item := range controlled {
							changeEntryRow(latest.TurnID, item, a)
						}
					})
				})

				if len(unattributed) > 0 {
					inspectorCard("归属待确认", components.IconWarn, components.AmberColor, func() int { return len(unattributed) }, func() {
						ui.Text("以下变化来自终端命令或外部程序，未归入本轮受控编辑：").Style(components.MetaText)
						ui.Column().Style(s.Gap(components.Space2XS), s.MinWidth(0), s.MarginX(-components.SpaceS)).Children(func() {
							for _, item := range unattributed {
								changeEntryRow(latest.TurnID, item, a)
							}
						})
					})
				}
			})
		})
	}
}

func changeTypeTag(t string) (string, s.Color) {
	switch t {
	case "added":
		return "新增", components.GreenColor
	case "deleted":
		return "删除", components.RedColor
	default:
		return "修改", components.AccentTextColor
	}
}

func changeEntryRow(turnID string, item TurnChangeItem, a Actions) {
	tag, tint := changeTypeTag(item.ChangeType)
	var metaParts []string
	if item.DiffStatus == "ok" && (item.Additions > 0 || item.Deletions > 0) {
		metaParts = append(metaParts, fmt.Sprintf("+%d -%d", item.Additions, item.Deletions))
	}
	if item.Binary {
		metaParts = append(metaParts, "二进制")
	}
	if item.TooLarge {
		metaParts = append(metaParts, "超大文件")
	}
	if item.Incomplete {
		metaParts = append(metaParts, "记录不完整")
	}
	if item.DiffStatus == "baseline_unavailable" {
		metaParts = append(metaParts, "无基线")
	}
	meta := strings.Join(metaParts, " · ")

	ui.Button("").Label("查看改动 "+item.Path).OnClick(func() {
		if a.OnOpenDiff != nil {
			a.OnOpenDiff(turnID, item.ID)
		}
	}).Style(components.ListRow, components.HRow, s.Width(s.Fill), s.Padding(components.SpaceXSPlus, components.SpaceS), s.Gap(components.SpaceS)).Children(func() {
		ui.Text(tag).Style(components.MetaText, s.TextColor(tint), s.NoWrap(true))
		ui.Column().Style(s.Grow(1), s.MinWidth(0)).Children(func() {
			ui.Text(item.Path).Tooltip(item.Path).Style(components.BodyPlainText, s.SingleLine(true), s.MinWidth(0))
			if meta != "" {
				ui.Text(meta).Style(components.MetaText, s.SingleLine(true))
			}
		})
	})
}

/* ------------------------------------------- AF03: Line-by-Line Diff Modal */

func diffPreviewDialog(m *Model, a Actions) {
	_ = a
	open := ui.NewSignal(false)
	ui.Watch(func() *DiffPreviewState { return m.DiffPreview.Get() }, func(v, _ *DiffPreviewState) {
		open.Set(v != nil && v.Open)
	})
	ui.Watch(func() bool { return open.Get() }, func(v, _ bool) {
		if !v && m.DiffPreview.Peek() != nil {
			m.DiffPreview.Set(nil)
		}
	})
	ui.DialogBase(open, func(backdrop, panel ui.Element) {
		backdrop.Style(s.Background(components.SmokeColor), ui.Animate(components.TrFade)).OnClick(func() { open.Set(false) })
		panel.Style(
			s.Width(diffDialogWidth), s.MaxWidth(diffDialogWidth), s.Height(diffDialogHeight),
			s.Background(components.CardColor), s.Radius(components.RadiusCard),
			s.BorderWidth(1), s.BorderColor(components.StrokeColor), components.ShadowDialog,
			s.Padding(components.SpaceL), s.Gap(components.SpaceM), ui.Animate(trDialog),
		).Children(func() {
			ui.Dynamic(func() {
				dp := m.DiffPreview.Get()
				if dp == nil {
					return
				}
				tag, _ := changeTypeTag(dp.Entry.ChangeType)
				ui.Row().Style(components.HRow, s.Gap(components.SpaceS)).Children(func() {
					ui.Column().Style(s.Grow(1), s.MinWidth(0)).Children(func() {
						ui.Text(dp.Entry.Path).Style(components.BodyStrongText, s.SingleLine(true))
						sub := tag + " · " + dp.Entry.AttributionLabel
						if dp.Entry.DiffStatus == "ok" {
							sub += fmt.Sprintf(" · +%d -%d", dp.Entry.Additions, dp.Entry.Deletions)
						}
						ui.Text(sub).Style(components.MetaText)
					})
					components.IconButton("关闭差异对比", components.IconDismiss, func() { open.Set(false) })
				})

				if dp.Loading {
					components.Muted("正在加载逐行对比…")
					return
				}
				if dp.Error != "" {
					inlineMessage(func() string { return dp.Error }, components.ToneFailed)
					return
				}
				if dp.Entry.StatusNote != "" {
					ui.Column().Style(
						s.Background(components.AmberSoftColor), s.BorderWidth(1), s.BorderColor(components.AmberStrokeColor),
						s.Radius(components.RadiusControl), s.Padding(components.SpaceS, components.SpaceM),
					).Children(func() {
						ui.Text(dp.Entry.StatusNote).Style(components.CaptionText)
					})
				}

				if len(dp.Hunks) == 0 {
					components.Muted("无逐行差异可展示")
					return
				}

				ui.ScrollView().Label("逐行差异内容").Style(
					s.Grow(1), s.MinHeight(0), s.Width(s.Fill),
					s.Background(components.CodeBgColor), s.Radius(components.RadiusCard),
					s.Padding(components.SpaceS),
				).Children(func() {
					ui.Column().Style(s.Gap(components.SpaceXS), s.MinWidth(0)).Children(func() {
						for _, hunk := range dp.Hunks {
							ui.Text(hunk.Header).Style(components.MetaText, s.Font(components.FontMono), s.Padding(components.Space2XS, components.SpaceXS))
							for _, ln := range hunk.Lines {
								diffCodeRow(ln)
							}
						}
					})
				})
			})
		})
	})
}

func diffCodeRow(ln DiffLineView) {
	bg := s.Transparent
	prefix := " "
	txtColor := components.CodeTextColor
	switch ln.Type {
	case "add":
		bg = components.GreenSoftColor
		prefix = "+"
		txtColor = components.GreenColor
	case "del":
		bg = components.RedSoftColor
		prefix = "-"
		txtColor = components.RedColor
	}
	oldNum := ""
	if ln.OldLine > 0 {
		oldNum = itoa(ln.OldLine)
	}
	newNum := ""
	if ln.NewLine > 0 {
		newNum = itoa(ln.NewLine)
	}
	ui.Row().Style(components.HRow, s.Background(bg), s.Padding(0, components.SpaceXS), s.Gap(components.SpaceXS), s.MinWidth(0)).Children(func() {
		ui.Text(oldNum).Style(components.MetaText, s.Font(components.FontMono), s.Width(diffLineNumWidth), s.NoWrap(true))
		ui.Text(newNum).Style(components.MetaText, s.Font(components.FontMono), s.Width(diffLineNumWidth), s.NoWrap(true))
		ui.Text(prefix+" "+ln.Text).Selectable().Style(s.Font(components.FontMono), s.FontSize(components.FontSizeCaption), s.TextColor(txtColor), s.Grow(1), s.MinWidth(0))
	})
}

/* ------------------------------------------- AF04: Goal Checklist Card */

func goalCriterionTone(c GoalCriterionView) (string, components.Tone) {
	if c.Stale {
		return "已过期", components.ToneNeedsMe
	}
	switch c.Status {
	case "passed":
		return "通过", components.ToneDone
	case "failed":
		return "失败", components.ToneFailed
	case "blocked":
		return "阻塞", components.ToneNeedsMe
	default:
		return "待验证", components.TonePending
	}
}

// goalChecklistCard renders the persisted Goal acceptance checklist with live
// progress (e.g. "2/3"), explicit non-passed reasons, evidence items, and a
// re-verify trigger. Shared between Inspector and Review views.
func goalChecklistCard(m *Model, a Actions) {
	ui.Dynamic(func() {
		d := m.Detail.Get()
		if d == nil || d.GoalChecklist == nil || (!d.GoalMode && d.GoalChecklist.Total == 0) {
			return
		}
		gc := d.GoalChecklist
		title := "目标验收清单"
		badge := gc.Label
		if gc.PlanDraftOnly {
			badge = "草稿 · " + itoa(gc.Total) + " 条"
		}
		inspectorCard(title, components.IconCheckC, components.Text2Color, nil, func() {
			ui.Row().Style(components.HRow, s.Gap(components.SpaceS)).Children(func() {
				ui.Text("进度 " + badge).Style(components.BodyStrongText)
				if gc.Stale > 0 {
					ui.Text(itoa(gc.Stale)+" 条需重验").Style(components.MetaText, s.TextColor(components.AmberColor))
				}
				if gc.PlanDraftOnly {
					ui.Text("计划批准前仅拟定标准").Style(components.MetaText)
				}
			})
			if len(gc.Items) == 0 {
				components.Muted("尚未拆解验收标准")
				return
			}
			ui.Column().Style(s.Gap(components.SpaceS), s.MinWidth(0)).Children(func() {
				for _, item := range gc.Items {
					it := item
					statusLabel, tone := goalCriterionTone(it)
					ui.Column().Style(
						s.Background(components.LayerColor), s.Radius(components.RadiusControl),
						s.BorderWidth(1), s.BorderColor(components.DividerColor),
						s.Padding(components.SpaceS), s.Gap(components.SpaceXS), s.MinWidth(0),
					).Children(func() {
						ui.Row().Style(components.HRow, s.Gap(components.SpaceXS), s.MinWidth(0)).Children(func() {
							components.StatusDot(tone, components.DotSize)
							ui.Text(statusLabel).Style(components.MetaText, s.NoWrap(true))
							ui.Text(it.Description).Style(components.BodyMediumText, s.Grow(1), s.MinWidth(0))
							if it.Status == "passed" && !gc.PlanDraftOnly && a.OnRevalidateGoal != nil {
								components.ButtonOf(components.ButtonSubtle, "重验", components.IconRefresh, func() {
									a.OnRevalidateGoal(it.ID)
								}).Tooltip("标记证据过期并要求重新验证")
							}
						})
						if it.Status != "passed" && it.Reason != "" {
							ui.Text("原因：" + it.Reason).Style(components.MetaText)
						}
						for _, ev := range it.Evidence {
							e := ev
							evText := e.Summary
							if e.Kind == "artifact_version" && e.Version > 0 {
								evText = fmt.Sprintf("产物 %s v%d", e.Title, e.Version)
							} else if e.Kind == "source" && e.Path != "" {
								evText = "来源 " + e.Path
								if e.LineRange != "" {
									evText += "#" + e.LineRange
								}
							}
							if e.Stale {
								evText += "（已过期）"
							}
							if e.Kind == "artifact_version" && e.ArtifactID != "" && a.OnOpenArtifact != nil {
								ui.Button("").Label(evText).OnClick(func() {
									a.OnOpenArtifact(e.ArtifactID)
								}).Style(components.ListRow, components.HRow, s.Padding(components.Space2XS, components.SpaceXS)).Children(func() {
									components.Icon(components.IconDoc, components.IconSm, components.Text2Color)
									ui.Text(evText).Style(components.MetaText, s.SingleLine(true))
								})
							} else {
								ui.Text("· " + evText).Style(components.MetaText)
							}
						}
					})
				}
			})
		})
	})
}
