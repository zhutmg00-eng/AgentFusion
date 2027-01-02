package migrationhost

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"agentfusion/native/internal/client"
)

func standaloneOptions(t *testing.T) Options {
	t.Helper()
	return Options{Standalone: true, DataRoot: filepath.Join(t.TempDir(), "isolated"), Open: func(context.Context, string, string, func(string, string, string, any, bool) error) (App, error) {
		return &justSessions{}, nil
	}}
}

func startStandalone(t *testing.T, o Options) *Instance {
	t.Helper()
	p, e := Start(t.Context(), o)
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() {
		if e := p.Shutdown(); e != nil {
			t.Error(e)
		}
	})
	return p
}

func historyRequest(t *testing.T, p *Instance, path string, auth []string, status int) string {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), "GET", p.BaseURL+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, token := range auth {
		req.Header.Add("Authorization", "Bearer "+token)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	wire, err := io.ReadAll(res.Body)
	if err != nil || res.StatusCode != status || strings.Contains(string(wire), p.Token) {
		t.Fatalf("status %d want %d, read error %v", res.StatusCode, status, err)
	}
	return string(wire)
}

func TestStandaloneThreadReplayAndShutdown(t *testing.T) {
	o := standaloneOptions(t)
	p := startStandalone(t, o)
	path := "/api/thread/session%3Aa/events"
	historyRequest(t, p, path, nil, 401)
	historyRequest(t, p, path, []string{p.Token, "bad"}, 401)
	historyRequest(t, p, path+"?access_token="+p.Token, nil, 401)
	historyRequest(t, p, "/api/thread/session%3Aa%2Fb/events", []string{p.Token}, 404)
	for i := 0; i < 18; i++ {
		if err := p.events.publish("session:a", "session.a.message", "server", map[string]int{"n": i}, true); err != nil {
			t.Fatal(err)
		}
	}
	for _, row := range []struct {
		thread, topic string
		persist       bool
	}{{"session:b", "session.b.other", true}, {"session:a", "session.a.turn_event", false}, {"", "global", true}} {
		if err := p.events.publish(row.thread, row.topic, "server", nil, row.persist); err != nil {
			t.Fatal(err)
		}
	}
	if err := p.Shutdown(); err != nil {
		t.Fatal(err)
	}
	token := p.Token
	p = startStandalone(t, o)
	historyRequest(t, p, path, []string{token}, 401)
	raw := historyRequest(t, p, path+"?after_seq=5&limit=12", []string{p.Token}, 200)
	var body struct {
		Thread string `json:"thread_id"`
		Events []struct {
			Thread        string `json:"thread_id"`
			Payload       struct{ N int }
			TS            float64
			Seq           int
			Topic, Sender string
		}
	}
	if err := json.Unmarshal([]byte(raw), &body); err != nil || body.Thread != "session:a" || len(body.Events) != 12 {
		t.Fatal("thread page", err, len(body.Events))
	}
	for i, ev := range body.Events {
		if ev.Thread != "session:a" || ev.TS <= 0 || ev.Seq != i+6 || ev.Payload.N != i+5 || ev.Topic != "session.a.message" || ev.Sender != "server" {
			t.Fatal("bad event", i)
		}
	}
	raw = historyRequest(t, p, path+"?after_seq=18", []string{p.Token}, 200)
	if !strings.Contains(raw, `"events":[]`) {
		t.Fatal("cross-thread or ephemeral replay")
	}
	c, err := client.New(p.BaseURL, p.Token)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	s, err := c.Events(ctx, "16")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, want := range []string{"17", "18", "19", "20", "20"} {
		ev, e := s.Next()
		if e != nil || ev.ID != want || strings.Contains(ev.Data, "turn_event") {
			t.Fatal("replay", want, ev.ID, e)
		}
	}
	if err := p.events.publish("session:a", "session.a.message", "server", nil, true); err != nil {
		t.Fatal(err)
	}
	if ev, e := s.Next(); e != nil || ev.ID != "21" || ev.OnlyID {
		t.Fatal("new event", ev.ID, e)
	}
	if err = p.Shutdown(); err != nil {
		t.Fatal(err)
	}
	if err = p.events.publish("session:a", "late", "server", nil, true); err == nil {
		t.Fatal("accepted after shutdown")
	}
	if p = startStandalone(t, o); p.events.seq != 21 {
		t.Fatal("shutdown lost cursor")
	}
}

func TestStandaloneReplayWindowAndDeletionRecovery(t *testing.T) {
	dir := t.TempDir()
	b, e := newDurableBus(dir)
	if e != nil {
		t.Fatal(e)
	}
	defer b.close()
	if e = b.publish("session:x", "session.x.message", "server", map[string]string{"value": "synthetic-private"}, true); e != nil {
		t.Fatal(e)
	}
	for i := 0; i < maxKeep; i++ {
		if e = b.publish("session:y", "session.y.message", "server", map[string]int{"n": i}, true); e != nil {
			t.Fatal(e)
		}
	}
	// The oldest row is accessible via the thread API, outside the SSE window.
	w := httptest.NewRecorder()
	r := httptest.NewRequest("GET", "/api/thread/session:x/events", nil)
	b.serveThread(w, r)
	if !strings.Contains(w.Body.String(), "synthetic-private") {
		t.Fatal("history truncated")
	}
	b.close()
	b, e = newDurableBus(dir)
	if e != nil {
		t.Fatal(e)
	}
	defer b.close()
	var recovered []string
	for i := 0; i < 2; i++ {
		if e = b.reconcile(t.Context(), func(_ context.Context, sid string) (bool, error) {
			recovered = append(recovered, sid)
			return sid == "x", nil
		}); e != nil {
			t.Fatal(e)
		}
	}
	if len(recovered) != 4 || b.seq != maxKeep+2 {
		t.Fatal("recovery skipped old thread or duplicated deletion", b.seq)
	}
	if e = b.publish("session:x", "session.x.late", "server", nil, false); e == nil {
		t.Fatal("late frame")
	}
	w = httptest.NewRecorder()
	b.serveThread(w, r)
	if strings.Contains(w.Body.String(), "synthetic-private") || strings.Count(w.Body.String(), "session.x.deleted") != 1 {
		t.Fatal("deleted thread exposed")
	}
	page, e := b.journal.ReadPage(t.Context(), "", 0, b.seq, 1)
	if e != nil || len(page) != 1 || string(page[0].Wire) != "null" {
		t.Fatal("tombstone did not scrub payload", e)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	w = httptest.NewRecorder()
	r = httptest.NewRequestWithContext(ctx, "GET", "/api/events?thread=x", nil)
	r.Header.Set("Last-Event-ID", "0")
	// Cancel once the cursor-only frame has been flushed.
	out := &cancelAfterFlush{ResponseRecorder: w, cancel: cancel, remaining: 2}
	b.serveEvents(out, r)
	if strings.Count(w.Body.String(), "id: ") != 2 || strings.Count(w.Body.String(), "session.x.deleted") != 1 || strings.Contains(w.Body.String(), "session.y") {
		t.Fatal("cursor window or filter")
	}
}

type cancelAfterFlush struct {
	*httptest.ResponseRecorder
	cancel    context.CancelFunc
	remaining int
}

func (w *cancelAfterFlush) Flush() {
	w.ResponseRecorder.Flush()
	w.remaining--
	if w.remaining == 0 {
		w.cancel()
	}
}

func TestStandaloneConcurrentOrderAndSlowSubscriber(t *testing.T) {
	b, e := newDurableBus(t.TempDir())
	if e != nil {
		t.Fatal(e)
	}
	defer b.close()
	slow := &subscriber{ch: make(chan envelope, 1)}
	fast := &subscriber{ch: make(chan envelope, 64)}
	b.subs[slow], b.subs[fast] = true, true
	var wg sync.WaitGroup
	for i := 0; i < 32; i++ {
		wg.Go(func() {
			if err := b.publish("session:a", "session.a.message", "s", map[string]string{"id": fmt.Sprint(i)}, true); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if b.subs[slow] || !b.subs[fast] || len(fast.ch) != 32 {
		t.Fatal("backpressure")
	}
	rows, err := b.journal.ReadPage(t.Context(), "", 0, 32, 32)
	if err != nil || len(rows) != 32 {
		t.Fatal(err)
	}
	for i, row := range rows {
		ev := <-fast.ch
		if row.Seq != uint64(i+1) || ev.Seq != row.Seq || string(ev.Wire) != string(row.Wire) {
			t.Fatal("live and persisted order differ")
		}
	}
}

func TestStandaloneFactoryFailureReleasesJournal(t *testing.T) {
	o := standaloneOptions(t)
	bad := o
	bad.Open = func(context.Context, string, string, func(string, string, string, any, bool) error) (App, error) {
		return nil, io.ErrUnexpectedEOF
	}
	if _, e := Start(t.Context(), bad); !errors.Is(e, io.ErrUnexpectedEOF) {
		t.Fatal(e)
	}
	startStandalone(t, o)
}
