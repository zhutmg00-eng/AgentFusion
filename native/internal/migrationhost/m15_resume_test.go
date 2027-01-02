package migrationhost

import (
	"agentfusion/native/internal/client"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestUnresolvedApprovalCannotResurfaceAfterRestart(t *testing.T) {
	o := standaloneOptions(t)
	p := startStandalone(t, o)
	push := func(owner, id string, resolved bool) {
		t.Helper()
		topic := "approval_requested"
		pl := map[string]any{"id": id, "status": "pending"}
		if resolved {
			topic = "approval_resolved"
			pl = map[string]any{"id": id, "requestId": id, "outcome": "deny", "status": "denied"}
		}
		if e := p.events.publish("session:"+owner, "session."+owner+"."+topic, "server", pl, true); e != nil {
			t.Fatal(e)
		}
	}
	// Same request id in two scopes: an acknowledgement must never leak across them.
	push("a", "ap-one", false)
	push("b", "ap-one", false)
	push("b", "ap-one", true)
	// The product has no transferable approval grant after a process exits, even when
	// the UI previously saw a pending card. Preserve the distinction from a user denial.
	for round := 0; round < 2; round++ {
		if e := p.Shutdown(); e != nil {
			t.Fatal(e)
		}
		p = startStandalone(t, o)
		if p.events.seq != 4 {
			t.Fatalf("restart %d: wanted exactly one invalidation, got cursor %d", round, p.events.seq)
		}
		for _, tc := range []struct{ sid, last string }{{"a", "interrupted"}, {"b", "denied"}} {
			body := historyRequest(t, p, "/api/thread/session:"+tc.sid+"/events", []string{p.Token}, 200)
			var hist struct {
				Events []struct {
					Topic   string
					Payload map[string]any
				}
			}
			if json.Unmarshal([]byte(body), &hist) != nil || len(hist.Events) != 2 || hist.Events[1].Payload["status"] != tc.last || hist.Events[1].Payload["requestId"] != "ap-one" {
				t.Fatal("unexpected replayed approval", round, tc.sid)
			}
			if tc.sid == "a" && (hist.Events[1].Payload["outcome"] != "unknown" || hist.Events[1].Payload["refresh_required"] != true) {
				t.Fatal("recovery pretended to know the side effect")
			}
		}
	}
}
func TestStreamRefusesStaleCredentialsOnce(t *testing.T) {
	o := standaloneOptions(t)
	p := startStandalone(t, o)
	oldToken := p.Token
	if e := p.Shutdown(); e != nil {
		t.Fatal(e)
	}
	p = startStandalone(t, o)
	c, e := client.New(p.BaseURL, oldToken)
	if e != nil {
		t.Fatal(e)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 650*time.Millisecond)
	defer cancel()
	s, e := c.Events(ctx, "0")
	if e != nil {
		t.Fatal(e)
	}
	defer s.Close()
	_, e = s.Next()
	if !errors.Is(e, client.ErrUnauthorized) {
		t.Fatalf("expected typed 401, got %v", e)
	}
	// No query-string fallback or alternate token.
	if out := historyRequest(t, p, "/api/thread/session:a/events?access_token="+p.Token, nil, http.StatusUnauthorized); !strings.Contains(out, "unauthorized") {
		t.Fatal("unexpected rejection")
	}
}
