package gateway

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"agentfusion/native/internal/kernel/chat"
	"agentfusion/native/internal/kernel/messages"
	"agentfusion/native/internal/kernel/responses"
)

// All three adapters share one endpoint rule when called directly (without the
// gateway's safeBase): no remote plain http, no userinfo, no query; and a nil
// context is an error rather than a panic.
func TestAdaptersShareEndpointValidation(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hits.Add(1) }))
	defer srv.Close()
	adapters := map[string]Provider{"chat": chat.Stream, "responses": responses.Stream, "messages": messages.Stream}
	for name, stream := range adapters {
		for _, base := range []string{"http://203.0.113.7/v1", "https://user:pw@api.example/v1", "https://api.example/v1?x=1", "ftp://api.example", ""} {
			var got []Obj
			e := stream(context.Background(), Obj{"id": "m", "baseUrl": base}, Obj{}, "k", srv.Client(), func(v Obj) error { got = append(got, v); return nil })
			if e != nil || len(got) != 1 || got[0]["type"] != "error" || got[0]["retryable"] != false {
				t.Fatalf("%s %q: %v %v", name, base, e, got)
			}
		}
		//lint:ignore SA1012 nil context is the case under test
		if e := stream(nil, Obj{"baseUrl": srv.URL}, Obj{}, "", srv.Client(), func(Obj) error { return nil }); e == nil || !strings.Contains(e.Error(), "context") {
			t.Fatalf("%s: nil ctx -> %v", name, e)
		}
	}
	if hits.Load() != 0 {
		t.Fatal("request sent to rejected endpoint")
	}
}
