package sessionflow

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestDesktopLiveActivityAndSafeToolTarget(t *testing.T) {
	var step atomic.Int32
	gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/models" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"data":[{"id":"deepseek-v4.1-flash"}]}`)
			return
		}
		n := step.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)
		send := func(line string) {
			fmt.Fprintf(w, "data: %s\n\n", line)
			if flusher != nil {
				flusher.Flush()
			}
		}
		if n == 1 {
			send(`{"choices":[{"delta":{"role":"assistant","reasoning_content":"先规划写入内容"}}]}`)
			send(`{"choices":[{"delta":{"content":"准备写文件"}}]}`)
			send(`{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"tc-1","type":"function","function":{"name":"write","arguments":"{\"path\":\"notes/part1.md\","}}]}}]}`)
			// Sleep past the 350ms throttle so tool_call_delta emits a byte progress event.
			time.Sleep(380 * time.Millisecond)
			send(`{"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"\"content\":\"SECRET_BODY_DO_NOT_LEAK\"}"}}]},"finish_reason":"tool_calls"}]}`)
			send("[DONE]")
			return
		}
		send(`{"choices":[{"delta":{"role":"assistant","content":"已完成写入"},"finish_reason":"stop"}]}`)
		send("[DONE]")
	}))
	defer gw.Close()

	var mu sync.Mutex
	var phases []string
	var sawBytes int
	var sawTarget string
	var sawTextSegment bool
	var leakedSecret bool

	root := t.TempDir()
	work := t.TempDir()
	srv, err := OpenDesktop(context.Background(), root, fakeVault{}, func(thread, topic, actor string, payload any, persistent bool) error {
		mu.Lock()
		defer mu.Unlock()
		p := o(payload)
		raw := fmt.Sprint(payload)
		if strings.Contains(raw, "SECRET_BODY_DO_NOT_LEAK") {
			leakedSecret = true
		}
		if strings.HasSuffix(topic, ".activity") {
			if persistent {
				t.Errorf("activity event must be ephemeral")
			}
			ph := s(p["phase"])
			phases = append(phases, ph)
			if ph == "tool_generating" {
				if n, ok := p["bytes"].(int); ok && n > sawBytes {
					sawBytes = n
				}
			}
		}
		if strings.HasSuffix(topic, ".turn_event") {
			if p["type"] == "tool_start" {
				if p["args"] != nil {
					t.Errorf("tool_start must never carry raw args")
				}
				sawTarget = s(p["target"])
			}
			if p["type"] == "text_segment" && s(p["text"]) == "准备写文件" {
				sawTextSegment = true
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()

	wire(t, srv, "PUT", "/api/settings", M{"provider": "custom", "gateway_url": gw.URL + "/v1", "api_key": "synthetic-test-key"}, 200)
	wire(t, srv, "POST", "/api/projects", M{"root_path": work}, 201)
	created := wire(t, srv, "POST", "/api/sessions", M{"prompt": "写一段笔记"}, 201)
	sid := s(created["id"])
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		snap := wire(t, srv, "GET", "/api/sessions/"+sid, nil, 200)
		if snap["busy"] != true {
			if snap["error"] != nil {
				t.Fatalf("turn error: %v", snap["error"])
			}
			break
		}
		time.Sleep(15 * time.Millisecond)
	}

	mu.Lock()
	defer mu.Unlock()
	if leakedSecret {
		t.Fatal("raw file content leaked into ephemeral SSE events")
	}
	if sawTarget != "notes/part1.md" {
		t.Fatalf("expected safe target notes/part1.md on tool_start, got %q", sawTarget)
	}
	if !sawTextSegment {
		t.Fatal("desktop session did not forward text_segment")
	}
	if sawBytes <= 0 {
		t.Fatalf("expected positive tool_generating bytes progress, got %d (phases=%v)", sawBytes, phases)
	}
	joined := strings.Join(phases, ",")
	for _, want := range []string{"model_wait", "thinking", "tool_generating", "tool_running"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("missing expected phase %q in %v", want, phases)
		}
	}
}
