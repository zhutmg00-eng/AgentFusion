package execution

import (
	"context"
	"encoding/json"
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
