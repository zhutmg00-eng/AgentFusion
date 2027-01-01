package transport

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestGuardBoundsWaitsNotTotal(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		f := w.(http.Flusher)
		for i := 0; i < 8; i++ {
			w.Write([]byte("x"))
			f.Flush()
			time.Sleep(30 * time.Millisecond)
		}
		if r.URL.Path == "/stall" {
			<-r.Context().Done()
		}
	}))
	defer srv.Close()
	for _, path := range []string{"/ok", "/stall"} {
		g := NewGuard(context.Background(), nil).WithLimits(time.Second, 100*time.Millisecond)
		req, _ := http.NewRequestWithContext(g.Context(), http.MethodPost, srv.URL+path, nil)
		resp, e := g.Do(srv.Client(), req)
		if e != nil {
			t.Fatal(e)
		}
		b, e := io.ReadAll(resp.Body)
		resp.Body.Close()
		g.Close()
		if path == "/ok" && (e != nil || len(b) != 8) {
			t.Fatal(path, e, len(b))
		}
		if path == "/stall" && (e != ErrIdleTimeout || len(b) != 8) {
			t.Fatal(path, e, len(b))
		}
	}
}

func TestEndpoint(t *testing.T) {
	for raw, ok := range map[string]bool{
		" https://api.example/v1/ ": true, "http://127.0.0.1:1/v1": true, "http://localhost:9": true, "http://[::1]:9": true,
		"http://api.example": false, "ftp://x": false, "https://u:p@x": false, "https://x/?a=1": false, "https://x/#f": false, `https://x\y`: false, "": false, "/v1": false,
	} {
		if _, e := Endpoint(raw); (e == nil) != ok {
			t.Errorf("%q: %v", raw, e)
		}
	}
	if b, _ := Endpoint(" https://a.example/v1// "); b != "https://a.example/v1" {
		t.Fatal(b)
	}
}

func TestClientStripsTotalTimeout(t *testing.T) {
	c := Client(&http.Client{Timeout: time.Second})
	if c.Timeout != 0 || c.CheckRedirect == nil {
		t.Fatal(c)
	}
	g := NewGuard(context.Background(), &http.Client{Timeout: 7 * time.Second})
	defer g.Close()
	if g.header != 7*time.Second || g.idle != 7*time.Second {
		t.Fatal(g.header, g.idle)
	}
}
