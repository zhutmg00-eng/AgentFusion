//go:build windows

package main

import (
	"agentfusion/native/internal/app"
	"agentfusion/native/internal/client"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestPilotDeletionScrubsReplayAcrossRestart(t *testing.T) {
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "POST" && r.URL.Path == "/v1/chat/completions" {
			w.Header().Set("Content-Type", "application/json")
			body, _ := io.ReadAll(r.Body)
			text := "KEEP-OTHER-FIXTURE-128"
			if bytes.Contains(body, []byte("REMOVE-ONLY-THIS-FIXTURE-927")) {
				text = "REMOVE-ONLY-THIS-FIXTURE-927"
			}
			fmt.Fprintf(w, `{"choices":[{"message":{"content":%q},"finish_reason":"stop"}]}`, text)
			return
		}
		if r.URL.Path != "/v1/models" || r.Method != "GET" {
			t.Error("unexpected route")
			w.WriteHeader(400)
			return
		}
		w.Header().Set("X-AgentFusion-Pilot-Fixture", "1")
		fmt.Fprint(w, `{"data":[{"id":"pilot-chat"}]}`)
	}))
	defer mock.Close()
	root := filepath.Join(t.TempDir(), "go-migration-pilot-delete")
	o := flags{nativePilot: true, dataRoot: root, pilotEndpoint: mock.URL + "/v1"}
	open := func() (*app.Service, *client.Client) {
		t.Helper()
		_, launch, e := backendFor(o)
		if e != nil {
			t.Fatal(e)
		}
		v, e := launch(t.Context())
		if e != nil {
			t.Fatal(e)
		}
		t.Cleanup(func() { v.Shutdown() })
		c, e := client.New(v.BaseURL, v.Token)
		if e != nil {
			t.Fatal(e)
		}
		return v, c
	}
	v, c := open()
	const sensitive = "REMOVE-ONLY-THIS-FIXTURE-927"
	const keep = "KEEP-OTHER-FIXTURE-128"
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	stream, e := c.Events(ctx, "")
	if e != nil {
		t.Fatal(e)
	}
	defer stream.Close()
	if f, er := stream.Next(); er != nil || !f.OnlyID {
		t.Fatal("no initial cursor", er)
	}
	for _, x := range []struct{ id, title string }{{"gone", sensitive}, {"other", keep}} {
		_, er := c.Do(ctx, "POST", "/api/sessions", map[string]any{"session_id": x.id, "title": x.title, "prompt": x.title, "project_id": "pilot-project"})
		if er != nil {
			t.Fatal(er)
		}
		for {
			frame, er := stream.Next()
			if er != nil {
				t.Fatal("missing completion event", x.id, er)
			}
			var v struct{ Topic string }
			_ = json.Unmarshal([]byte(frame.Data), &v)
			if v.Topic == "session."+x.id+".updated" {
				break
			}
		}
	}
	stream.Close()
	path := filepath.Join(root, "pilot-events.json")
	old, e := os.ReadFile(path)
	if e != nil || !bytes.Contains(old, []byte(sensitive)) || !bytes.Contains(old, []byte(keep)) {
		t.Fatal("fixture did not populate both stored payloads", e)
	}
	if e = c.DeleteSession(t.Context(), "gone"); e != nil {
		t.Fatal(e)
	}
	assertClean := func(c *client.Client) {
		t.Helper()
		b, e := os.ReadFile(path)
		if e != nil || bytes.Contains(b, []byte(sensitive)) || !bytes.Contains(b, []byte(keep)) {
			t.Fatal("replay snapshot retained deleted payload or lost peer", e)
		}
		var rows []struct{ Seq uint64 }
		if e = json.Unmarshal(b, &rows); e != nil || len(rows) < 2 {
			t.Fatal(e)
		}
		ctx, cancel := context.WithTimeout(t.Context(), 6*time.Second)
		defer cancel()
		stream, e := c.Events(ctx, "0")
		if e != nil {
			t.Fatal(e)
		}
		defer stream.Close()
		peer := false
		for _, r := range rows {
			frame, er := stream.Next()
			if er != nil || fmt.Sprint(r.Seq) != frame.ID || bytes.Contains([]byte(frame.Data), []byte(sensitive)) {
				t.Fatal("replay leaked payload or cursor gap", frame.ID, er)
			}
			if bytes.Contains([]byte(frame.Data), []byte(keep)) {
				peer = true
			}
		}
		if !peer {
			t.Fatal("peer's data omitted")
		}
		if _, e = c.Session(ctx, "gone"); e == nil {
			t.Fatal("deleted session returned")
		}
	}
	assertClean(c)
	if e = v.Shutdown(); e != nil {
		t.Fatal(e)
	}
	// Simulate power loss after SQLite commits deletion but before event-file rename.
	// Synthetic disk snapshot deliberately contains the old content until next open.
	if e = os.WriteFile(path, old, 0600); e != nil {
		t.Fatal(e)
	}
	v, c = open()
	assertClean(c)
	if e = v.Shutdown(); e != nil {
		t.Fatal(e)
	}
}
