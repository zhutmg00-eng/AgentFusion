package client

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

func newTestClient(t *testing.T, handler http.Handler) (*Client, *httptest.Server) {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	c, err := New(srv.URL, "test-token-0123456789")
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return c, srv
}

func TestNewRejectsNonLoopbackBaseURL(t *testing.T) {
	bad := []string{
		"", "http://example.com:8720", "https://127.0.0.1:8720",
		"http://127.0.0.1", "http://127.0.0.1:8720/api", "http://user:pw@127.0.0.1:8720",
		"ftp://127.0.0.1:8720", "http://10.0.0.5:8720",
	}
	for _, raw := range bad {
		if _, err := New(raw, "tok"); err == nil {
			t.Fatalf("New(%q) should fail", raw)
		}
	}
	for _, ok := range []string{"http://127.0.0.1:1", "http://[::1]:8720", "http://localhost:8720", "http://127.0.0.1:8720/"} {
		if _, err := New(ok, "tok"); err != nil {
			t.Fatalf("New(%q): %v", ok, err)
		}
	}
}

func TestDoInjectsBearerAndNeverSendsOrigin(t *testing.T) {
	var gotAuth, gotOrigin, gotPath string
	c, _ := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		gotOrigin = r.Header.Get("Origin")
		gotPath = r.URL.Path
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	}))
	if _, err := c.Do(context.Background(), "GET", "/api/health", nil); err != nil {
		t.Fatalf("Do: %v", err)
	}
	if gotAuth != "Bearer test-token-0123456789" {
		t.Fatalf("Authorization = %q", gotAuth)
	}
	if gotOrigin != "" {
		t.Fatalf("desktop gate forbids Origin, got %q", gotOrigin)
	}
	if gotPath != "/api/health" {
		t.Fatalf("path = %q", gotPath)
	}
	// The token must never be recoverable from the client's own formatting.
	if strings.Contains(c.String(), "test-token") || strings.Contains(fmt.Sprintf("%+v", c), "test-token") {
		t.Fatal("client formatting leaks the token")
	}
}

func TestDoErrorMapping(t *testing.T) {
	cases := []struct {
		status int
		want   error
		kind   ErrorKind
	}{
		{http.StatusUnauthorized, ErrUnauthorized, KindUnauthorized},
		{http.StatusForbidden, ErrForbidden, KindForbidden},
		{http.StatusNotFound, ErrNotFound, KindNotFound},
		{http.StatusConflict, ErrConflict, KindConflict},
		{http.StatusInternalServerError, ErrServer, KindServer},
		{http.StatusTeapot, ErrStatus, KindStatus},
	}
	for _, tc := range cases {
		t.Run(fmt.Sprint(tc.status), func(t *testing.T) {
			c, _ := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(`{"error":"nope","echo":"` + r.Header.Get("Authorization") + `"}`))
			}))
			_, err := c.Do(context.Background(), "GET", "/api/health", nil)
			if !errors.Is(err, tc.want) {
				t.Fatalf("errors.Is(%v, %v) = false", err, tc.want)
			}
			var cerr *Error
			if !errors.As(err, &cerr) {
				t.Fatalf("want *Error, got %T", err)
			}
			if cerr.Kind != tc.kind || cerr.Status != tc.status {
				t.Fatalf("kind=%s status=%d", cerr.Kind, cerr.Status)
			}
			if cerr.Body == "" {
				t.Fatal("body summary missing")
			}
			// The echoed Authorization header must be scrubbed from the summary.
			if strings.Contains(err.Error(), "test-token-0123456789") {
				t.Fatalf("error echoes the token: %v", err)
			}
			if !strings.Contains(cerr.Body, "<token>") {
				t.Fatalf("token not redacted in body summary: %q", cerr.Body)
			}
		})
	}
}

func TestDoBlocksRedirect(t *testing.T) {
	var hits int
	c, srv := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		if r.URL.Path == "/api/health" {
			http.Redirect(w, r, "/elsewhere", http.StatusFound)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	_, err := c.Do(context.Background(), "GET", "/api/health", nil)
	if err == nil {
		t.Fatal("redirect must be blocked")
	}
	if !errors.Is(err, ErrRedirect) {
		t.Fatalf("want ErrRedirect, got %v", err)
	}
	if hits != 1 {
		t.Fatalf("redirect was followed: %d hits at %s", hits, srv.URL)
	}
}

func TestDoIgnoresProxyEnvironment(t *testing.T) {
	t.Setenv("HTTP_PROXY", "http://127.0.0.1:1")
	t.Setenv("http_proxy", "http://127.0.0.1:1")
	t.Setenv("NO_PROXY", "")
	c, _ := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	}))
	if _, err := c.Do(context.Background(), "GET", "/api/health", nil); err != nil {
		t.Fatalf("loopback request went through a proxy: %v", err)
	}
}

func TestDoNetworkError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	url := srv.URL
	srv.Close()
	c, err := New(url, "tok")
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.Do(context.Background(), "GET", "/api/health", nil)
	if !errors.Is(err, ErrNetwork) {
		t.Fatalf("want ErrNetwork, got %v", err)
	}
}

func TestDoRejectsBadPath(t *testing.T) {
	c, _ := New("http://127.0.0.1:1", "tok")
	if _, err := c.Do(context.Background(), "GET", "api/health", nil); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("want ErrInvalidRequest, got %v", err)
	}
	if _, err := c.Do(context.Background(), "GET", "//evil/api", nil); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("want ErrInvalidRequest, got %v", err)
	}
}

func TestReadEndpoints(t *testing.T) {
	c, _ := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test-token-0123456789" {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":"unauthorized"}`))
			return
		}
		switch r.URL.Path {
		case "/api/health":
			_, _ = w.Write([]byte(`{"status":"ok","version":"0.4.0","gateway":{"ok":true,"models":3},"sessions":2,"errors":null}`))
		case "/api/approvals":
			_, _ = w.Write([]byte(`{"approvals":[{"id":"a1","tool":"shell","status":"pending","room_id":"s1"}],"mode":"ask"}`))
		case "/api/sessions":
			_, _ = w.Write([]byte(`{"sessions":[{"session_id":"s1","title":"任务","state":"running"}],"active_project_id":"p1"}`))
		case "/api/sessions/s1":
			_, _ = w.Write([]byte(`{"session_id":"s1","title":"任务","state":"ready","messages":[{"seq":1,"speaker":"user","content":"你好","kind":"user"}]}`))
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"not found"}`))
		}
	}))
	ctx := context.Background()

	health, err := c.Health(ctx)
	if err != nil || health.Status != "ok" || !health.Gateway.OK || health.Gateway.Models != 3 || health.Sessions != 2 {
		t.Fatalf("health: %+v %v", health, err)
	}
	approvals, err := c.Approvals(ctx)
	if err != nil || len(approvals.Approvals) != 1 || approvals.Approvals[0].Tool != "shell" || approvals.Mode != "ask" {
		t.Fatalf("approvals: %+v %v", approvals, err)
	}
	list, err := c.Sessions(ctx, "p1")
	if err != nil || len(list.Sessions) != 1 || list.Sessions[0].Title != "任务" {
		t.Fatalf("sessions: %+v %v", list, err)
	}
	session, err := c.Session(ctx, "s1")
	if err != nil || session.State != "ready" || len(session.Messages) != 1 || session.Messages[0].Content != "你好" {
		t.Fatalf("session: %+v %v", session, err)
	}
	if _, err := c.Session(ctx, ""); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("empty id: %v", err)
	}
	if _, err := c.Session(ctx, "missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing session: %v", err)
	}
}

// --- SSE ------------------------------------------------------------------

// sseServer starts a server that runs fn for each request and sets the SSE
// headers. fn drives the response until it returns.
func sseServer(t *testing.T, fn func(w http.ResponseWriter, r *http.Request)) *Client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		w.WriteHeader(http.StatusOK)
		fn(w, r)
	}))
	t.Cleanup(srv.Close)
	c, err := New(srv.URL, "test-token-0123456789")
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func flush(t *testing.T, w http.ResponseWriter, s string) {
	t.Helper()
	if _, err := io.WriteString(w, s); err != nil {
		t.Fatalf("write: %v", err)
	}
	if f, ok := w.(http.Flusher); ok {
		f.Flush()
	}
}

func nextEvent(t *testing.T, s *EventStream) Event {
	t.Helper()
	type result struct {
		ev  Event
		err error
	}
	ch := make(chan result, 1)
	go func() {
		ev, err := s.Next()
		ch <- result{ev, err}
	}()
	select {
	case r := <-ch:
		if r.err != nil {
			t.Fatalf("Next: %v", r.err)
		}
		return r.ev
	case <-time.After(10 * time.Second):
		t.Fatal("Next timed out")
	}
	return Event{}
}

func TestEventsFrames(t *testing.T) {
	release := make(chan struct{})
	c := sseServer(t, func(w http.ResponseWriter, r *http.Request) {
		// id-only cursor frame
		flush(t, w, "id: 7\n\n")
		// persistent frame with multi-line data
		flush(t, w, "id: 8\nevent: session.s1.message\ndata: {\"topic\":\"session.s1.message\",\ndata: \"payload\":1}\n\n")
		// ephemeral frame without id: must NOT inherit id 8
		flush(t, w, "data: {\"ephemeral\":true}\n\n")
		// heartbeat comment, then a retry hint
		flush(t, w, ": keepalive\n\n")
		flush(t, w, "retry: 1500\nid: 9\ndata: tail\n\n")
		<-release
	})
	defer close(release)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stream, err := c.Events(ctx, "")
	if err != nil {
		t.Fatalf("Events: %v", err)
	}
	defer func() { _ = stream.Close() }()

	ev := nextEvent(t, stream)
	if ev.ID != "7" || !ev.Persistent || !ev.OnlyID || ev.Data != "" {
		t.Fatalf("id-only frame mis-decoded: %+v", ev)
	}
	ev = nextEvent(t, stream)
	if ev.ID != "8" || !ev.Persistent || ev.OnlyID || ev.Event != "session.s1.message" {
		t.Fatalf("persistent frame mis-decoded: %+v", ev)
	}
	if ev.Data != "{\"topic\":\"session.s1.message\",\n\"payload\":1}" {
		t.Fatalf("multi-line data not joined with \\n: %q", ev.Data)
	}
	ev = nextEvent(t, stream)
	if ev.ID != "" || ev.Persistent || ev.OnlyID {
		t.Fatalf("ephemeral frame inherited an id: %+v", ev)
	}
	if ev.Data != `{"ephemeral":true}` {
		t.Fatalf("ephemeral payload: %q", ev.Data)
	}
	// The heartbeat produced no event; the next frame comes after it.
	ev = nextEvent(t, stream)
	if ev.ID != "9" || ev.Data != "tail" || !ev.HasRetry || ev.Retry != 1500*time.Millisecond {
		t.Fatalf("frame after heartbeat: %+v", ev)
	}
	if stream.LastEventID() != "9" {
		t.Fatalf("cursor = %q", stream.LastEventID())
	}
}

func TestEventsReconnectsWithLastEventID(t *testing.T) {
	var mu chan struct{}
	_ = mu
	calls := make(chan string, 4)
	c := sseServer(t, func(w http.ResponseWriter, r *http.Request) {
		calls <- r.Header.Get("Last-Event-ID")
		select {
		case <-r.Context().Done():
			return
		default:
		}
		if r.Header.Get("Last-Event-ID") == "" {
			flush(t, w, "id: 11\ndata: first\n\n")
			// Dropping the handler closes the connection.
			return
		}
		flush(t, w, "id: 12\ndata: second\n\n")
		<-r.Context().Done()
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stream, err := c.Events(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	stream.SetBackoff(5*time.Millisecond, 20*time.Millisecond)
	defer func() { _ = stream.Close() }()

	if ev := nextEvent(t, stream); ev.ID != "11" || ev.Data != "first" {
		t.Fatalf("first event: %+v", ev)
	}
	if ev := nextEvent(t, stream); ev.ID != "12" || ev.Data != "second" {
		t.Fatalf("replayed event: %+v", ev)
	}
	if got := <-calls; got != "" {
		t.Fatalf("first request must not send Last-Event-ID, got %q", got)
	}
	if got := <-calls; got != "11" {
		t.Fatalf("reconnect sent Last-Event-ID %q, want 11", got)
	}
}

func TestEventsUTF8SplitAcrossChunksAndLargeFrame(t *testing.T) {
	big := strings.Repeat("长", 12000) // 36 KB of UTF-8
	c := sseServer(t, func(w http.ResponseWriter, r *http.Request) {
		payload := []byte("data: " + big + "\n\n")
		// Split inside a multi-byte rune.
		flush(t, w, string(payload[:2]))
		flush(t, w, string(payload[2:3]))
		flush(t, w, string(payload[3:]))
		<-r.Context().Done()
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stream, err := c.Events(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = stream.Close() }()
	ev := nextEvent(t, stream)
	if ev.Data != big {
		t.Fatalf("large/UTF-8 data mismatch: got %d bytes want %d", len(ev.Data), len(big))
	}
}

func TestEventsOversizedFrameIsAnError(t *testing.T) {
	c := sseServer(t, func(w http.ResponseWriter, r *http.Request) {
		flush(t, w, "data: "+strings.Repeat("x", 4096)+"\n\n")
		<-r.Context().Done()
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stream, err := c.Events(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	stream.SetMaxFrame(1024)
	stream.SetBackoff(5*time.Millisecond, 10*time.Millisecond)
	defer func() { _ = stream.Close() }()
	_, err = stream.Next()
	if !errors.Is(err, ErrFrameTooLarge) {
		t.Fatalf("want ErrFrameTooLarge, got %v", err)
	}
}

func TestEventsStopsOnContextCancel(t *testing.T) {
	c := sseServer(t, func(w http.ResponseWriter, r *http.Request) {
		flush(t, w, ": keepalive\n\n")
		<-r.Context().Done()
	})
	ctx, cancel := context.WithCancel(context.Background())
	stream, err := c.Events(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	stream.SetIdleTimeout(30 * time.Second)
	done := make(chan error, 1)
	go func() {
		_, err := stream.Next()
		done <- err
	}()
	time.Sleep(100 * time.Millisecond)
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("want context.Canceled, got %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Next did not return after cancel")
	}
}

func TestEventsHeartbeatTimeoutReconnects(t *testing.T) {
	calls := make(chan int, 4)
	n := 0
	c := sseServer(t, func(w http.ResponseWriter, r *http.Request) {
		n++
		calls <- n
		if n == 1 {
			flush(t, w, ": keepalive\n\n")
			// stall: no heartbeats, connection stays open
			<-r.Context().Done()
			return
		}
		flush(t, w, "id: 21\ndata: after-idle\n\n")
		<-r.Context().Done()
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stream, err := c.Events(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	stream.SetIdleTimeout(150 * time.Millisecond)
	stream.SetBackoff(5*time.Millisecond, 20*time.Millisecond)
	defer func() { _ = stream.Close() }()
	ev := nextEvent(t, stream)
	if ev.ID != "21" || ev.Data != "after-idle" {
		t.Fatalf("unexpected event after reconnect: %+v", ev)
	}
	_ = os.Getenv("UNUSED")
}
