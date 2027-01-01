package execution

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func startAsk(t *testing.T, b *ApprovalBroker, ctx context.Context, s, turn, id string, count *atomic.Int32) (M, <-chan error) {
	t.Helper()
	entered := make(chan M, 1)
	done := make(chan error, 1)
	go func() {
		yes, e := b.AskNotify(ctx, s, turn, id, "browser_close", "never disclose this raw input", func(k string, m M) {
			if k == "approval_requested" {
				entered <- m
			}
		})
		if yes {
			count.Add(1)
		}
		done <- e
	}()
	select {
	case req := <-entered:
		return req, done
	case e := <-done:
		t.Fatal(e)
	case <-time.After(3 * time.Second):
		t.Fatal("not ready")
	}
	return nil, nil
}
func decide(t *testing.T, b *ApprovalBroker, id string, body M, intended int) M {
	t.Helper()
	code, data, ok := b.HTTP("POST", "/api/approvals/"+id, nil, body)
	if !ok || code != intended {
		t.Fatal(code, data)
	}
	return data.(M)
}
func TestDecisionReleasesExactlyOne(t *testing.T) {
	b := NewApprovalBroker(time.Minute)
	defer b.Close()
	var count atomic.Int32
	ctx := context.Background()
	x, dx := startAsk(t, b, ctx, "s", "t", "x", &count)
	y, dy := startAsk(t, b, ctx, "s", "t", "y", &count)
	a, c := x["id"].(string), y["id"].(string)
	if a == c || x["once_only"] != true {
		t.Fatal(x, y)
	}
	decide(t, b, a, M{"decision": "allow", "scope": "session"}, 409)
	decide(t, b, a, M{"decision": "allow", "by": "agent"}, 409)
	decide(t, b, a, M{"decision": "allow", "session_id": "other"}, 409)
	decide(t, b, a, M{"decision": "allow", "scope": "once", "by": "user"}, 200)
	<-dx
	decide(t, b, a, M{"decision": "allow"}, 409)
	_, list, _ := b.HTTP("GET", "/api/approvals", url.Values{"room_id": {"s"}}, nil)
	pending := list.(M)["approvals"].([]M)
	if count.Load() != 1 || len(pending) != 1 || pending[0]["id"] != c {
		t.Fatal(count.Load(), pending)
	}
	decide(t, b, c, M{"decision": "deny"}, 200)
	<-dy
	if count.Load() != 1 {
		t.Fatal("deny executed")
	}
	_, resp, _ := b.HTTP("GET", "/api/approvals/audit", nil, nil)
	aud := resp.(M)["audit"].([]M)
	js, _ := json.Marshal(aud)
	if len(aud) != 2 || strings.Contains(string(js), "raw input") || strings.Contains(string(js), "Args") {
		t.Fatal(aud)
	}
	if _, err := b.Ask(ctx, "s", "t", "x", "browser_close", ""); err == nil {
		t.Fatal("duplicate scoped call accepted")
	}
}
func TestAuditWriteFailureNeverReleasesAnAction(t *testing.T) {
	b := NewApprovalBroker(time.Minute)
	defer b.Close()
	e := b.AttachAudit(nil, func(M) error { return context.Canceled })
	if e != nil {
		t.Fatal(e)
	}
	var count atomic.Int32
	r, done := startAsk(t, b, context.Background(), "s", "t", "c", &count)
	decide(t, b, r["id"].(string), M{"decision": "allow", "scope": "once"}, 503)
	if e = <-done; e == nil || count.Load() != 0 {
		t.Fatal(e, count.Load())
	}
	if yes, e := b.Ask(context.Background(), "s", "t", "next", "browser_close", ""); yes || e == nil {
		t.Fatal("journal failure not closed")
	}
}
func TestCancelExpireCloseDenyLateDecisions(t *testing.T) {
	for _, action := range []string{"abort", "turn", "expire", "close"} {
		t.Run(action, func(t *testing.T) {
			ttl := time.Minute
			if action == "expire" {
				ttl = 100 * time.Millisecond
			}
			b := NewApprovalBroker(ttl)
			var count atomic.Int32
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			x, d := startAsk(t, b, ctx, "s", "t", "c", &count)
			switch action {
			case "abort":
				cancel()
			case "turn":
				b.CancelTurn("s", "t")
			case "close":
				b.Close()
			}
			select {
			case e := <-d:
				if e == nil {
					t.Fatal("expected cancelled result")
				}
			case <-time.After(time.Second):
				t.Fatal("approval still waiting")
			}
			decide(t, b, x["id"].(string), M{"decision": "allow"}, 409)
			if count.Load() != 0 {
				t.Fatal("late action")
			}
		})
	}
}

// Consumed once-only requests are forgotten after their TTL, so the in-memory
// table (capped at 4096) does not fill up and refuse every later approval.
func TestApprovalBrokerPrunesConsumed(t *testing.T) {
	b := NewApprovalBroker(15 * time.Millisecond)
	for i := 0; i < 5; i++ {
		if ok, _ := b.Ask(context.Background(), "s", "t", fmt.Sprintf("c%d", i), "browser_close", ""); ok {
			t.Fatal("approved without a decision")
		}
	}
	b.mu.Lock()
	n := len(b.rows)
	b.mu.Unlock()
	if n == 0 || n > 5 {
		t.Fatal("rows before prune", n) // later asks already prune older ones
	}
	time.Sleep(40 * time.Millisecond)
	code, body, _ := b.HTTP("GET", "/api/approvals/audit", url.Values{}, nil)
	b.mu.Lock()
	n, orderN := len(b.rows), len(b.order)
	b.mu.Unlock()
	if n != 0 || orderN != 0 {
		t.Fatal("consumed rows not pruned", n, orderN)
	}
	if code != 200 || len(body.(M)["audit"].([]M)) != 5 {
		t.Fatal("audit history must survive pruning", body)
	}
	// A still-pending request is never pruned.
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { b.Ask(ctx, "s", "t2", "live", "browser_close", ""); close(done) }()
	time.Sleep(5 * time.Millisecond)
	b.mu.Lock()
	b.prune(time.Now().Add(time.Hour))
	n = len(b.rows)
	b.mu.Unlock()
	cancel()
	<-done
	if n != 1 {
		t.Fatal("pending request pruned", n)
	}
}
