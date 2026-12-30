package components

import (
	"slices"
	"sort"
	"strconv"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// 并行子代理（PR7；ui-restraint 克制版）：子代理并排成等宽的浅底卡（WashColor，无描边、无阴影、
// 无彩色顶边），卡内是「名字半粗 + 右侧小圆点与灰色状态 / 任务 / 当前动作 + 耗时」；没有分叉与汇合
// 曲线，块尾是一行灰字「汇合 · 1/3 已返回…」。超过 LaneMax 个子代理时按 需要我 > 失败 > 运行 > 完成
// 排序，前 LaneMax-1 个成卡，其余进可点开的「+N 个子代理」卡。
//
// 数据走信号：状态变化时只重绘小圆点、换文字，不重建整块；新卡按 ID 定键淡入（MotionLaneAppear）。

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

// LanesOpts 配置一块车道。
type LanesOpts struct {
	// Waiting 是旧版主干等待段上的标注（克制版不画，保留字段以免调用方改动）。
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

// Lanes 画一块并行子代理：并排的浅底卡（含「+N」卡）、展开的「+N」网格与一行汇合灰字。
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

	gap := float32(RailRowGap)
	if o.Tail {
		gap = SpaceXS
	}
	return ui.Column().Label("并行子代理").Style(s.Gap(LaneGap), s.MinWidth(0), s.Shrink(0), s.PaddingTop(SpaceXS), s.PaddingBottom(gap)).Children(func() {
		ui.Row().Style(s.Direction(s.Horizontal), s.Align(s.Stretch), s.Gap(LaneGap), s.MinWidth(0)).Children(func() {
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
		joinRow(returned, o)
	})
}

// joinRow 是汇合行：一行灰字「汇合 · 2/3 已返回，主代理等待其余子代理」，前面一个随状态换形的小圆点。
func joinRow(returned *ui.Memo[bool], o LanesOpts) {
	tone := func() Tone {
		if returned.Get() {
			return ToneDone
		}
		return ToneRunning
	}
	ui.Row().Style(HRow, s.Gap(QuietGap), s.MinWidth(0), s.PaddingTop(2)).Children(func() {
		DynamicStatusDot(tone, DotSize)
		ui.Text("汇合").Unselectable().Style(MetaText, s.NoWrap(true))
		if o.Join != nil {
			ui.Text("·").Unselectable().Style(MetaText)
			ui.Text(o.Join).Unselectable().Style(MetaText, s.SingleLine(true), s.MinWidth(0))
		}
	})
}

var laneCardStyle = s.Of(
	WashSurface, s.Position(s.Relative), s.Overflow(s.Clip), s.Grow(1), s.Basis(0), s.MinWidth(0),
	s.Gap(0), MotionLaneAppear,
)

var laneTrigger = s.Of(
	s.Direction(s.Vertical), s.Align(s.Stretch), s.Justify(s.Start), s.Gap(SpaceXS),
	s.Padding(WashPadY, WashPadX), s.Width(s.Fill), s.MinWidth(0),
	s.Background(s.Transparent), s.BorderWidth(0), s.Radius(0), s.Cursor(s.CursorPointer),
	ui.Animate(TrInteractive),
	s.Hover(s.Background(SubtleColor)),
	s.Pressed(s.Background(SubtlePressedColor)),
)

var lanePanel = s.Of(
	s.Padding(0, WashPadX, WashPadY, WashPadX), s.Gap(SpaceXS), s.MinWidth(0), MotionExpand,
)

// laneHead 是卡片首行：名字（半粗）+ 右侧小圆点与灰色状态文字。
func laneHead(role func() string, status func() string, tone func() Tone) {
	ui.Row().Style(HRow, s.Gap(SpaceXS+2), s.MinWidth(0)).Children(func() {
		ui.Text(role).Unselectable().Style(styleBodyStrong, s.SingleLine(true), s.MinWidth(0), s.Shrink(1))
		ui.Spacer()
		DynamicQuietStatus(status, tone)
	})
}

// laneFoot 是卡片末行：当前动作（灰）+ 右侧耗时（等宽灰）。
func laneFoot(activity, elapsed *ui.Memo[string]) {
	ui.Row().Style(HRow, s.Gap(SpaceS), s.MinWidth(0)).Children(func() {
		ui.Text(activity).Unselectable().Style(MetaText, s.MaxLines(1), s.MinWidth(0), s.Grow(1), s.Basis(0))
		ui.Text(elapsed).Unselectable().Style(styleMonoSmall, s.TextColor(MetaColor))
	})
}

// laneCard 是一个子代理：浅底卡，「名字 + 状态 / 任务 / 当前动作 + 耗时」三行；点击展开模型与完整结果。
// 数据来自行 store：状态变化只重绘小圆点、换文字。
func laneCard(st *ui.Store[LaneSub], onExpand func()) {
	tone := st.Select(func(x *LaneSub) Tone { return x.Tone })
	role := st.Select(func(x *LaneSub) string { return x.Role })
	status := st.Select(func(x *LaneSub) string { return x.Status })
	open := ui.NewSignal(false)
	watchExpand(open, onExpand)
	ui.Column().Style(laneCardStyle).Children(func() {
		parts := ui.CollapsibleBase(open)
		parts.Trigger.Label("子代理 " + role.Peek()).Style(laneTrigger).Children(func() {
			laneHead(role.Get, status.Get, tone.Get)
			laneText(st.Select(func(x *LaneSub) string { return x.Task }), styleBody, Text2Color)
			laneFoot(st.Select(func(x *LaneSub) string { return x.Activity }), st.Select(func(x *LaneSub) string { return x.Elapsed }))
		})
		parts.Panel(func(panel ui.Element) {
			panel.Style(lanePanel)
			ui.Text(func() string {
				if m := st.Get().Model; m != "" {
					return "模型 " + m
				}
				return ""
			}).Unselectable().Style(styleMonoSmall, s.TextColor(MetaColor))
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

// overflowCard 是「+N 个子代理」卡：折叠时每个子代理仍有小圆点 + 名称 + 状态文字 + 当前动作，
// 信息不丢、只是不占车道；点击整卡展开为逐个完整卡片，再点收起。
func overflowCard(hidden *ui.Memo[[]LaneSub], more *ui.Signal[bool], onExpand func()) {
	watchExpand(more, onExpand)
	ui.Column().Style(laneCardStyle).Children(func() {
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
				}).Unselectable().Style(MetaText)
				Chevron(more)
			})
			ui.Show(more.Get, func() {
				ui.Text(func() string { return "已在下方展开 " + strconv.Itoa(len(hidden.Get())) + " 个子代理" }).Unselectable().
					Style(MetaText, s.MinWidth(0), MotionAppear)
			}, func() {
				ui.Column().Style(s.Gap(SpaceXS+2), s.MinWidth(0), MotionExpand).Children(func() {
					ui.For(hidden, func(x LaneSub) string { return x.ID }, func(x LaneSub) {
						ui.Column().Style(s.Gap(0), s.MinWidth(0), MotionLaneAppear).Children(func() {
							ui.Row().Style(HRow, s.Gap(SpaceXS+2), s.MinWidth(0)).Children(func() {
								StatusDot(x.Tone, DotSize)
								ui.Text(x.Role).Unselectable().Style(styleCaptionStrong, s.TextColor(TextColor), s.SingleLine(true), s.MinWidth(0), s.Shrink(1))
								ui.Text(x.Status).Unselectable().Style(MetaText, s.NoWrap(true))
								ui.Spacer()
								ui.Text(x.Elapsed).Unselectable().Style(styleMonoSmall, s.TextColor(MetaColor))
							})
							if x.Activity != "" {
								ui.Text(x.Activity).Unselectable().Style(MetaText, s.MaxLines(1), s.MinWidth(0), s.PaddingLeft(DotSize+SpaceXS+2))
							}
						})
					})
				})
			})
		})

	})
}

// hiddenGrid 是展开后的「+N」子代理：在卡片下方按每行最多 LaneMax 张的网格铺开完整浅底卡，
// 不拉高上面的卡片。
func hiddenGrid(hidden *ui.Memo[[]LaneSub]) {
	ui.Row().Style(
		s.Direction(s.Horizontal), s.Wrap(true), s.Align(s.Start), s.Gap(LaneGap), s.MinWidth(0), MotionExpand,
	).Children(func() {
		ui.ForStore(hidden, func(x LaneSub) string { return x.ID }, func(st *ui.Store[LaneSub]) {
			ui.Column().Style(WashSurface, s.Grow(1), s.Basis(s.Percent(28)), s.MinWidth(LaneCardMinW), MotionLaneAppear).Children(func() {
				tone := st.Select(func(x *LaneSub) Tone { return x.Tone })
				ui.Column().Style(s.Padding(WashPadY, WashPadX), s.Gap(SpaceXS), s.MinWidth(0)).Children(func() {
					laneHead(st.Select(func(x *LaneSub) string { return x.Role }).Get, func() string { return st.Get().Status }, tone.Get)
					laneText(st.Select(func(x *LaneSub) string { return x.Task }), styleBody, Text2Color)
					laneFoot(st.Select(func(x *LaneSub) string { return x.Activity }), st.Select(func(x *LaneSub) string { return x.Elapsed }))
				})
			})
		})
	})
}
