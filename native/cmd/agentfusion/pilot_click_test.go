//go:build windows

package main

import (
	"agentfusion/native/internal/app"
	"encoding/json"
	"fmt"
	"github.com/egoist/mygo/ui"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func clickReply(w http.ResponseWriter, proto string, n int) {
	w.Header().Set("Content-Type", "text/event-stream")
	write := func(obj map[string]any) { b, _ := json.Marshal(obj); fmt.Fprintf(w, "data: %s\n\n", b) }
	args := `{"path":"from-click.txt","content":"clicked"}`
	switch proto {
	case "openai-completions":
		delta := map[string]any{"content": "verified native click"}
		r := "stop"
		if n == 1 {
			delta = map[string]any{"tool_calls": []any{map[string]any{"index": 0, "id": "ui-call", "function": map[string]any{"name": "write", "arguments": args}}}}
			r = "tool_calls"
		}
		write(map[string]any{"choices": []any{map[string]any{"delta": delta, "finish_reason": r}}})
		fmt.Fprint(w, "data: [DONE]\n\n")
	case "openai-responses":
		if n == 1 {
			f := map[string]any{"id": "fi", "type": "function_call", "call_id": "ui-call", "name": "write", "arguments": ""}
			write(map[string]any{"type": "response.output_item.added", "output_index": 0, "item": f})
			write(map[string]any{"type": "response.function_call_arguments.delta", "item_id": "fi", "output_index": 0, "delta": args})
			f["arguments"] = args
			write(map[string]any{"type": "response.output_item.done", "output_index": 0, "item": f})
			write(map[string]any{"type": "response.completed", "response": map[string]any{"status": "completed", "output": []any{f}}})
		} else {
			m := map[string]any{"id": "reply", "role": "assistant", "type": "message", "status": "completed", "content": []any{map[string]any{"type": "output_text", "text": "verified native click"}}}
			write(map[string]any{"type": "response.output_text.delta", "item_id": "reply", "output_index": 0, "content_index": 0, "delta": "verified native click"})
			write(map[string]any{"type": "response.completed", "response": map[string]any{"status": "completed", "output": []any{m}}})
		}
	case "anthropic-messages":
		write(map[string]any{"type": "message_start", "message": map[string]any{"id": "reply", "role": "assistant", "content": []any{}}})
		r := "end_turn"
		if n == 1 {
			write(map[string]any{"type": "content_block_start", "index": 0, "content_block": map[string]any{"type": "tool_use", "id": "ui-call", "name": "write", "input": map[string]any{}}})
			write(map[string]any{"type": "content_block_delta", "index": 0, "delta": map[string]any{"type": "input_json_delta", "partial_json": args}})
			r = "tool_use"
		} else {
			write(map[string]any{"type": "content_block_start", "index": 0, "content_block": map[string]any{"type": "text", "text": ""}})
			write(map[string]any{"type": "content_block_delta", "index": 0, "delta": map[string]any{"type": "text_delta", "text": "verified native click"}})
		}
		write(map[string]any{"type": "content_block_stop", "index": 0})
		write(map[string]any{"type": "message_delta", "delta": map[string]any{"stop_reason": r}})
		write(map[string]any{"type": "message_stop"})
	}
}
func TestGoPilotNativeComposerClick(t *testing.T) {
	for _, cs := range []struct{ proto, path string }{{"openai-completions", "/v1/chat/completions"}, {"openai-responses", "/v1/responses"}, {"anthropic-messages", "/v1/messages"}} {
		t.Run(cs.proto, func(t *testing.T) {
			base := t.TempDir()
			dir := filepath.Join(base, "go-migration-pilot-ui")
			var calls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == "GET" && r.URL.Path == "/v1/models" {
					w.Header().Set("X-AgentFusion-Pilot-Fixture", "1")
					fmt.Fprint(w, `{"data":[{"id":"pilot-chat"}]}`)
					return
				}
				if r.URL.Path != cs.path || r.Method != "POST" {
					t.Errorf("unexpected protocol route %s %s", r.Method, r.URL.Path)
					w.WriteHeader(404)
					return
				}
				b, e := io.ReadAll(io.LimitReader(r.Body, 2<<20))
				if e != nil {
					t.Error(e)
					return
				}
				var req map[string]any
				if json.Unmarshal(b, &req) != nil || req["model"] != "pilot-chat" {
					t.Error("bad synthetic model")
					return
				}
				n := int(calls.Add(1))
				if n > 2 {
					t.Errorf("unexpected retry %d", n)
					w.WriteHeader(500)
					return
				}
				if n == 2 && !strings.Contains(string(b), "ui-call") {
					t.Error("tool return lost call ID")
				}
				clickReply(w, cs.proto, n)
			}))
			defer srv.Close()
			root, launch, e := backendFor(flags{dataRoot: dir, nativePilot: true, pilotProtocol: cs.proto, pilotEndpoint: srv.URL + "/v1"})
			if e != nil {
				t.Fatal(e)
			}
			ctl := app.New(app.Options{DataRoot: root, Launch: launch, RefreshDebounce: 5 * time.Millisecond})
			tt := ui.NewTester(app.Root(app.RootOptions{Controller: ctl, DataRoot: root}), 1320, 860)
			defer tt.Close()
			wait := func(label string, ok func() bool) {
				t.Helper()
				until := time.Now().Add(12 * time.Second)
				for time.Now().Before(until) {
					tt.Advance(30 * time.Millisecond)
					if ok() {
						return
					}
					time.Sleep(5 * time.Millisecond)
				}
				t.Fatalf("%s; phase=%v error=%q calls=%d", label, ctl.Phase(), ctl.Model().NewTaskError.Peek(), calls.Load())
			}
			wait("ready", func() bool {
				_, ok := tt.AccessNamed("新对话输入")
				return ctl.Phase() == app.PhaseWorkbench && ctl.Model().ModelReady.Peek() && ok
			})
			if e = tt.Click("新对话项目"); e != nil {
				t.Fatal(e)
			}
			tt.Advance(150 * time.Millisecond)
			if e = tt.Click("Go 合成试用"); e != nil {
				t.Fatal(e)
			}
			tt.Advance(150 * time.Millisecond)
			if e = tt.Focus("新对话输入"); e != nil {
				t.Fatal(e)
			}
			tt.Type("write fixture from click")
			tt.Advance(60 * time.Millisecond)
			if e = tt.Click("发送"); e != nil {
				t.Fatal(e)
			}
			wait("visible final reply", func() bool {
				d := ctl.Model().Current()
				if d == nil || d.Running() {
					return false
				}
				for _, b := range d.Blocks {
					if !b.User && strings.Contains(b.Body, "verified native click") {
						return true
					}
				}
				return false
			})
			raw, e := os.ReadFile(filepath.Join(dir, "workspace", "from-click.txt"))
			if e != nil || string(raw) != "clicked" || calls.Load() != 2 {
				t.Fatal("wrong real-file side effect", e, calls.Load())
			}
		})
	}
}
