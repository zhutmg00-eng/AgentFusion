package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestPairedRoutesPurposesAndSingleAccounting(t *testing.T) {
	type expected struct {
		path, key string
		noTools   bool
	}
	var mu sync.Mutex
	seen := map[string]expected{}
	bads := 0
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var b Obj
		json.NewDecoder(r.Body).Decode(&b)
		id, _ := b["model"].(string)
		mu.Lock()
		want, ok := seen[id]
		mu.Unlock()
		_, h := b["tools"]
		auth := r.Header.Get("Authorization")
		if r.Header.Get("x-api-key") != "" {
			auth = r.Header.Get("x-api-key")
		}
		if !ok || want.path != r.URL.Path || want.key != auth || h == want.noTools {
			mu.Lock()
			bads++
			mu.Unlock()
		}
		n.Add(1)
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/chat/completions":
			fmt.Fprint(w, `{"choices":[{"message":{"content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":3,"completion_tokens":2}}`)
		case "/v1/responses":
			fmt.Fprint(w, `{"status":"completed","output":[{"type":"message","content":[{"type":"output_text","text":"ok"}]}],"usage":{"input_tokens":3,"output_tokens":2}}`)
		case "/v1/messages":
			fmt.Fprint(w, `{"content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn","usage":{"input_tokens":3,"output_tokens":2}}`)
		default:
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()
	var ms []Obj
	var jobs []struct{ id, purpose string }
	for i, api := range []string{"openai-completions", "openai-responses", "anthropic-messages"} {
		for j, p := range []string{"main", "Title", "Session Summary", "reflection"} {
			id := fmt.Sprintf("fixture-%d-%d", i, j)
			path := []string{"/v1/chat/completions", "/v1/responses", "/v1/messages"}[i]
			key := "Bearer fixture-key"
			if i == 2 {
				key = "fixture-key"
			}
			seen[id] = expected{path, key, j != 0}
			ms = append(ms, Obj{"id": id, "api": api, "baseUrl": srv.URL + "/v1"})
			jobs = append(jobs, struct{ id, purpose string }{id, p})
		}
	}
	bills := map[string]int{}
	g, e := NewWithUsage(ms, "", "fixture-key", srv.Client(), func(r UsageRecord) {
		mu.Lock()
		defer mu.Unlock()
		bills[r.Model]++
		if r.Usage["purpose"] != r.Purpose || r.Usage["total"] != float64(5) {
			bads++
		}
	})
	if e != nil {
		t.Fatal(e)
	}
	var wg sync.WaitGroup
	for _, j := range jobs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			req := Obj{"modelId": j.id, "purpose": j.purpose, "messages": []any{Obj{"role": "user", "content": "ok"}}, "tools": []any{Obj{"name": "read"}}}
			terms := 0
			e := g.Stream(context.Background(), req, func(ev Obj) error {
				switch ev["type"] {
				case "finish":
					terms++
					u := ev["message"].(Obj)["usage"].(Obj)
					if u["purpose"] != Purpose(j.purpose) {
						t.Error("tag drift")
					}
				case "error":
					t.Errorf("unexpected error in %s: %v", j.id, ev)
				}
				return nil
			})
			if e != nil || terms != 1 || len(req["tools"].([]any)) != 1 {
				t.Errorf("terminal or caller mutation for %s", j.id)
			}
		}()
	}
	wg.Wait()
	if bads != 0 || len(bills) != 12 || n.Load() != 12 {
		t.Fatalf("bad=%d bills=%v sends=%d", bads, bills, n.Load())
	}
	for _, b := range bills {
		if b != 1 {
			t.Fatal("double billing")
		}
	}
}
func TestRefreshBindsGeneration(t *testing.T) {
	entered := make(chan struct{})
	resume := make(chan struct{})
	var a, b atomic.Int32
	old := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		if r.Header.Get("Authorization") != "Bearer old-fixture" {
			t.Error("old key mismatch")
		}
		a.Add(1)
		close(entered)
		<-resume
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer old.Close()
	next := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer new-fixture" {
			t.Error("new key mismatch")
		}
		b.Add(1)
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer next.Close()
	model := func(base string) Obj { return Obj{"id": "same", "baseUrl": base, "api": "openai-completions"} }
	g, e := New([]Obj{model(old.URL)}, "same", "old-fixture", old.Client())
	if e != nil {
		t.Fatal(e)
	}
	req := Obj{"messages": []any{}}
	done := make(chan error, 1)
	sink := func(ev Obj) error {
		if ev["type"] == "error" {
			return fmt.Errorf("terminal failure")
		}
		return nil
	}
	go func() { done <- g.Stream(context.Background(), req, sink) }()
	select {
	case <-entered:
	case <-time.After(time.Second * 2):
		close(resume)
		t.Fatal("old request not started")
	}
	if err := g.Replace([]Obj{model(next.URL)}, "same", "new-fixture"); err != nil {
		t.Fatal(err)
	}
	close(resume)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if err := g.Stream(context.Background(), req, sink); err != nil {
		t.Fatal(err)
	}
	if a.Load() != 1 || b.Load() != 1 {
		t.Fatal("duplicate or lost send")
	}
	if err := g.Replace([]Obj{model(next.URL), {"id": "x", "baseUrl": "https://other.invalid"}}, "same", "new-fixture"); err == nil {
		t.Fatal("credential spans origins")
	}
}
