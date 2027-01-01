package gateway

import (
	"agentfusion/native/internal/kernel/catalog"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func TestLateRefreshAndRetiredKey(t *testing.T) {
	entered := make(chan struct{})
	release := make(chan struct{})
	var a, b atomic.Int32
	mk := func(slow bool, key string, n *atomic.Int32) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") != "Bearer "+key {
				t.Error("wrong generation credentials")
			}
			switch r.URL.Path {
			case "/v1/models":
				if slow {
					close(entered)
					<-release
				}
				fmt.Fprint(w, `{"data":[{"id":"same"}]}`)
			case "/v1/chat/completions":
				n.Add(1)
				fmt.Fprint(w, "data: [DONE]\n\n")
			default:
				w.WriteHeader(404)
			}
		}))
	}
	old, newer := mk(true, "key-old-fixture", &a), mk(false, "key-new-fixture", &b)
	defer old.Close()
	defer newer.Close()
	r := NewRuntime(nil, nil)
	one := make(chan error, 1)
	go func() {
		one <- r.Refresh(context.Background(), catalog.Config{Provider: "custom", Base: old.URL + "/v1", Key: "key-old-fixture"}, "same")
	}()
	select {
	case <-entered:
	case <-time.After(time.Second * 2):
		close(release)
		t.Fatal("no probe")
	}
	e := r.Refresh(context.Background(), catalog.Config{Provider: "custom", Base: newer.URL + "/v1", Key: "key-new-fixture"}, "same")
	close(release)
	if e != nil || <-one == nil {
		t.Fatal("stale probe crossed revision")
	}
	res, e := r.Gateway().GenerateOnce(context.Background(), Obj{"purpose": "title", "messages": []any{}, "modelId": "same"})
	if e != nil || !res.OK || a.Load() != 0 || b.Load() != 1 {
		t.Fatal("model generation drift", res, e, a.Load(), b.Load())
	}
}
