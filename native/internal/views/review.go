package views

import (
	"context"
	"maps"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"

	"agentfusion/native/internal/components"
)

// 审阅队列页（PR9）。状态全部在本文件自管，不改 Model：
//   - 队列 = 左栏「待验收」分组（ReviewQueue），按左栏顺序；
//   - 当前项 = Model.Selected（上一项/下一项走与左栏相同的选中流程，入口照常拉快照）；
//   - 交付物按当前会话与文件异步读取，离线示例可由 SetReviewPreview 提供文本；
//   - 验收只调用 Actions.OnAccept，界面不自己把任务改成已验收；没有验收标准数据，所以不画勾选清单。

// reviewState 是审阅队列页的界面状态。
type reviewState struct {
	open *ui.Signal[bool]
	// source 是预览方式：0 渲染、1 源文。
	source *ui.Signal[int]
	// file 是当前预览的交付物 ID（"" 表示第一个）。
	file *ui.Signal[string]
	// previews 是交付物 ID → 预览文本（Markdown 源文）。
	previews *ui.Signal[map[string]string]
}

// reviewStates 按 Model 保存审阅页状态；只在主线程读写。工作台销毁时由 navPane 的清理删掉。
var reviewStates = map[*Model]*reviewState{}

func reviewFor(m *Model) *reviewState {
	if rs, ok := reviewStates[m]; ok {
		return rs
	}
	rs := &reviewState{
		open:     ui.NewSignal(false),
		source:   ui.NewSignal(0),
		file:     ui.NewSignal(""),
		previews: ui.NewSignalFunc[map[string]string](nil, maps.Equal[map[string]string]),
	}
	reviewStates[m] = rs
	return rs
}

func forgetReview(m *Model, rs *reviewState) {
	if reviewStates[m] == rs {
		delete(reviewStates, m)
	}
}

// SetReviewPreview 提供（或用空串清除）一个交付物的预览文本，供审阅队列页显示。
// 主线程调用；入口拿到文件内容后再调用，没有调用时页面显示「暂无预览」。
func SetReviewPreview(m *Model, fileID, text string) {
	rs := reviewFor(m)
	next := maps.Clone(rs.previews.Peek())
	if next == nil {
		next = map[string]string{}
	}
	if text == "" {
		delete(next, fileID)
	} else {
		next[fileID] = text
	}
	rs.previews.Set(next)
}

// openReview 打开审阅队列：当前任务不在队列里时切到队列第一项。
func openReview(m *Model, a Actions, rs *reviewState) {
	// 产物页在中栏优先于审阅队列（centerOrPage）：从产物页切过来时先关掉它，
	// 否则 rs.open 已为真、左栏入口也显示选中，中栏却仍停在产物页——看起来就是「打不开」。
	if m.ArtifactsOpen() {
		m.CloseArtifacts()
	}
	q := ReviewQueue(m.Sessions.Peek())
	cur := m.Selected.Peek()
	if reviewIndex(q, cur) < 0 && len(q) > 0 {
		selectForReview(m, a, q[0].ID)
	}
	rs.open.Set(true)
}

func selectForReview(m *Model, a Actions, id string) {
	if m.SelectSession(id) && a.OnSelectSession != nil {
		a.OnSelectSession(id)
	}
}

// reviewIndex 返回 id 在队列中的位置，不在时返回 -1。
func reviewIndex(q []SessionSummary, id string) int {
	for i, item := range q {
		if item.ID == id {
			return i
		}
	}
	return -1
}

var reviewMdOptions = markdown.Options{
	PreserveLineBreaks: true,
	Theme:              mdOptions.Theme,
}

func reviewPage(m *Model, a Actions, rs *reviewState) {
	c := ui.Current()
	queue := ui.NewMemoFunc(func() []SessionSummary { return ReviewQueue(m.Sessions.Get()) }, sameSessions)
	idx := ui.NewMemo(func() int { return reviewIndex(queue.Get(), m.Selected.Get()) })
	detail := func() *SessionDetail { return m.Detail.Get() }
	step := func(delta int) {
		q, i := queue.Peek(), idx.Peek()
		j := i + delta
		if i < 0 {
			j = 0
		}
		if j >= 0 && j < len(q) {
			selectForReview(m, a, q[j].ID)
		}
	}

	ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill), s.MinWidth(0), s.Align(s.Stretch), components.MotionFade).Label("审阅队列").Children(func() {
		// 队列条（ui-restraint：无底色，只有下分隔线）：灰字「审阅队列 第 i / n 项」、下一项标题、上一项 / 下一项、关闭。
		ui.Row().Style(components.HRow, s.Shrink(0), s.MinWidth(0),
			s.Padding(components.SpaceS, components.SpaceL, components.SpaceS, components.Space2XL),
			s.BorderWidth(0, 0, 1, 0), s.BorderColor(components.DividerColor),
		).Children(func() {
			components.StatusDot(components.ToneReview, components.DotSize)
			ui.Text("审阅队列").Style(components.CaptionStrongText, s.NoWrap(true))
			ui.Text(func() string {
				n := len(queue.Get())
				switch {
				case n == 0:
					return "队列已清空"
				case idx.Get() < 0:
					return "当前任务不在队列中 · 共 " + itoa(n) + " 项"
				default:
					return "第 " + itoa(idx.Get()+1) + " / " + itoa(n) + " 项"
				}
			}).ContentTransition(ui.ContentTransition{Numeric: true, Animation: components.SpringBase}).
				Style(components.MetaText, s.NoWrap(true))
			ui.Spacer()
			ui.Text(func() string {
				q, i := queue.Get(), idx.Get()
				if i+1 < len(q) {
					return "下一项：" + q[i+1].Title
				}
				return ""
			}).Style(components.MetaText, s.SingleLine(true), s.MinWidth(0), s.Shrink(1))
			components.IconButton("上一项", components.IconChevL, func() { step(-1) }).
				Disabled(func() bool { return idx.Get() <= 0 }).Tooltip("上一项")
			components.IconButton("下一项", components.IconChevR, func() { step(1) }).
				Disabled(func() bool {
					i := idx.Get()
					return len(queue.Get()) == 0 || (i >= 0 && i+1 >= len(queue.Get()))
				}).Tooltip("下一项")
			components.IconButton("关闭审阅队列", components.IconDismiss, func() { rs.open.Set(false) }).Tooltip("关闭审阅队列")
		})

		ui.Show(func() bool { return detail() == nil }, func() {
			ui.Column().Style(s.Grow(1), s.Align(s.Center), s.Justify(s.Center)).Children(func() {
				components.EmptyState(components.IconReview, "没有待验收的任务", "任务产出交付物后会进入这里", nil)
			})
		}, func() {
			reviewBody(m, a, rs, c)
		})
	})
}

func sameSessions(a, b []SessionSummary) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func reviewBody(m *Model, a Actions, rs *reviewState, c *ui.Context) {
	detail := func() *SessionDetail { return m.Detail.Get() }
	ready := func() bool { d := detail(); return d != nil && d.State == StateReady }
	planning := func() bool { return ready() && detail().PlanPending }
	accepted := func() bool { d := detail(); return d != nil && d.State == StateAccepted }

	// 与会话页共用元信息行，任务标题和状态在工具栏内。
	ui.Column().Style(s.Gap(components.SpaceXSPlus), s.Shrink(0), s.MinWidth(0),
		s.Padding(components.PadPanelY, components.Space2XL, components.SpaceS, components.Space2XL)).Children(func() {
		taskMetadata(m)
	})

	ui.ScrollView().Style(s.Grow(1), s.MinHeight(0), s.MinWidth(0)).Children(func() {
		ui.Column().Style(s.Gap(components.SpaceM), s.MinWidth(0),
			s.Padding(components.SpaceS, components.Space2XL, components.PadPanelY, components.Space2XL)).Children(func() {
			verdictCard(m)
			goalChecklistCard(m, a)
			previewCard(m, rs, a)
			recapCard(m)
		})
	})

	// 底部验收卡（ui-restraint）：中性浅底卡，标题 + 灰色说明 +「退回修改」文字按钮 +「标记已验收」实底主按钮；
	// 已验收时只剩一行「● 已验收」与说明。
	ui.Column().Style(s.Shrink(0), s.Padding(0, components.Space2XL, components.PadPanelY, components.Space2XL)).Children(func() {
		ui.Show(accepted, func() {
			ui.Column().Style(components.WashSurface, s.Padding(components.WashPadY, components.WashPadX), s.Gap(components.SpaceXS), components.MotionAppear).Children(func() {
				ui.Row().Style(components.HRow, s.Gap(components.QuietGap)).Children(func() {
					components.StatusDot(components.ToneDone, components.DotSize)
					components.BodyText("已验收")
				})
				ui.Text("交付物保留在项目中，任务已移入「已完成」。").Style(components.MetaText)
			})
		}, func() {
			ui.Column().Label("确认交付结果").Style(components.WashSurface, s.Padding(components.WashPadY, components.WashPadX, components.SpaceSPlus, components.WashPadX),
				s.Gap(components.SpaceXS), components.MotionAppear).Children(func() {
				ui.Show(planning, func() {
					components.BodyText("确认执行计划")
				}, func() { components.BodyText("确认交付结果") })
				ui.Show(func() bool {
					d := detail()
					return d != nil && d.PendingArtifactID != "" && d.PendingArtifactVersion > 0
				}, func() {
					ui.Text(func() string {
						if planning() {
							return planApprovalHint(detail())
						}
						return "待验收版本 · v" + itoa(detail().PendingArtifactVersion)
					}).Style(components.MetaText)
				})
				ui.Text(func() string {
					if planning() {
						return "批准后开始执行。如需调整，请退回会话发送修改意见。"
					}
					return "验收后保留交付物。退回修改后，请在会话里发送修改意见。"
				}).Style(components.MetaText)
				ui.Row().Style(components.HRow, s.Gap(components.SpaceXS), s.MarginTop(components.SpaceXS)).Children(func() {
					ui.Spacer()
					components.ButtonOf(components.ButtonSubtle, "退回修改", components.IconEdit, func() {
						rs.open.Set(false)
						c.Announce("已回到会话，请在输入框写下修改意见后发送")
					})
					ui.Show(planning, func() {
						components.ButtonOf(components.ButtonAccent, "按计划执行", components.IconCheck, func() {
							if a.OnApprovePlan != nil {
								rs.open.Set(false)
								a.OnApprovePlan()
							}
						})
					}, func() {
						components.ButtonOf(components.ButtonAccent, "标记已验收", components.IconCheckC, func() {
							if a.OnAccept != nil {
								a.OnAccept()
							}
						}).Disabled(func() bool { return !ready() })
					})
				})
			})
		})
	})
}

// verdictCard 是交付结论：最后一条模型正文（Markdown）+ 真实计数（步骤、子代理、交付物）。
func verdictCard(m *Model) {
	conclusion := ui.NewMemo(func() string {
		d := m.Detail.Get()
		if d == nil {
			return ""
		}
		for i := len(d.Blocks) - 1; i >= 0; i-- {
			b := d.Blocks[i]
			if b.Kind == KindText && !b.User && b.Body != "" {
				return b.Body
			}
		}
		return ""
	})
	stats := ui.NewMemo(func() string {
		d := m.Detail.Get()
		if d == nil {
			return ""
		}
		sub := 0
		for _, b := range d.Blocks {
			if b.Kind == KindSubagent {
				sub++
			}
		}
		parts := ""
		add := func(n int, unit string) {
			if n <= 0 {
				return
			}
			if parts != "" {
				parts += " · "
			}
			parts += itoa(n) + unit
		}
		add(stepCount(d.Blocks), " 步")
		add(sub, " 个子代理")
		add(len(d.Deliverables), " 个交付物")
		return parts
	})
	// ui-restraint：结论不是卡片，是直接排版的正文，上面一行「交付结论」+ 灰色计数。
	ui.Column().Style(s.Padding(components.SpaceXS, 0, components.SpaceXS, 0), s.Gap(components.SpaceS), s.MinWidth(0), s.Shrink(0)).Label("交付结论").Children(func() {
		ui.Row().Style(components.HRow, s.Gap(components.SpaceSPlus)).Children(func() {
			components.BodyLarge("交付结论").Style(s.Grow(1))
			ui.Text(stats.Get).Style(components.MetaText, s.NoWrap(true))
		})
		ui.Show(func() bool { return conclusion.Get() == "" }, func() {
			components.Muted("暂无结论")
		}, func() {
			ui.Dynamic(func() {
				markdown.View(AlignNumericTables(conclusion.Get()), &reviewMdOptions)
			})
		})
	})
}

// previewCard 是交付物预览：选择交付物、渲染/源文切换；没有预览内容时显示「暂无预览」。
func previewCard(m *Model, rs *reviewState, a Actions) {
	files := ui.NewMemoFunc(func() []FileItem {
		if d := m.Detail.Get(); d != nil {
			return d.Deliverables
		}
		return nil
	}, func(a, b []FileItem) bool {
		if len(a) != len(b) {
			return false
		}
		for i := range a {
			if a[i] != b[i] {
				return false
			}
		}
		return true
	})
	current := ui.NewMemo(func() FileItem {
		fs := files.Get()
		id := rs.file.Get()
		for _, f := range fs {
			if f.ID == id {
				return f
			}
		}
		if len(fs) > 0 {
			return fs[0]
		}
		return FileItem{}
	})

	// The card header and body share the same cancellable metadata read.
	type selection struct {
		Session string
		File    FileItem
	}
	var preview *ui.Async[Preview]
	if a.LoadPreview != nil {
		preview = ui.NewAsync(func() selection { return selection{m.Selected.Get(), current.Get()} }, func(ctx context.Context, key selection) (Preview, error) {
			if key.Session == "" || key.File.ID == "" || key.File.Status != FileReady {
				return Preview{}, nil
			}
			return a.LoadPreview(ctx, key.Session, key.File.ID), nil
		})
	}
	ui.Column().Style(components.CardSurface, s.Gap(0), s.MinWidth(0), s.Shrink(0), s.Overflow(s.Clip)).Label("交付物预览").Children(func() {
		ui.Row().Style(components.HRow, s.Gap(components.SpaceM), s.Padding(components.SpaceSPlus, components.SpaceM, components.SpaceSPlus, components.SpaceL), s.MinWidth(0)).Children(func() {
			ui.Box().Style(s.Width(components.Space3XL), s.Height(components.Space3XL), s.Radius(components.RadiusControl),
				s.Background(components.ToneSoft(components.ToneReview)), s.Align(s.Center), s.Justify(s.Center), s.Shrink(0)).Children(func() {
				ui.Icon(func() *ui.SVG {
					return components.IconSVG(components.FileIcon(current.Get().Name))
				}).Style(s.Width(components.IconLg), s.Height(components.IconLg), s.TextColor(components.TealColor))
			})
			ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(0)).Children(func() {
				components.BodyStrong(func() string {
					if f := current.Get(); f.ID != "" {
						return f.Name
					}
					return "交付物"
				}).Style(s.SingleLine(true), s.Width(s.Fill))
				components.Caption(func() string {
					f := current.Get()
					if f.ID == "" {
						return noData
					}
					out := "交付物"
					if size := f.SizeLabel(); size != "" {
						out += " · " + size
					}
					if st := f.Status.Label(); st != "" {
						out += " · " + st
					}
					return out
				}).Style(s.TextColor(components.Text2Color), s.SingleLine(true), s.Width(s.Fill))
			})
			ui.Show(func() bool { return len(files.Get()) > 1 }, func() {
				ui.SelectNamed(rs.file, func() []string {
					fs := files.Get()
					out := make([]string, 0, len(fs))
					for _, f := range fs {
						out = append(out, f.ID)
					}
					return out
				}, func(id string) string {
					for _, f := range files.Peek() {
						if f.ID == id {
							return f.Name
						}
					}
					return id
				}).Label("选择交付物").Style(s.MaxWidth(compactSelectMaxWidth))
			})
			ui.Dynamic(func() {
				if preview == nil || preview.Get().File == nil {
					components.SelectorBar(rs.source, "预览方式", "渲染", "源文")
				}
			})
		})
		components.Rule()
		ui.Column().Style(s.Padding(components.SpaceM, components.PadCardX, components.PadCardY, components.PadCardX), s.MinWidth(0),
			s.Background(components.LayerColor)).Children(func() {
			ui.Dynamic(func() {
				f := current.Get()
				if a.LoadPreview == nil {
					previewBody(Preview{Text: rs.previews.Get()[f.ID]}, rs.source)
					return
				}
				ui.Loading(func() { components.Muted("正在读取文件…") }, func() {
					ui.Dynamic(func() {
						p := preview.Get()
						if p.File != nil {
							documentPane(a, *p.File, true)
							return
						}
						previewBody(p, rs.source)
					})
				})
			})
		})
	})
}

// recapCard 是执行回顾：把时间线压成「每步一行」（形状 + 类别 + 名称 + 耗时），最多 8 行。
func recapCard(m *Model) {
	steps := ui.NewMemoFunc(func() []Block {
		d := m.Detail.Get()
		if d == nil {
			return nil
		}
		var out []Block
		for _, b := range d.Blocks {
			switch b.Kind {
			case KindTool, KindSubagent, KindThinking:
				out = append(out, b)
			}
		}
		if len(out) > recapMax {
			out = out[len(out)-recapMax:]
		}
		return out
	}, func(a, b []Block) bool {
		if len(a) != len(b) {
			return false
		}
		for i := range a {
			if a[i].ID != b[i].ID || a[i].Status != b[i].Status || a[i].Title != b[i].Title {
				return false
			}
		}
		return true
	})
	ui.Column().Style(components.WashSurface, s.Padding(components.SpaceM, components.WashPadX), s.Gap(components.SpaceS), s.MinWidth(0), s.Shrink(0)).Label("执行回顾").Children(func() {
		ui.Row().Style(components.HRow).Children(func() {
			components.Icon(components.IconBranch, components.IconMd, components.Text2Color)
			components.BodyStrong("执行回顾").Style(s.Grow(1))
			components.Caption(func() string {
				d := m.Detail.Get()
				if d == nil {
					return ""
				}
				if n := stepCount(d.Blocks); n > 0 {
					return "共 " + itoa(n) + " 步"
				}
				return ""
			}).Style(s.TextColor(components.Text2Color))
		})
		ui.Show(func() bool { return len(steps.Get()) == 0 }, func() {
			components.Muted(noData)
		}, func() {
			ui.Column().Style(s.Gap(components.SpaceXSPlus), s.MinWidth(0)).Children(func() {
				ui.For(steps, func(b Block) string { return b.ID }, func(b Block) {
					recapRow(b)
				})
			})
		})
	})
}

const recapMax = 8

func recapRow(b Block) {
	kind := "工具"
	name := b.Title
	switch b.Kind {
	case KindSubagent:
		kind = "子代理"
		if b.Target != "" {
			name = b.Title + " · " + b.Target
		}
	case KindThinking:
		kind = "思考"
		if name == "" {
			name = "思考过程"
		}
	}
	ui.Row().Style(components.HRow, s.MinWidth(0), components.MotionAppear).Children(func() {
		components.StatusDot(b.Status.Tone(), components.DotSize)
		ui.Text(kind).Style(components.MetaText,
			s.Width(components.Space4XL), s.Shrink(0))
		ui.Text(name).Style(components.BodyPlainText, s.Grow(1), s.MinWidth(0), s.SingleLine(true))
		if b.Status != StatusDone {
			ui.Text(b.Status.Label()).Style(components.MetaText)
		}
		if el := b.ElapsedLabel(); el != "" {
			components.Numeric(el)
		}
	})
}
