package gateway

import (
	"context"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type fakeHTTP func(*http.Request) (*http.Response, error)

func (f fakeHTTP) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func TestAbortIgnoresLateTransport(t *testing.T) {
	entered := make(chan struct{})
	free := make(chan struct{})
	finished := make(chan struct{})
	var count, charge atomic.Int32
	cl := &http.Client{Transport: fakeHTTP(func(*http.Request) (*http.Response, error) {
		close(entered)
		<-free
		defer close(finished)
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"text/event-stream"}}, Body: io.NopCloser(strings.NewReader("data: [DONE]\n\n"))}, nil
	})}
	g, e := NewWithUsage([]Obj{{"id": "test", "baseUrl": "http://127.0.0.1/v1"}}, "test", "", cl, func(UsageRecord) { charge.Add(1) })
	if e != nil {
		t.Fatal(e)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- g.Stream(ctx, Obj{"messages": []any{}}, func(e Obj) error {
			count.Add(1)
			if e["code"] != "aborted" {
				t.Errorf("late event: %v", e["type"])
			}
			return nil
		})
	}()
	<-entered
	cancel()
	select {
	case e := <-done:
		if e != nil {
			t.Fatal(e)
		}
	case <-time.After(time.Second):
		close(free)
		t.Fatal("consumer blocked by provider")
	}
	close(free)
	<-finished
	if n := count.Load(); n != 1 || charge.Load() != 0 {
		t.Fatalf("events=%d charge=%d", n, charge.Load())
	}
}
