package views

import (
	"strings"
	"time"

	"github.com/egoist/mygo/ui"

	"agentfusion/native/internal/components"
)

// 会话时间轴（PR6/PR7）：任务头下的六阶段步进条 + 按阶段分组的轨道时间轴。
//
// 仍是一张 ui.List 虚拟列表（长回复按顶层块分块，m0-long-markdown.md）：行 = 阶段头、
// 折叠行、步骤、结论卡分块、用户要求、并行车道块。外层 Selectable().CopyData 保持跨块复制，
// FollowEnd 跟随最新输出，上滚后右下角出现「回到最新」。
//
//   - 已完成且步骤 ≥ 2 的阶段默认折叠成「N 个步骤 · 读取 2 · 思考 1」（单步阶段折叠了也省不了
//     空间，直接显示）；当前阶段总是展开；主代理正文是阶段结论卡，用户要求始终可见。
//   - 子代理按阶段归成一块车道（components.Lanes），数据走信号：状态变化只过渡颜色。
//   - 折叠状态按「会话/阶段」保存在本视图里，切换会话后保留。

type railKind int

const (
	railUser railKind = iota
	railHead
	railFold
	railStep
	railText
	railLanes
)

// railItem 是时间轴虚拟列表的一行。
type railItem struct {
	Key  string
	Kind railKind
	// Row 是该行对应的块（分块正文为其中一块），供跨块复制与渲染。
	Row TimelineRow
	// 阶段信息（阶段头、折叠行、结论卡、车道）。
	Phase     PhaseID
	PhaseName string
	PhaseMeta string
	PhaseTone components.Tone
	Current   bool
	Steps     int
	Digest    string
	FoldKey   string
	// 结论卡分块：首块画卡头，末块收圆角。
	First, Last bool
	// Head / Tail 是整条轨道的首行 / 末行（竖线在此截断）。
	Head, Tail bool
	// Reveal 是刚展开的折叠阶段里的步骤（淡入）。
	Reveal bool
}

// Equal 让列表只在一行的展示内容变化时重建它。
func (r railItem) Equal(o railItem) bool {
	return r.Key == o.Key && r.Kind == o.Kind && r.Row.Equal(o.Row) && r.Phase == o.Phase &&
		r.PhaseName == o.PhaseName && r.PhaseMeta == o.PhaseMeta && r.PhaseTone == o.PhaseTone &&
		r.Current == o.Current && r.Steps == o.Steps && r.Digest == o.Digest && r.FoldKey == o.FoldKey &&
		r.First == o.First && r.Last == o.Last && r.Head == o.Head && r.Tail == o.Tail && r.Reveal == o.Reveal
}

// phaseFoldable 报告阶段是否默认折叠：已完成、不是当前阶段、步骤 ≥ 2。
func phaseFoldable(p Phase) bool {
	return p.Tone == components.ToneDone && !p.Current && p.Steps >= 2
}

// BuildRailItems 把快照与阶段投影排成时间轴行（纯函数，便于测试）。
// open(foldKey) 返回某个折叠阶段是否被用户展开。
func BuildRailItems(d *SessionDetail, ph []Phase, liveID string, open func(key string) bool) []railItem {
	if d == nil || len(d.Blocks) == 0 {
		return nil
	}
	rows := ExpandTimelineRows(d.Blocks, liveID)
	byBlock := make(map[string][]TimelineRow, len(d.Blocks))
	for _, r := range rows {
		byBlock[r.SourceBlockID] = append(byBlock[r.SourceBlockID], r)
	}
	var out []railItem
	for _, p := range ph {
		if len(p.Blocks) == 0 {
			continue
		}
		base := railItem{Phase: p.ID, PhaseName: p.Name, PhaseMeta: p.Meta, PhaseTone: p.Tone, Current: p.Current}
		head := base
		head.Key, head.Kind = "phase:"+itoa(int(p.ID)), railHead
		out = append(out, head)

		foldable := phaseFoldable(p)
		opened := true
		var fold *railItem // 折叠行放在用户要求之后、第一个步骤或结论之前
		if foldable {
			fk := d.ID + "/" + itoa(int(p.ID))
			opened = open != nil && open(fk)
			f := base
			f.Key, f.Kind, f.Steps, f.Digest, f.FoldKey = "fold:"+itoa(int(p.ID)), railFold, p.Steps, p.Digest, fk
			fold = &f
		}
		lanesDone := false
		for _, bi := range p.Blocks {
			b := d.Blocks[bi]
			if fold != nil && !(b.Kind == KindText && b.User) {
				out = append(out, *fold)
				fold = nil
			}
			switch {
			case b.Kind == KindText && b.User:
				it := base
				it.Kind, it.Row = railUser, byBlock[b.ID][0]
				it.Key = it.Row.Key
				out = append(out, it)
			case b.Kind == KindText:
				parts := byBlock[b.ID]
				for i, r := range parts {
					it := base
					it.Kind, it.Row, it.Key = railText, r, r.Key
					it.First, it.Last = i == 0, i == len(parts)-1
					out = append(out, it)
				}
			case !opened:
				continue
			case b.Kind == KindSubagent:
				if lanesDone {
					continue
				}
				lanesDone = true
				it := base
				it.Kind, it.Key = railLanes, "lanes:"+itoa(int(p.ID))
				it.Row = TimelineRow{Key: it.Key, SourceBlockID: it.Key, ChunkCount: 1}
				out = append(out, it)
			default:
				it := base
				it.Kind, it.Row = railStep, byBlock[b.ID][0]
				it.Key, it.Reveal = it.Row.Key, foldable
				out = append(out, it)
			}
		}
		if fold != nil {
			out = append(out, *fold)
		}
	}
	if len(out) > 0 {
		out[0].Head = true
		out[len(out)-1].Tail = true
	}
	return out
}

// foldSet 保存折叠阶段的展开信号（按「会话/阶段」），视图存活期间保留。
type foldSet struct{ m map[string]*ui.Signal[bool] }

func (f *foldSet) get(key string) *ui.Signal[bool] {
	if sig, ok := f.m[key]; ok {
		return sig
	}
	sig := ui.NewSignal(false)
	f.m[key] = sig
	return sig
}

// laneSubs 把快照里的子代理块转成车道数据，按阶段分组；正等审批的子代理画「需要我」。
func laneSubs(d *SessionDetail, ph []Phase) map[PhaseID][]components.LaneSub {
	if d == nil {
		return nil
	}
	waiting := map[string]bool{}
	for _, ap := range d.Approvals {
		if ap.Source != "" {
			waiting[ap.Source] = true
		}
	}
	out := map[PhaseID][]components.LaneSub{}
	for _, p := range ph {
		for _, i := range p.Blocks {
			b := d.Blocks[i]
			if b.Kind != KindSubagent {
				continue
			}
			out[p.ID] = append(out[p.ID], laneSub(b, waiting[b.Title] && b.Status != StatusDone))
		}
	}
	return out
}

func laneSub(b Block, needsMe bool) components.LaneSub {
	ls := components.LaneSub{
		ID: b.ID, RunID: b.RunID, Role: b.Title, Task: b.Target, Model: b.Model, Elapsed: clockLabel(b.Elapsed),
		Detail: b.Body, Activity: lastLine(b.Body),
	}
	switch {
	case needsMe:
		ls.Tone, ls.Status = components.ToneNeedsMe, "等待审批"
	case b.Status == StatusDone:
		ls.Tone, ls.Status = components.ToneDone, "已返回"
	case b.Status == StatusStreaming:
		ls.Tone, ls.Status = components.ToneRunning, "进行中"
	case b.Status == StatusFailed:
		ls.Tone, ls.Status = components.ToneFailed, "失败"
	case b.Status == StatusStopped:
		ls.Tone, ls.Status = components.TonePending, "已停止"
	default:
		ls.Tone, ls.Status = components.TonePending, "等待"
	}
	if ls.Activity == "" {
		ls.Activity = ls.Status
	}
	return ls
}

// clockLabel 把子代理耗时写成「2:06」「0:52」，车道上数字宽度一致。
func clockLabel(d time.Duration) string {
	if d <= 0 {
		return ""
	}
	sec := int(d / time.Second)
	ss := sec % 60
	pad := ""
	if ss < 10 {
		pad = "0"
	}
	return itoa(sec/60) + ":" + pad + itoa(ss)
}

func lastLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.LastIndexByte(s, '\n'); i >= 0 {
		return strings.TrimSpace(s[i+1:])
	}
	return s
}

func firstLine(s string, max int) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	r := []rune(s)
	if len(r) > max {
		return string(r[:max]) + "…"
	}
	return s
}

// taskStepper 是任务头元信息下的六阶段步进条。
func taskStepper(m *Model) {
	ph := ui.NewMemoFunc(func() []Phase { return DetailPhases(m.Detail.Get()) }, phasesEqual)
	ui.Show(func() bool { return len(ph.Get()) == int(phaseCount) }, func() {
		components.Stepper(int(phaseCount), "任务阶段", func(i int) components.StepperPhase {
			list := ph.Get()
			if i >= len(list) {
				return components.StepperPhase{Name: PhaseNames[i], Tone: components.TonePending}
			}
			p := list[i]
			return components.StepperPhase{Name: p.Name, Meta: p.Meta, Tone: p.Tone, Current: p.Current, Skipped: p.Skipped, Label: p.Label()}
		})
	})
}

var verbIcons = map[string]components.IconName{
	"读取": components.IconRead, "搜索": components.IconSearch, "运行": components.IconTerminal,
	"写入": components.IconEdit, "调用": components.IconPlug, "思考": components.IconBrain,
	"委派": components.IconBranch, "审批": components.IconShield,
}
