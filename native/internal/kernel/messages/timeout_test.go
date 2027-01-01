package messages

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestIdleTimeoutNotTotal(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	defer srv.Close()
	c := srv.Client()
	c.Timeout = 100 * time.Millisecond
	var last obj
	start := time.Now()
	e := Stream(context.Background(), obj{"id": "m", "baseUrl": srv.URL}, obj{}, "", c, func(v obj) error { last = v; return nil })
	if e != nil || time.Since(start) > 2*time.Second || last["type"] != "error" || last["retryable"] != true || !strings.Contains(str(last["message"]), "空闲超时") {
		t.Fatal(e, last)
	}
}
