package sessionflow

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func TestPinnedProtocolEndToEnd(t *testing.T) {
	for _, proto := range []string{"openai-completions", "openai-responses", "anthropic-messages"} {
		t.Run(proto, func(t *testing.T) {
			root := t.TempDir()
			var n atomic.Int32
			g := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				k := n.Add(1)
				var body M
				if e := json.NewDecoder(r.Body).Decode(&body); e != nil {
					t.Error(e)
				}
				if body["model"] != "pilot-chat" {
					t.Error("wrong pinned model")
				}
				if k == 2 {
					raw, _ := json.Marshal(body)
					if !strings.Contains(string(raw), "verified-call") {
						t.Error("tool result not associated")
					}
				}
				w.Header().Set("Content-Type", "application/json")
				args := M{"path": "checked.txt", "content": proto}
				encoded, _ := json.Marshal(args)
				var answer M
				switch proto {
				case "openai-completions":
					if r.URL.Path != "/chat/completions" {
						t.Error("wrong path", r.URL.Path)
					}
					stop := "stop"
					msg := M{"role": "assistant", "content": "ok"}
					if k == 1 {
						stop = "tool_calls"
						msg = M{"role": "assistant", "content": nil, "tool_calls": []any{M{"id": "verified-call", "type": "function", "function": M{"name": "write", "arguments": string(encoded)}}}}
					}
					answer = M{"choices": []any{M{"message": msg, "finish_reason": stop}}}
				case "openai-responses":
					if r.URL.Path != "/responses" {
						t.Error("wrong path", r.URL.Path)
					}
					o := M{"type": "message", "role": "assistant", "content": []any{M{"type": "output_text", "text": "ok"}}}
					if k == 1 {
						o = M{"type": "function_call", "id": "item1", "call_id": "verified-call", "name": "write", "arguments": string(encoded)}
					}
					answer = M{"id": "fixture", "status": "completed", "output": []any{o}}
				case "anthropic-messages":
					if r.URL.Path != "/v1/messages" {
						t.Error("wrong path", r.URL.Path)
					}
					reason := "end_turn"
					o := M{"type": "text", "text": "ok"}
					if k == 1 {
						reason = "tool_use"
						o = M{"type": "tool_use", "id": "verified-call", "name": "write", "input": args}
					}
					answer = M{"type": "message", "role": "assistant", "stop_reason": reason, "content": []any{o}}
				}
				if k > 2 {
					t.Error("unexpected model replay")
				}
				_ = json.NewEncoder(w).Encode(answer)
			}))
			defer g.Close()
			v, e := OpenWithProtocol(context.Background(), root, g.URL, proto, nil)
			if e != nil {
				t.Fatal(e)
			}
			defer v.Close()
			wire(t, v, "POST", "/api/sessions", M{"session_id": "route", "prompt": "write a fixture"}, 201)
			st := idle(t, v, "route")
			if st["state"] != "idle" || st["last_preview"] != "ok" || n.Load() != 2 {
				t.Fatalf("round %v,%v,%v", st["state"], st["error"], n.Load())
			}
			b, e := os.ReadFile(filepath.Join(root, "workspace", "checked.txt"))
			if e != nil || string(b) != proto {
				t.Fatal("wrong disk result", e)
			}
			if e = v.Close(); e != nil {
				t.Fatal(e)
			}
			other := "openai-responses"
			if proto == "openai-responses" {
				other = "anthropic-messages"
			}
			mismatch, e := OpenWithProtocol(context.Background(), root, g.URL, other, nil)
			if e == nil {
				mismatch.Close()
				t.Fatal("rebound stored session to a different protocol")
			}
			reopen, e := OpenWithProtocol(context.Background(), root, g.URL, proto, nil)
			if e != nil {
				t.Fatal(e)
			}
			defer reopen.Close()
			after := wire(t, reopen, "GET", "/api/sessions/route", nil, 200)
			if after["last_preview"] != "ok" || n.Load() != 2 {
				t.Fatal("restart lost or replayed work")
			}
		})
	}
}
func TestNoStaleGoalDeliveryAfterPlainFollowup(t *testing.T) {
	g := mockChat(t)
	defer g.Close()
	v, e := Open(context.Background(), t.TempDir(), g.URL, nil)
	if e != nil {
		t.Fatal(e)
	}
	defer v.Close()
	p := "/api/sessions/stale"
	wire(t, v, "POST", "/api/sessions", M{"session_id": "stale", "prompt": "/goal execute result"}, 201)
	first := idle(t, v, "stale")
	if first["state"] != "ready" {
		t.Fatal("expected result ready")
	}
	ref := o(first["pending_review"])
	wire(t, v, "POST", p+"/messages", M{"content": "unrelated followup"}, 202)
	second := idle(t, v, "stale")
	if second["state"] != "idle" || second["pending_review"] != nil {
		t.Fatal("unrelated followup adopted stale delivery")
	}
	wire(t, v, "POST", p+"/accept", M{"artifact_id": ref["artifact_id"], "version": ref["version"]}, 409)
}

var _ = fmt.Sprint
