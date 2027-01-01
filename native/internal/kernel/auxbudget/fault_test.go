package auxbudget

import (
	"agentfusion/native/internal/kernel/gateway"
	"agentfusion/native/internal/kernel/persistence"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestCancelBeforeAndAfterDispatch(t *testing.T) {
	var hits atomic.Int32
	entered := make(chan struct{})
	stop := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		close(entered)
		select {
		case <-r.Context().Done():
		case <-stop:
		}
	}))
	defer srv.Close()
	defer close(stop)
	d, _ := dbAt(t)
	defer d.Close()
	g := gw(t, srv, "")
	c, off := context.WithCancel(t.Context())
	l := &faulty{db: d, hook: func(n int) {
		if n == 2 {
			off()
		}
	}}
	s := makeService(t, g, l, cfg(1))
	r, e := s.Generate(c, "before", "title", "s", "u", "")
	if e == nil || hits.Load() != 0 || r.Receipt.State != "released" || r.Receipt.ChargedPico != 0 {
		t.Fatal("pre-dispatch cancellation billed", r, e, hits.Load())
	}
	s = makeService(t, g, d, cfg(1))
	c, off = context.WithCancel(t.Context())
	defer off()
	done := make(chan error, 1)
	go func() { _, e := s.Generate(c, "after", "title", "s", "u", ""); done <- e }()
	<-entered
	off()
	if e := <-done; e == nil {
		t.Fatal("cancellation incorrectly successful")
	}
	x, ok, e := s.Inspect(t.Context(), "after")
	if e != nil || !ok || x.State != "settled" || x.Method != "conservative" || x.Charged != (Tokens{320, 32}) || x.ChargedPico != 384000000 || hits.Load() != 1 {
		t.Fatal(x, ok, e, hits.Load())
	}
}
func TestRebindingBeforeWireAndRollDay(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits.Add(1); answer(w, true) }))
	defer srv.Close()
	d, _ := dbAt(t)
	defer d.Close()
	g := gw(t, srv, "old-binding")
	day := time.Date(2027, 1, 1, 23, 59, 59, 0, time.UTC)
	c := cfg(1)
	c.Now = func() time.Time { return day }
	first := true
	l := &faulty{db: d, hook: func(n int) {
		if first {
			first = false
			if e := g.Replace(models(srv.URL), "main", "new-binding"); e != nil {
				t.Error(e)
			}
		}
	}}
	s := makeService(t, g, l, c)
	r, e := s.Generate(t.Context(), "old", "title", "s", "u", "")
	if e == nil || hits.Load() != 0 || r.Receipt.State != "released" {
		t.Fatal("persisted quote crossed credential rotation", r, e)
	}
	s = makeService(t, g, d, c)
	if _, e := s.Generate(t.Context(), "old", "title", "s", "u", ""); e == nil {
		t.Fatal("released ID not tombstoned")
	}
	_, e = s.Generate(t.Context(), "first", "title", "s", "u", "")
	if e != nil {
		t.Fatal(e)
	}
	d1, e := s.Snapshot(t.Context())
	if e != nil || d1.Day != "2027-01-01" || d1.Calls != 1 {
		t.Fatal(d1, e)
	}
	day = day.Add(2 * time.Second)
	v, e := s.Snapshot(t.Context())
	if e != nil || v.Day != "2027-01-02" || v.Calls != 0 {
		t.Fatal(v, e)
	}
	if _, e := s.Generate(t.Context(), "first", "title", "s", "u", ""); e == nil || hits.Load() != 1 {
		t.Fatal("day rollover replayed prior request", e)
	}
}
func TestActualAboveAdmissionEstimateIsVisibleAndStopsNext(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"choices":[{"message":{"role":"assistant","content":"done"},"finish_reason":"stop"}],"usage":{"prompt_tokens":640,"completion_tokens":32}}`)
	}))
	defer srv.Close()
	d, _ := dbAt(t)
	defer d.Close()
	s := makeService(t, gw(t, srv, ""), d, cfg(.000384))
	r, e := s.Generate(t.Context(), "one", "title", "s", "u", "")
	if e != nil || r.Receipt.ChargedPico != 704000000 {
		t.Fatal(r, e)
	}
	if _, e := s.Generate(t.Context(), "two", "title", "s", "u", ""); e == nil || hits.Load() != 1 {
		t.Fatal("provider-reported overage lost", e)
	}
}
func TestCrashPendingBillingNoReplay(t *testing.T) {
	// The only process forcibly stopped is the test child started below. A
	// genuine outgoing loopback request occurs before the parent stops it.
	if file := os.Getenv("AF_SYNTHETIC_AUX_CRASH_DB"); file != "" {
		if filepath.Base(file) != "go-pilot.db" || !strings.Contains(file, "TestCrashPendingBillingNoReplay") {
			t.Fatal("invalid synthetic recovery root")
		}
		ep := os.Getenv("AF_SYNTHETIC_AUX_GATEWAY")
		if !strings.HasPrefix(ep, "http://127.0.0.1:") {
			t.Fatal("loopback fixture required")
		}
		db, e := persistence.OpenPilotBusiness(file)
		if e != nil {
			t.Fatal(e)
		}
		defer db.Close()
		g, e := gateway.New(models(ep), "main", "", &http.Client{Timeout: 20 * time.Second})
		if e != nil {
			t.Fatal(e)
		}
		s := makeService(t, g, db, cfg(.000384))
		if _, e = s.Generate(t.Context(), "pending", "title", "synthetic-free-text", "SYNTHETIC_PRIVATE_PAYLOAD", ""); e != nil {
			t.Fatal(e)
		}
		return
	}
	var hits atomic.Int32
	entered := make(chan struct{})
	stop := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if hits.Add(1) == 1 {
			close(entered)
		}
		select {
		case <-stop:
		case <-r.Context().Done():
		}
	}))
	defer srv.Close()
	defer close(stop)
	d, file := dbAt(t)
	if e := d.Close(); e != nil {
		t.Fatal(e)
	}
	exe, e := os.Executable()
	if e != nil {
		t.Fatal(e)
	}
	helper, done := context.WithTimeout(t.Context(), 15*time.Second)
	defer done()
	cmd := exec.CommandContext(helper, exe, "-test.run=^TestCrashPendingBillingNoReplay$", "-test.count=1")
	cmd.Env = append(os.Environ(), "AF_SYNTHETIC_AUX_CRASH_DB="+file, "AF_SYNTHETIC_AUX_GATEWAY="+srv.URL)
	if e = cmd.Start(); e != nil {
		t.Fatal(e)
	}
	stopped := false
	defer func() {
		if !stopped {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	}()
	select {
	case <-entered:
	case <-helper.Done():
		t.Fatal("helper never dispatched")
	}
	if e = cmd.Process.Kill(); e != nil {
		t.Fatal(e)
	}
	_ = cmd.Wait()
	stopped = true
	d, e = persistence.OpenPilotBusiness(file)
	if e != nil {
		t.Fatal(e)
	}
	defer d.Close()
	s := makeService(t, gw(t, srv, ""), d, cfg(.000384))
	r, exists, e := s.Inspect(t.Context(), "pending")
	if e != nil || !exists || r.State != "sent" {
		t.Fatal(r, exists, e)
	}
	v, e := s.Snapshot(t.Context())
	if e != nil || v.Held != 1 || v.PendingPico != 384000000 {
		t.Fatal(v, e)
	}
	for _, id := range []string{"pending", "different"} {
		if _, e = s.Generate(t.Context(), id, "title", "x", "y", ""); e == nil {
			t.Fatal("allowed ambiguous replay or double booking")
		}
	}
	if hits.Load() != 1 {
		t.Fatal("unexpected second dispatch")
	}
	if e = d.UpdatePilotAux(t.Context(), func(b json.RawMessage) (json.RawMessage, error) {
		if strings.Contains(string(b), "SYNTHETIC_PRIVATE_PAYLOAD") || strings.Contains(string(b), "synthetic-free-text") {
			return nil, errors.New("prompt stored in ledger")
		}
		return nil, nil
	}); e != nil {
		t.Fatal(e)
	}
}
