package migrationhost

import (
	"agentfusion/native/internal/client"
	"agentfusion/native/internal/kernel/sessionflow"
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
)

type syntheticM15Vault struct{}

func (syntheticM15Vault) Protect(b []byte) ([]byte, error)   { return append([]byte(nil), b...), nil }
func (syntheticM15Vault) Unprotect(b []byte) ([]byte, error) { return append([]byte(nil), b...), nil }

func TestDesktopModelLedgerMatrix(t *testing.T) {
	t.Setenv("PATH", "")
	t.Setenv("AGENTFUSION_NODE", "not-available")
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
	defer cancel()
	var all, children, parents atomic.Int32
	started := make(chan struct{})
	gone := make(chan struct{})
	model := "ledger-local"
	gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "GET" && r.URL.Path == "/v1/models" {
			fmt.Fprint(w, `{"data":[{"id":"ledger-local"}]}`)
			return
		}
		if r.Method != "POST" || r.URL.Path != "/v1/chat/completions" {
			t.Error("unknown upstream route")
			http.Error(w, "bad", 400)
			return
		}
		body, e := io.ReadAll(r.Body)
		if e != nil {
			t.Error(e)
			return
		}
		all.Add(1)
		if strings.Contains(string(body), "slow-fixture") {
			close(started)
			select {
			case <-r.Context().Done():
				close(gone)
			case <-ctx.Done():
			}
			return
		}
		var q struct {
			Tools    []struct{ Function struct{ Name string } }
			Messages []struct{ Role string }
		}
		if json.Unmarshal(body, &q) != nil {
			t.Error("invalid request")
			return
		}
		delegate := false
		toolresult := false
		for _, tr := range q.Tools {
			if tr.Function.Name == "subagent" {
				delegate = true
			}
		}
		for _, m := range q.Messages {
			if m.Role == "tool" {
				toolresult = true
			}
		}
		prompt, completion, read, write := 9, 3, 2, 0
		msg := map[string]any{"role": "assistant", "content": "complete"}
		finish := "stop"
		if !delegate {
			children.Add(1)
			prompt, completion, read, write = 11, 4, 2, 1
		} else if strings.Contains(string(body), "alpha-fixture") {
			parents.Add(1)
			if toolresult {
				prompt, completion, read, write = 21, 7, 1, 0
			} else {
				prompt, completion, read, write = 20, 3, 4, 2
				finish = "tool_calls"
				msg = map[string]any{"role": "assistant", "content": nil, "tool_calls": []any{map[string]any{"id": "c-delegate", "type": "function", "function": map[string]string{"name": "subagent", "arguments": `{"tasks":[{"agent":"explore","task":"child-first"},{"agent":"reviewer","task":"child-second"}]}`}}}}
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"id": "same-provider-id", "model": model, "choices": []any{map[string]any{"index": 0, "message": msg, "finish_reason": finish}}, "usage": map[string]int{"prompt_tokens": prompt, "completion_tokens": completion, "prompt_cache_hit_tokens": read, "prompt_cache_write_tokens": write, "total_tokens": prompt + completion}})
	}))
	defer gw.Close()
	o := standaloneOptions(t)
	o.Open = func(c context.Context, root, _ string, pub func(string, string, string, any, bool) error) (App, error) {
		return sessionflow.OpenDesktop(c, root, syntheticM15Vault{}, pub)
	}
	var c *client.Client
	var p *Instance
	start := func() {
		p = startStandalone(t, o)
		var e error
		c, e = client.New(p.BaseURL, p.Token)
		if e != nil {
			t.Fatal(e)
		}
	}
	start()
	prov, base, key := "custom", gw.URL+"/v1", "synthetic"
	if _, e := c.UpdateSettings(ctx, client.UpdateSettingsRequest{Provider: &prov, GatewayURL: &base, APIKey: &key}); e != nil {
		t.Fatal(e)
	}
	add := func(id, prompt string) (client.CreateSessionRequest, string) {
		q := client.CreateSessionRequest{RequestID: strings.Repeat(id, 32), Preset: "collaborate", Prompt: prompt, Model: model}
		s, e := c.CreateSession(ctx, q)
		if e != nil {
			t.Fatal(e)
		}
		return q, s.ID
	}
	wait := func(id string) *client.Session {
		for ctx.Err() == nil {
			row, e := c.Session(ctx, id)
			if e != nil {
				t.Fatal(e)
			}
			if !row.Busy {
				return row
			}
			time.Sleep(8 * time.Millisecond)
		}
		t.Fatal("wait")
		return nil
	}
	a, sid := add("a", "alpha-fixture")
	ra := wait(sid)
	if ra.Error != nil {
		t.Fatal("alpha failed: ", *ra.Error)
	}
	_, b := add("b", "beta-fixture")
	wait(b)
	repeat := func() {
		r, e := c.CreateSession(ctx, a)
		if e != nil || r.ID != sid {
			t.Fatalf("duplicate create %v", e)
		}
	}
	repeat()
	_, g := add("c", "slow-fixture")
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal("no slow request")
	}
	if _, e := c.Do(ctx, "POST", "/api/sessions/"+g+"/abort", map[string]any{}); e != nil {
		t.Fatal(e)
	}
	select {
	case <-gone:
	case <-ctx.Done():
		t.Fatal("upstream not cancelled")
	}
	wait(g)
	verify := func() {
		t.Helper()
		raw, e := c.Do(ctx, "GET", "/api/stats", nil)
		if e != nil {
			t.Fatal(e)
		}
		var out struct {
			Tokens map[string]int
			Counts struct {
				Sessions int
				Subruns  int
				Calls    int `json:"model_calls"`
			}
		}
		if json.Unmarshal(raw, &out) != nil || out.Tokens["prompt"] != 57 || out.Tokens["completion"] != 21 || out.Tokens["cache_read"] != 11 || out.Tokens["cache_write"] != 4 || out.Counts.Sessions != 3 || out.Counts.Subruns != 2 || out.Counts.Calls != 5 || all.Load() != 6 || children.Load() != 2 || parents.Load() != 2 {
			t.Fatalf("ledger mismatch %s; posts=%d children=%d parents=%d", raw, all.Load(), children.Load(), parents.Load())
		}
		for _, v := range []struct {
			id    string
			calls int
		}{{sid, 4}, {b, 1}, {g, 0}} {
			s, e := c.Session(ctx, v.id)
			if e != nil {
				t.Fatal(e)
			}
			var m map[string]int
			if json.Unmarshal(s.Usage, &m) != nil || m["calls"] != v.calls {
				t.Fatal("per-session receipt mismatch")
			}
		}
	}
	verify()
	for range 2 {
		if e := p.Shutdown(); e != nil {
			t.Fatal(e)
		}
		start()
		repeat()
		verify()
	}
}
