package host

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"agentfusion/native/internal/protocol"
)

func TestModelNegotiationRejectsOldService(t *testing.T) {
	opts := fixtureOptions(t, "entry_ok.js")
	opts.GoModels = true
	inst, err := Launch(launchContext(t), opts)
	if inst != nil {
		defer inst.Close()
	}
	if err == nil || asHostError(t, err).Kind != KindProtocol {
		t.Fatal("missing model negotiation accepted")
	}
}

func TestModelPipes(t *testing.T) {
	var count atomic.Int32
	reply := strings.Repeat("流", 20000)
	gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		count.Add(1)
		raw, _ := io.ReadAll(io.LimitReader(r.Body, 2<<20))
		if r.Method != "POST" || !strings.HasPrefix(r.UserAgent(), "Go-http-client/") || !strings.Contains(string(raw), strings.Repeat("合成", 80000)) {
			t.Error("invalid POST body or executor")
		}
		if r.URL.Path == "/v1/messages" {
			if r.Header.Get("x-api-key") != "test-secret" {
				t.Error("missing messages credential")
			}
		} else if r.Header.Get("Authorization") != "Bearer test-secret" {
			t.Error("missing bearer")
		}
		w.Header().Set("Content-Type", "text/event-stream")
		send := func(format string, args ...any) { fmt.Fprintf(w, "data: "+format+"\n\n", args...) }
		switch r.URL.Path {
		case "/v1/chat/completions":
			send(`{"choices":[{"delta":{"content":"%s"},"finish_reason":"stop"}]}`, reply)
			send("[DONE]")
		case "/v1/responses":
			send(`{"type":"response.output_text.delta","item_id":"r","output_index":0,"content_index":0,"delta":"%s"}`, reply)
			send(`{"type":"response.completed","response":{"status":"completed","output":[{"id":"r","role":"assistant","type":"message","content":[{"type":"output_text","text":"%s"}]}]}}`, reply)
		case "/v1/messages":
			send(`{"type":"message_start","message":{"id":"r","role":"assistant","content":[]}}`)
			send(`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`)
			send(`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"%s"}}`, reply)
			send(`{"type":"content_block_stop","index":0}`)
			send(`{"type":"message_delta","delta":{"stop_reason":"end_turn"}}`)
			send(`{"type":"message_stop"}`)
		default:
			t.Error("unexpected path")
			w.WriteHeader(404)
		}
	}))
	defer gw.Close()
	opts := fixtureOptions(t, "entry_models.js")
	opts.GoModels = true
	opts.ExtraEnv = []string{"FUSION_GATEWAY=" + gw.URL + "/v1"}
	inst := mustLaunch(t, opts)
	if err := inst.waitExit(15 * time.Second); err != nil {
		t.Fatal(err)
	}
	if err := inst.Wait(); err != nil {
		t.Fatal(err)
	}
	if count.Load() != 3 {
		t.Fatalf("got %d provider POSTs", count.Load())
	}
}

func TestModelBridgeRejectsReplay(t *testing.T) {
	events := make(chan modelFrame, 4)
	b := newModelBridge(func(v any) error { events <- v.(modelFrame); return nil })
	defer b.close()
	var calls atomic.Int32
	gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		http.Error(w, "test-secret", 503)
	}))
	defer gw.Close()
	raw := []byte(fmt.Sprintf(`{"apiKey":"test-secret","model":{"id":"m","api":"openai-completions","baseUrl":"%s/v1"},"request":{"messages":[],"modelId":"m"}}`, gw.URL))
	input := modelFrame{Type: protocol.TypeModelRequest, ID: 1, Data: raw}
	deliver := func() { data, _ := json.Marshal(input); b.handle(protocol.Frame{Type: input.Type, Raw: data}) }
	deliver()
	deliver()
	select {
	case out := <-events:
		var ev map[string]any
		if json.Unmarshal(out.Data, &ev) != nil || ev["type"] != "error" || ev["retryable"] != false || ev["code"] != float64(503) || strings.Contains(string(out.Data), "test-secret") {
			t.Fatal("incorrect or unsafe error event")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("missing error")
	}
	waitFor(t, "release model call", func() bool { b.mu.Lock(); defer b.mu.Unlock(); return len(b.active) == 0 })
	deliver()
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.active) != 0 || calls.Load() != 1 {
		t.Fatal("model request replayed")
	}
}
