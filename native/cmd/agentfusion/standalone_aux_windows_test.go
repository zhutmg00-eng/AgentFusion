package main

import (
	"agentfusion/native/internal/client"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// New → save source → configure an independently selected aux model through
// the normal native client. All providers and contents are local fixtures.
func TestGoDesktopAuxRoutingAndHistory(t *testing.T) {
	t.Setenv("PATH", "")
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
	defer cancel()
	var mainCalls, titles, summaries atomic.Int32
	hold := make(chan struct{})
	started := make(chan struct{})
	gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Header.Get("Authorization") != "Bearer fixture" {
			t.Error("credential scope")
			w.WriteHeader(401)
			return
		}
		if r.Method == "GET" && r.URL.Path == "/v1/models" {
			io.WriteString(w, `{"data":[{"id":"main"},{"id":"helper"}]}`)
			return
		}
		var req struct {
			Model    string
			Messages []map[string]any
			Tools    []any
		}
		if r.Method != "POST" || json.NewDecoder(r.Body).Decode(&req) != nil {
			w.WriteHeader(400)
			return
		}
		response := "reply"
		switch req.Model {
		case "main":
			mainCalls.Add(1)
		case "helper":
			if len(req.Tools) != 0 {
				t.Error("aux got tools")
			}
			body, _ := json.Marshal(req.Messages)
			bs := string(body)
			if strings.Contains(bs, "neverSendMe") || strings.Contains(bs, "mail@example.org") {
				t.Error("private data left aux boundary")
			}
			if strings.Contains(bs, "session_summary") {
				summaries.Add(1)
				response = `{"done":[{"text":"replied","ref":2}],"next":[{"text":"check evidence","source":"suggested"}]}`
			} else {
				index := titles.Add(1)
				response = "验收路由检查"
				if index == 2 {
					close(started)
					select {
					case <-hold:
					case <-r.Context().Done():
						return
					}
				}
			}
		default:
			t.Errorf("wrong actor %s", req.Model)
		}
		json.NewEncoder(w).Encode(map[string]any{"id": "s", "choices": []any{map[string]any{"index": 0, "message": map[string]any{"role": "assistant", "content": response}, "finish_reason": "stop"}}, "usage": map[string]any{"prompt_tokens": 9, "completion_tokens": 3, "total_tokens": 12}})
	}))
	defer gw.Close()
	root := filepath.Join(t.TempDir(), "auxroot")
	f := parseFlagsFrom([]string{"--go-backend", "--data-root", root})
	_, launch, e := backendFor(f)
	if e != nil {
		t.Fatal(e)
	}
	server, e := launch(ctx)
	if e != nil {
		t.Fatal(e)
	}
	defer func() { server.Shutdown() }()
	api, e := client.New(server.BaseURL, server.Token)
	if e != nil {
		t.Fatal(e)
	}
	provider, base, key := "custom", gw.URL+"/v1", "fixture"
	if _, e = api.UpdateSettings(ctx, client.UpdateSettingsRequest{Provider: &provider, GatewayURL: &base, APIKey: &key}); e != nil {
		t.Fatal(e)
	}
	settings := &client.AuxSettings{ModelID: "helper", RecapEnabled: true, Recap: &client.AuxRecapConfig{IdleDelayMs: 75, DisplayIntervalHours: 72}, Prices: &client.AuxPricePair{}, DailyCounts: map[string]int{"title": 5, "session_summary": 5, "reflection": 0}}
	got, e := api.UpdateSettings(ctx, client.UpdateSettingsRequest{Aux: settings})
	if e != nil || got.Aux == nil || got.Aux.ModelID != "helper" {
		t.Fatalf("save explicit aux: %v", e)
	}
	create := func(id, prompt, title string) *client.Session {
		t.Helper()
		s, e := api.CreateSession(ctx, client.CreateSessionRequest{RequestID: strings.Repeat(id, 32), Prompt: prompt, Title: title, Model: "main"})
		if e != nil {
			t.Fatal(e)
		}
		return s
	}
	wait := func(sid string, ok func(*client.Session) bool) {
		t.Helper()
		for ctx.Err() == nil {
			s, e := api.Session(ctx, sid)
			if e != nil {
				t.Fatal(e)
			}
			if ok(s) {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatalf("session did not settle: main=%d title=%d recap=%d", mainCalls.Load(), titles.Load(), summaries.Load())
	}
	s := create("a", "检查路由 token=neverSendMe mail@example.org", "")
	wait(s.ID, func(s *client.Session) bool { return !s.Busy && s.Title == "验收路由检查" })
	for _, task := range []string{"verify the result", "check the next stage"} {
		if _, e := api.SendMessage(ctx, s.ID, task, "", ""); e != nil {
			t.Fatal(e)
		}
		wait(s.ID, func(s *client.Session) bool { return !s.Busy })
	}
	var recap *client.SessionRecap
	for ctx.Err() == nil {
		recap, e = api.SessionRecapManual(ctx, s.ID)
		if e != nil {
			t.Fatal(e)
		}
		if recap.Show && recap.Recap != nil {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if recap == nil || recap.Recap == nil || recap.Recap.Covered() != 6 || len(recap.Recap.Sections.Done) != 1 || recap.Recap.Sections.Done[0].Ref != 2 {
		t.Fatal("recap without checked evidence")
	}
	if e = api.AckRecapShown(ctx, s.ID, recap.Recap.ID, true); e != nil {
		t.Fatal(e)
	}
	if z, e := api.SessionRecap(ctx, s.ID); e != nil || z.Show {
		t.Fatal("repeat auto-show", e)
	}
	locked := create("b", "测试手工命名与迟到答复", "")
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal("late fixture")
	}
	if _, e = api.Do(ctx, "PATCH", "/api/sessions/"+locked.ID, map[string]string{"title": "手动标题"}); e != nil { // API may protect active runs; wait for main first.
		wait(locked.ID, func(s *client.Session) bool { return !s.Busy })
		if _, e = api.Do(ctx, "PATCH", "/api/sessions/"+locked.ID, map[string]string{"title": "手动标题"}); e != nil {
			t.Fatal(e)
		}
	}
	close(hold)
	wait(locked.ID, func(s *client.Session) bool { return !s.Busy && s.Title == "手动标题" })
	fixed := create("c", "第三个任务", "固定标题")
	wait(fixed.ID, func(s *client.Session) bool { return !s.Busy })
	if e = server.Shutdown(); e != nil {
		t.Fatal(e)
	}
	server, e = launch(ctx)
	if e != nil {
		t.Fatal(e)
	}
	api, e = client.New(server.BaseURL, server.Token)
	if e != nil {
		t.Fatal(e)
	}
	rr, e := api.SessionRecapManual(ctx, s.ID)
	if e != nil || !rr.Show || rr.Recap.ID != recap.Recap.ID {
		t.Fatal("lost recap", e)
	}
	x, e := api.Settings(ctx)
	if e != nil || x.Aux == nil || x.Aux.Usage == nil || x.Aux.Usage.Spent.Calls != 3 {
		t.Fatalf("ledger after restart: %v", e)
	}
	if mainCalls.Load() != 5 || titles.Load() != 2 || summaries.Load() != 1 {
		t.Errorf("actual main/title/summary %d/%d/%d", mainCalls.Load(), titles.Load(), summaries.Load())
	}
	file, e := os.ReadFile(filepath.Join(root, "data", "go-pilot.db"))
	if e != nil || strings.Contains(string(file), "Bearer fixture") {
		t.Fatal("credential stored in cleartext")
	}
	t.Log(fmt.Sprintf("Go process=%d main=%d title=%d recap=%d; PATH empty, zero tool access, restart no replay", server.PID, mainCalls.Load(), titles.Load(), summaries.Load()))
}
