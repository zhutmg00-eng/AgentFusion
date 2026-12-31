package app

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"agentfusion/native/internal/client"
	"agentfusion/native/internal/state"
	"agentfusion/native/internal/views"
)

func TestTurnProgressAndSteering(t *testing.T) {
	f := newFake(t)
	c := newController(t, f, &fakeLauncher{})
	c.Start()
	waitFor(t, "workbench", func() bool { return c.Phase() == PhaseWorkbench })
	m := c.Model()
	m.SelectSession("s1")
	c.Actions().OnSelectSession("s1")
	waitFor(t, "load", func() bool { return m.Current().Running() && m.Current().Usage.HasData })
	enter := func(p string) {
		c.handleEvent(client.Event{Data: `{"topic":"session.s1.turn_event","payload":` + p + "}"})
	}
	enter(`{"type":"usage_sample","turn_id":"turn-7","context":{"total_prompt_tokens":28374,"output_tokens":70,"context_window_tokens":1048576,"model":"live-model"}}`)
	if d := m.Current(); d.Usage.Used != 28374 || d.Model != "live-model" {
		t.Fatalf("usage %+v model %s", d.Usage, d.Model)
	}
	m.SetDraft("只看文档")
	c.Actions().OnSubmit("只看文档", "")
	waitFor(t, "steer", func() bool { return m.Draft.Peek() == "" })
	reqs := f.requestsWith("/steer", http.MethodPost)
	if len(reqs) != 1 || !strings.Contains(reqs[0].Body, `"turn_id":"turn-7"`) || len(f.requestsWith("/messages", http.MethodPost)) > 0 {
		t.Fatalf("wrong turn: %+v", reqs)
	}
	enter(`{"type":"steering","turn_id":"turn-7","text":"只看文档"}`)
	enter(`{"type":"steered","turn_id":"turn-7","text":"只看文档"}`)
	d := m.Current()
	if !slices.ContainsFunc(d.Blocks, func(b views.Block) bool {
		return b.User && strings.Contains(b.Body, "已送达主代理") && strings.Contains(b.Body, "只看文档")
	}) {
		t.Fatalf("missing steering status %+v", d.Blocks)
	}
	f.set(func(f *fake) { f.sendConflict = true })
	m.SetDraft("补充")
	c.Actions().OnSubmit("补充", "")
	waitFor(t, "conflict", func() bool { return m.SessionError.Peek() != "" })
	if m.Draft.Peek() != "补充" {
		t.Fatal("lost draft")
	}
	c.Actions().OnStop()
	waitFor(t, "stopping", func() bool { return m.Current().Stopping })
	c.handleEvent(client.Event{Data: `{"topic":"session.s1.turn_completed","payload":{"turn_id":"turn-7","state":"idle","aborted":true}}`})
	if m.Current().Stopping || strings.Contains(m.SessionNotice.Peek(), "收敛") {
		t.Fatal("stale stopping")
	}
}

func TestWorkerActivityAndStopSummary(t *testing.T) {
	c := &Controller{}
	raw := json.RawMessage(`[{"run_id":"a","agent":"worker","status":"running","task":"检查文档","turn_id":"t","model":"test","events":[{"type":"start","model":"test"},{"type":"tool_start","tool":"read","args":{"path":"README.md"},"toolCallId":"1"},{"type":"thinking_delta","text":"private"}]}]`)
	c.installRunsLocked("s", raw, "t")
	var p state.TurnEventPayload
	if err := json.Unmarshal([]byte(`{"type":"subagent_activity","turn_id":"t","run_id":"a","event":{"type":"tool_end","toolCallId":"1","tool":"read","result":"完成读取","ms":15,"error":false}}`), &p); err != nil {
		t.Fatal(err)
	}
	if !c.progressLocked("s", p) {
		t.Fatal("not updated")
	}
	c.installRunsLocked("s", raw, "t")
	d, _, _ := c.viewDetailLocked("s")
	if len(d.Blocks) != 1 || d.Blocks[0].Kind != views.KindSubagent {
		t.Fatalf("missing run %+v", d.Blocks)
	}
	trace := d.Blocks[0].Trace.Parts[0].Text
	if !strings.Contains(trace, "README.md") || !strings.Contains(trace, "完成读取") || !strings.Contains(trace, "15 ms") || strings.Contains(trace, "private") {
		t.Fatalf("trace %s", trace)
	}
	blocks := messageBlocksWithRuns(state.Message{Seq: 2, Meta: json.RawMessage(`{"timeline":[{"type":"subagent_call","subrun_ids":["a"]},{"type":"steering","text":"未处理"}],"aborted":true,"child_states":["aborted","done","running"]}`)}, c.currentRuns)
	if len(blocks) != 3 || blocks[0].Trace.Parts[0].Text != trace || !strings.Contains(blocks[1].Body, "未送达") || !strings.Contains(blocks[2].Body, "1 个子代理尚未确认停止") {
		t.Fatalf("summary %+v", blocks)
	}
}

func TestChildStreamsAreOrderedAndNotRepeated(t *testing.T) {
	c := &Controller{}
	for _, p := range []state.TurnEventPayload{
		{Type: "subagent_started", Agent: "worker"},
		{Type: "stream", Kind: "thinking", Delta: "先读"},
		{Type: "stream", Kind: "thinking", Delta: "文档"},
		{Type: "stream", Kind: "text", Delta: "正在"},
		{Type: "subagent_activity", Event: state.ChildEvent{Type: "text_segment", Text: "正在检查"}},
		{Type: "subagent_activity", Event: state.ChildEvent{Type: "tool_start", Tool: "read"}},
		{Type: "stream", Kind: "thinking", Delta: "继续核对"},
	} {
		p.RunID = "child"
		if !c.progressLocked("s", p) {
			t.Fatal(p.Type)
		}
	}
	parts := c.currentRuns["child"].Trace.Parts
	if len(parts) != 4 || parts[0].Text != "先读文档" || parts[0].Partial || parts[1].Text != "正在检查" || parts[2].Count != 1 || !parts[3].Partial {
		t.Fatalf("wrong parts %+v", parts)
	}
}
