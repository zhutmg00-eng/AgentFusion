package app

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"agentfusion/native/internal/client"
	"agentfusion/native/internal/state"
	"agentfusion/native/internal/views"
)

func steeringBlock(id, text string, delivered, ended bool) views.Block {
	label, status := "插话 · 等待当前步骤结束", views.StatusPending
	if delivered {
		label, status = "插话 · 已送达主代理", views.StatusDone
	} else if ended {
		label, status = "插话 · 回合已结束，未送达", views.StatusStopped
	}
	return views.Block{ID: id, Kind: views.KindText, User: true, Status: status, Body: label + "\n" + text}
}

func stopSummary(reason string, meta messageMeta, runs map[string]subrunView) string {
	states := meta.ChildStates
	if len(states) == 0 {
		for _, e := range meta.Timeline {
			for _, id := range e.SubrunIDs {
				states = append(states, runs[id].Status)
			}
		}
	}
	if len(states) == 0 {
		if reason == "已手动停止" {
			return "本轮已手动停止"
		}
		return "本轮已停止 · " + reason
	}
	var stopped, done, failed int
	for _, s := range states {
		switch subrunStatus(s, views.StatusPending) {
		case views.StatusStopped:
			stopped++
		case views.StatusDone:
			done++
		case views.StatusFailed:
			failed++
		}
	}
	parts := []string{"主代理已停止"}
	if reason != "" && reason != "已手动停止" {
		parts = append(parts, reason)
	}
	for i, n := range []int{stopped, done, failed, len(states) - stopped - done - failed} {
		if n > 0 {
			parts = append(parts, fmt.Sprintf("%d 个子代理%s", n, []string{"已停止", "已返回", "失败", "尚未确认停止"}[i]))
		}
	}
	return strings.Join(parts, " · ")
}

func (c *Controller) progressLocked(id string, p state.TurnEventPayload) bool {
	if p.Type == "usage_sample" && p.Context.Input > 0 {
		if c.contexts == nil {
			c.contexts = make(map[string]*client.SessionContextReport)
		}
		rep := &client.SessionContextReport{SessionID: id, Source: "live"}
		main := client.ContextMember{BotID: "main", Model: p.Context.Model, InputTokens: p.Context.Input, OutputTokens: p.Context.Output, ContextWindowTokens: p.Context.Limit}
		if prev := c.contexts[id]; prev != nil {
			for _, m := range prev.Members {
				if m.BotID == "main" {
					main.Compactions = m.Compactions
					continue
				}
				rep.Members = append(rep.Members, m)
			}
		}
		rep.Members = append(rep.Members, main)
		c.contexts[id] = rep
		return true
	}
	if p.RunID == "" {
		return false
	}
	r := c.currentRuns[p.RunID]
	switch p.Type {
	case "subagent_started":
		if r.ID != "" {
			return false
		}
		r = subrunView{ID: p.RunID, Turn: p.TurnID, Agent: p.Agent, Task: p.Task, Call: p.ToolCallID2, Mode: p.Mode, Status: "running"}
	case "stream":
		if r.Status != "running" || p.Delta == "" || len(r.Events) > 200 {
			return false
		}
		typ := "text_segment"
		if p.Kind == "thinking" {
			typ = "thinking"
		}
		if n := len(r.Events); n > 0 && r.Events[n-1].Type == typ && r.Events[n-1].Partial {
			last := &r.Events[n-1]
			if p.Offset != nil && *p.Offset < len(last.Text) {
				return false
			}
			last.Text += p.Delta
		} else {
			r.Events = append(r.Events, state.ChildEvent{Type: typ, Text: p.Delta, Partial: true})
		}
		r.traceEvents()
	case "subagent_activity":
		if r.Status != "running" || len(r.Events) >= 201 {
			return false
		}
		switch p.Event.Type {
		case "start", "usage_sample", "tool_start", "tool_end", "text_segment", "truncated", "mission_progress":
			if n := len(r.Events); p.Event.Type == "text_segment" && n > 0 && r.Events[n-1].Type == "text_segment" && r.Events[n-1].Partial {
				r.Events[n-1] = p.Event
			} else {
				r.Events = append(r.Events, p.Event)
			}
			r.traceEvents()
		default:
			return false
		}
	case "subagent_finished":
		if r.ID == "" {
			return false
		}
		r.MS, r.Status, r.Model = p.MS, p.Status, p.Model
		r.Error, _ = p.Error.(string)
		_ = json.Unmarshal(p.Result, &r.Result)
		if len(p.Activity) > 0 {
			r.Events = p.Activity
		}
		r.traceEvents()
	default:
		return false
	}
	if c.currentRuns == nil {
		c.currentRuns = map[string]subrunView{}
	}
	c.currentRuns[r.ID] = r
	return true
}

func newerEvents(a, b []state.ChildEvent) bool {
	if len(a) != len(b) {
		return len(a) > len(b)
	}
	if len(a) == 0 {
		return false
	}
	last, other := a[len(a)-1], b[len(b)-1]
	return last.Type == other.Type && other.Partial && (!last.Partial || len(last.Text) > len(other.Text))
}

// A snapshot can arrive after a more recent SSE frame. Keep the most complete
// activity and restore cards for children already running when the view opened.
func (c *Controller) installRunsLocked(sid string, raw json.RawMessage, turn string) {
	runs := indexSubruns(raw)
	if turn != "" {
		if runs == nil {
			runs = map[string]subrunView{}
		}
		for id, live := range c.currentRuns {
			if live.Turn != turn {
				continue
			}
			r, ok := runs[id]
			if !ok || r.Status == "running" && (live.Status != "running" || newerEvents(live.Events, r.Events)) {
				runs[id] = live
			}
		}
		var active []subrunView
		for _, r := range runs {
			if r.Turn == turn {
				active = append(active, r)
			}
		}
		sort.Slice(active, func(i, j int) bool { return active[i].Created < active[j].Created })
		for _, r := range active {
			p := state.TurnEventPayload{Type: "subagent_started", TurnID: turn, RunID: r.ID, Mode: r.Mode, ToolCallID2: r.Call, Agent: r.Agent, Task: r.Task}
			c.snap.Live, _ = c.snap.MergeTurn(sid, p)
			if r.Status != "running" {
				p.Type, p.Status, p.MS, p.Model, p.Error = "subagent_finished", r.Status, r.MS, r.Model, r.Error
				p.Result, _ = json.Marshal(r.Result)
				c.snap.Live, _ = c.snap.MergeTurn(sid, p)
			}
		}
	}
	c.currentRuns = runs
}

func childBlocks(blocks []views.Block, r subrunView) []views.Block {
	// A child stream belongs in its own panel, never the parent's answer.
	for i := range blocks {
		b := &blocks[i]
		if b.Kind != views.KindSubagent {
			continue
		}
		b.Trace = r.Trace
		if b.Model == "" {
			b.Model = r.Model
		}
		return blocks[i : i+1]
	}
	return nil
}

func eventText(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	return string(raw)
}

func (r *subrunView) traceEvents() {
	log := &views.WorkerLog{}
	var tools strings.Builder
	calls := map[string]int{}
	count := 0
	flush := func() {
		if tools.Len() == 0 {
			return
		}
		log.Parts = append(log.Parts, views.WorkerPart{Kind: "tools", Count: count, Text: strings.TrimSpace(tools.String())})
		tools.Reset()
		count = 0
	}
	for index, e := range r.Events {
		switch e.Type {
		case "start", "usage_sample":
			if e.Model != "" {
				r.Model = e.Model
			}
		case "tool_start":
			count++
			calls[e.Call] = count
			fmt.Fprintf(&tools, "%d. %s\n%s\n", count, e.Tool, eventText(e.Args))
		case "tool_end":
			status := "成功"
			if err := eventText(e.Error); err != "" && err != "false" {
				status = "失败"
				if err != "true" {
					status += " · " + err
				}
			}
			if i := calls[e.Call]; i > 0 && i != count {
				fmt.Fprintf(&tools, "第 %d 步 · ", i)
			}
			fmt.Fprintf(&tools, "%s · %d ms\n%s\n\n", status, e.MS, eventText(e.Result))
		case "text_segment", "thinking", "mission_progress", "truncated":
			flush()
			text := e.Text
			if text == "" {
				text = e.Note
			}
			if text != "" {
				log.Parts = append(log.Parts, views.WorkerPart{Kind: e.Type, Text: text, Partial: e.Partial && index == len(r.Events)-1 && r.Status == "running"})
			}
		}
	}
	flush()
	r.Trace = log
}
