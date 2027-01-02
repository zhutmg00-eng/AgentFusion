package migrationhost

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"agentfusion/native/internal/kernel/persistence"
	"agentfusion/native/internal/kernel/sessionflow"
)

// Inject a lost write or a lost acknowledgement at the boundary between the
// business and event SQLite connections. Neither path may run the model twice.
type interruptTerminal struct {
	*sessionflow.Server
	stage string
}

func (a *interruptTerminal) BindTerminalSink(sink func(persistence.TerminalBatch) (bool, error)) error {
	return a.Server.BindTerminalSink(func(batch persistence.TerminalBatch) (bool, error) {
		if a.stage == "before" {
			return false, io.ErrUnexpectedEOF
		}
		fresh, e := sink(batch)
		if a.stage == "after" && e == nil {
			return fresh, io.ErrUnexpectedEOF
		}
		return fresh, e
	})
}

func TestStandaloneTerminalRecovery(t *testing.T) {
	for _, stage := range []string{"before", "after", "normal"} {
		t.Run(stage, func(t *testing.T) {
			var calls atomic.Int32
			gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprint(w, `{"id":"fixture","choices":[{"index":0,"message":{"role":"assistant","content":"synthetic result"},"finish_reason":"stop"}]}`)
			}))
			defer gateway.Close()
			o := standaloneOptions(t)
			var app *interruptTerminal
			start := func(mode string) *Instance {
				o.Open = func(ctx context.Context, root, _ string, pub func(string, string, string, any, bool) error) (App, error) {
					s, e := sessionflow.Open(ctx, root, gateway.URL, pub)
					if e != nil {
						return nil, e
					}
					app = &interruptTerminal{Server: s, stage: mode}
					return app, nil
				}
				return startStandalone(t, o)
			}
			p := start(stage)
			ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
			defer cancel()
			req, err := http.NewRequestWithContext(ctx, "POST", p.BaseURL+"/api/sessions", strings.NewReader(`{"session_id":"terminal","prompt":"fixture"}`))
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Authorization", "Bearer "+p.Token)
			req.Header.Set("Content-Type", "application/json")
			res, e := http.DefaultClient.Do(req)
			if e != nil {
				t.Fatal(e)
			}
			res.Body.Close()
			if res.StatusCode != 201 {
				t.Fatal(res.StatusCode)
			}
			if e = app.WaitIdle(ctx, "terminal"); e != nil {
				t.Fatal(e)
			}
			check := func(want int) {
				t.Helper()
				body := historyRequest(t, p, "/api/thread/session:terminal/events", []string{p.Token}, 200)
				var out struct {
					Events []struct {
						Topic string
						Seq   int
					}
				}
				if err = json.Unmarshal([]byte(body), &out); err != nil {
					t.Fatal(err)
				}
				wantTopics := []string{"session.terminal.message", "session.terminal.turn_completed", "session.terminal.updated"}
				first := -1
				for i, topic := range wantTopics {
					if strings.Count(body, topic) != want {
						t.Fatal("notification count mismatch", topic, want)
					}
					if want == 1 {
						n := len(out.Events) - 3 + i
						if n < 0 || out.Events[n].Topic != topic {
							t.Fatal("terminal event order", i)
						}
						if first < 0 {
							first = out.Events[n].Seq
						}
						if out.Events[n].Seq != first+i {
							t.Fatal("terminal sequence gap")
						}
					}
				}
				state := historyRequest(t, p, "/api/sessions/terminal", []string{p.Token}, 200)
				if !strings.Contains(state, "synthetic result") || calls.Load() != 1 {
					t.Fatal("lost committed response or repeated model", calls.Load())
				}
			}
			if stage == "before" {
				check(0)
			} else {
				check(1)
			}
			for range 2 {
				if e = p.Shutdown(); e != nil {
					t.Fatal(e)
				}
				p = start("recovery")
				check(1)
			}
		})
	}
}
