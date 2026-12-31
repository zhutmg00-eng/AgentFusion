package app

import (
	"encoding/json"
	"strconv"
	"time"

	"agentfusion/native/internal/state"
	"agentfusion/native/internal/views"
)

// Only use an explicit parallel call and its referenced runs. A chain also has multiple runs.
type subrunView struct {
	ID      string             `json:"run_id"`
	Turn    string             `json:"turn_id"`
	Mode    string             `json:"mode"`
	Created string             `json:"created_at"`
	Events  []state.ChildEvent `json:"events"`
	Trace   *views.WorkerLog   `json:"-"`
	Call    string             `json:"tool_call_id"`
	Agent   string             `json:"agent"`
	Task    string             `json:"task"`
	Status  string             `json:"status"`
	Result  string             `json:"result"`
	Error   string             `json:"error"`
	Model   string             `json:"model"`
	MS      int                `json:"ms"`
}

func indexSubruns(raw json.RawMessage) map[string]subrunView {
	var rows []subrunView
	if len(raw) == 0 || json.Unmarshal(raw, &rows) != nil {
		return nil
	}
	out := make(map[string]subrunView, len(rows))
	for _, r := range rows {
		if r.ID != "" {
			r.traceEvents()
			out[r.ID] = r
		}
	}
	return out
}

func subrunStatus(status string, fallback views.BlockStatus) views.BlockStatus {
	switch status {
	case "done", "completed":
		return views.StatusDone
	case "aborted", "cancelled", "stopped", "skipped":
		return views.StatusStopped
	case "failed", "error":
		return views.StatusFailed
	case "running":
		return views.StatusStreaming
	}
	return fallback
}

func parallelHistory(base string, index int, e timelineEntry, runs map[string]subrunView) []views.Block {
	if len(e.SubrunIDs) == 0 {
		return nil
	}
	prefix := base + "parallel:" + strconv.Itoa(index)
	group := ""
	if e.Mode == "parallel" && len(e.SubrunIDs) > 1 {
		group = prefix
	}
	var out []views.Block
	seen := map[string]bool{}
	for _, id := range e.SubrunIDs {
		if seen[id] {
			continue
		}
		seen[id] = true
		r, ok := runs[id]
		if !ok || r.Agent == "" || r.Call != "" && r.Call != e.ToolCallID {
			return nil
		}
		body := r.Result
		if r.Error != "" {
			body = r.Error
		}
		status := subrunStatus(r.Status, views.StatusPending)
		out = append(out, views.Block{ID: prefix + "/" + id, Trace: r.Trace, Kind: views.KindSubagent, Title: r.Agent, Target: r.Task, Body: body, Model: r.Model, Elapsed: time.Duration(r.MS) * time.Millisecond, Status: status, ParallelID: group, RunID: id})
	}
	if len(out) < len(e.SubrunIDs) {
		return nil
	}
	return out
}

func liveCallID(t state.LiveTurn, id string) string {
	t.Key.RunID = ""
	return liveKey(t) + id
}

// A tool_start and its subagent_started events describe one dispatch. Keep its
// original position but display the child runs, not the wrapper a second time.
func withoutParallelParents(bs []views.Block) []views.Block {
	groups := map[string][]views.Block{}
	for _, b := range bs {
		if b.ParallelID != "" && b.Kind == views.KindSubagent {
			groups[b.ParallelID] = append(groups[b.ParallelID], b)
		}
	}
	if len(groups) == 0 {
		return bs
	}
	out := make([]views.Block, 0, len(bs))
	for _, b := range bs {
		// A reconnect may replay the parent after its children. Emit the
		// group once at the first matching event, in either arrival order.
		key := b.ParallelID
		if b.Kind == views.KindTool {
			key = b.ID
		}
		if members, ok := groups[key]; ok {
			out = append(out, members...)
			groups[key] = nil
			continue
		}
		out = append(out, b)
	}
	return out
}
