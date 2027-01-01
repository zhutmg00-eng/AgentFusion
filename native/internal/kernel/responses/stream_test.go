package responses

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type fixture struct {
	Name                     string
	Model, Request, WantBody obj
	Status                   int
	ContentType, Wire        string
	Want                     []any
}

func canonical(t *testing.T, v any) any {
	switch x := v.(type) {
	case []any:
		for i, o := range x {
			x[i] = canonical(t, o)
		}
	case map[string]any:
		for k, o := range x {
			switch k {
			case "timestamp":
				if f, ok := o.(float64); !ok || f <= 0 {
					t.Fatal("missing timestamp")
				}
				delete(x, k)
			case "argumentsError":
				if str, ok := o.(string); ok && strings.HasPrefix(str, "工具参数不是合法 JSON：") {
					x[k] = "<invalid-json>"
				}
			default:
				x[k] = canonical(t, o)
			}
		}
	}
	return v
}
func TestConformance(t *testing.T) {
	paths, e := filepath.Glob("testdata/*.json")
	if e != nil {
		t.Fatal(e)
	}
	var count int
	for _, file := range paths {
		b, e := os.ReadFile(file)
		if e != nil {
			t.Fatal(e)
		}
		var fixtures []fixture
		if e = json.Unmarshal(b, &fixtures); e != nil {
			t.Fatal(e)
		}
		for _, f := range fixtures {
			count++
			t.Run(f.Name, func(t *testing.T) {
				var n atomic.Int32
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					n.Add(1)
					if r.Method != "POST" || r.URL.Path != "/v1/responses" || r.Header.Get("Authorization") != "Bearer api-key-offline" || r.Header.Get("Accept") != "text/event-stream" {
						t.Error("unexpected HTTP metadata")
					}
					var got obj
					if e := json.NewDecoder(r.Body).Decode(&got); e != nil || !reflect.DeepEqual(got, f.WantBody) {
						t.Errorf("body mismatch: got %#v want %#v err %v", got, f.WantBody, e)
					}
					w.Header().Set("Content-Type", f.ContentType)
					w.WriteHeader(f.Status)
					io.WriteString(w, f.Wire)
				}))
				defer server.Close()
				f.Model["baseUrl"] = server.URL + "/v1///"
				var events []any
				e := Stream(context.Background(), f.Model, f.Request, "api-key-offline", server.Client(), func(ev obj) error {
					b, e := json.Marshal(ev)
					if e != nil {
						return e
					}
					var m obj
					if e = json.Unmarshal(b, &m); e != nil {
						return e
					}
					events = append(events, canonical(t, m))
					return nil
				})
				if e != nil || n.Load() != 1 || !reflect.DeepEqual(events, f.Want) {
					t.Fatalf("events %#v\nwant %#v\nrequests %d err %v", events, f.Want, n.Load(), e)
				}
			})
		}
	}
	if count < 18 {
		t.Fatal("missing provider fixtures")
	}
}
func TestRedirectNeverReplays(t *testing.T) {
	var primary, other atomic.Int32
	server2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { other.Add(1) }))
	defer server2.Close()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		primary.Add(1)
		http.Redirect(w, r, server2.URL, http.StatusTemporaryRedirect)
	}))
	defer server.Close()
	var events []obj
	err := Stream(context.Background(), obj{"baseUrl": server.URL}, nil, "fake-token", server.Client(), func(e obj) error { events = append(events, e); return nil })
	if err != nil || primary.Load() != 1 || other.Load() != 0 || len(events) != 1 || events[0]["type"] != "error" || strings.Contains(s(events[0]["message"]), "fake-token") {
		t.Fatal("redirect replay or leaked synthetic credential", err, events)
	}
}
func TestCancelAndConsumerStop(t *testing.T) {
	for _, mode := range []string{"cancel", "consumer"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			closed := make(chan struct{})
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				w.Header().Set("Content-Type", "text/event-stream")
				io.WriteString(w, "data: {\"type\":\"response.output_text.delta\",\"delta\":\"x\"}\n\n")
				w.(http.Flusher).Flush()
				<-r.Context().Done()
				close(closed)
			}))
			defer server.Close()
			sentinel := errors.New("consumer stopped")
			var events []obj
			err := Stream(ctx, obj{"baseUrl": server.URL}, nil, "", server.Client(), func(e obj) error {
				events = append(events, e)
				if e["type"] == "text_delta" {
					if mode == "consumer" {
						return sentinel
					}
					cancel()
				}
				return nil
			})
			select {
			case <-closed:
			case <-time.After(time.Second):
				t.Fatal("upstream stream still active")
			}
			if calls.Load() != 1 {
				t.Fatalf("requests=%d", calls.Load())
			}
			if mode == "consumer" {
				if !errors.Is(err, sentinel) || len(events) != 2 {
					t.Fatal(err, events)
				}
			} else if err != nil || len(events) != 3 || !reflect.DeepEqual(events[2], aborted()) {
				t.Fatal(err, events)
			}
		})
	}
}
