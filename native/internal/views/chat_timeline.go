// 自然对话时间轴（01-natural-dialog.md §03）：行模型 BuildChatRows + 行视图。

package views

import (
	"context"
	"fmt"
	"strings"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/transfer"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"

	"agentfusion/native/internal/components"
)

// chatRowKind 是自然时间轴的一行种类。
type chatRowKind int

const (
	chatParallel chatRowKind = iota // 同一并行调用的子代理
	chatWorker
	chatUser // 用户消息（浅底块）
	chatFold // 本回合已完成步骤合并行「已执行 N 个步骤」
	chatStep // 进行中 / 失败 / 停止的步骤（当前动作，展开可见证据）
	chatText // 助手正文（分块 Markdown；普通问答直接排版，无结论卡头）
)

// chatRow 是自然时间轴虚拟列表的一行。
type chatRow struct {
	Key     string
	Kind    chatRowKind
	Row     TimelineRow // chatUser / chatText：分块行（跨块复制沿用 chunks.go）
	Block   Block       // chatStep：步骤块
	Steps   int         // chatFold：合并的已完成步骤数
	Digest  string      // chatFold：步骤摘要（读取 2 · 运行 1）
	FoldKey string      // chatFold：展开状态键（会话/回合）
	Turn    int         // 所属回合序号（0 起）
}

func chatRowsEqual(a, b []chatRow) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		x, y := a[i], b[i]
		if x.Key != y.Key || x.Kind != y.Kind || x.Turn != y.Turn || x.Steps != y.Steps ||
			x.Digest != y.Digest || x.FoldKey != y.FoldKey || !x.Row.Equal(y.Row) || !x.Block.Equal(y.Block) {
			return false
		}
	}
	return true
}

// BuildChatRows 把会话块按「回合」投影成自然时间轴的行（纯函数，便于测试）。
//
//   - 一条用户消息开启一个回合；回合内的块都属于它（开头没有用户消息的块归回合 -1）。
//   - 已完成（Done）的步骤合并成一个 chatFold 行「已执行 N 个步骤」，放在用户消息之后、
//     其余内容之前（单个完成步骤不值得折叠，照常显示为步骤行）；展开可见每个步骤的证据。
//   - 未完成的步骤（运行中 / 等待 / 失败 / 停止）逐行显示——「展开当前动作」。
//   - 助手正文按块排版：普通问答没有步骤也没有结论卡头，直接是正文。
//
// open(foldKey) 返回某个合并行是否被用户展开：展开时在合并行之后插回每个已完成
// 步骤的行（与旧时间轴折叠阶段同一套做法——步骤是列表里的独立行，按 open 插入，
// 01-natural-dialog.md §03「完成步骤合并为已执行 N 个步骤，可查看证据」）。
func BuildChatRows(d *SessionDetail, liveID string, open func(key string) bool) []chatRow {
	if d == nil || len(d.Blocks) == 0 {
		return nil
	}
	rows := ExpandTimelineRows(d.Blocks, liveID)
	byBlock := map[string][]TimelineRow{}
	for _, r := range rows {
		byBlock[r.SourceBlockID] = append(byBlock[r.SourceBlockID], r)
	}
	var out []chatRow
	turn := -1
	parallel := make(map[string]int)
	for _, b := range d.Blocks {
		if b.Kind == KindSubagent && b.ParallelID != "" {
			parallel[b.ParallelID]++
		}
	}
	seen := map[string]bool{}
	var foldPart int
	doneIdx := []int{} // 本回合已完成步骤的块下标
	flushFold := func() {
		if len(doneIdx) < 2 {
			// 单个完成步骤不折叠：按原顺序作为步骤行输出。
			for _, bi := range doneIdx {
				b := d.Blocks[bi]
				if rs := byBlock[b.ID]; len(rs) > 0 {
					out = append(out, chatRow{Key: rs[0].Key, Kind: chatStep, Block: b, Row: rs[0], Turn: turn})
				}
			}
			doneIdx = doneIdx[:0]
			return
		}
		key := d.ID + "/turn/" + itoa(turn)
		if foldPart > 0 {
			key += "/" + d.Blocks[doneIdx[0]].ID
		}
		foldPart++
		out = append(out, chatRow{
			Key: "fold:" + key, Kind: chatFold, Turn: turn,
			Steps:   len(doneIdx),
			Digest:  StepDigest(d.Blocks, doneIdx),
			FoldKey: key,
		})
		if open != nil && open(key) {
			// 展开时把合并的步骤按原顺序插回合并行之后，证据（输入摘要与结果）随行可见。
			for _, bi := range doneIdx {
				b := d.Blocks[bi]
				if rs := byBlock[b.ID]; len(rs) > 0 {
					out = append(out, chatRow{Key: rs[0].Key, Kind: chatStep, Block: b, Row: rs[0], Turn: turn})
				} else {
					out = append(out, chatRow{Key: b.ID, Kind: chatStep, Block: b, Turn: turn})
				}
			}
		}
		doneIdx = doneIdx[:0]
	}
	for i, b := range d.Blocks {
		switch {
		case b.Kind == KindSubagent && parallel[b.ParallelID] > 1:
			if seen[b.ParallelID] {
				continue
			}
			seen[b.ParallelID] = true
			flushFold()
			out = append(out, chatRow{Key: "parallel:" + b.ParallelID, Kind: chatParallel, FoldKey: b.ParallelID, Turn: turn})
		case b.Kind == KindSubagent && b.RunID != "":
			flushFold()
			out = append(out, chatRow{Key: "worker:" + b.RunID, Kind: chatWorker, FoldKey: b.RunID, Turn: turn})
		case b.Kind == KindText && b.User:
			flushFold()
			turn++
			foldPart = 0
			if rs := byBlock[b.ID]; len(rs) > 0 {
				out = append(out, chatRow{Key: rs[0].Key, Kind: chatUser, Row: rs[0], Turn: turn})
			}
		case b.Kind == KindText:
			for _, r := range byBlock[b.ID] {
				out = append(out, chatRow{Key: r.Key, Kind: chatText, Row: r, Turn: turn})
			}
		default:
			if b.Status == StatusDone {
				doneIdx = append(doneIdx, i)
				continue
			}
			flushFold() // 未完成步骤出现在合并行之后：先结算已完成部分
			if rs := byBlock[b.ID]; len(rs) > 0 {
				out = append(out, chatRow{Key: rs[0].Key, Kind: chatStep, Block: b, Row: rs[0], Turn: turn})
			} else {
				out = append(out, chatRow{Key: b.ID, Kind: chatStep, Block: b, Turn: turn})
			}
		}
	}
	flushFold()

	return out
}

// chatTimeline 是自然对话时间轴：按回合组织，普通问答直接是正文，
// 多步执行合并已完成步骤、展开当前动作；审批卡仍在输入区上方（approval.go）。
func chatTimeline(m *Model, a Actions) {
	_ = a
	folds := &foldSet{m: map[string]*ui.Signal[bool]{}}
	liveActiveID := ui.NewMemo(func() string {
		l := m.Live.Get()
		if l.Done {
			return ""
		}
		return l.BlockID
	})
	items := ui.NewMemoFunc(func() []chatRow {
		return BuildChatRows(m.Detail.Get(), liveActiveID.Get(), func(k string) bool { return folds.get(k).Get() })
	}, chatRowsEqual)
	rows := ui.NewMemoFunc(func() []TimelineRow {
		its := items.Get()
		out := make([]TimelineRow, len(its))
		for i, it := range its {
			if it.Kind == chatUser || it.Kind == chatText || it.Kind == chatStep {
				out[i] = it.Row
			}
		}
		return out
	}, timelineRowsEqual)
	var list *ui.ListElement[chatRow, string]
	// The controller passes a persisted message sequence. Resolve it in the actual virtual list.
	m.jumpToMessage = func(seq int) bool {
		if list == nil {
			return false
		}
		rows := items.Peek()
		if seq <= 0 {
			for i := len(rows) - 1; i >= 0; i-- {
				if rows[i].Kind == chatText {
					list.ScrollTo(i, s.Start)
					return true
				}
			}
			return false
		}
		prefix := "m" + itoa(seq) + ":"
		for i, row := range rows {
			if strings.HasPrefix(row.Row.SourceBlockID, prefix) {
				list.ScrollTo(i, s.Start)
				return true
			}
		}
		return false
	}
	ui.OnCleanup(func() { m.jumpToMessage = nil })
	hold := func() {
		if list != nil {
			list.ScrollBy(-1)
		}
	}
	ui.Column().Style(s.Grow(1), s.MinHeight(0), s.MinWidth(0)).Children(func() {
		ui.Show(func() bool { return m.Detail.Get() != nil }, func() {
			ui.Show(func() bool { return len(items.Get()) > 0 }, func() {
				ui.ZStack().Style(s.Grow(1), s.MinHeight(0), s.MinWidth(0), s.Align(s.Stretch), s.Justify(s.Start)).Children(func() {
					ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill), s.MinHeight(0), s.MinWidth(0)).
						Selectable().
						CopyData(func(parts []ui.SelectedText) transfer.Data {
							return CopyTimelineSelection(rows.Peek(), parts)
						}).
						Children(func() {
							list = ui.List(items, func(r chatRow) string { return r.Key }, func(r chatRow, _ ui.ListRow) {
								chatRowView(m, a, r, folds, hold)
							}).FollowEnd().Label("消息时间线").
								RowStyle(s.Padding(0, components.SpaceS, 0, components.SpaceS)).
								Style(s.Grow(1), s.MinHeight(0), s.MinWidth(0))
						})
					ui.Show(func() bool { return list != nil && !list.AtEnd() }, func() {
						ui.Row().Style(
							s.Position(s.Absolute), s.Right(components.SpaceM), s.Bottom(components.SpaceM),
							components.MotionAppear,
						).Children(func() {
							components.ButtonOf(components.ButtonStandard, "回到最新", components.IconChevD, func() {
								if list != nil {
									list.ScrollToEnd()
								}
							}).Style(s.Background(components.CardColor), s.Radius(components.RadiusPill), components.ShadowFlyout)
						})
					})
				})
			}, func() {
				ui.Column().Style(s.Grow(1), s.Align(s.Center), s.Justify(s.Center)).Children(func() {
					components.EmptyState(components.IconChat, "这个对话还没有消息", "在下面写下要求，Enter 发送，Shift+Enter 换行", nil)
				})
			})
		}, func() {
			ui.Column().Style(s.Grow(1), s.Align(s.Center), s.Justify(s.Center)).Children(func() {
				components.EmptyStateCompact(components.IconChat, "正在加载对话内容…", "", nil)
			})
		})
	})
}

// chatRowView 渲染自然时间轴的一行。
func chatRowView(m *Model, a Actions, r chatRow, folds *foldSet, hold func()) {
	switch r.Kind {
	case chatParallel:
		parallelCards(m, r.FoldKey, folds, hold)
	case chatUser:
		components.RailRow(components.RailOpts{Gap: components.SpaceM}, func() {
			ui.Column().Style(
				components.WashSurface,
				s.Padding(components.WashPadY, components.WashPadX), s.Gap(components.SpaceXS), s.Shrink(0),
			).Children(func() {
				ui.Text("我的要求").Unselectable().Style(components.MetaText)
				if r.Row.Block.Body != "" {
					ui.Text(r.Row.Block.Body).Selectable().Style(components.ReadingText)
				}
				// AF01: persisted user image attachments (survive restart!)
				if len(r.Row.Block.Images) > 0 {
					sessionID := m.Selected.Peek()
					ui.Row().Style(s.Direction(s.Horizontal), s.Wrap(true), s.Gap(components.SpaceS), s.MarginTop(components.SpaceXS)).Children(func() {
						for _, img := range r.Row.Block.Images {
							chatUserImageThumb(m, a, sessionID, img)
						}
					})
				}
				// AF02: persisted `@` material reference badges
				if len(r.Row.Block.References) > 0 {
					ui.Row().Style(s.Direction(s.Horizontal), s.Wrap(true), s.Gap(components.SpaceXS), s.MarginTop(components.SpaceXS)).Children(func() {
						for _, ref := range r.Row.Block.References {
							rf := ref
							label := "@" + rf.Label
							if rf.StartLine > 0 && rf.LineCount > 0 && !strings.Contains(label, "行") {
								label += fmt.Sprintf("（%d 行）", rf.LineCount)
							}
							if rf.Kind == "artifact" && rf.ArtifactID != "" && a.OnOpenArtifact != nil {
								ui.Button("").Label(label).OnClick(func() {
									a.OnOpenArtifact(rf.ArtifactID)
									if rf.Version > 0 && a.OnSelectArtifactVersion != nil {
										a.OnSelectArtifactVersion(rf.ArtifactID, rf.Version)
									}
								}).Style(components.ListRow, components.HRow, s.Padding(components.Space2XS, components.SpaceS),
									s.Background(components.LayerColor), s.BorderWidth(1), s.BorderColor(components.DividerColor),
									s.Radius(components.RadiusControl)).Children(func() {
									components.Icon(components.IconReview, components.IconSm, components.Text2Color)
									ui.Text(label).Style(components.MetaText, s.SingleLine(true))
								})
							} else {
								ui.Row().Style(components.HRow, s.Padding(components.Space2XS, components.SpaceS),
									s.Background(components.LayerColor), s.BorderWidth(1), s.BorderColor(components.DividerColor),
									s.Radius(components.RadiusControl)).Children(func() {
									components.Icon(components.IconDoc, components.IconSm, components.Text2Color)
									ui.Text(label).Style(components.MetaText, s.SingleLine(true))
								})
							}
						}
					})
				}
			})
		})
	case chatFold:
		open := folds.get(r.FoldKey)
		steps, digest := itoa(r.Steps), r.Digest
		components.FoldRow(open, "本回合步骤", func() string {
			if open.Get() {
				return "已执行 " + steps + " 个步骤 · 收起"
			}
			if digest == "" {
				return "已执行 " + steps + " 个步骤"
			}
			return "已执行 " + steps + " 个步骤 · " + digest
		}, hold)
	case chatWorker:
		workerPanel(m, r.FoldKey, folds.get("worker/"+r.FoldKey), folds, hold)
	case chatStep:
		chatStepRow(r, hold)
	case chatText:
		chatTextRow(m, r)
	}
}

// chatStepRow 是一行步骤（当前动作或未完成步骤）：复用 timeline.go 的动词图标与
// 步骤行组件，单击展开输入摘要与结果（证据）。
func chatStepRow(r chatRow, hold func()) {
	b := r.Block
	verb := StepVerb(b)
	p := components.StepProps{
		Icon: verbIcons[verb], Tone: b.Status.Tone(), Time: b.ElapsedLabel(),
		Head: true, Tail: true, OnExpand: hold,
	}
	if b.Status != StatusDone {
		p.Status = b.Status.Label()
	}
	switch b.Kind {
	case KindThinking:
		p.Label, p.Target, p.Italic = "思考过程", firstLine(b.Body, 48), true
	case KindApproval:
		p.Label = "审批记录 · " + b.Title
		p.Target = b.Target
		p.Status = ""
	case KindSubagent:
		p.Label = "委派 " + b.Title
		if b.Target != "" {
			p.Label = "委派 " + b.Title + " · " + firstLine(b.Target, 32)
		}
	default:
		p.Label = b.Title
		if b.Target != "" {
			p.Label = b.Title + " " + b.Target
		}
	}
	open := ui.NewSignal(false)
	components.StepRow(open, p, func() {
		switch {
		case b.Kind == KindApproval && b.Decision != "":
			components.StepDetailText("裁决：" + b.Decision)
		case b.Body == "":
			components.Muted("暂无详情。")
		default:
			components.StepDetailText(b.Body)
		}
	})
}

// chatTextRow 是助手正文：直接排版（普通问答没有「主代理结论」卡头）；
// 最后一条流式正文按字揭示，封口后切为完成态。多步回合的正文同样是正文。
func chatTextRow(m *Model, r chatRow) {
	srcID := r.Row.SourceBlockID
	live := func() bool {
		l := m.Live.Get()
		return l.BlockID == srcID && !l.Done
	}
	components.RailRow(components.RailOpts{Gap: components.SpaceM}, func() {
		ui.Column().Style(s.Gap(components.SpaceXSPlus), s.MinWidth(0), s.Shrink(0)).Children(func() {
			ui.Show(live, func() {
				markdown.Stream(
					func() string { return m.Live.Get().Text },
					func() bool { return m.Live.Get().Done },
					&mdOptions,
				)
			}, func() {
				if r.Row.Block.Body != "" {
					markdown.View(AlignNumericTables(r.Row.Block.Body), &mdChunkOptions)
				}
			})
		})
	})
}

func chatUserImageThumb(m *Model, a Actions, sessionID string, img MessageImage) {
	ctxUI := ui.Current()
	post := func(fn func()) {
		if a.PostToMain != nil {
			a.PostToMain(fn)
		} else if ctxUI != nil {
			ctxUI.Post(fn)
		} else {
			fn()
		}
	}
	bmp := ui.NewSignal[*ui.Bitmap](nil)
	if a.LoadSessionImageThumb != nil && sessionID != "" && img.FileID != "" {
		go func() {
			loaded := a.LoadSessionImageThumb(context.Background(), sessionID, img.FileID)
			if loaded != nil {
				post(func() { bmp.Set(loaded) })
			}
		}()
	}
	sub := fmt.Sprintf("%d×%d · %s", img.Width, img.Height, attachmentSizeLabel(img.Bytes))
	ui.Button("").Label("查看图片 "+img.Name).Tooltip(img.Name+"（"+sub+"）").OnClick(func() {
		m.ImageLightbox.Set(&ImageLightbox{
			Name:      img.Name,
			Subtitle:  sub,
			Bitmap:    bmp.Peek(),
			SessionID: sessionID,
			FileID:    img.FileID,
		})
	}).Style(
		s.Padding(0), s.Background(components.LayerColor),
		s.BorderWidth(1), s.BorderColor(components.StrokeColor), s.Radius(components.RadiusControl),
		s.Width(chatImageThumbWidth), s.Height(chatImageThumbHeight), s.Overflow(s.Clip),
	).Children(func() {
		ui.Dynamic(func() {
			if b := bmp.Get(); b != nil {
				ui.Image(b).Fit(ui.Cover).Style(s.Width(s.Fill), s.Height(s.Fill))
			} else {
				ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill), s.Align(s.Center), s.Justify(s.Center), s.Padding(components.SpaceXS)).Children(func() {
					components.Icon(components.IconEye, components.IconMd, components.Text2Color)
					ui.Text(img.Name).Style(components.MetaText, s.SingleLine(true))
				})
			}
		})
	})
}
