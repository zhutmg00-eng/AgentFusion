package sessionflow

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

func TestNativeDeltaWireForDesktopConsumer(t *testing.T) {
	g := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		for _, frame := range []string{`{"choices":[{"delta":{"role":"assistant","reasoning_content":"think"}}]}`, `{"choices":[{"delta":{"content":"A"}}]}`, `{"choices":[{"delta":{"content":"B"},"finish_reason":"stop"}]}`, "[DONE]"} {
			fmt.Fprintf(w, "data: %s\n\n", frame)
		}
	}))
	defer g.Close()
	var mu sync.Mutex
	text, thinking := "", ""
	terminal := 0
	turnID := ""
	v, e := Open(context.Background(), t.TempDir(), g.URL, func(thread, topic, actor string, payload any, persistent bool) error {
		mu.Lock()
		defer mu.Unlock()
		if thread != "session:wire" {
			t.Errorf("cross-session event")
		}
		if strings.HasSuffix(topic, ".turn_started") {
			turnID = s(o(payload)["turn_id"])
		}
		if strings.HasSuffix(topic, ".stream") {
			t.Error("unhandled desktop topic")
		}
		if strings.HasSuffix(topic, ".turn_completed") {
			terminal++
		}
		if topic != "session.wire.turn_event" {
			return nil
		}
		p := o(payload)
		if p["type"] == "stream" {
			if s(p["turn_id"]) == "" || p["turn_id"] != turnID || actor != "harness" || persistent {
				t.Error("stream routing changed")
			}
			switch p["kind"] {
			case "text":
				text += s(p["delta"])
			case "thinking":
				thinking += s(p["delta"])
			default:
				t.Error("unknown stream kind")
			}
		}
		return nil
	})
	if e != nil {
		t.Fatal(e)
	}
	defer v.Close()
	wire(t, v, "POST", "/api/sessions", M{"session_id": "wire", "prompt": "synthetic stream"}, 201)
	st := idle(t, v, "wire")
	if st["state"] != "idle" || text != "AB" || thinking != "think" || terminal != 1 {
		t.Fatalf("wire mismatch (text=%q thinking=%q end=%d state=%v)", text, thinking, terminal, st["state"])
	}
	ms := st["messages"].([]any)
	m := o(ms[len(ms)-1])
	if m["content"] != "AB" {
		b, _ := json.Marshal(m["content"])
		t.Fatal("saved assistant reply mismatch", string(b))
	}
}

func TestStandaloneLiveToolEventsDoNotPersist(t *testing.T) {
	g := mockChat(t)
	defer g.Close()
	var mu sync.Mutex
	var kinds []string
	v, err := Open(t.Context(), t.TempDir(), g.URL, func(thread, topic, actor string, payload any, persistent bool) error {
		if !strings.HasSuffix(topic, ".turn_event") {
			return nil
		}
		mu.Lock()
		defer mu.Unlock()
		p := o(payload)
		if persistent || s(p["turn_id"]) == "" {
			t.Error("turn event entered history or lost its turn")
		}
		if p["type"] == "stream" {
			return nil
		}
		if s(p["toolCallId"]) != "p" || p["args"] != nil || p["result"] != nil {
			t.Error("invalid tool event scope or payload")
		}
		kinds = append(kinds, s(p["type"]))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	wire(t, v, "POST", "/api/sessions", M{"session_id": "live", "prompt": "/plan /goal build plan"}, 201)
	idle(t, v, "live")
	mu.Lock()
	defer mu.Unlock()
	if strings.Join(kinds, ",") != "tool_start,tool_end" {
		t.Fatal(kinds)
	}
}
