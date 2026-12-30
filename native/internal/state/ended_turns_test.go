package state

import (
	"strconv"
	"strings"
	"testing"
)

func endedCount(s Snapshot, sid string) int {
	n := 0
	for key := range s.EndedTurns {
		if strings.HasPrefix(key, sid+"\x00") {
			n++
		}
	}
	return n
}

// EndedTurns 只保留每个会话最近 maxEndedTurnsPerSession 个已结束 turn：
// 更早的键被逐出（迟到的极旧增量重新放行），最近窗口内仍被拦截，
// 同 ID 复活（turn_started）不受影响，会话之间互不挤占。
func TestEndedTurnsStayBoundedPerSession(t *testing.T) {
	var snap Snapshot
	snap.CurrentSessionID = "s1"
	endTurn := func(sid, tid string, i int) {
		n := strconv.Itoa(i)
		snap = snap.Apply(ev(sid+"s"+n, "session."+sid+".turn_started", `{"turn_id":"`+tid+`"}`), nil)
		snap = snap.Apply(ev(sid+"c"+n, "session."+sid+".turn_completed", `{"turn_id":"`+tid+`"}`), nil)
	}

	for i := 0; i < 80; i++ {
		endTurn("s1", "t"+strconv.Itoa(i), i)
	}
	if got := endedCount(snap, "s1"); got != 64 {
		t.Fatalf("s1 ended keys = %d, want %d", got, 64)
	}
	// 最早被逐出：t0 的迟到增量重新放行；最近的 t79 仍被拦截。
	if _, idx := snap.MergeLive("s1", []byte(`{"turn_id":"t0","type":"stream","delta":"晚"}`)); idx < 0 {
		t.Fatal("被逐出的旧 turn 迟到增量仍被拦截")
	}
	snap = snap.Apply(ev("z1", "session.s1.turn_started", `{"turn_id":"t0"}`), nil) // 复活 t0 会清键
	snap = snap.Apply(ev("z2", "session.s1.turn_completed", `{"turn_id":"t0"}`), nil)
	if _, idx := snap.MergeLive("s1", []byte(`{"turn_id":"t79","type":"stream","delta":"晚"}`)); idx >= 0 {
		t.Fatal("最近窗口内的迟到增量未被拦截")
	}

	// 另一个会话的结束不会挤占 s1 的窗口。
	for i := 0; i < 80; i++ {
		endTurn("s2", "u"+strconv.Itoa(i), 100+i)
	}
	if got := endedCount(snap, "s1"); got != 64 {
		t.Fatalf("s2 结束后 s1 ended keys = %d, want 64", got)
	}
	if got := endedCount(snap, "s2"); got != 64 {
		t.Fatalf("s2 ended keys = %d, want 64", got)
	}

	// 复活：窗口内的 turn_started 删除同键，之后再结束回到窗口内。
	snap = snap.Apply(ev("r1", "session.s2.turn_started", `{"turn_id":"u79"}`), nil)
	if got := endedCount(snap, "s2"); got != 63 {
		t.Fatalf("复活后 s2 ended keys = %d, want 63", got)
	}
	if _, idx := snap.MergeLive("s2", []byte(`{"turn_id":"u79","type":"stream","delta":"活"}`)); idx < 0 {
		t.Fatal("复活后的增量被拦截")
	}

	// 会话删除清掉它的全部结束键与顺序表。
	snap = snap.Apply(ev("del", "session.s2.deleted", `{}`), nil)
	if got := endedCount(snap, "s2"); got != 0 {
		t.Fatalf("删除后 s2 ended keys = %d, want 0", got)
	}
	if _, ok := snap.endedOrder["s2"]; ok {
		t.Fatal("删除后 s2 顺序表仍在")
	}
}

// 有界化不得破坏快照不可变性：对旧快照继续应用事件不会改动它的
// EndedTurns / endedOrder。
func TestEndedTurnsImmutableAcrossApplies(t *testing.T) {
	var snap Snapshot
	snap.CurrentSessionID = "s1"
	for i := 0; i < 70; i++ {
		n := strconv.Itoa(i)
		snap = snap.Apply(ev("a"+n, "session.s1.turn_started", `{"turn_id":"t`+n+`"}`), nil)
		snap = snap.Apply(ev("b"+n, "session.s1.turn_completed", `{"turn_id":"t`+n+`"}`), nil)
	}
	frozen := endedCount(snap, "s1")
	keys := len(snap.EndedTurns)

	next := snap.Apply(ev("more", "session.s1.turn_started", `{"turn_id":"t99"}`), nil)
	next = next.Apply(ev("more2", "session.s1.turn_completed", `{"turn_id":"t99"}`), nil)
	if got := endedCount(next, "s1"); got != 64 {
		t.Fatalf("next ended keys = %d, want 64", got)
	}
	if endedCount(snap, "s1") != frozen || len(snap.EndedTurns) != keys {
		t.Fatalf("旧快照被改动: %d/%d -> %d/%d", frozen, keys, endedCount(snap, "s1"), len(snap.EndedTurns))
	}
}
