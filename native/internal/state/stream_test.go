package state

import "testing"

func TestBackgroundMessageDoesNotReplaceSelectedHistory(t *testing.T) {
	base := Snapshot{
		CurrentSessionID: "a", Messages: []Message{{Seq: 1, Content: "当前"}},
		Live: []LiveTurn{{Key: StreamKey{SessionID: "b", TurnID: "t"}}},
	}
	next := base.Apply(ev("12", "session.b.message", `{"message":{"seq":1,"content":"后台","meta":{"turn_id":"t"}}}`), nil)
	if len(next.Messages) != 1 || next.Messages[0].Content != "当前" || len(next.Live) != 0 || next.Mark != 0 {
		t.Fatalf("background message leaked: %+v", next)
	}
}

func TestBusySnapshotPreservesActiveLiveOnly(t *testing.T) {
	base := Snapshot{CurrentSessionID: "a", Live: []LiveTurn{
		{Key: StreamKey{SessionID: "a", TurnID: "t"}, Text: "仍在输出"},
		{Key: StreamKey{SessionID: "a", TurnID: "t", RunID: "r"}, Text: "子代理"},
		{Key: StreamKey{SessionID: "a", TurnID: "old"}},
		{Key: StreamKey{SessionID: "b", TurnID: "s"}},
	}}
	snap := SessionSnapshot{SessionID: "a", Summary: SessionSummary{SessionID: "a", ActiveTurnID: "t", Busy: true}}
	next, ok := base.ApplyCurrentSnapshot(snap, LoadToken{}, nil)
	if !ok || len(next.Live) != 3 || next.Live[0].Text != "仍在输出" || next.Live[1].Text != "子代理" || len(base.Live) != 4 {
		t.Fatalf("lost or stale deltas: %+v", next.Live)
	}
	snap.Summary.Busy = false
	done, _ := next.ApplyCurrentSnapshot(snap, LoadToken{}, nil)
	if len(done.Live) != 1 || done.Live[0].Key.SessionID != "b" {
		t.Fatalf("stale live after completion: %+v", done.Live)
	}
}

func TestMergeLiveIsolatedAndLateFrames(t *testing.T) {
	s := Snapshot{CurrentSessionID: "a"}
	s = s.Apply(ev("", "session.a.turn_event", `{"turn_id":"t","type":"tool_start","toolCallId":"tool"}`), nil)
	live, idx := s.MergeLive("a", []byte(`{"turn_id":"t","type":"tool_end","toolCallId":"tool","error":false}`))
	if idx != 0 || s.Live[0].Timeline[0].Done || !live[0].Timeline[0].Done || !*live[0].Timeline[0].OK {
		t.Fatal("failed to isolate tool update")
	}
	s = s.Apply(ev("1", "session.a.turn_completed", `{"turn_id":"t"}`), nil)
	for _, raw := range []string{`{"turn_id":"t","type":"stream","delta":"late"}`, `{"type":"unknown"}`, `{`} {
		if got, i := s.MergeLive("a", []byte(raw)); i != -1 || len(got) != 0 {
			t.Fatalf("unexpected live update: %+v", got)
		}
	}
}
