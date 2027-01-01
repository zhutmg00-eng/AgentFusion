package chat

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestSharedRequests(t *testing.T) {
	var cs []struct {
		Name                 string
		Model, Request, Want obj
	}
	b, e := os.ReadFile("testdata/requests.json")
	if e != nil {
		t.Fatal(e)
	}
	if e = json.Unmarshal(b, &cs); e != nil {
		t.Fatal(e)
	}
	for _, c := range cs {
		t.Run(c.Name, func(t *testing.T) {
			got, e := BuildBody(c.Model, c.Request)
			if e != nil {
				t.Fatal(e)
			}
			encoded, _ := json.Marshal(got)
			var actual obj
			json.Unmarshal(encoded, &actual)
			if !reflect.DeepEqual(actual, c.Want) {
				t.Fatalf("body mismatch for synthetic case %s: %s", c.Name, encoded)
			}
		})
	}
}
func TestHTTPBoundaries(t *testing.T) {
	for _, code := range []int{400, 401, 408, 429, 500, 503} {
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			if r.Method != "POST" || r.URL.Path != "/v1/chat/completions" || r.Header.Get("Authorization") != "Bearer fixture-key" || r.Header.Get("Accept") != "text/event-stream" {
				t.Error("wrong request contract")
			}
			w.WriteHeader(code)
			io.WriteString(w, "secret: fixture-key")
		}))
		var got []obj
		e := Stream(context.Background(), obj{"id": "fixture", "baseUrl": srv.URL + "/v1"}, obj{"messages": []any{}}, "fixture-key", srv.Client(), func(o obj) error { got = append(got, o); return nil })
		srv.Close()
		if e != nil || calls.Load() != 1 || len(got) != 1 || got[0]["code"] != code || got[0]["retryable"] != (code == 408 || code == 429 || code >= 500) || strings.Contains(str(got[0]["message"]), "fixture-key") {
			t.Fatalf("HTTP %d: invalid count/classification/redaction", code)
		}
	}
	var from, to atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { to.Add(1) }))
	defer target.Close()
	source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { from.Add(1); http.Redirect(w, r, target.URL, 307) }))
	defer source.Close()
	var events []obj
	cb := func(o obj) error { events = append(events, o); return nil }
	if err := Stream(context.Background(), obj{"baseUrl": source.URL}, obj{}, "fixture-key", source.Client(), cb); err != nil || len(events) != 1 || events[0]["type"] != "error" || from.Load() != 1 || to.Load() != 0 {
		t.Fatal("redirect replay or wrong classifier")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	events = nil
	Stream(ctx, obj{"baseUrl": source.URL}, obj{}, "", source.Client(), cb)
	if events[0]["code"] != "aborted" || from.Load() != 1 {
		t.Fatal("pre-abort leaked request")
	}
	var reached atomic.Int32
	cancelled := make(chan struct{})
	late := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		reached.Add(1)
		<-r.Context().Done()
		close(cancelled)
	}))
	defer late.Close()
	ctx, stop := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer stop()
	events = nil
	Stream(ctx, obj{"baseUrl": late.URL}, obj{}, "", late.Client(), cb)
	if len(events) != 1 || events[0]["code"] != "aborted" || reached.Load() != 1 {
		t.Fatal("deadline")
	}
	select {
	case <-cancelled:
	case <-time.After(time.Second):
		t.Fatal("request not cancelled")
	}
}
