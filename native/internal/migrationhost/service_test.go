package migrationhost

import (
	"agentfusion/native/internal/client"
	"context"
	"errors"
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

type justSessions struct{ closed atomic.Int32 }

func (e *justSessions) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/api/sessions" || r.Method != "GET" {
		reject(w, 501, "unsupported test session route")
		return
	}
	writeJSON(w, 200, map[string]any{"sessions": []any{}, "active_project_id": ProjectID})
}
func (e *justSessions) IsPilotDeleted(context.Context, string) (bool, error) { return false, nil }
func (e *justSessions) Close() error                                         { e.closed.Add(1); return nil }
func fixture(t *testing.T) (string, *atomic.Int32) {
	t.Helper()
	calls := new(atomic.Int32)
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Method != "GET" || r.URL.Path != "/v1/models" || r.Header.Get("Authorization") != "" {
			t.Error("unexpected discovery", r.Method, r.URL.Path)
			return
		}
		w.Header().Set("X-AgentFusion-Pilot-Fixture", "1")
		fmt.Fprint(w, `{"data":[{"id":"pilot-chat"}]}`)
	}))
	t.Cleanup(s.Close)
	return s.URL + "/v1", calls
}

func TestRejectExistingRootsBeforeWrites(t *testing.T) {
	base := t.TempDir()
	dir := filepath.Join(base, "go-migration-pilot-unowned")
	if e := os.Mkdir(dir, 0700); e != nil {
		t.Fatal(e)
	}
	old := filepath.Join(dir, "workspace.sqlite")
	if e := os.WriteFile(old, []byte("existing fixture"), 0600); e != nil {
		t.Fatal(e)
	}
	for _, p := range []string{"", base, dir, "go-migration-pilot-relative"} {
		if _, e := PrepareRoot(p); e == nil {
			t.Fatalf("%q erroneously accepted", p)
		}
	}
	entries, _ := os.ReadDir(dir)
	b, _ := os.ReadFile(old)
	if len(entries) != 1 || string(b) != "existing fixture" {
		t.Fatal("existing root was touched")
	}
	allowed := filepath.Join(base, "go-migration-pilot-synthetic")
	if _, e := PrepareRoot(allowed); e != nil {
		t.Fatal(e)
	}
	if _, e := PrepareRoot(allowed); e != nil {
		t.Fatal(e)
	}
	if e := os.Mkdir(filepath.Join(allowed, "data"), 0700); e != nil {
		t.Fatal(e)
	}
	if e := os.WriteFile(filepath.Join(allowed, "data", "fusion.db"), []byte("preexisting"), 0600); e != nil {
		t.Fatal(e)
	}
	if _, e := PrepareRoot(allowed); e == nil {
		t.Fatal("old product DB accepted inside previously marked dir")
	}
	// A copied manifest shouldn't turn an unrelated root into a valid pilot.
	other := filepath.Join(base, "go-migration-pilot-other")
	_ = os.Mkdir(other, 0700)
	m, _ := os.ReadFile(filepath.Join(allowed, markerName))
	_ = os.WriteFile(filepath.Join(other, markerName), m, 0600)
	if _, e := PrepareRoot(other); e == nil {
		t.Fatal("copied identity accepted")
	}
}
func TestVerifyEndpointOnlyOptInMock(t *testing.T) {
	for _, v := range []string{"https://example.invalid/v1", "http://localhost:123/v1", "http://127.0.0.1:123/v1?opt=1", "http://user@127.0.0.1:123/v1", "http://127.0.0.1/v1"} {
		if _, e := validateEndpoint(v); e == nil {
			t.Fatalf("bad endpoint accepted: %s", v)
		}
	}
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, `{"data":[{"id":"pilot-chat"}]}`) }))
	defer s.Close()
	if _, e := VerifyEndpoint(t.Context(), s.URL+"/v1"); e == nil {
		t.Fatal("generic localhost gateway accepted")
	}
	yes, count := fixture(t)
	if _, e := VerifyEndpoint(t.Context(), yes); e != nil || count.Load() != 1 {
		t.Fatal(e, count.Load())
	}
}
func TestRealDesktopClientReplayAndRestart(t *testing.T) {
	endpoint, requests := fixture(t)
	dir := filepath.Join(t.TempDir(), "go-migration-pilot-accept")
	var notify func(string, string, string, any, bool) error
	var impl *justSessions
	o := Options{DataRoot: dir, Endpoint: endpoint, Version: "fixture", Open: func(_ context.Context, root, base string, p func(string, string, string, any, bool) error) (App, error) {
		notify = p
		impl = &justSessions{}
		if root != dir || base != endpoint {
			return nil, errors.New("unexpected fixtures")
		}
		return impl, nil
	}}
	start := func() (*Instance, *client.Client) {
		p, e := Start(t.Context(), o)
		if e != nil {
			t.Fatal(e)
		}
		t.Cleanup(func() { _ = p.Shutdown() })
		c, e := client.New(p.BaseURL, p.Token)
		if e != nil {
			t.Fatal(e)
		}
		return p, c
	}
	p, c := start()
	// Same data cannot be opened by a second writer while this one is live.
	if dup, e := Start(t.Context(), o); e == nil {
		dup.Shutdown()
		t.Fatal("duplicate writer")
	}
	for _, a := range []struct {
		path, token, origin, host string
		want                      int
	}{{"/api/health", "", "", "", 401}, {"/api/health", "bad", "", "", 401}, {"/api/health", p.Token, "https://example.invalid", "", 403}, {"/api/health", p.Token, "", "example.invalid:123", 403}, {"/", p.Token, "", "", 404}, {"/api/settings", p.Token, "", "", 200}, {"/api/unavailable", p.Token, "", "", 501}} {
		req, _ := http.NewRequest("GET", p.BaseURL+a.path, nil)
		if a.token != "" {
			req.Header.Set("Authorization", "Bearer "+a.token)
		}
		if a.origin != "" {
			req.Header.Set("Origin", a.origin)
		}
		if a.host != "" {
			req.Host = a.host
		}
		res, e := http.DefaultClient.Do(req)
		if e != nil {
			t.Fatal(e)
		}
		res.Body.Close()
		if res.StatusCode != a.want {
			t.Errorf("%s status=%d want=%d", a.path, res.StatusCode, a.want)
		}
	}
	h, e := c.Health(t.Context())
	if e != nil || h.Kernel != "go-pilot" || !h.Gateway.OK || h.Model != ModelID {
		t.Fatal(h, e)
	}
	pr, e := c.Projects(t.Context())
	if e != nil || len(pr.Projects) != 1 || pr.Projects[0].ID != ProjectID {
		t.Fatal(pr, e)
	}
	m, e := c.Models(t.Context())
	if e != nil || len(m.Data) != 1 || m.CurrentModel != ModelID {
		t.Fatal(m, e)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	stream, e := c.Events(ctx, "")
	if e != nil {
		t.Fatal(e)
	}
	f, e := stream.Next()
	if e != nil || !f.OnlyID || f.ID != "0" {
		t.Fatal("fresh cursor", f, e)
	}
	for i, keep := range []bool{true, false, true} {
		if e = notify("session:a", "session.a.event", "pilot", map[string]int{"n": i}, keep); e != nil {
			t.Fatal(e)
		}
		f, e = stream.Next()
		if e != nil || f.Persistent != keep || !strings.Contains(f.Data, fmt.Sprintf("\"n\":%d", i)) {
			t.Fatal(i, f, e)
		}
	}
	stream.Close()
	if e = p.Shutdown(); e != nil || impl.closed.Load() != 1 {
		t.Fatal(e, impl.closed.Load())
	}
	if e = p.Shutdown(); e != nil || impl.closed.Load() != 1 {
		t.Fatal("not idempotent", e)
	}
	if e = notify("session:a", "late", "pilot", nil, true); e == nil {
		t.Fatal("write after shutdown")
	}
	old := p.Token
	p, c = start()
	if p.Token == old {
		t.Fatal("token persisted on restart")
	}
	s, e := c.Events(ctx, "1")
	if e != nil {
		t.Fatal(e)
	}
	defer s.Close()
	f, e = s.Next()
	if e != nil || f.ID != "2" || !strings.Contains(f.Data, "\"n\":2") {
		t.Fatal("persistent replay", f, e)
	}
	f, e = s.Next()
	if e != nil || !f.OnlyID || f.ID != "2" {
		t.Fatal("resume cursor", f, e)
	}
	if requests.Load() != 2 {
		t.Fatal("unexpected model calls on startup/duplicate", requests.Load())
	}
}
func TestIsolateSlowSubscriberAndMalformedHistory(t *testing.T) {
	dir := t.TempDir()
	b, e := newBus(dir)
	if e != nil {
		t.Fatal(e)
	}
	slow := &subscriber{ch: make(chan envelope, 1)}
	b.subs[slow] = true
	for i := 0; i < 3; i++ {
		if e = b.publish("session:x", "topic", "pilot", i, false); e != nil {
			t.Fatal(e)
		}
	}
	if b.subs[slow] || b.seq != 0 {
		t.Fatal("slow stream retained or ephemeral persisted")
	}
	if !matchTopic("a", "session:a") || !matchTopic("a", "") || matchTopic("a", "session:b") {
		t.Fatal("thread filter")
	}
	if e = b.publish("a", "topic", "pilot", map[string]string{"x": strings.Repeat("x", maxEvent+1)}, true); e == nil || b.seq != 0 {
		t.Fatal("oversize advanced cursor")
	}
	if e = os.WriteFile(b.file, []byte("{bad"), 0600); e != nil {
		t.Fatal(e)
	}
	if _, e = newBus(dir); e == nil {
		t.Fatal("malformed snapshot silently reset")
	}
	raw, _ := os.ReadFile(b.file)
	if string(raw) != "{bad" {
		t.Fatal("corrupt state rewritten")
	}
}
func TestSessionFactoryFailureReleasesOwner(t *testing.T) {
	url, _ := fixture(t)
	dir := filepath.Join(t.TempDir(), "go-migration-pilot-fail")
	o := Options{DataRoot: dir, Endpoint: url, Open: func(context.Context, string, string, func(string, string, string, any, bool) error) (App, error) {
		return nil, io.ErrUnexpectedEOF
	}}
	if _, e := Start(t.Context(), o); !errors.Is(e, io.ErrUnexpectedEOF) {
		t.Fatal(e)
	}
	o.Open = func(context.Context, string, string, func(string, string, string, any, bool) error) (App, error) {
		return &justSessions{}, nil
	}
	p, e := Start(t.Context(), o)
	if e != nil {
		t.Fatal(e)
	}
	defer p.Shutdown()
}
