package app

import (
	"encoding/json"
	"testing"
	"time"

	"agentfusion/native/internal/state"
	"agentfusion/native/internal/views"
)

func TestControllerParallelDispatch(t *testing.T) {
	c := &Controller{}
	for _, raw := range []string{
		`{"type":"tool_start","turn_id":"t","tool":"subagent","toolCallId":"p"}`,
		`{"type":"subagent_started","turn_id":"t","mode":"parallel","tool_call_id":"p","run_id":"one","agent":"worker","task":"写入"}`,
		`{"type":"subagent_started","turn_id":"t","mode":"parallel","tool_call_id":"p","run_id":"two","agent":"explore","task":"核对"}`,
		`{"type":"subagent_started","turn_id":"t","mode":"parallel","tool_call_id":"p","run_id":"two","agent":"explore","task":"核对"}`,
		`{"type":"subagent_activity","turn_id":"t","run_id":"one","event":{"type":"tool_start","tool":"write_file"}}`,
		`{"type":"subagent_finished","turn_id":"t","run_id":"two","status":"done","result":"完成核对","ms":2300}`,
	} {
		c.snap.Live, _ = c.snap.MergeLive("s", json.RawMessage(raw))
	}
	d, _, _ := c.viewDetailLocked("s")
	var subs []views.Block
	for _, b := range d.Blocks {
		if b.Kind == views.KindTool {
			t.Fatal("repeated wrapper")
		}
		if b.Kind == views.KindSubagent {
			subs = append(subs, b)
		}
	}
	if len(subs) != 2 || subs[0].ParallelID == "" || subs[0].ParallelID != subs[1].ParallelID || subs[0].Body != "write_file" || subs[1].Body != "完成核对" || subs[1].Elapsed != 2300*time.Millisecond || subs[1].Status != views.StatusDone || subs[1].ID == subs[0].ID {
		t.Fatalf("live %+v", subs)
	}
	runs := indexSubruns(json.RawMessage(`[{"run_id":"one","tool_call_id":"p","agent":"worker","status":"done"},{"run_id":"two","tool_call_id":"p","agent":"explore","status":"error","error":"失败"}]`))
	msg := state.Message{Seq: 2, Meta: json.RawMessage(`{"timeline":[{"type":"subagent_call","mode":"parallel","tool_call_id":"p","subrun_ids":["one","two"]}]}`)}
	bs := messageBlocksWithRuns(msg, runs)
	if len(bs) != 2 || bs[1].Status != views.StatusFailed || bs[0].ParallelID != bs[1].ParallelID || bs[0].ParallelID == "" {
		t.Fatalf("history %+v", bs)
	}
	msg.Meta = json.RawMessage(`{"timeline":[{"type":"subagent_call","mode":"chain","tool_call_id":"p","subrun_ids":["one","two"]}]}`)
	if bs := messageBlocksWithRuns(msg, runs); len(bs) != 2 || bs[0].ParallelID != "" || bs[1].ParallelID != "" || bs[1].RunID != "two" {
		t.Fatal("chained dispatch grouped")
	}
}

func TestParallelReplayOrder(t *testing.T) {
	child := views.Block{Kind: views.KindSubagent, ID: "one", ParallelID: "p"}
	parent := views.Block{Kind: views.KindTool, ID: "p"}
	other := views.Block{Kind: views.KindText, ID: "text"}
	for _, blocks := range [][]views.Block{{child, other, parent}, {parent, child, other, parent}, {child, other}} {
		got := withoutParallelParents(blocks)
		if len(got) != 2 || got[0].ID != child.ID || got[1].ID != other.ID {
			t.Errorf("replayed %+v", got)
		}
	}
}
