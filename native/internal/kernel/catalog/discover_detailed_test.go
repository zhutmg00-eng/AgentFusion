package catalog

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestDiscoverDetailedStatusTimeoutAndCancel(t *testing.T) {
	t.Run("success-returns-url-status-models", func(t *testing.T) {
		client := &http.Client{Transport: transport(func(r *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: 200,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(strings.NewReader(`{"data":[{"id":"m1"}]}`)),
			}, nil
		})}
		res := DiscoverDetailed(context.Background(), Config{Provider: "openai", Base: "https://api.openai.com/v1", Key: "sk-test"}, DiscoverOptions{}, client)
		if !res.OK || res.Status != 200 || res.URL != "https://api.openai.com/v1/models" || len(res.Models) != 1 || res.Canceled {
			t.Fatalf("unexpected success result: %+v", res)
		}
	})

	t.Run("http-error-preserves-status", func(t *testing.T) {
		client := &http.Client{Transport: transport(func(r *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: 503,
				Header:     http.Header{},
				Body:       io.NopCloser(strings.NewReader("")),
			}, nil
		})}
		res := DiscoverDetailed(context.Background(), Config{Provider: "openai", Base: "https://api.openai.com/v1", Key: "sk-test"}, DiscoverOptions{}, client)
		if res.OK || res.Status != 503 || res.Error != "HTTP 503" || res.Canceled {
			t.Fatalf("unexpected http error result: %+v", res)
		}
	})

	t.Run("caller-cancel-sets-canceled-flag", func(t *testing.T) {
		entered := make(chan struct{})
		client := &http.Client{Transport: transport(func(r *http.Request) (*http.Response, error) {
			close(entered)
			<-r.Context().Done()
			return nil, r.Context().Err()
		})}
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan DiscoverResult, 1)
		go func() {
			done <- DiscoverDetailed(ctx, Config{Provider: "openai", Base: "https://api.openai.com/v1", Key: "sk-test"}, DiscoverOptions{Timeout: 5 * time.Second}, client)
		}()
		select {
		case <-entered:
			cancel()
		case <-time.After(time.Second):
			cancel()
			t.Fatal("discover did not start")
		}
		res := <-done
		if res.OK || !res.Canceled || res.Error != "canceled" || !errors.Is(res.cause, context.Canceled) {
			t.Fatalf("expected canceled result, got %+v", res)
		}
	})

	t.Run("timeout-distinguished-from-cancel", func(t *testing.T) {
		client := &http.Client{Transport: transport(func(r *http.Request) (*http.Response, error) {
			<-r.Context().Done()
			return nil, r.Context().Err()
		})}
		res := DiscoverDetailed(context.Background(), Config{Provider: "openai", Base: "https://api.openai.com/v1", Key: "sk-test"}, DiscoverOptions{Timeout: 40 * time.Millisecond}, client)
		if res.OK || res.Canceled || !strings.HasPrefix(res.Error, "timeout after ") || !errors.Is(res.cause, context.DeadlineExceeded) {
			t.Fatalf("expected timeout result, got %+v", res)
		}
	})
}
