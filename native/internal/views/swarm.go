// Swarm 看板（docs/SWARM.md）：中栏输入框上方一条 swarm 概览，右侧看板面板三页——
// 看板（消息流，谁 → 谁、什么类型）、成员（名册与当前动作）、关系图（谁点名了谁，可回放）。
//
// 版式遵守 ui-restraint（docs/UI_RESTRAINT.md）：分组靠浅底与留白，层级靠字重与灰阶；
// 彩色只有状态小圆点与成员头像；消息不加卡片外框，只有协调者的分派与收尾是浅底块。

package views

import (
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"agentfusion/native/internal/components"
)

// SwarmPaneWidth 是看板面板宽度：比检查器宽，够放下一条带点名的消息。
const SwarmPaneWidth = 440

// 消息正文超过这么多行时先折叠，点「展开」看全文。
const swarmFoldLines = 8

var swarmRoleLabel = map[string]string{"coordinator": "协调者", "worker": "执行者", "verifier": "验证者", "scout": "调研员"}

var swarmKindLabel = map[string]string{
	"task": "分派", "update": "进展", "question": "提问", "answer": "答复", "result": "结果",
	"review": "评审", "verdict": "结论", "system": "系统", "done": "收尾",
}

var swarmStateLabel = map[string]string{"spawning": "启动中", "active": "工作中", "waiting": "待命", "done": "已完成", "killed": "已移除"}

func swarmMemberTone(state string) components.Tone {
	switch state {
	case "active", "spawning":
		return components.ToneRunning
	case "done":
		return components.ToneDone
	case "killed":
		return components.ToneFailed
	default:
		return components.TonePending
	}
}

func swarmStatusTone(v *SwarmView) components.Tone {
	if v == nil {
		return components.TonePending
	}
	switch v.Status {
	case SwarmRunning:
		return components.ToneRunning
	case SwarmDone:
		return components.ToneDone
	case SwarmFailed:
		return components.ToneFailed
	default:
		return components.TonePending
	}
}

func swarmOf(m *Model) *SwarmView {
	if d := m.Detail.Get(); d != nil {
		return d.Swarm
	}
	return nil
}

func roleLabel(role string) string {
	if l, ok := swarmRoleLabel[role]; ok {
		return l
	}
	return role
}

// swarmSummary 是概览与面板共用的一行灰字：「3 名成员工作中 · 24 条消息」。
func swarmSummary(v *SwarmView) string {
	if v == nil {
		return ""
	}
	head := v.Status.Label()
	if v.Running() {
		if n := v.Working(); n > 0 {
			head = fmt.Sprintf("Orchestrator 调度中 · %d 名成员工作中", n)
		} else {
			head = "Orchestrator 规划调度中"
		}
	}
	return fmt.Sprintf("%s · %d 名成员 · %d 条消息", head, v.Workers(), v.PostCount)
}

// ---------- 中栏概览 ----------

// swarmStrip 是输入框上方的 swarm 概览：成员头像、标题、状态与「打开看板」。
func swarmStrip(m *Model, a Actions) {
	p := swarmFor(m)
	ui.Show(func() bool { return swarmOf(m) != nil }, func() {
		ui.Row().Label("Swarm 概览").Style(
			components.WashSurface, components.HRow, s.Gap(components.SpaceM),
			s.Padding(components.SpaceSPlus, components.SpaceM, components.SpaceSPlus, components.SpaceM),
			s.MinWidth(0), s.Shrink(0), components.MotionAppear,
		).Children(func() {
			avatarStack(m)
			ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(components.Space2XS)).Children(func() {
				ui.Text(func() string {
					if v := swarmOf(m); v != nil {
						return "Swarm · " + v.Title
					}
					return ""
				}).Style(components.BodyMediumText, s.SingleLine(true), s.Ellipsis("…"), s.MinWidth(0))
				components.DynamicQuietStatus(func() string { return swarmSummary(swarmOf(m)) }, func() components.Tone { return swarmStatusTone(swarmOf(m)) })
			})
			ui.Show(func() bool { return p.open.Get() }, func() {
				components.SubtleButton("收起看板", func() { m.CloseSwarm() })
			}, func() {
				components.Button("打开看板", func() { m.OpenSwarm("") })
			})
		})
	})
}

// avatarStack 是叠放的成员头像（最多 5 个，其余显示「+N」）。
func avatarStack(m *Model) {
	names := ui.NewMemoFunc(func() []string {
		v := swarmOf(m)
		if v == nil {
			return nil
		}
		var out []string
		for _, mem := range v.Members {
			if mem.State != "killed" {
				out = append(out, mem.Name)
			}
		}
		return out
	}, slices.Equal[[]string])
	ui.Row().Style(s.Direction(s.Horizontal), s.Align(s.Center), s.Shrink(0)).Children(func() {
		ui.For(func() []string {
			list := names.Get()
			if len(list) > 5 {
				list = list[:5]
			}
			return list
		}, func(n string) string { return n }, func(n string) {
			ui.Row().Style(s.Radius(14), s.Padding(2), s.Background(components.WashColor), s.MarginLeft(-6), s.Shrink(0)).Children(func() {
				components.Avatar(n, 24)
			})
		})
		ui.Show(func() bool { return len(names.Get()) > 5 }, func() {
			ui.Text(func() string { return "+" + strconv.Itoa(len(names.Get())-5) }).Style(components.MetaText, s.MarginLeft(components.SpaceXS))
		})
	}).Style(s.PaddingLeft(6))
}

// ---------- 右侧面板 ----------

// swarmPane 是看板面板：标题区 + 三页（看板 / 成员 / 关系图）。宽屏右栏与窄屏抽屉共用。
func swarmPane(m *Model, a Actions, extra ...s.Attr) {
	p := swarmFor(m)
	attrs := append([]s.Attr{
		s.Background(components.LayerAltColor),
		s.Padding(components.PadPanelY, components.PadPanelX), s.Gap(components.SpaceM), s.MinWidth(0), s.Shrink(0),
	}, extra...)
	ui.Column().Label("Swarm 看板").Style(attrs...).Children(func() {
		ui.Row().Style(components.HRow, s.MinWidth(0)).Children(func() {
			components.Icon(components.IconPeople, components.IconMd, components.Text2Color)
			ui.Text(func() string {
				if v := swarmOf(m); v != nil {
					return v.Title
				}
				return "Swarm"
			}).Style(components.BodyStrongText, s.SingleLine(true), s.Ellipsis("…"), s.Grow(1), s.MinWidth(0))
			components.IconButton("关闭看板", components.IconDismiss, func() { m.CloseSwarm() })
		})
		ui.Column().Style(s.Gap(components.SpaceXS), s.MinWidth(0), s.Shrink(0)).Children(func() {
			components.DynamicQuietStatus(func() string { return swarmSummary(swarmOf(m)) }, func() components.Tone { return swarmStatusTone(swarmOf(m)) })
			ui.Text(func() string {
				if v := swarmOf(m); v != nil {
					return v.Objective
				}
				return ""
			}).Style(components.CaptionText, s.MaxLines(2), s.Ellipsis("…"), s.MinWidth(0))
			swarmWorkspaceLine(m, a)
		})
		ui.Tabs(p.tab, "看板", "成员", "关系图").Style(s.Shrink(0))
		ui.Column().Role(ui.RoleTabPanel).Style(s.Grow(1), s.MinHeight(0), s.MinWidth(0)).Children(func() {
			for i, page := range []func(){swarmBoardPage(m), swarmMembersPage(m), swarmGraphPage(m)} {
				ui.Column().Style(s.Grow(1), s.MinHeight(0), s.MinWidth(0)).
					Hidden(func() bool { return p.tab.Get() != i }).Children(page)
			}
		})
	})
}

// swarmWorkspaceLine 说明改动落在哪里：进行中是「独立工作副本」，结束后是集成结果的去向。
func swarmWorkspaceLine(m *Model, a Actions) {
	confirming := ui.NewSignal(false)
	ui.Show(func() bool { v := swarmOf(m); return v != nil && (v.Landing != nil || v.Isolated || v.Drafts) }, func() {
		ui.Column().Style(s.Gap(components.Space2XS), s.MinWidth(0)).Children(func() {
			components.DynamicQuietStatus(func() string {
				v := swarmOf(m)
				if v == nil {
					return ""
				}
				if v.Landing != nil {
					return v.Landing.Label()
				}
				if v.Running() && v.Drafts {
					return "分稿模式：成员只写自己负责的文件，原文件改动前自动备份"
				}
				if v.Running() {
					return "执行者在各自的工作副本里改动，复核通过后一次性应用到项目"
				}
				return "项目未改动"
			}, func() components.Tone {
				v := swarmOf(m)
				switch {
				case v == nil || v.Landing == nil:
					return components.TonePending
				case v.Landing.Drafts && v.Landing.Restored:
					return components.TonePending
				case v.Landing.OK:
					return components.ToneDone
				case v.Landing.Stopped:
					return components.TonePending
				default:
					return components.ToneFailed
				}
			})
			ui.Show(func() bool { v := swarmOf(m); return v != nil && v.Landing != nil && v.Landing.PatchPath != "" }, func() {
				ui.Text(func() string {
					if v := swarmOf(m); v != nil && v.Landing != nil {
						return v.Landing.PatchPath
					}
					return ""
				}).Selectable().Style(components.MonoSmallText, s.MaxLines(2), s.Ellipsis("…"), s.MinWidth(0))
			})
			// 分稿模式结束后：一键还原（先确认，避免误点覆盖文件）。
			ui.Show(func() bool {
				v := swarmOf(m)
				return a.OnRestoreSwarm != nil && v != nil && !v.Running() && v.Landing != nil && v.Landing.Restorable && !v.Landing.Restored
			}, func() {
				ui.Row().Style(components.HRow, s.Gap(components.SpaceS), s.PaddingTop(components.Space2XS), s.MinWidth(0)).Children(func() {
					ui.Show(func() bool { return confirming.Get() }, func() {
						ui.Text("把这些文件恢复到 swarm 之前？新建的文件会被删除。").Style(components.CaptionText, s.Shrink(1), s.MinWidth(0))
						components.SubtleButton("取消", func() { confirming.Set(false) })
						components.Button("还原", func() {
							confirming.Set(false)
							a.OnRestoreSwarm()
						})
					}, func() {
						components.SubtleButton("还原改动", func() { confirming.Set(true) })
					})
				})
			})
		})
	})
}

// ---------- 看板页 ----------

func postsEqual(a, b []SwarmPost) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].Seq != b[i].Seq || len(a[i].Body) != len(b[i].Body) {
			return false
		}
	}
	return true
}

func swarmBoardPage(m *Model) func() {
	return func() {
		p := swarmFor(m)
		posts := ui.NewMemoFunc(func() []SwarmPost {
			v := swarmOf(m)
			if v == nil {
				return nil
			}
			who := p.filter.Get()
			if who == "" {
				return v.Posts
			}
			out := make([]SwarmPost, 0, len(v.Posts))
			for _, post := range v.Posts {
				if post.Concerns(who) {
					out = append(out, post)
				}
			}
			return out
		}, postsEqual)
		members := ui.NewMemoFunc(func() []string {
			var out []string
			if v := swarmOf(m); v != nil {
				for _, mem := range v.Members {
					out = append(out, mem.Name)
				}
			}
			return out
		}, slices.Equal[[]string])

		ui.Column().Style(s.Grow(1), s.MinHeight(0), s.MinWidth(0), s.Gap(components.SpaceS)).Children(func() {
			// 成员筛选：「全部」+ 每个成员；选中是浅底 + 深字。
			ui.Row().Label("按成员筛选").Style(components.HRow, s.Wrap(true), s.Gap(components.SpaceXS), s.MinWidth(0), s.Shrink(0)).Children(func() {
				filterChip(p, "", "全部")
				ui.For(members, func(n string) string { return n }, func(n string) {
					filterChip(p, n, "@"+n)
				})
			})
			ui.Show(func() bool { return len(posts.Get()) == 0 }, func() {
				ui.Column().Style(s.Grow(1), s.Align(s.Center), s.Justify(s.Center)).Children(func() {
					components.Muted("还没有消息")
				})
			}, func() {
				ui.ScrollView().FollowEnd().Label("看板消息").Style(s.Grow(1), s.MinHeight(0), s.MinWidth(0)).Children(func() {
					ui.Column().Style(s.Gap(components.SpaceL), s.MinWidth(0), s.PaddingBottom(components.SpaceS), s.PaddingRight(components.SpaceXS)).Children(func() {
						ui.For(posts, func(post SwarmPost) int { return post.Seq }, func(post SwarmPost) {
							swarmPostRow(m, post)
						})
					})
				})
			})
		})
	}
}

func filterChip(p *swarmPanel, name, label string) {
	selected := func() bool { return p.filter.Get() == name }
	ui.Button("").Label(label).Selected(selected).OnClick(func() { p.filter.Set(name) }).Style(
		components.HRow, s.Gap(components.SpaceXSPlus), s.Height(26), s.PaddingX(components.SpaceS),
		s.Radius(components.RadiusRow), s.BorderWidth(0), s.Shrink(0), s.Cursor(s.CursorPointer),
		s.Background(func() s.Color {
			if selected() {
				return components.NavSelectedColor
			}
			return s.Transparent
		}),
		s.Checked(s.Background(components.NavSelectedColor)),
		ui.Animate(components.TrInteractive), s.Hover(s.Background(components.SubtleColor)),
	).Children(func() {
		if name != "" {
			components.Avatar(name, 16)
		}
		ui.Text(label).Style(components.SmallText, s.NoWrap(true),
			s.TextColor(func() s.Color {
				if selected() {
					return components.TextColor
				}
				return components.Text2Color
			}),
			s.When(selected, s.FontWeight(components.WeightMedium)))
	})
}

// swarmPostRow 是一条消息：头像 | 发帖人 → 点名 · 类型 · #序号 时间 / 正文。
// 系统消息是居中的一行灰字；协调者的分派与收尾放在浅底块里。
func swarmPostRow(m *Model, post SwarmPost) {
	if post.From == "system" && len([]rune(post.Body)) > 36 {
		// 长的系统消息不画两侧细线（换行后细线会被挤成短划），只是一段居中的灰字。
		ui.Text(post.Body).Selectable().Style(components.MetaText, s.MaxLines(4), s.Ellipsis("…"), s.MinWidth(0),
			s.TextAlign(s.Center), s.PaddingX(components.SpaceL))
		return
	}
	if post.From == "system" {
		ui.Row().Label("系统消息").Style(components.HRow, s.Gap(components.SpaceS), s.MinWidth(0)).Children(func() {
			ui.Box().Style(s.Grow(1), s.Height(1), s.Background(components.DividerColor), s.MinWidth(12))
			ui.Text(post.Body).Style(components.MetaText, s.MaxLines(3), s.Ellipsis("…"), s.Shrink(1), s.MinWidth(0), s.TextAlign(s.Center))
			ui.Box().Style(s.Grow(1), s.Height(1), s.Background(components.DividerColor), s.MinWidth(12))
		})
		return
	}
	wash := post.From == "coordinator" && (post.Kind == "task" || post.Kind == "done")
	ui.Row().Label(fmt.Sprintf("#%d @%s %s", post.Seq, post.From, swarmKindLabel[post.Kind])).Style(
		s.Direction(s.Horizontal), s.Align(s.Start), s.Gap(components.SpaceSPlus), s.MinWidth(0),
		s.When(wash, components.WashSurface), s.When(wash, s.Padding(components.SpaceSPlus, components.SpaceM)),
		components.MotionAppear,
	).Children(func() {
		components.Avatar(post.From, 24)
		ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(components.SpaceXS)).Children(func() {
			ui.Row().Style(components.HRow, s.Gap(components.SpaceXSPlus), s.MinWidth(0)).Children(func() {
				ui.Text("@"+post.From).Style(components.SmallStrongText, s.NoWrap(true), s.Shrink(0))
				if len(post.Mentions) > 0 {
					ui.Text("→ "+joinMentions(post.Mentions)).Style(components.MetaText, s.SingleLine(true), s.Ellipsis("…"), s.Shrink(1), s.MinWidth(0))
				}
				kindMark(post)
				ui.Spacer()
				ui.Text(postMeta(post)).Style(components.MetaText, s.NoWrap(true), s.Shrink(0), components.NumericText)
			})
			postBody(post)
		})
	})
}

func joinMentions(names []string) string {
	out := make([]string, len(names))
	for i, n := range names {
		out[i] = "@" + n
	}
	return strings.Join(out, " ")
}

func postMeta(post SwarmPost) string {
	meta := "#" + strconv.Itoa(post.Seq)
	if post.Time != "" {
		meta += " · " + post.Time
	}
	return meta
}

// kindMark 是消息类型：结论带状态点（通过绿、未通过红），结果带青点，其余只是灰字。
func kindMark(post SwarmPost) {
	label := swarmKindLabel[post.Kind]
	if label == "" {
		label = post.Kind
	}
	switch {
	case post.Kind == "verdict" && post.Verdict == "pass":
		components.QuietStatus("通过", components.ToneDone).Style(s.Shrink(0))
	case post.Kind == "verdict" && post.Verdict == "fail":
		components.QuietStatus("未通过", components.ToneFailed).Style(s.Shrink(0))
	case post.Kind == "result":
		components.QuietStatus(label, components.ToneReview).Style(s.Shrink(0))
	case post.Kind == "question":
		components.QuietStatus(label, components.ToneNeedsMe).Style(s.Shrink(0))
	case post.Kind == "done":
		components.QuietStatus(label, components.ToneDone).Style(s.Shrink(0))
	default:
		ui.Text("· "+label).Style(components.MetaText, s.NoWrap(true), s.Shrink(0))
	}
}

// postBody 是正文：可选中；超过 swarmFoldLines 行先折叠。
func postBody(post SwarmPost) {
	lines := strings.Count(post.Body, "\n") + 1 + len([]rune(post.Body))/48
	if lines <= swarmFoldLines {
		ui.Text(post.Body).Selectable().Style(components.BodyPlainText, s.MinWidth(0))
		return
	}
	open := ui.NewSignal(false)
	ui.Text(post.Body).Selectable().Style(components.BodyPlainText, s.MinWidth(0),
		s.MaxLines(func() int {
			if open.Get() {
				return 0
			}
			return swarmFoldLines
		}), s.Ellipsis("…"))
	ui.Button("").Label("展开或收起全文").OnClick(func() { open.Set(!open.Peek()) }).Style(
		s.AlignSelf(s.Start), s.Background(s.Transparent), s.BorderWidth(0), s.Padding(0), s.Cursor(s.CursorPointer),
	).Children(func() {
		ui.Text(func() string {
			if open.Get() {
				return "收起"
			}
			return "展开全文"
		}).Style(components.CaptionText, s.TextColor(components.AccentTextColor))
	})
}

// ---------- 成员页 ----------

func membersEqual(a, b []SwarmMember) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		x, y := a[i], b[i]
		if x.Name != y.Name || x.State != y.State || x.Activity != y.Activity || x.Turns != y.Turns || x.LastSeq != y.LastSeq || x.Brief != y.Brief || x.Workdir != y.Workdir || x.Merges != y.Merges || x.DraftsDir != y.DraftsDir {
			return false
		}
	}
	return true
}

func swarmMembersPage(m *Model) func() {
	return func() {
		group := func(title string, keep func(SwarmMember) bool) {
			list := ui.NewMemoFunc(func() []SwarmMember {
				v := swarmOf(m)
				if v == nil {
					return nil
				}
				var out []SwarmMember
				for _, mem := range v.Members {
					if keep(mem) {
						out = append(out, mem)
					}
				}
				return out
			}, membersEqual)
			ui.Show(func() bool { return len(list.Get()) > 0 }, func() {
				ui.Column().Style(s.Gap(components.SpaceXS), s.MinWidth(0)).Children(func() {
					ui.Row().Style(components.HRow, s.Gap(components.SpaceXSPlus), s.PaddingX(components.SpaceXS)).Children(func() {
						ui.Text(title).Style(components.CaptionStrongText)
						components.MetaCount(func() int { return len(list.Get()) })
					})
					ui.For(list, func(mem SwarmMember) string { return mem.Name }, func(mem SwarmMember) {
						memberRow(m, mem)
					})
				})
			})
		}
		ui.ScrollView().Label("成员名册").Style(s.Grow(1), s.MinHeight(0), s.MinWidth(0)).Children(func() {
			ui.Column().Style(s.Gap(components.SpaceL), s.MinWidth(0), s.PaddingBottom(components.SpaceS)).Children(func() {
				group("协调者", func(x SwarmMember) bool { return x.Role == "coordinator" })
				group("工作中", func(x SwarmMember) bool {
					return x.Role != "coordinator" && (x.State == "active" || x.State == "spawning")
				})
				group("待命", func(x SwarmMember) bool { return x.Role != "coordinator" && x.State == "waiting" })
				group("已完成", func(x SwarmMember) bool { return x.Role != "coordinator" && x.State == "done" })
				group("已移除", func(x SwarmMember) bool { return x.Role != "coordinator" && x.State == "killed" })
			})
		})
	}
}

// memberRow 是名册里的一名成员：头像 + 名字 + 角色 / 状态 + 当前动作，下面两行 brief。
// 点一下跳到看板页并只看与他有关的消息。
func memberRow(m *Model, mem SwarmMember) {
	ui.Button("").Label("查看 @"+mem.Name+" 的消息").OnClick(func() { m.OpenSwarm(mem.Name) }).Style(
		s.Direction(s.Horizontal), s.Align(s.Start), s.Gap(components.SpaceSPlus), s.MinWidth(0), s.Width(s.Fill),
		s.Padding(components.SpaceSPlus, components.SpaceSPlus), s.Radius(components.RadiusRow), s.BorderWidth(0),
		s.Background(s.Transparent), s.Cursor(s.CursorPointer),
		ui.Animate(components.TrInteractive), s.Hover(s.Background(components.SubtleColor)),
	).Children(func() {
		components.Avatar(mem.Name, 28)
		ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(components.Space2XS), s.Align(s.Stretch)).Children(func() {
			ui.Row().Style(components.HRow, s.Gap(components.SpaceXSPlus), s.MinWidth(0)).Children(func() {
				ui.Text("@"+mem.Name).Style(components.BodyMediumText, s.NoWrap(true), s.Shrink(0))
				ui.Text(roleLabel(mem.Role)).Style(components.MetaText, s.NoWrap(true), s.Shrink(0))
				ui.Spacer()
				components.QuietStatus(swarmStateLabel[mem.State], swarmMemberTone(mem.State))
			})
			activity := mem.Activity
			if activity == "" && mem.Turns > 0 {
				activity = fmt.Sprintf("已工作 %d 轮", mem.Turns)
			}
			if activity != "" {
				ui.Text(activity).Style(components.MonoSmallText, s.SingleLine(true), s.Ellipsis("…"), s.MinWidth(0))
			}
			if mem.Brief != "" {
				ui.Text(mem.Brief).Style(components.CaptionText, s.MaxLines(2), s.Ellipsis("…"), s.MinWidth(0))
			}
			if place := memberPlace(mem); place != "" {
				ui.Text(place).Style(components.MetaText, s.SingleLine(true), s.Ellipsis("…"), s.MinWidth(0))
			}
			if len(mem.Owns) > 0 {
				ui.Text("负责 "+strings.Join(mem.Owns, "、")).Style(components.CaptionText, s.SingleLine(true), s.Ellipsis("…"), s.MinWidth(0))
			}
		})
	})
}

// memberPlace 是成员在哪里工作：自己的工作副本（附合入次数）或集成副本。
func memberPlace(mem SwarmMember) string {
	if mem.DraftsDir != "" && mem.Workdir == "" {
		return "有自己的草稿区"
	}
	if mem.Workdir == "" {
		return ""
	}
	switch mem.Role {
	case "verifier":
		return "在集成副本上复核"
	case "worker":
		if mem.Merges > 0 {
			return fmt.Sprintf("独立工作副本 · 已合入 %d 次", mem.Merges)
		}
		return "独立工作副本 · 尚未合入"
	}
	return ""
}

// ---------- 关系图页 ----------

func swarmGraphPage(m *Model) func() {
	return func() {
		p := swarmFor(m)
		maxSeq := ui.NewMemo(func() int {
			if v := swarmOf(m); v != nil && len(v.Posts) > 0 {
				return v.Posts[len(v.Posts)-1].Seq
			}
			return 0
		})
		firstSeq := ui.NewMemo(func() int {
			if v := swarmOf(m); v != nil && len(v.Posts) > 0 {
				return v.Posts[0].Seq
			}
			return 0
		})
		at := func() int {
			if r := p.replay.Get(); r > 0 && r < maxSeq.Get() {
				return r
			}
			return 0
		}
		var canvas ui.Element
		ui.Column().Style(s.Grow(1), s.MinHeight(0), s.MinWidth(0), s.Gap(components.SpaceM)).Children(func() {
			canvas = ui.Box().Label("成员关系图").Style(
				s.Grow(1), s.MinHeight(220), s.MinWidth(0), components.WashSurface,
			).Draw(func(pt *ui.Painter, r ui.Rect) {
				drawSwarmGraph(pt, r, swarmOf(m), at())
			})
			ui.Effect(func() {
				swarmOf(m)
				at()
				canvas.Repaint()
			})
			// 回放：⟨ 上一条  第 N / M 条  下一条 ⟩ · 实时
			ui.Row().Label("回放").Style(components.HRow, s.Gap(components.SpaceXS), s.Shrink(0)).Children(func() {
				step := func(d int) {
					cur := p.replay.Peek()
					if cur <= 0 || cur >= maxSeq.Peek() {
						cur = maxSeq.Peek()
					}
					next := cur + d
					if next < firstSeq.Peek() {
						next = firstSeq.Peek()
					}
					if next >= maxSeq.Peek() {
						next = 0
					}
					p.replay.Set(next)
				}
				components.IconButton("上一条", components.IconChevL, func() { step(-1) })
				ui.Text(func() string {
					if at() == 0 {
						return fmt.Sprintf("实时 · 共 %d 条", maxSeq.Get())
					}
					return fmt.Sprintf("第 %d / %d 条", at(), maxSeq.Get())
				}).Style(components.MetaText, components.NumericText, s.NoWrap(true), s.MinWidth(92), s.TextAlign(s.Center))
				components.IconButton("下一条", components.IconChevR, func() { step(1) })
				ui.Spacer()
				ui.Show(func() bool { return at() != 0 }, func() {
					components.SubtleButton("回到实时", func() { p.replay.Set(0) })
				}, func() {
					components.SubtleButton("从头回放", func() { p.replay.Set(firstSeq.Peek()) })
				})
			})
			// 当前消息：回放位置（或最新）那一条，一行摘要。
			ui.Show(func() bool { _, ok := swarmOf(m).PostAt(at()); return ok }, func() {
				ui.Row().Style(components.HRow, s.Gap(components.SpaceS), s.MinWidth(0), s.Shrink(0)).Children(func() {
					ui.Text(func() string {
						post, _ := swarmOf(m).PostAt(at())
						head := "@" + post.From
						if len(post.Mentions) > 0 {
							head += " → " + joinMentions(post.Mentions)
						}
						return fmt.Sprintf("#%d %s：%s", post.Seq, head, oneLine(post.Body, 90))
					}).Style(components.CaptionText, s.MaxLines(2), s.Ellipsis("…"), s.MinWidth(0))
				})
			})
		})
	}
}

func oneLine(text string, max int) string {
	t := strings.Join(strings.Fields(text), " ")
	r := []rune(t)
	if len(r) > max {
		return string(r[:max-1]) + "…"
	}
	return t
}

type graphNode struct {
	name    string
	x, y    float32
	ox, oy  float32 // 朝外的单位方向：名字标在节点外侧，不压在连线上
	state   string
	visible bool
}

// swarmGraphLayout 把成员放在椭圆上，协调者居中。只放回放位置之前出现过的成员。
func swarmGraphLayout(v *SwarmView, r ui.Rect, upto int) []graphNode {
	if v == nil {
		return nil
	}
	seen := map[string]bool{"coordinator": true}
	for _, p := range v.Posts {
		if upto > 0 && p.Seq > upto {
			break
		}
		seen[p.From] = true
		for _, m := range p.Mentions {
			seen[m] = true
		}
	}
	// 所有成员（协调者在正上方）排在一个椭圆上：任意两点的连线都是弦，不会穿过别的节点。
	var nodes []graphNode
	cx, cy := r.X+r.W/2, r.Y+r.H/2
	rx := max(40, r.W/2-64)
	ry := max(40, r.H/2-46)
	n := len(v.Members)
	for i, mem := range v.Members {
		angle := -math.Pi/2 + 2*math.Pi*float64(i)/float64(max(n, 1))
		nodes = append(nodes, graphNode{
			name: mem.Name, state: mem.State, visible: seen[mem.Name],
			x: cx + rx*float32(math.Cos(angle)), y: cy + ry*float32(math.Sin(angle)),
			ox: float32(math.Cos(angle)), oy: float32(math.Sin(angle)),
		})
	}
	return nodes
}

const graphNodeRadius = 18

// drawSwarmGraph 画关系图：边是带箭头的弧线，粗细随点名次数，最后一条消息走的边用强调色；
// 节点是成员头像色的圆 + 首字母，外圈一道状态色细环，下面是名字。
func drawSwarmGraph(p *ui.Painter, r ui.Rect, v *SwarmView, upto int) {
	nodes := swarmGraphLayout(v, r, upto)
	if len(nodes) == 0 {
		return
	}
	pos := map[string]graphNode{}
	for _, n := range nodes {
		pos[n.name] = n
	}
	for _, e := range v.Edges(upto) {
		a, okA := pos[e.From]
		b, okB := pos[e.To]
		if !okA || !okB || e.From == e.To {
			continue
		}
		drawGraphEdge(p, a, b, e)
	}
	for _, n := range nodes {
		if !n.visible {
			continue
		}
		bg, fg := components.AvatarColors(n.name)
		p.FillPath((&ui.Path{}).Circle(n.x, n.y, graphNodeRadius), bg)
		ring := components.Text3Color.Alpha(0.35)
		switch swarmMemberTone(n.state) {
		case components.ToneRunning:
			ring = components.AccentColor
		case components.ToneDone:
			ring = components.GreenColor
		case components.ToneFailed:
			ring = components.RedColor
		}
		p.StrokePath((&ui.Path{}).Circle(n.x, n.y, graphNodeRadius+3), 1.5, ring)
		init := p.ShapeText(components.AvatarInitial(n.name), s.Of(s.FontSize(components.FontSizeSmall), s.FontWeight(components.WeightStrong)), 0)
		p.Text(init, n.x-init.Width/2, n.y-init.Height/2, fg)
		label := p.ShapeText("@"+n.name, components.CaptionText, 0)
		gap := float32(graphNodeRadius + 8)
		lx := n.x + n.ox*gap - label.Width/2 + n.ox*label.Width/2
		ly := n.y + n.oy*gap - label.Height/2 + n.oy*label.Height/2
		lx = max(r.X+4, min(lx, r.X+r.W-label.Width-4))
		ly = max(r.Y+2, min(ly, r.Y+r.H-label.Height-2))
		p.Text(label, lx, ly, components.Text2Color)
	}
}

func drawGraphEdge(p *ui.Painter, a, b graphNode, e SwarmEdge) {
	dx, dy := b.x-a.x, b.y-a.y
	dist := float32(math.Hypot(float64(dx), float64(dy)))
	if dist < 1 {
		return
	}
	ux, uy := dx/dist, dy/dist
	// 弧线向右手边弯：A→B 与 B→A 两条边分开，不重叠。
	nx, ny := -uy, ux
	bend := min(18, dist*0.10)
	sx, sy := a.x+ux*(graphNodeRadius+5), a.y+uy*(graphNodeRadius+5)
	ex, ey := b.x-ux*(graphNodeRadius+7), b.y-uy*(graphNodeRadius+7)
	mx, my := (sx+ex)/2+nx*bend, (sy+ey)/2+ny*bend
	width := float32(1.2 + math.Min(2.8, math.Log2(float64(e.Count))))
	col := components.Text3Color.Alpha(0.55)
	if e.Latest {
		col = components.AccentColor
	}
	p.StrokePath((&ui.Path{}).MoveTo(sx, sy).QuadTo(mx, my, ex, ey).Cap(ui.RoundCap), width, col)
	// 箭头：沿曲线末端切线方向。
	tx, ty := ex-mx, ey-my
	tl := float32(math.Hypot(float64(tx), float64(ty)))
	if tl > 0 {
		tx, ty = tx/tl, ty/tl
		size := 5 + width
		p.FillPath((&ui.Path{}).MoveTo(ex+tx*2, ey+ty*2).
			LineTo(ex-tx*size-ty*size*0.6, ey-ty*size+tx*size*0.6).
			LineTo(ex-tx*size+ty*size*0.6, ey-ty*size-tx*size*0.6).Close(), col)
	}
	if e.Count > 1 {
		lx, ly := (sx+2*mx+ex)/4, (sy+2*my+ey)/4
		l := p.ShapeText(strconv.Itoa(e.Count), s.Of(components.MicroText, components.NumericText), 0)
		pad := float32(4)
		p.Fill(ui.Rect{X: lx - l.Width/2 - pad, Y: ly - l.Height/2 - 1, W: l.Width + 2*pad, H: l.Height + 2}, components.LayerAltColor, (l.Height+2)/2)
		tc := components.Text2Color
		if e.Latest {
			tc = components.AccentTextColor
		}
		p.Text(l, lx-l.Width/2, ly-l.Height/2, tc)
	}
}
