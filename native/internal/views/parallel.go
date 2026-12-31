package views

import (
	"slices"
	"strings"

	"agentfusion/native/internal/components"
	"github.com/egoist/mygo/ui"
)

// A tool call may be followed by a chain or by separate calls. Only a known
// parallel dispatch can become a group, even when the rows are adjacent.
func parallelGroups(d *SessionDetail) map[string][]components.LaneSub {
	if d == nil {
		return nil
	}
	active := map[string]int{}
	for _, b := range d.Blocks {
		if b.Kind == KindSubagent && b.Status == StatusStreaming {
			active[b.Title]++
		}
	}
	groups := map[string][]components.LaneSub{}
	for _, b := range d.Blocks {
		if b.Kind != KindSubagent || b.ParallelID == "" {
			continue
		}
		waiting := false
		if b.Status == StatusStreaming {
			for _, ap := range d.Approvals {
				source := strings.TrimPrefix(ap.Source, "子代理 ")
				if source != "" && (source == b.RunID || source == b.Title && active[b.Title] == 1) {
					waiting = true
					if b.Body == "" {
						b.Body = strings.TrimSpace(ap.Tool + " " + ap.Target)
					}
					break
				}
			}
		}
		groups[b.ParallelID] = append(groups[b.ParallelID], laneSub(b, waiting))
	}
	// Distinguish repeated roles by dispatch order, before display sorting.
	for _, members := range groups {
		counts, seen := map[string]int{}, map[string]int{}
		for _, x := range members {
			counts[x.Role]++
		}
		for i, x := range members {
			if counts[x.Role] > 1 {
				seen[x.Role]++
				members[i].Role = x.Role + " " + itoa(seen[x.Role])
			}
		}
	}
	return groups
}

func parallelCards(m *Model, key string, folds *foldSet, hold func()) {
	members := ui.NewMemoFunc(func() []components.LaneSub { return parallelGroups(m.Detail.Get())[key] }, slices.Equal[[]components.LaneSub])
	done := func() int {
		n := 0
		for _, x := range members.Get() {
			if x.Tone == components.ToneDone {
				n++
			}
		}
		return n
	}
	finished := func() bool { return done() == len(members.Get()) }
	expanded := folds.get("parallel/" + key)
	ui.Show(finished, func() {
		components.FoldRow(expanded, "并行执行详情", func() string {
			if expanded.Get() {
				return "收起子代理详情"
			}
			return itoa(done()) + " 个子代理已全部返回"
		}, hold)
	})
	ui.Show(func() bool { return !finished() || expanded.Get() }, func() {
		components.Lanes(members.Get, components.LanesOpts{OnOpen: func(id string) {
			open := folds.get("worker/" + id)
			open.Set(!open.Peek())
			if hold != nil {
				hold()
			}
		}, OnExpand: hold, More: folds.get("more/" + key), Tail: true, Join: func() string {
			var stopped, failed int
			for _, x := range members.Get() {
				if x.Status == "已停止" {
					stopped++
				}
				if x.Tone == components.ToneFailed {
					failed++
				}
			}
			text := itoa(done()) + "/" + itoa(len(members.Get())) + " 已返回"
			if stopped+failed > 0 {
				var parts []string
				for i, n := range []int{done(), stopped, failed, len(members.Get()) - done() - stopped - failed} {
					if n > 0 {
						parts = append(parts, itoa(n)+" 个"+[]string{"已返回", "已停止", "失败", "未结束"}[i])
					}
				}
				text = strings.Join(parts, " · ")
			}
			for _, x := range members.Get() {
				if x.Tone == components.ToneNeedsMe {
					return text + "，" + x.Role + " 等待审批"
				}
			}
			return text
		}})
	})
	ids := ui.NewMemoFunc(func() []string {
		var out []string
		for _, x := range members.Get() {
			if x.RunID != "" {
				out = append(out, x.RunID)
			}
		}
		return out
	}, slices.Equal[[]string])
	ui.For(ids, func(id string) string { return id }, func(id string) {
		open := folds.get("worker/" + id)
		ui.Show(open, func() { workerPanel(m, id, open, folds, hold) })
	})
}
