package components

import (
	"slices"
	"sort"
	"strconv"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// 并行子代理车道（PR7）：分叉 → 车道卡 → 汇合，三段在同一块里，分支线是自绘贝塞尔曲线：
// 已返回画实线，未返回画虚线，主干虚线并标「主代理等待」。超过 LaneMax 个子代理时按
// 需要我 > 失败 > 运行 > 完成 排序，前 LaneMax-1 个成车道，其余进可点开的「+N 个子代理」卡。
//
// 车道数据走信号：状态变化时卡片顶条与状态胶囊颜色过渡、分支线重绘，不重建整块；
// 新车道按 ID 定键淡入（MotionLaneAppear）。

// LaneSub 是一个子代理在车道上的展示数据。
type LaneSub struct {
	ID string
	// Role 是子代理名（worker、explore…）。
	Role string
	// Task 是交给它的任务。
	Task string
	// Status 是状态文字（进行中、已返回、等待审批…），与 Tone 同时出现。
	Status string
	Tone   Tone
	// Activity 是当前动作或结论的一句话。
	Activity string
	// Detail 是展开后可见的完整结果。
	Detail  string
	Model   string
	Elapsed string
}

// laneRank 是车道排序：需要我 > 失败 > 运行 > 待验收 > 完成 > 未开始。
var laneRank = map[Tone]int{ToneNeedsMe: 0, ToneFailed: 1, ToneRunning: 2, ToneReview: 3, ToneDone: 4, TonePending: 5}

// SplitLanes 把子代理分成车道与折叠两组：≤ LaneMax 个全部成车道（保持原顺序）；
// 更多时稳定排序后前 LaneMax-1 个成车道，其余进「+N」。
func SplitLanes(ss []LaneSub) (vis, hidden []LaneSub) {
	if len(ss) <= LaneMax {
		return ss, nil
	}
	sorted := append([]LaneSub(nil), ss...)
	sort.SliceStable(sorted, func(i, j int) bool { return laneRank[sorted[i].Tone] < laneRank[sorted[j].Tone] })
	return sorted[:LaneMax-1], sorted[LaneMax-1:]
}

// LaneCenters 返回主干 x 与 n 列车道的中心 x（r 是整行宽的矩形，含耗时列与轨道列）。
func LaneCenters(r ui.Rect, n int) (gx float32, cs []float32) {
	gx = r.X + RailTimeW + RailGutterW/2
	if n <= 0 {
		return gx, nil
	}
	x0 := r.X + RailTimeW + RailGutterW + RailContentPad
	w := (r.X + r.W - x0 - LaneGap*float32(n-1)) / float32(n)
	for i := 0; i < n; i++ {
		cs = append(cs, x0+float32(i)*(w+LaneGap)+w/2)
	}
	return gx, cs
}

// branch 画一条竖向 S 形三次贝塞尔分支。
func branch(p *ui.Painter, x0, y0, x1, y1 float32, t Tone, dashed bool, width float32) {
	my := (y0 + y1) / 2
	path := (&ui.Path{}).MoveTo(x0, y0).CubeTo(x0, my, x1, my, x1, y1)
	if dashed {
		path.Dash(0, LaneDash, LaneDashGap)
	}
	p.StrokePath(path, width, ToneLine(t))
}

// DrawBranches 画分叉（join=false：主干 → 各车道）或汇合（join=true：各车道 → 主干）。
// 「+N」列画成一束细线，每条细线仍是对应子代理的状态色。
func DrawBranches(p *ui.Painter, r ui.Rect, vis, hidden []LaneSub, join bool) {
	n := len(vis)
	if len(hidden) > 0 {
		n++
	}
	gx, cs := LaneCenters(r, n)
	p.StrokePath((&ui.Path{}).MoveTo(gx, r.Y).LineTo(gx, r.Y+r.H).Dash(0, LaneDashGap, LaneDashGap), 1.5, StrokeStrongColor)
	line := func(x float32, t Tone, w float32) {
		if join {
			branch(p, x, r.Y, gx, r.Y+r.H, t, t != ToneDone, w)
		} else {
			branch(p, gx, r.Y, x, r.Y+r.H, t, false, w)
		}
	}
	for i, sb := range vis {
		line(cs[i], sb.Tone, LaneLineW)
	}
	for k, sb := range hidden {
		off := (float32(k) - float32(len(hidden)-1)/2) * LaneBundleStep
		line(cs[len(vis)]+off, sb.Tone, LaneLineThinW)
	}
	if !join {
		p.FillPath((&ui.Path{}).Circle(gx, r.Y+1, LaneJoinDot), AccentColor)
	}
}

// LanesOpts 配置一块车道。
type LanesOpts struct {
	// Waiting 是主干等待段上的标注（「主代理等待」）；全部返回后不画。
	Waiting string
	// Join 是汇合行文字（「2/3 已返回，主代理等待其余子代理」）。
	Join func() string
	// More 持有「+N」卡的展开状态（调用方持有，切换会话后保留）。
	More *ui.Signal[bool]
	// Tail 为真表示这是时间轴最后一行。
	Tail bool
	// OnExpand 在车道卡或「+N」展开时调用（见 StepProps.OnExpand）。
	OnExpand func()
}

type laneSplit struct{ vis, hidden []LaneSub }

func laneSplitEqual(a, b laneSplit) bool {
	return slices.Equal(a.vis, b.vis) && slices.Equal(a.hidden, b.hidden)
}

func allReturned(ss []LaneSub) bool {
	for _, x := range ss {
		if x.Tone == ToneRunning || x.Tone == ToneNeedsMe || x.Tone == TonePending {
			return false
		}
	}
	return true
}

// Lanes 画一块并行子代理：分叉线、车道卡（含「+N」卡）、汇合线与汇合行。
func Lanes(subs func() []LaneSub, o LanesOpts) ui.Element {
	split := ui.NewMemoFunc(func() laneSplit {
		v, h := SplitLanes(subs())
		return laneSplit{v, h}
	}, laneSplitEqual)
	vis := ui.NewMemoFunc(func() []LaneSub { return split.Get().vis }, slices.Equal[[]LaneSub])
	hidden := ui.NewMemoFunc(func() []LaneSub { return split.Get().hidden }, slices.Equal[[]LaneSub])
	returned := ui.NewMemo(func() bool { return allReturned(subs()) })
	more := o.More
	if more == nil {
		more = ui.NewSignal(false)
	}

	return ui.Column().Label("并行子代理").Style(s.Gap(0), s.MinWidth(0), s.Shrink(0)).Children(func() {
		fork := ui.Box().Style(s.Height(LaneForkH), s.Width(s.Fill)).Draw(func(p *ui.Painter, r ui.Rect) {
			x := split.Peek()
			DrawBranches(p, r, x.vis, x.hidden, false)
		})
		row := ui.Row().Style(
			s.Direction(s.Horizontal), s.Align(s.Stretch), s.Gap(LaneGap), s.MinWidth(0),
			s.PaddingLeft(RailTimeW+RailGutterW+RailContentPad),
		).Draw(func(p *ui.Painter, r ui.Rect) {
			gx := r.X + RailTimeW + RailGutterW/2
			p.StrokePath((&ui.Path{}).MoveTo(gx, r.Y).LineTo(gx, r.Y+r.H).Dash(0, LaneDashGap, LaneDashGap), 1.5, StrokeStrongColor)
			if o.Waiting != "" && !returned.Peek() {
				l := p.ShapeText(o.Waiting, s.Of(s.FontSize(FontSizeMonoSmall), s.Font(FontUI)), 0)
				bx := ui.Rect{X: r.X + 2, Y: r.Y + r.H/2 - l.Height/2 - 3, W: l.Width + SpaceS, H: l.Height + 6}
				p.Fill(bx, LayerColor, RadiusXs)
				p.Text(l, bx.X+SpaceXS, r.Y+r.H/2-l.Height/2, Text2Color)
			}
		}).Children(func() {
			ui.ForStore(vis, func(x LaneSub) string { return x.ID }, func(st *ui.Store[LaneSub]) {
				laneCard(st, o.OnExpand)
			})
			ui.Show(func() bool { return len(hidden.Get()) > 0 }, func() {
				overflowCard(hidden, more, o.OnExpand)
			})
		})
		ui.Show(func() bool { return more.Get() && len(hidden.Get()) > 0 }, func() {
			hiddenGrid(hidden)
		})
		join := ui.Box().Style(s.Height(LaneForkH), s.Width(s.Fill)).Draw(func(p *ui.Painter, r ui.Rect) {
			x := split.Peek()
			DrawBranches(p, r, x.vis, x.hidden, true)
		})
		ui.Effect(func() {
			split.Get()
			returned.Get()
			fork.Repaint()
			row.Repaint()
			join.Repaint()
		})
		joinRow(returned, o)
	})
}

// joinRow 是汇合行：轨道节点（运行中 → 全部返回后完成）+「汇合」+ 进度文字。
func joinRow(returned *ui.Memo[bool], o LanesOpts) {
	tone := func() Tone {
		if returned.Get() {
			return ToneDone
		}
		return ToneRunning
	}
	ui.Row().Style(railRowStyle).Children(func() {
		ui.Box().Style(s.Width(RailTimeW), s.Shrink(0))
		var g ui.Element
		g = ui.Box().Style(railGutter).Draw(func(p *ui.Painter, r ui.Rect) {
			drawRailLine(p, r, false, o.Tail, RailNodeTop)
			cx, cy := r.X+r.W/2, r.Y+RailNodeTop
			p.FillPath((&ui.Path{}).Circle(cx, cy, RailNode/2+2), LayerColor)
			t := ToneRunning
			if returned.Peek() {
				t = ToneDone
			}
			DrawGlyph(p, ui.Rect{X: cx - RailNode/2, Y: cy - RailNode/2, W: RailNode, H: RailNode}, t)
		})
		ui.Effect(func() {
			returned.Get()
			g.Repaint()
		})
		ui.Row().Style(HRow, s.Grow(1), s.MinWidth(0), s.MinHeight(ControlHeight), s.Align(s.Start), s.PaddingTop(SpaceS-2),
			s.PaddingLeft(RailContentPad), s.PaddingBottom(RailRowGap)).Children(func() {
			ui.Text("汇合").Unselectable().Style(styleCaptionStrong, MotionStatus, s.TextColor(func() s.Color { return ToneText(tone()) }))
			if o.Join != nil {
				ui.Text(o.Join).Unselectable().Style(styleCaption, s.SingleLine(true), s.MinWidth(0))
			}
		})
	})
}

var laneCardStyle = s.Of(
	CardSurface, s.Position(s.Relative), s.Overflow(s.Clip), s.Grow(1), s.Basis(0), s.MinWidth(0),
	s.Gap(0), MotionLaneAppear,
)

var laneTrigger = s.Of(
	s.Direction(s.Vertical), s.Align(s.Stretch), s.Justify(s.Start), s.Gap(SpaceXS+1),
	s.Padding(SpaceM-1, SpaceM, SpaceS+2, SpaceM), s.Width(s.Fill), s.MinWidth(0),
	s.Background(s.Transparent), s.BorderWidth(0), s.Radius(0), s.Cursor(s.CursorPointer),
	ui.Animate(TrInteractive),
	s.Hover(s.Background(SubtleColor)),
	s.Pressed(s.Background(SubtlePressedColor)),
)

var lanePanel = s.Of(
	s.Padding(SpaceS, SpaceM, SpaceM, SpaceM), s.BorderWidth(1, 0, 0, 0), s.BorderColor(DividerColor),
	s.MinWidth(0), MotionExpand,
)

// laneCard 是一条车道：顶缘状态色条 + 名称 + 状态胶囊 + 任务 + 当前动作 + 模型/耗时；
// 点击展开完整结果。数据来自行 store：状态变化只过渡颜色、换文字。
func laneCard(st *ui.Store[LaneSub], onExpand func()) {
	tone := st.Select(func(x *LaneSub) Tone { return x.Tone })
	role := st.Select(func(x *LaneSub) string { return x.Role })
	status := st.Select(func(x *LaneSub) string { return x.Status })
	open := ui.NewSignal(false)
	watchExpand(open, onExpand)
	ui.Column().Style(laneCardStyle).Children(func() {
		laneTopBar(func() s.Color { return ToneLine(tone.Get()) })
		parts := ui.CollapsibleBase(open)
		parts.Trigger.Label("子代理 " + role.Peek()).Style(laneTrigger).Children(func() {
			ui.Row().Style(HRow, s.Gap(SpaceXS+2), s.MinWidth(0)).Children(func() {
				ui.Text(role).Unselectable().Style(styleBodyStrong, s.SingleLine(true), s.MinWidth(0), s.Shrink(1))
				ui.Spacer()
				DynamicStatusBadge(status.Get, tone.Get)
			})
			laneText(st.Select(func(x *LaneSub) string { return x.Task }), styleBody, TextColor)
			ui.Row().Style(HRow, s.Gap(SpaceXS+2), s.MinWidth(0)).Children(func() {
				DynamicGlyph(tone.Get, RailNode/2+2)
				ui.Text(st.Select(func(x *LaneSub) string { return x.Activity })).Unselectable().
					Style(styleCaption, s.MaxLines(1), s.MinWidth(0), s.Grow(1), s.Basis(0))
			})
			ui.Row().Style(HRow, s.Gap(SpaceXS+2), s.MinWidth(0), s.MarginTop(2)).Children(func() {
				ui.Text(st.Select(func(x *LaneSub) string { return x.Model })).Unselectable().
					Style(styleMonoSmall, s.SingleLine(true), s.MinWidth(0), s.Shrink(1))
				ui.Spacer()
				ui.Text(st.Select(func(x *LaneSub) string { return x.Elapsed })).Unselectable().
					Style(styleMonoSmall, s.TextColor(Text2Color))
			})
		})
		parts.Panel(func(panel ui.Element) {
			panel.Style(lanePanel)
			ui.Text(func() string {
				if d := st.Get().Detail; d != "" {
					return d
				}
				return "暂无结果。"
			}).Selectable().Style(styleBody, s.TextColor(Text2Color), s.MinWidth(0))
		})
	})
}

func laneText(v *ui.Memo[string], st s.Attr, c s.Color) {
	ui.Text(v).Unselectable().Style(st, s.TextColor(c), s.MaxLines(1), s.MinWidth(0))
}

// laneTopBar 是车道卡顶缘的 3 DIP 状态色条，颜色随状态过渡。
func laneTopBar(c func() s.Color) {
	ui.Box().Style(
		s.Position(s.Absolute), s.Left(0), s.Right(0), s.Top(0), s.Height(RailBarW),
		s.Background(c), MotionStatus,
	)
}

// overflowCard 是「+N 个子代理」卡：折叠时每个子代理仍有形状 + 名称 + 状态文字 + 当前动作，
// 信息不丢、只是不占车道；点击整卡展开为逐个完整卡片，再点收起。
func overflowCard(hidden *ui.Memo[[]LaneSub], more *ui.Signal[bool], onExpand func()) {
	watchExpand(more, onExpand)
	var bar ui.Element
	ui.Column().Style(laneCardStyle).Children(func() {
		bar = ui.Box().Style(s.Position(s.Absolute), s.Left(0), s.Right(0), s.Top(0), s.Height(RailBarW)).
			Draw(func(p *ui.Painter, r ui.Rect) {
				hs := hidden.Peek()
				if len(hs) == 0 {
					return
				}
				w := r.W / float32(len(hs))
				for i, sb := range hs {
					p.Fill(ui.Rect{X: r.X + float32(i)*w, Y: r.Y, W: w, H: r.H}, ToneLine(sb.Tone), 0)
				}
			})
		ui.Effect(func() {
			hidden.Get()
			bar.Repaint()
		})
		parts := ui.CollapsibleBase(more)
		label := func() string { return "+" + strconv.Itoa(len(hidden.Get())) + " 个子代理" }
		parts.Trigger.Label("更多子代理").Style(laneTrigger).Children(func() {
			ui.Row().Style(HRow, s.Gap(SpaceXS+2), s.MinWidth(0)).Children(func() {
				ui.Text(label).Unselectable().Style(styleBodyStrong, s.NoWrap(true)).
					ContentTransition(ui.ContentTransition{Numeric: true, Animation: SpringBase})
				ui.Spacer()
				ui.Text(func() string {
					if more.Get() {
						return "收起"
					}
					return "展开"
				}).Unselectable().Style(styleCaption, s.TextColor(Text3Color))
				Chevron(more)
			})
			ui.Show(more.Get, func() {
				ui.Text(func() string { return "已在下方展开 " + strconv.Itoa(len(hidden.Get())) + " 个子代理" }).Unselectable().
					Style(styleCaption, s.MinWidth(0), MotionAppear)
			}, func() {
				ui.Column().Style(s.Gap(SpaceXS+2), s.MinWidth(0), MotionExpand).Children(func() {
					ui.For(hidden, func(x LaneSub) string { return x.ID }, func(x LaneSub) {
						ui.Column().Style(s.Gap(0), s.MinWidth(0), MotionLaneAppear).Children(func() {
							ui.Row().Style(HRow, s.Gap(SpaceXS+2), s.MinWidth(0)).Children(func() {
								Glyph(x.Tone, GlyphSm)
								ui.Text(x.Role).Unselectable().Style(styleCaptionStrong, s.TextColor(TextColor), s.SingleLine(true), s.MinWidth(0), s.Shrink(1))
								ui.Text(x.Status).Unselectable().Style(styleCaption, s.TextColor(ToneText(x.Tone)), s.NoWrap(true))
								ui.Spacer()
								ui.Text(x.Elapsed).Unselectable().Style(styleMonoSmall, s.TextColor(Text2Color))
							})
							if x.Activity != "" {
								ui.Text(x.Activity).Unselectable().Style(styleCaption, s.MaxLines(1), s.MinWidth(0), s.PaddingLeft(GlyphSm+SpaceXS+2))
							}
						})
					})
				})
			})
		})

	})
}

// hiddenGrid 是展开后的「+N」子代理：在车道下方按每行最多 LaneMax 张的网格铺开完整卡片，
// 不拉高上面的车道卡；主干虚线继续穿过这一段。
func hiddenGrid(hidden *ui.Memo[[]LaneSub]) {
	ui.Row().Style(
		s.Direction(s.Horizontal), s.Wrap(true), s.Align(s.Start), s.Gap(LaneGap), s.MinWidth(0),
		s.PaddingLeft(RailTimeW+RailGutterW+RailContentPad), s.PaddingTop(LaneGap), MotionExpand,
	).Draw(func(p *ui.Painter, r ui.Rect) {
		gx := r.X + RailTimeW + RailGutterW/2
		p.StrokePath((&ui.Path{}).MoveTo(gx, r.Y).LineTo(gx, r.Y+r.H).Dash(0, LaneDashGap, LaneDashGap), 1.5, StrokeStrongColor)
	}).Children(func() {
		ui.ForStore(hidden, func(x LaneSub) string { return x.ID }, func(st *ui.Store[LaneSub]) {
			ui.Column().Style(CardSurface, s.Position(s.Relative), s.Overflow(s.Clip), s.Grow(1), s.Basis(s.Percent(28)), s.MinWidth(LaneCardMinW), MotionLaneAppear).Children(func() {
				tone := st.Select(func(x *LaneSub) Tone { return x.Tone })
				laneTopBar(func() s.Color { return ToneLine(tone.Get()) })
				ui.Column().Style(s.Padding(SpaceM-1, SpaceM, SpaceS+2, SpaceM), s.Gap(SpaceXS+1), s.MinWidth(0)).Children(func() {
					ui.Row().Style(HRow, s.Gap(SpaceXS+2), s.MinWidth(0)).Children(func() {
						ui.Text(st.Select(func(x *LaneSub) string { return x.Role })).Unselectable().Style(styleBodyStrong, s.SingleLine(true), s.MinWidth(0), s.Shrink(1))
						ui.Spacer()
						DynamicStatusBadge(func() string { return st.Get().Status }, tone.Get)
					})
					laneText(st.Select(func(x *LaneSub) string { return x.Task }), styleBody, TextColor)
					laneText(st.Select(func(x *LaneSub) string { return x.Activity }), styleCaption, Text2Color)
					ui.Row().Style(HRow, s.MinWidth(0)).Children(func() {
						ui.Text(st.Select(func(x *LaneSub) string { return x.Model })).Unselectable().Style(styleMonoSmall, s.SingleLine(true), s.MinWidth(0), s.Shrink(1))
						ui.Spacer()
						ui.Text(st.Select(func(x *LaneSub) string { return x.Elapsed })).Unselectable().Style(styleMonoSmall, s.TextColor(Text2Color))
					})
				})
			})
		})
	})
}
