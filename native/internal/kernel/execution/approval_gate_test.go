package execution

import (
	"context"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

// While a foreground call waits for a human, the session's other calls keep
// running; once approved, the call re-checks replay state under the gate.
func TestApprovalWaitDoesNotHoldGate(t *testing.T) {
	dir := t.TempDir()
	if e := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("hi"), 0600); e != nil {
		t.Fatal(e)
	}
	var runs atomic.Int32
	waiting, release := make(chan struct{}, 2), make(chan struct{})
	fg := map[string]Foreground{"fg": {Description: "probe", Parameters: M{"type": "object"}, Validate: func(M) error { return nil },
		Run: func(context.Context, Request) (string, error) { runs.Add(1); return "ran", nil }}}
	x := setup(t, Config{Root: dir, Allowed: []string{"fg", "read", "write"}, Authorize: permit, Foreground: fg,
		Approve: func(_ context.Context, r Request) (Decision, error) {
			waiting <- struct{}{}
			<-release
			return Decision{SessionID: r.SessionID, CallID: r.CallID, Nonce: r.Nonce, Allow: true}, nil
		}})
	ctx := context.Background()
	first, second := make(chan M, 1), make(chan M, 1)
	go func() { first <- x.Execute(ctx, call("dup", "fg", M{})) }()
	<-waiting
	go func() { second <- x.Execute(ctx, call("dup", "fg", M{})) }()
	<-waiting // both are waiting for a human at the same time
	done := make(chan M, 2)
	go func() {
		done <- x.Execute(ctx, call("r", "read", M{"path": "a.txt"}))
		done <- x.Execute(ctx, call("w", "write", M{"path": "b.txt", "content": "x"}))
	}()
	for i := 0; i < 2; i++ {
		select {
		case r := <-done:
			if r["isError"] == true {
				t.Fatal(r)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("call blocked behind a pending approval")
		}
	}
	close(release)
	a, b := <-first, <-second
	okCount := 0
	for _, r := range []M{a, b} {
		if r["isError"] != true {
			okCount++
		} else if kind(r) != "loop" {
			t.Fatal("duplicate refused for the wrong reason", r)
		}
	}
	if okCount != 1 || runs.Load() != 1 {
		t.Fatal("same call ID ran twice after concurrent approvals", a, b, runs.Load())
	}
}
