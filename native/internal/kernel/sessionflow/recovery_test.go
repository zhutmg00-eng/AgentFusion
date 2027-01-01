package sessionflow

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestProcessLossDuringQuestion(t *testing.T) {
	if root := os.Getenv("AGENTFUSION_SYNTHETIC_CRASH_ROOT"); root != "" {
		v, e := Open(context.Background(), root, os.Getenv("AGENTFUSION_SYNTHETIC_GATEWAY"), func(_, topic, _ string, _ any, _ bool) error {
			if strings.HasSuffix(topic, ".ask_requested") {
				os.Exit(23)
			}
			return nil
		})
		if e != nil {
			t.Fatal(e)
		}
		defer v.Close()
		wire(t, v, "POST", "/api/sessions", M{"session_id": "interrupt", "prompt": "fixture"}, 201)
		time.Sleep(15 * time.Second)
		t.Fatal("never reached pending ask")
	}
	if testing.Short() {
		t.Skip("external crash/restart process")
	}
	var requests atomic.Int32
	g := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		calls := []any{}
		for _, q := range []struct{ id, name, args string }{{"w", "write", `{"path":"once.txt","content":"one"}`}, {"ask", "ask_user", `{"question":"wait?"}`}} {
			calls = append(calls, M{"id": q.id, "type": "function", "function": M{"name": q.name, "arguments": q.args}})
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(M{"choices": []any{M{"message": M{"role": "assistant", "tool_calls": calls}, "finish_reason": "tool_calls"}}})
	}))
	defer g.Close()
	root := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), 22*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestProcessLossDuringQuestion$")
	cmd.Env = append(os.Environ(), "AGENTFUSION_SYNTHETIC_CRASH_ROOT="+root, "AGENTFUSION_SYNTHETIC_GATEWAY="+g.URL)
	out, e := cmd.CombinedOutput()
	var exit *exec.ExitError
	if !errors.As(e, &exit) || exit.ExitCode() != 23 {
		t.Fatalf("fixture process did not reach deterministic stop: %v %s", e, out)
	}
	v, e := Open(context.Background(), root, g.URL, nil)
	if e != nil {
		t.Fatal(e)
	}
	defer v.Close()
	st := wire(t, v, "GET", "/api/sessions/interrupt", nil, 200)
	if st["busy"] != false || st["active"] != nil || st["state"] != "attention" || len(st["pending_asks"].([]any)) != 0 {
		t.Error("interrupted operation was resumed or lost")
	}
	if requests.Load() != 1 {
		t.Fatal("unexpected model replay")
	}
	b, e := os.ReadFile(filepath.Join(root, "workspace", "once.txt"))
	if e != nil || string(b) != "one" {
		t.Fatal("committed file missing")
	}
	r := v.records["interrupt"]
	if len(r.Actions) != 1 {
		t.Fatal("durable write reservation missing")
	}
	for _, status := range r.Turns {
		if status != "interrupted" {
			t.Error(status)
		}
	}
}
