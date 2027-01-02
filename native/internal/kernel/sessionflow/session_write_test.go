package sessionflow

import (
	"context"
	"testing"
	"time"
)

// A slow journal write of one session must not block other sessions, and a
// concurrent mutation of the same session waits for it instead of losing it.
func TestSessionWriteOutsideGlobalLock(t *testing.T) {
	gw := mockChat(t)
	defer gw.Close()
	v, e := Open(context.Background(), t.TempDir(), gw.URL, nil)
	if e != nil {
		t.Fatal(e)
	}
	defer v.Close()
	for _, sid := range []string{"sess-a", "sess-b"} {
		v.mu.Lock()
		r := record{ID: sid, Protocol: v.protocol, Title: sid, Files: map[string]file{}, Actions: map[string]bool{}, Turns: map[string]string{"turn-" + sid: "running"}, Active: "turn-" + sid}
		if e := v.save(r); e != nil {
			t.Fatal(e)
		}
		v.mu.Unlock()
	}
	entered, release := make(chan struct{}), make(chan struct{})
	beforeSessionWrite = func(sid string) {
		if sid == "sess-a" {
			close(entered)
			<-release
		}
	}
	defer func() { beforeSessionWrite = nil }()
	aDone := make(chan error, 1)
	go func() {
		aDone <- journal{srv: v, sid: "sess-a", tid: "turn-sess-a"}.Append(context.Background(), "turn-sess-a", []M{{"role": "tool", "toolCallId": "x", "content": "a"}})
	}()
	<-entered
	// Other session: read and journal write both complete while A is on disk.
	done := make(chan error, 1)
	go func() {
		wire(t, v, "GET", "/api/sessions/sess-b", nil, 200)
		done <- journal{srv: v, sid: "sess-b", tid: "turn-sess-b"}.Append(context.Background(), "turn-sess-b", []M{{"role": "tool", "toolCallId": "y", "content": "b"}})
	}()
	select {
	case e := <-done:
		if e != nil {
			t.Fatal(e)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("session B blocked behind session A's write")
	}
	// Same session: a second journal write waits for the first.
	sameDone := make(chan error, 1)
	go func() {
		sameDone <- journal{srv: v, sid: "sess-a", tid: "turn-sess-a"}.Append(context.Background(), "turn-sess-a", []M{{"role": "tool", "toolCallId": "z", "content": "a2"}})
	}()
	select {
	case <-sameDone:
		t.Fatal("same-session write did not wait")
	case <-time.After(100 * time.Millisecond):
	}
	beforeSessionWrite = nil
	close(release)
	if e := <-aDone; e != nil {
		t.Fatal(e)
	}
	if e := <-sameDone; e != nil {
		t.Fatal(e)
	}
	v.mu.Lock()
	h := v.records["sess-a"].History
	v.mu.Unlock()
	if len(h) != 2 || h[0]["toolCallId"] != "x" || h[1]["toolCallId"] != "z" {
		t.Fatal("lost or reordered update", h)
	}
	saved, e := v.db.LoadPilotSessions()
	if e != nil || len(saved["sess-a"]) == 0 {
		t.Fatal(e)
	}
}
