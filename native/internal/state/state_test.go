package state

import (
	"encoding/json"
	"testing"
)

func ev(id, topic, payload string) Event {
	return Event{ID: id, Topic: topic, Payload: json.RawMessage(payload)}
}

func TestApplySessionsListAndUpdatedEvent(t *testing.T) {
	var snap Snapshot
	snap = snap.ApplySessions([]SessionSummary{
		{SessionID: "s1", Title: "一", UpdatedAt: "2024-01-01"},
		{SessionID: "s2", Title: "二", UpdatedAt: "2024-01-03"},
	}, "p1")
	if len(snap.Sessions) != 2 || snap.Sessions[0].SessionID != "s2" || snap.NoCurrentProject != "p1" {
		t.Fatalf("sessions: %+v", snap.Sessions)
	}
	next := snap.Apply(ev("1", "session.s1.updated", `{"session_id":"s1","title":"改","updated_at":"2024-01-05"}`), nil)
	if len(next.Sessions) != 2 {
		t.Fatalf("upsert duplicated the session: %+v", next.Sessions)
	}
	if next.Sessions[0].SessionID != "s1" || next.Sessions[0].Title != "改" {
		t.Fatalf("updated event not merged: %+v", next.Sessions)
	}
	// The receiver must never change.
	if snap.Sessions[0].SessionID != "s2" || snap.Sessions[0].Title != "二" || snap.Sessions[1].Title != "一" {
		t.Fatalf("receiver mutated: %+v", snap.Sessions)
	}
	// deleted removes it and clears the current session.
	cur := next
	cur.CurrentSessionID = "s1"
	cur.Messages = []Message{{Seq: 1}}
	after := cur.Apply(ev("2", "session.s1.deleted", `{}`), nil)
	if len(after.Sessions) != 1 || after.CurrentSessionID != "" || len(after.Messages) != 0 {
		t.Fatalf("delete: %+v", after)
	}
}

func TestLiveDeltaMergePerTurnAndRun(t *testing.T) {
	var snap Snapshot
	snap.CurrentSessionID = "s1"

	snap = snap.Apply(ev("", "session.s1.turn_event", `{"type":"stream","kind":"text","delta":"你","turn_id":"t1"}`), nil)
	snap = snap.Apply(ev("", "session.s1.turn_event", `{"type":"stream","kind":"text","delta":"好","turn_id":"t1"}`), nil)
	// A subagent run keeps its own buffer.
	snap = snap.Apply(ev("", "session.s1.turn_event", `{"type":"stream","kind":"text","delta":"子","turn_id":"t1","run_id":"r1"}`), nil)
	// Thinking is separate from text.
	snap = snap.Apply(ev("", "session.s1.turn_event", `{"type":"stream","kind":"thinking","delta":"想","turn_id":"t1"}`), nil)

	live := snap.LiveFor("s1")
	if len(live) != 2 {
		t.Fatalf("want 2 streams (main + run), got %d: %+v", len(live), live)
	}
	if live[0].Key.RunID != "" || live[0].Text != "你好" || live[0].Thinking != "想" {
		t.Fatalf("main stream: %+v", live[0])
	}
	if live[1].Key.RunID != "r1" || live[1].Text != "子" {
		t.Fatalf("run stream: %+v", live[1])
	}

	// text_segment seals the buffer.
	snap = snap.Apply(ev("", "session.s1.turn_event", `{"type":"text_segment","text":"完整段","turn_id":"t1"}`), nil)
	live = snap.LiveFor("s1")
	if live[0].Text != "" || len(live[0].Sealed) != 1 || live[0].Sealed[0] != "完整段" {
		t.Fatalf("text_segment did not seal: %+v", live[0])
	}
	if len(live[0].Timeline) != 1 || live[0].Timeline[0].Type != "text" || live[0].Timeline[0].Text != "完整段" {
		t.Fatalf("sealed text not in timeline: %+v", live[0].Timeline)
	}
	// A new delta after the seal starts a new buffer.
	snap = snap.Apply(ev("", "session.s1.turn_event", `{"type":"stream","kind":"text","delta":"新","turn_id":"t1"}`), nil)
	if got := snap.LiveFor("s1")[0]; got.Text != "新" || len(got.Sealed) != 1 {
		t.Fatalf("post-seal delta: %+v", got)
	}
}

func TestToolsPairByToolCallID(t *testing.T) {
	var snap Snapshot
	snap.CurrentSessionID = "s1"
	snap = snap.Apply(ev("", "session.s1.turn_event", `{"type":"tool_start","tool":"read_file","toolCallId":"c1","args":{"path":"a"},"turn_id":"t1"}`), nil)
	snap = snap.Apply(ev("", "session.s1.turn_event", `{"type":"tool_start","tool":"grep","toolCallId":"c2","args":{},"turn_id":"t2"}`), nil)
	// tool_end pairs by id, not by order.
	snap = snap.Apply(ev("", "session.s1.turn_event", `{"type":"tool_end","toolCallId":"c1","error":null,"ms":12,"turn_id":"t1"}`), nil)

	var first TimelineItem
	for _, live := range snap.LiveFor("s1") {
		if live.Key.TurnID != "t1" {
			continue
		}
		first = live.Timeline[0]
	}
	if !first.Done || first.OK == nil || !*first.OK || first.MS != 12 {
		t.Fatalf("tool not paired: %+v", first)
	}
	for _, live := range snap.LiveFor("s1") {
		if live.Key.TurnID == "t2" && live.Timeline[0].Done {
			t.Fatalf("wrong tool paired: %+v", live.Timeline[0])
		}
	}
	// An error result marks the tool as failed.
	snap = snap.Apply(ev("", "session.s1.turn_event", `{"type":"tool_end","toolCallId":"c2","error":"boom","ms":3,"turn_id":"t2"}`), nil)
	for _, live := range snap.LiveFor("s1") {
		if live.Key.TurnID == "t2" {
			item := live.Timeline[0]
			if !item.Done || item.OK == nil || *item.OK {
				t.Fatalf("failed tool not marked: %+v", item)
			}
		}
	}
	// subagent cards pair by run id.
	snap = snap.Apply(ev("", "session.s1.turn_event", `{"type":"subagent_started","tool_call_id":"c9","run_id":"r1","agent":"researcher","task":"调研","turn_id":"t3"}`), nil)
	snap = snap.Apply(ev("", "session.s1.turn_event", `{"type":"subagent_finished","run_id":"r1","turn_id":"t3"}`), nil)
	for _, live := range snap.LiveFor("s1") {
		if live.Key.TurnID == "t3" {
			item := live.Timeline[0]
			if item.Type != "subagent" || item.Name != "researcher" || !item.Done {
				t.Fatalf("subagent card: %+v", item)
			}
		}
	}
}

func TestFinalMessageReplacesLivePlaceholder(t *testing.T) {
	var snap Snapshot
	snap.CurrentSessionID = "s1"
	snap = snap.Apply(ev("1", "session.s1.turn_started", `{"turn_id":"t1"}`), nil)
	snap = snap.Apply(ev("", "session.s1.turn_event", `{"type":"stream","kind":"text","delta":"实时","turn_id":"t1"}`), nil)
	if len(snap.LiveFor("s1")) != 1 || len(snap.Messages) != 0 {
		t.Fatalf("live placeholder missing: %+v", snap.Live)
	}

	msg := `{"message":{"seq":7,"speaker":"assistant","kind":"assistant","content":"最终","ts":"2024-01-01T00:00:00Z","meta":{"turn_id":"t1"}}}`
	snap = snap.Apply(ev("2", "session.s1.message", msg), nil)
	if len(snap.LiveFor("s1")) != 0 {
		t.Fatalf("live placeholder not dropped: %+v", snap.Live)
	}
	if len(snap.Messages) != 1 || snap.Messages[0].Content != "最终" || snap.Messages[0].TurnID != "t1" {
		t.Fatalf("messages: %+v", snap.Messages)
	}
	// Replaying the same message (same seq) must not duplicate it.
	snap = snap.Apply(ev("3", "session.s1.message", msg), nil)
	if len(snap.Messages) != 1 {
		t.Fatalf("final message appended twice: %+v", snap.Messages)
	}
}

func TestLateDeltasAfterTurnEndAreIgnored(t *testing.T) {
	var snap Snapshot
	snap.CurrentSessionID = "s1"
	snap = snap.Apply(ev("1", "session.s1.turn_started", `{"turn_id":"t1"}`), nil)
	snap = snap.Apply(ev("", "session.s1.turn_event", `{"type":"stream","kind":"text","delta":"a","turn_id":"t1"}`), nil)
	snap = snap.Apply(ev("2", "session.s1.turn_completed", `{"turn_id":"t1","state":"ready"}`), nil)
	if len(snap.LiveFor("s1")) != 0 {
		t.Fatalf("live kept after turn_completed: %+v", snap.Live)
	}
	snap = snap.Apply(ev("", "session.s1.turn_event", `{"type":"stream","kind":"text","delta":"迟到","turn_id":"t1"}`), nil)
	if len(snap.LiveFor("s1")) != 0 {
		t.Fatalf("late delta was applied: %+v", snap.Live)
	}
	if snap.ActiveTurns["s1"] != "" {
		t.Fatalf("active turn not cleared: %+v", snap.ActiveTurns)
	}
	// state_changed to a terminal state also ends the turn.
	snap = snap.Apply(ev("3", "session.s1.turn_started", `{"turn_id":"t2"}`), nil)
	snap = snap.Apply(ev("", "session.s1.turn_event", `{"type":"stream","kind":"text","delta":"b","turn_id":"t2"}`), nil)
	snap = snap.Apply(ev("4", "session.s1.state_changed", `{"state":"interrupted","turn_id":"t2"}`), nil)
	snap = snap.Apply(ev("", "session.s1.turn_event", `{"type":"stream","kind":"text","delta":"迟到2","turn_id":"t2"}`), nil)
	if len(snap.LiveFor("s1")) != 0 {
		t.Fatalf("late delta after terminal state applied: %+v", snap.Live)
	}
}

func TestDedupeDropsReplayedPersistentEvents(t *testing.T) {
	d := NewDedupe(16)
	var snap Snapshot
	snap.CurrentSessionID = "s1"

	apply := func(id, topic, payload string) {
		snap = snap.Apply(ev(id, topic, payload), d)
	}
	apply("10", "session.s1.message", `{"message":{"seq":1,"speaker":"user","content":"一"}}`)
	apply("10", "session.s1.message", `{"message":{"seq":1,"speaker":"user","content":"一"}}`)
	if len(snap.Messages) != 1 {
		t.Fatalf("duplicate id applied: %+v", snap.Messages)
	}
	// Replay of an older cursor value is dropped as well.
	apply("9", "session.s1.message", `{"message":{"seq":2,"speaker":"user","content":"旧"}}`)
	if len(snap.Messages) != 1 {
		t.Fatalf("older cursor applied: %+v", snap.Messages)
	}
	apply("11", "session.s1.message", `{"message":{"seq":3,"speaker":"user","content":"新"}}`)
	if len(snap.Messages) != 2 || snap.Messages[1].Content != "新" {
		t.Fatalf("newer cursor dropped: %+v", snap.Messages)
	}
	// Ephemeral frames have no id and are never deduplicated.
	snap = snap.Apply(ev("", "session.s1.turn_event", `{"type":"stream","kind":"text","delta":"x","turn_id":"t1"}`), d)
	snap = snap.Apply(ev("", "session.s1.turn_event", `{"type":"stream","kind":"text","delta":"x","turn_id":"t1"}`), d)
	if got := snap.LiveFor("s1")[0].Text; got != "xx" {
		t.Fatalf("ephemeral deltas were deduplicated: %q", got)
	}
	// Non-numeric ids use the bounded window.
	d2 := NewDedupe(2)
	if !d2.Accept("a") || !d2.Accept("b") || !d2.Accept("c") {
		t.Fatal("fresh ids rejected")
	}
	if !d2.Accept("a") {
		t.Fatal("evicted id must be accepted again")
	}
}

func TestGenerationAndEventMarkDiscardStaleResponses(t *testing.T) {
	var gen Generation
	var snap Snapshot
	snap.CurrentSessionID = "s1"

	first := snap.LoadToken(&gen) // epoch 1, mark 0
	snap = snap.Apply(ev("1", "session.s1.updated", `{"session_id":"s1","title":"新"}`), nil)
	if snap.Mark != 1 {
		t.Fatalf("persistent event did not advance the mark: %d", snap.Mark)
	}
	// The in-flight snapshot predates that event and must be discarded.
	next, ok := snap.ApplyCurrentSnapshot(SessionSnapshot{
		SessionID: "s1",
		Summary:   SessionSummary{SessionID: "s1", Title: "旧"},
		Messages:  []Message{{Seq: 1, Content: "旧"}},
	}, first, &gen)
	if ok {
		t.Fatal("stale snapshot was applied over a newer event")
	}
	if next.Sessions[0].Title != "新" || len(next.Messages) != 0 {
		t.Fatalf("rejected snapshot leaked into the state: %+v", next.Sessions)
	}

	// A second epoch makes the first epoch stale even without new events.
	tok2 := snap.LoadToken(&gen)
	next, ok = snap.ApplyCurrentSnapshot(SessionSnapshot{
		SessionID: "s1",
		Summary:   SessionSummary{SessionID: "s1", Title: "最新"},
		Messages:  []Message{{Seq: 2, Content: "最新"}},
	}, tok2, &gen)
	if !ok {
		t.Fatal("fresh snapshot rejected")
	}
	if next.CurrentSessionID != "s1" || len(next.Messages) != 1 || next.Messages[0].Content != "最新" {
		t.Fatalf("snapshot not applied: %+v", next)
	}
	// An older epoch arriving later is dropped by the generation guard.
	gen.Next()
	_, ok = next.ApplyCurrentSnapshot(SessionSnapshot{
		SessionID: "s1", Summary: SessionSummary{SessionID: "s1", Title: "过期"},
	}, tok2, &gen)
	if ok {
		t.Fatal("stale generation applied")
	}
	if !gen.Stale(tok2.Gen) || gen.Stale(gen.Current()) {
		t.Fatalf("generation semantics broken: current=%d", gen.Current())
	}
}

func TestApprovalsAndUnknownTopics(t *testing.T) {
	var snap Snapshot
	snap = snap.ApplyApprovals([]Approval{{ID: "a1", Tool: "shell", SessionID: "s1"}})
	if snap.PendingApprovalCount() != 1 {
		t.Fatalf("approvals: %+v", snap.PendingApprovals)
	}
	snap = snap.Apply(ev("1", "session.s1.approval_requested", `{"id":"a2","tool":"write","reason":"写文件"}`), nil)
	if snap.PendingApprovalCount() != 2 {
		t.Fatalf("approval_requested: %+v", snap.PendingApprovals)
	}
	snap = snap.Apply(ev("2", "session.s1.approval_resolved", `{"requestId":"a1","outcome":"allow"}`), nil)
	if snap.PendingApprovalCount() != 1 || snap.PendingApprovals[0].ID != "a2" {
		t.Fatalf("approval_resolved: %+v", snap.PendingApprovals)
	}
	// harness.* topics and unknown kinds leave the snapshot untouched.
	before := snap
	snap = snap.Apply(ev("3", "harness.main.request_usage", `{"tokens":10}`), nil)
	snap = snap.Apply(ev("4", "session.s1.unknown_kind", `{}`), nil)
	if len(snap.Messages) != len(before.Messages) || snap.PendingApprovalCount() != before.PendingApprovalCount() {
		t.Fatal("unknown topics changed the snapshot")
	}
}

func TestSnapshotIsImmutableAcrossApplies(t *testing.T) {
	base := Snapshot{
		CurrentSessionID: "s1",
		Sessions:         []SessionSummary{{SessionID: "s1", Title: "原始"}},
		Messages:         []Message{{Seq: 1, Content: "原始", Timeline: []TimelineItem{{Type: "text", Text: "原始"}}}},
		PendingApprovals: []Approval{{ID: "a1"}},
	}
	snapshotCopy := base.Sessions[0]
	msgCopy := base.Messages[0]

	next := base.Apply(ev("1", "session.s1.turn_event", `{"type":"stream","kind":"text","delta":"x","turn_id":"t1"}`), nil)
	next = next.Apply(ev("2", "session.s1.updated", `{"session_id":"s1","title":"改"}`), nil)
	next = next.Apply(ev("3", "session.s1.message", `{"message":{"seq":2,"content":"新"}}`), nil)
	next = next.Apply(ev("4", "session.s1.approval_requested", `{"id":"a2"}`), nil)

	if base.Sessions[0].Title != snapshotCopy.Title || base.Sessions[0].SessionID != snapshotCopy.SessionID {
		t.Fatalf("base session mutated: %+v", base.Sessions[0])
	}
	if base.Messages[0].Content != msgCopy.Content || len(base.Messages[0].Timeline) != 1 || base.Messages[0].Timeline[0].Text != "原始" {
		t.Fatalf("base message mutated: %+v", base.Messages[0])
	}
	if len(base.Live) != 0 || len(base.Messages) != 1 || len(base.PendingApprovals) != 1 {
		t.Fatalf("base snapshot mutated: %+v", base)
	}
	if len(next.Messages) != 2 || len(next.PendingApprovals) != 2 || len(next.Live) != 1 {
		t.Fatalf("new snapshot incomplete: %+v", next)
	}
}
