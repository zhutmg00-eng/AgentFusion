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
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func dbAt(t *testing.T) (*persistence.DB, string) {
	t.Helper()
	f := filepath.Join(t.TempDir(), "go-pilot.db")
	db, e := persistence.OpenPilotBusiness(f)
	if e != nil {
		t.Fatal(e)
	}
	return db, f
}
func models(base string) []gateway.Obj {
	return []gateway.Obj{{"id": "main", "api": "openai-completions", "baseUrl": base}, {"id": "aux", "api": "openai-completions", "baseUrl": base}}
}
func gw(t *testing.T, s *httptest.Server, key string) *gateway.Gateway {
	t.Helper()
	g, e := gateway.New(models(s.URL), "main", key, s.Client())
	if e != nil {
		t.Fatal(e)
	}
	return g
}
func cfg(limit float64) Config {
	return Config{ModelID: "aux", Prices: &Prices{1, 2}, MoneyLimit: &limit}
}
func makeService(t *testing.T, g *gateway.Gateway, db Ledger, conf Config) *Service {
	t.Helper()
	s, e := New(g, db, conf)
	if e != nil {
		t.Fatal(e)
	}
	return s
}
func answer(w http.ResponseWriter, usage bool) {
	w.Header().Set("Content-Type", "application/json")
	raw := map[string]any{"model": "aux", "choices": []any{map[string]any{"index": 0, "message": map[string]any{"role": "assistant", "content": "done"}, "finish_reason": "stop"}}}
	if usage {
		raw["usage"] = map[string]any{"prompt_tokens": 12, "completion_tokens": 3, "total_tokens": 15}
	}
	_ = json.NewEncoder(w).Encode(raw)
}
func TestSameNodePlans(t *testing.T) {
	b, e := os.ReadFile("testdata/plans.json")
	if e != nil {
		t.Fatal(e)
	}
	var cs []struct {
		Name, Purpose, System, User, Keep string
		Want                              Plan
	}
	if e = json.Unmarshal(b, &cs); e != nil {
		t.Fatal(e)
	}
	s := Service{caps: defaults}
	for _, c := range cs {
		t.Run(c.Name, func(t *testing.T) {
			if v := s.Plan(c.Purpose, c.System, c.User, c.Keep); v != c.Want {
				t.Fatal(v, c.Want)
			}
		})
	}
}
func TestUnconfiguredIsZeroNetwork(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits.Add(1); answer(w, true) }))
	defer srv.Close()
	d, _ := dbAt(t)
	defer d.Close()
	g := gw(t, srv, "")
	for _, c := range []Config{{}, {ModelID: "aux"}, {ModelID: "missing", Prices: &Prices{}}, {ModelID: "aux", Prices: &Prices{-1, 0}}} {
		if _, e := New(g, d, c); e == nil {
			t.Fatal(c)
		}
	}
	s := makeService(t, g, d, cfg(1))
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, e := s.Generate(ctx, "x", "title", "s", "u", ""); e == nil {
		t.Fatal("pre-cancelled")
	}
	for _, p := range []string{"main", "never"} {
		if _, e := s.Generate(t.Context(), "x", p, "s", "u", ""); e == nil {
			t.Fatal("unknown purpose")
		}
	}
	if _, e := s.Generate(t.Context(), "x", "title", strings.Repeat("中", 320), "u", ""); e == nil {
		t.Fatal("oversized prompt")
	}
	v, e := s.Snapshot(t.Context())
	if e != nil || hits.Load() != 0 || v.Held != 0 || v.Calls != 0 || v.SpentPico != 0 {
		t.Fatal(e, v, hits.Load())
	}
}
func TestConcurrentReservationsAndMissingUsage(t *testing.T) {
	var hits atomic.Int32
	entered := make(chan struct{}, 3)
	release := make(chan struct{})
	released := false
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		var b map[string]any
		json.NewDecoder(r.Body).Decode(&b)
		if b["model"] != "aux" || len(asTools(b["tools"])) > 0 || (b["max_tokens"] != float64(32) && b["max_completion_tokens"] != float64(32)) {
			t.Error("wire policy", b)
		}
		entered <- struct{}{}
		select {
		case <-r.Context().Done():
			return
		case <-release:
		}
		answer(w, false)
	}))
	defer func() {
		if !released {
			close(release)
		}
		srv.Close()
	}()
	d, f := dbAt(t)
	s := makeService(t, gw(t, srv, "synthetic-key"), d, cfg(.001152))
	const n = 48
	var wg sync.WaitGroup
	errCh := make(chan error, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, e := s.Generate(t.Context(), fmt.Sprintf("r-%d", i), "title", "s", "u", "head")
			errCh <- e
		}(i)
	}
	for i := 0; i < 3; i++ {
		select {
		case <-entered:
		case <-time.After(5 * time.Second):
			t.Fatal("three reservations did not run")
		}
	}
	// Out-of-order concurrent callers all test the same money ceiling.
	for i := 0; i < n-3; i++ {
		select {
		case e := <-errCh:
			if e == nil || e.Error() != "money_limit" {
				t.Fatal(e)
			}
		case <-time.After(6 * time.Second):
			t.Fatal("failed to deny oversubscription")
		}
	}
	v, e := s.Snapshot(t.Context())
	if e != nil || v.Held != 3 || v.PendingPico != 1152000000 || hits.Load() != 3 {
		t.Fatal(v, e, hits.Load())
	}
	close(release)
	released = true
	wg.Wait()
	for i := 0; i < 3; i++ {
		if e := <-errCh; e != nil {
			t.Fatal(e)
		}
	}
	v, e = s.Snapshot(t.Context())
	if e != nil || v.Held != 0 || v.Calls != 3 || v.SpentPico != 1152000000 || v.Spent != (Tokens{960, 96}) {
		t.Fatal(v, e)
	}
	if e = d.Close(); e != nil {
		t.Fatal(e)
	}
	d, e = persistence.OpenPilotBusiness(f)
	if e != nil {
		t.Fatal(e)
	}
	defer d.Close()
	s = makeService(t, gw(t, srv, "synthetic-key"), d, cfg(.001152))
	v, e = s.Snapshot(t.Context())
	if e != nil || v.Calls != 3 || v.SpentPico != 1152000000 {
		t.Fatal(v, e)
	}
	if _, e = s.Generate(t.Context(), "new", "title", "s", "u", ""); e == nil || hits.Load() != 3 {
		t.Fatal("restart reset spending", e)
	}
}
func asTools(v any) []any { a, _ := v.([]any); return a }
func TestFrozenEndpointCredentialsAndPrice(t *testing.T) {
	entered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	var h1, h2 atomic.Int32
	old := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h1.Add(1)
		if r.Header.Get("Authorization") != "Bearer old-fixture" {
			t.Error("old credential mismatch")
		}
		once.Do(func() { close(entered) })
		select {
		case <-release:
		case <-r.Context().Done():
			return
		}
		answer(w, true)
	}))
	defer old.Close()
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}()
	next := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h2.Add(1)
		if r.Header.Get("Authorization") != "Bearer new-fixture" {
			t.Error("new credential mismatch")
		}
		answer(w, true)
	}))
	defer next.Close()
	d, _ := dbAt(t)
	defer d.Close()
	g := gw(t, old, "old-fixture")
	s := makeService(t, g, d, cfg(1))
	var result Result
	done := make(chan error, 1)
	go func() { var e error; result, e = s.Generate(t.Context(), "r1", "title", "s", "u", ""); done <- e }()
	<-entered
	if e := g.Replace(models(next.URL), "main", "new-fixture"); e != nil {
		t.Fatal(e)
	}
	if _, e := s.Generate(t.Context(), "r2", "title", "s", "u", ""); e == nil || h2.Load() != 0 {
		t.Fatal("old quote used after provider refresh")
	}
	close(release)
	if e := <-done; e != nil || !result.OK || result.Receipt.ChargedPico != 18000000 || result.Receipt.Method != "measured" {
		t.Fatal(result, e)
	}
	c := cfg(1)
	c.Prices = &Prices{3, 5}
	s = makeService(t, g, d, c)
	res, e := s.Generate(t.Context(), "r2", "session_summary", "s", "u", "tail")
	if e != nil || res.Receipt.ChargedPico != 51000000 || h1.Load() != 1 || h2.Load() != 1 {
		t.Fatal(res, e, h1.Load(), h2.Load())
	}
	if _, e = s.Generate(t.Context(), "r1", "reflection", "different", "u", ""); e == nil || h2.Load() != 1 {
		t.Fatal("replayed settled id")
	}
}

type faulty struct {
	db    Ledger
	fail  int
	calls atomic.Int32
	hook  func(int)
}

func (l *faulty) UpdatePilotAux(ctx context.Context, f func(json.RawMessage) (json.RawMessage, error)) error {
	n := int(l.calls.Add(1))
	if l.hook != nil {
		l.hook(n)
	}
	if n == l.fail {
		return errors.New("injected ledger failure")
	}
	return l.db.UpdatePilotAux(ctx, f)
}
func TestWriteFaultsNeverReplay(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits.Add(1); answer(w, true) }))
	defer srv.Close()
	for _, step := range []int{1, 2, 3} {
		d, _ := dbAt(t)
		l := &faulty{db: d, fail: step}
		s := makeService(t, gw(t, srv, ""), l, cfg(1))
		start := hits.Load()
		_, e := s.Generate(t.Context(), "one", "title", "s", "u", "")
		if e == nil {
			t.Fatal("expected failure at", step)
		}
		status, ok, e := s.Inspect(t.Context(), "one")
		if e != nil {
			t.Fatal(e)
		}
		if step == 1 && (ok || hits.Load() != start) {
			t.Fatal("sent after initial booking failure", status)
		}
		if step == 2 && (status.State != "released" || status.ChargedPico != 0 || hits.Load() != start) {
			t.Fatal("charged before send", status)
		}
		if step == 3 {
			if status.State != "sent" || hits.Load() != start+1 {
				t.Fatal(status)
			}
			if _, e = s.Generate(t.Context(), "one", "title", "s", "u", ""); e == nil || hits.Load() != start+1 {
				t.Fatal("uncertain replay")
			}
		}
		d.Close()
	}
}
