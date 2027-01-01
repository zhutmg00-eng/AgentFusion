package turn

import (
	"context"
	"testing"
)

type blockingEnd struct {
	*testJournal
	entered, release chan struct{}
}

func (b blockingEnd) End(ctx context.Context, id string, r Result) error {
	close(b.entered)
	<-b.release
	return b.testJournal.End(ctx, id, r)
}

// Once the turn has decided to finish, Steer is refused instead of being
// accepted (202) and silently dropped.
func TestSteerRefusedAfterCompletionDecision(t *testing.T) {
	j := blockingEnd{&testJournal{}, make(chan struct{}), make(chan struct{})}
	rr := &Runner{Store: j, Stream: func(_ context.Context, _ Object, send func(Object) error) error {
		return send(finished("done", "stop"))
	}}
	out := make(chan Result, 1)
	go func() { res, _ := rr.Run(context.Background(), "t", "q", nil); out <- res }()
	<-j.entered
	if rr.Steer("too late") {
		t.Fatal("steer accepted after the turn closed its window")
	}
	close(j.release)
	if res := <-out; res.Status != "completed" || len(res.UnconsumedSteer) != 0 {
		t.Fatal(res)
	}
}

// A steer accepted while the turn ran but never delivered (the turn failed
// first) is returned in the result, not lost.
func TestUnconsumedSteerReturned(t *testing.T) {
	j := &testJournal{}
	var rr *Runner
	rr = &Runner{Store: j, RetryDelay: -1, Stream: func(_ context.Context, _ Object, send func(Object) error) error {
		if !rr.Steer("please also check X") {
			t.Error("steer refused while running")
		}
		return send(Object{"type": "error", "message": "boom", "retryable": false})
	}}
	res, e := rr.Run(context.Background(), "t", "q", nil)
	if e != nil || res.Status != "error" || len(res.UnconsumedSteer) != 1 || res.UnconsumedSteer[0] != "please also check X" {
		t.Fatal(res, e)
	}
	if rr.Steer("after end") {
		t.Fatal("steer accepted with no turn")
	}
}
