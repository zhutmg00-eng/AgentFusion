// Package migrationaccept runs task-level parity gates across real Go layers.
// Synthetic mock model output is computed from tool receipts, not the answer key.
package migrationaccept

import (
	"agentfusion/native/internal/kernel/sessionflow"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

type obj = map[string]any
type input struct {
	Path   string
	Values []int
}
type job struct {
	ID       string
	Files    []input
	Expected string
}

func original(f input) string {
	var b strings.Builder
	for i, v := range f.Values {
		fmt.Fprintf(&b, "AFROW|%d|%d|\n", i, v)
	}
	return b.String()
}
func rpc(t *testing.T, s *sessionflow.Server, m, p string, b obj) int {
	t.Helper()
	raw, _ := json.Marshal(b)
	r := httptest.NewRequest(m, p, strings.NewReader(string(raw)))
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	return w.Code
}
func TestSameMultiFileCohortAsNode(t *testing.T) {
	var jobs []job
	b, e := os.ReadFile("testdata/cohort.json")
	if e != nil {
		t.Fatal(e)
	}
	if e = json.Unmarshal(b, &jobs); e != nil {
		t.Fatal(e)
	}
	root := t.TempDir()
	work := filepath.Join(root, "workspace")
	var mu sync.Mutex
	var active job
	phase := 0
	requests := 0
	rows := regexp.MustCompile(`AFROW\|[0-9]+\|([0-9]+)\|`)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		requests++
		phase++
		var req obj
		if decodeErr := json.NewDecoder(r.Body).Decode(&req); decodeErr != nil {
			t.Error(decodeErr)
			return
		}
		var rec []string
		for _, x := range req["messages"].([]any) {
			m := x.(obj)
			if m["role"] == "tool" {
				v, _ := m["content"].(string)
				rec = append(rec, v)
			}
		}
		call := func(id, name string, a obj) obj {
			b, _ := json.Marshal(a)
			return obj{"id": id, "type": "function", "function": obj{"name": name, "arguments": string(b)}}
		}
		var calls []any
		switch phase {
		case 1:
			for j, f := range active.Files {
				calls = append(calls, call(fmt.Sprintf("r%d", j), "read", obj{"path": f.Path}))
			}
		case 2:
			if len(rec) != 3 {
				t.Errorf("wrong restore/read count %d", len(rec))
			}
			n, total := 0, 0
			for _, v := range rec {
				for _, m := range rows.FindAllStringSubmatch(v, -1) {
					x, _ := strconv.Atoi(m[1])
					n++
					total += x
				}
			}
			calls = []any{call("w", "write", obj{"path": active.ID + "/report.txt", "content": fmt.Sprintf("rows=%d;total=%d\n", n, total)})}
		case 3:
			if len(rec) != 4 {
				t.Error("write receipt missing")
			}
		default:
			t.Errorf("replay: %d", phase)
		}
		msg := obj{"role": "assistant", "content": "Complete"}
		end := "stop"
		if calls != nil {
			msg = obj{"role": "assistant", "content": nil, "tool_calls": calls}
			end = "tool_calls"
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(obj{"choices": []any{obj{"message": msg, "finish_reason": end}}})
	}))
	defer srv.Close()
	svc, e := sessionflow.Open(context.Background(), root, srv.URL, nil)
	if e != nil {
		t.Fatal(e)
	}
	defer svc.Close()
	for _, c := range jobs {
		if e = os.MkdirAll(filepath.Join(work, c.ID), 0700); e != nil {
			t.Fatal(e)
		}
		for _, f := range c.Files {
			if e = os.WriteFile(filepath.Join(work, f.Path), []byte(original(f)), 0600); e != nil {
				t.Fatal(e)
			}
		}
		mu.Lock()
		active = c
		phase = 0
		mu.Unlock()
		sid := "migration-" + c.ID
		if status := rpc(t, svc, "POST", "/api/sessions", obj{"session_id": sid, "prompt": "Reconcile only " + c.ID}); status != 201 {
			t.Fatal(status)
		}
		ctx, stop := context.WithTimeout(context.Background(), 20*time.Second)
		e = svc.WaitIdle(ctx, sid)
		stop()
		if e != nil {
			t.Fatal(e)
		}
		out, e := os.ReadFile(filepath.Join(work, c.ID, "report.txt"))
		if e != nil || string(out) != c.Expected {
			t.Fatalf("%s independent disk oracle failed: %q %v", c.ID, out, e)
		}
		for _, f := range c.Files {
			out, e := os.ReadFile(filepath.Join(work, f.Path))
			if e != nil || string(out) != original(f) {
				t.Fatalf("source mutated: %s", f.Path)
			}
		}
	}
	if requests != len(jobs)*3 {
		t.Errorf("sends=%d", requests)
	}
	if e = svc.Close(); e != nil {
		t.Fatal(e)
	}
	again, e := sessionflow.Open(context.Background(), root, srv.URL, nil)
	if e != nil {
		t.Fatal(e)
	}
	defer again.Close()
	for _, c := range jobs {
		if rpc(t, again, "GET", "/api/sessions/migration-"+c.ID, nil) != 200 {
			t.Fatal("lost session", c.ID)
		}
	}
	if requests != len(jobs)*3 {
		t.Fatal("reopen replayed model")
	}
}
