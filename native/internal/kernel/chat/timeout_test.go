package chat

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func slowSSE(chunks int, gap time.Duration, stallAfter int, stall time.Duration) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		f := w.(http.Flusher)
		for i := 0; i < chunks; i++ {
			if i == stallAfter {
				select {
				case <-time.After(stall):
				case <-r.Context().Done():
					return
				}
			}
			fmt.Fprintf(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"p%d \"}}]}\n\n", i)
			f.Flush()
			time.Sleep(gap)
		}
		fmt.Fprint(w, "data: {\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
		f.Flush()
	}))
}

// A stream that runs longer than the client's Timeout but never goes quiet for
// that long must complete: Timeout bounds waiting, not total duration.
func TestLongStreamOutlivesClientTimeout(t *testing.T) {
	srv := slowSSE(10, 40*time.Millisecond, -1, 0)
	defer srv.Close()
	client := srv.Client()
	client.Timeout = 150 * time.Millisecond
	var text strings.Builder
	var last map[string]any
	start := time.Now()
	e := Stream(context.Background(), obj{"id": "m", "baseUrl": srv.URL}, obj{"messages": []any{}}, "", client, func(o obj) error {
		if o["type"] == "text_delta" {
			text.WriteString(str(o["delta"]))
		}
		last = o
		return nil
	})
	if e != nil || time.Since(start) < 300*time.Millisecond || last["type"] != "finish" || strings.Count(text.String(), "p") != 10 {
		t.Fatal(e, time.Since(start), last, text.String())
	}
}

// A stream that goes silent past the idle bound ends with a retryable error
// naming the idle timeout, well before the stall would have ended.
func TestIdleTimeoutFires(t *testing.T) {
	srv := slowSSE(4, 0, 2, 3*time.Second)
	defer srv.Close()
	client := srv.Client()
	client.Timeout = 120 * time.Millisecond
	var last map[string]any
	start := time.Now()
	e := Stream(context.Background(), obj{"id": "m", "baseUrl": srv.URL}, obj{"messages": []any{}}, "", client, func(o obj) error { last = o; return nil })
	if e != nil || time.Since(start) > 2*time.Second || last["type"] != "error" || last["retryable"] != true || !strings.Contains(str(last["message"]), "空闲超时") {
		t.Fatal(e, time.Since(start), last)
	}
}

// Headers that never arrive are bounded too.
func TestHeaderTimeoutFires(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.Copy(io.Discard, r.Body); <-r.Context().Done() }))
	defer srv.Close()
	client := srv.Client()
	client.Timeout = 100 * time.Millisecond
	var last map[string]any
	e := Stream(context.Background(), obj{"id": "m", "baseUrl": srv.URL}, obj{}, "", client, func(o obj) error { last = o; return nil })
	if e != nil || last["type"] != "error" || last["retryable"] != true || !strings.Contains(str(last["message"]), "响应头超时") {
		t.Fatal(e, last)
	}
}
