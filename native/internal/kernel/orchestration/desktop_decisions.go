package orchestration

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// Only lane labels, lengths and limits cross this boundary. Child instructions,
// paths, human evidence and handoffs remain in the single Node task ledger.
type delegationRow struct {
	Object           bool
	Agent, Requested string
	Length           int
}

func PlanDelegation(raw json.RawMessage) (any, error) {
	var p struct {
		Allowed                           []string
		Single                            delegationRow
		Tasks, Chain                      []delegationRow
		NTasks, NChain, MaxJobs, MaxChars int
	}
	if len(raw) > 1<<20 || json.Unmarshal(raw, &p) != nil || p.MaxJobs != 8 || p.MaxChars != 12000 || p.NTasks < 0 || p.NChain < 0 || len(p.Allowed) > 1024 {
		return nil, errors.New("invalid delegation snapshot")
	}
	deny := func(s string) (any, error) { return Object{"ok": false, "reason": s}, nil }
	if len(p.Allowed) == 0 {
		return deny("当前没有可用的子代理类型。")
	}
	modes := 0
	mode := ""
	rows := []delegationRow{}
	if p.Single.Length > 0 {
		modes++
		mode = "single"
		rows = []delegationRow{p.Single}
	}
	if p.NTasks > 0 {
		modes++
		mode = "parallel"
		rows = p.Tasks
	}
	if p.NChain > 0 {
		modes++
		mode = "chain"
		rows = p.Chain
	}
	if modes == 0 {
		return deny("subagent 需要提供 task（单任务）、tasks（并行）或 chain（顺序链）之一。")
	}
	if modes != 1 {
		return deny("subagent 的 task / tasks / chain 只能提供一种模式。")
	}
	if mode == "parallel" && p.NTasks > p.MaxJobs {
		return deny(fmt.Sprintf("并行子任务最多 %d 个，收到 %d 个。", p.MaxJobs, p.NTasks))
	}
	if mode == "chain" && p.NChain > p.MaxJobs {
		return deny(fmt.Sprintf("链式子任务最多 %d 步，收到 %d 步。", p.MaxJobs, p.NChain))
	}
	if mode == "parallel" && len(rows) != p.NTasks || mode == "chain" && len(rows) != p.NChain {
		return nil, errors.New("incomplete batch")
	}
	out := []string{}
	for i, row := range rows {
		label := "task"
		if len(rows) > 1 {
			label = fmt.Sprintf("%s[%d]", mode, i)
		}
		if !row.Object {
			return deny(label + " 必须是 { agent?, task } 对象。")
		}
		if row.Length <= 0 {
			return deny(label + ".task 不能为空。")
		}
		if row.Length > p.MaxChars {
			return deny(fmt.Sprintf("%s.task 过长（%d 字符 > 上限 %d）。请拆小或写清验收标准。", label, row.Length, p.MaxChars))
		}
		selected := ""
		for _, a := range p.Allowed {
			if strings.ToLower(a) == row.Agent {
				selected = a
				break
			}
		}
		if selected == "" {
			return deny("未知或不可用的子代理类型「" + row.Requested + "」。可用：" + strings.Join(p.Allowed, "、") + "。")
		}
		out = append(out, selected)
	}
	return Object{"ok": true, "mode": mode, "lanes": out}, nil
}

// The captured report contains only criterion keys, scores and an opaque
// per-grade slot for local feedback. Never let a model-reported pass bypass
// threshold, missing/duplicate or failed-run checks.
func ScoreSprint(raw json.RawMessage) (any, error) {
	var p struct {
		Criteria []struct {
			ID        string
			Threshold *float64
		}
		Success bool
		Report  Object
	}
	if len(raw) > 2<<20 || json.Unmarshal(raw, &p) != nil || len(p.Criteria) > 4096 || len(asList(p.Report["grades"])) > 8192 {
		return nil, errors.New("invalid sprint snapshot")
	}
	c := make([]criterion, len(p.Criteria))
	for i, v := range p.Criteria {
		th := 70.
		if v.Threshold != nil {
			th = *v.Threshold
		}
		c[i] = criterion{ID: v.ID, Threshold: th}
	}
	g, pass := grade(c, p.Report, p.Success)
	return Object{"grades": g, "overallPassed": pass}, nil
}
