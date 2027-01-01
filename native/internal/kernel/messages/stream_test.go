package messages

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
)

type requestCase struct {
	Name                 string
	Model, Request, Want obj
}
type streamCase struct {
	Name   string
	Raw    string
	Status int
	Frames []obj
	JSON   obj
	Want   []obj
}
type corpus struct {
	Requests []requestCase
	Streams  []streamCase
}

func fixtures(t *testing.T) corpus {
	t.Helper()
	raw, e := os.ReadFile("testdata/messages.json")
	if e != nil {
		t.Fatal(e)
	}
	var c corpus
	if e = json.Unmarshal(raw, &c); e != nil {
		t.Fatal(e)
	}
	return c
}
func normalized(t *testing.T, v any) any {
	t.Helper()
	b, e := json.Marshal(v)
	if e != nil {
		t.Fatal(e)
	}
	var a any
	if e = json.Unmarshal(b, &a); e != nil {
		t.Fatal(e)
	}
	return a
}
func compare(t *testing.T, got, want any) {
	t.Helper()
	g, w := normalized(t, got), normalized(t, want)
	if !reflect.DeepEqual(g, w) {
		t.Fatalf("got: %#v\nwant: %#v", g, w)
	}
}

type roundTrip func(*http.Request) (*http.Response, error)

func (r roundTrip) RoundTrip(q *http.Request) (*http.Response, error) { return r(q) }
func TestRequestContracts(t *testing.T) {
	for _, c := range fixtures(t).Requests {
		t.Run(c.Name, func(t *testing.T) {
			before := normalized(t, c.Request)
			calls := 0
			client := http.Client{Transport: roundTrip(func(req *http.Request) (*http.Response, error) {
				calls++
				wantURL := strings.TrimSuffix(strings.TrimRight(str(c.Model["baseUrl"]), "/"), "/v1") + "/v1/messages"
				if req.Method != "POST" || req.URL.String() != wantURL || req.Header.Get("x-api-key") != "synthetic-key" || req.Header.Get("anthropic-version") != "2023-06-01" || req.Header.Get("Accept") != "text/event-stream" {
					t.Fatal(req.Method, req.URL, req.Header)
				}
				var w obj
				if e := json.NewDecoder(req.Body).Decode(&w); e != nil {
					t.Fatal(e)
				}
				compare(t, w, c.Want)
				return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("data: {\"type\":\"message_stop\"}\n\n"))}, nil
			})}
			var last any
			if e := Stream(context.Background(), c.Model, c.Request, "synthetic-key", &client, func(v obj) error { last = v["type"]; return nil }); e != nil || calls != 1 || last != "finish" {
				t.Fatal(e, calls, last)
			}
			compare(t, c.Request, before)
		})
	}
}
func wire(c streamCase) string {
	if c.Raw != "" {
		return c.Raw
	}
	if c.JSON != nil {
		b, _ := json.Marshal(c.JSON)
		return string(b)
	}
	var sb strings.Builder
	for _, v := range c.Frames {
		b, _ := json.Marshal(v)
		fmt.Fprintf(&sb, "data: %s\r\n\r\n", b)
	}
	return sb.String()
}
func TestEventsOverHTTP(t *testing.T) {
	for _, c := range fixtures(t).Streams {
		t.Run(c.Name, func(t *testing.T) {
			var calls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				if r.URL.Path != "/v1/messages" || r.Method != "POST" || r.Header.Get("x-api-key") != "synthetic-key" {
					t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
				}
				if c.JSON != nil {
					w.Header().Set("Content-Type", "application/json")
				} else {
					w.Header().Set("Content-Type", "text/event-stream")
				}
				if c.Status != 0 {
					w.WriteHeader(c.Status)
				}
				body := wire(c)
				for i := 0; i < len(body); i += 3 {
					_, _ = io.WriteString(w, body[i:min(len(body), i+3)])
					w.(http.Flusher).Flush()
				}
			}))
			defer srv.Close()
			var events []obj
			err := Stream(context.Background(), obj{"id": "m", "baseUrl": srv.URL}, obj{}, "synthetic-key", srv.Client(), func(v obj) error {
				if m := object(v["message"]); m != nil {
					if ts, ok := m["timestamp"].(int64); !ok || ts <= 0 {
						t.Fatal("timestamp not populated")
					}
					delete(m, "timestamp")
				}
				events = append(events, v)
				return nil
			})
			if err != nil || calls.Load() != 1 {
				t.Fatal(err, calls.Load())
			}
			compare(t, events, c.Want)
		})
	}
}
func TestRedirectNeverForwardsCredentialsOrReplays(t *testing.T) {
	var src, dest atomic.Int32
	next := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { dest.Add(1) }))
	defer next.Close()
	first := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		src.Add(1)
		http.Redirect(w, r, next.URL, http.StatusTemporaryRedirect)
	}))
	defer first.Close()
	var ev []obj
	e := Stream(context.Background(), obj{"baseUrl": first.URL}, obj{}, "synthetic-key", first.Client(), func(v obj) error { ev = append(ev, v); return nil })
	if e != nil || src.Load() != 1 || dest.Load() != 0 || len(ev) != 1 || ev[0]["type"] != "error" {
		t.Fatal(e, src.Load(), dest.Load(), ev)
	}
}
func TestAbortAndEmitterBoundaries(t *testing.T) {
	const tail = "data: {\"type\":\"message_stop\"}\n\n"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, tail) }))
	defer server.Close()
	m := obj{"id": "m", "baseUrl": server.URL}
	ctx, cancel := context.WithCancel(context.Background())
	var got []string
	err := Stream(ctx, m, obj{}, "", server.Client(), func(v obj) error {
		got = append(got, str(v["type"]))
		if v["type"] == "start" {
			cancel()
		}
		if v["type"] == "error" && v["code"] != "aborted" {
			t.Fatal(v)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	compare(t, got, []string{"start", "error"})
	sentinel := errors.New("stop consuming")
	got = nil
	err = Stream(context.Background(), m, obj{}, "", server.Client(), func(v obj) error { got = append(got, str(v["type"])); return sentinel })
	if !errors.Is(err, sentinel) {
		t.Fatal(err)
	}
	compare(t, got, []string{"start"})
}
