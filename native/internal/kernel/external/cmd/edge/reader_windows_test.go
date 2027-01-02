package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
)

func args(s string) map[string]json.RawMessage {
	var v map[string]json.RawMessage
	_ = json.Unmarshal([]byte(s), &v)
	return v
}
func TestBatchFixtureTLS(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Method != "GET" || r.Header.Get("Accept-Encoding") != "identity" || r.Header.Get("Cookie") != "" || r.Header.Get("Authorization") != "" {
			t.Error("unexpected request")
		}
		switch r.URL.Path {
		case "/csv":
			w.Header().Set("Content-Type", "text/csv")
			fmt.Fprint(w, "item,score\n")
			for i := 0; i < 16000; i++ {
				fmt.Fprintf(w, "sku%05d,%d\n", i, i%100)
			}
		case "/json":
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"nested":[{"v":7},{"v":15}]}`)
		case "/embed":
			w.Header().Set("Content-Type", "text/html")
			fmt.Fprint(w, `<div>visible</div><script id="state" type="application/json">{"foo":[3,7]}</script>`)
		case "/text":
			w.Header().Set("Content-Type", "text/plain")
			fmt.Fprint(w, "中文 public")
		case "/redirect":
			http.Redirect(w, r, "/other", 302)
		case "/oversize":
			w.Header().Set("Content-Type", "text/plain")
			fmt.Fprint(w, strings.Repeat("a", (2<<20)+1))
		default:
			t.Errorf("unexpected redirected path")
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	addr, _ := url.Parse(srv.URL)
	tr := srv.Client().Transport.(*http.Transport).Clone()
	tr.TLSClientConfig = tr.TLSClientConfig.Clone()
	tr.TLSClientConfig.ServerName = addr.Hostname()
	tr.DialContext = func(ctx context.Context, _, _ string) (net.Conn, error) {
		d := net.Dialer{}
		return d.DialContext(ctx, "tcp", addr.Host)
	}
	defer tr.CloseIdleConnections()
	read := func(raw string, b bool) resource { return fetchUsing(raw, b, tr) }
	got := batchRead(args(`{"urls":["https://docs.example.org/csv","https://docs.example.org/text","https://docs.example.org/redirect","https://docs.example.org/oversize"],"sort_by":"score","offset":1,"limit":2}`), read)
	pages := got["pages"].([]result)
	stats := pages[0]["result"].(result)
	rows := stats["rows"].([]any)
	if stats["total"] != 16000 || rows[0].(map[string]any)["item"] != "sku00199" || rows[1].(map[string]any)["item"] != "sku00299" || pages[1]["ok"] != false || pages[2]["ok"] != false || pages[3]["ok"] != false || calls.Load() != 4 {
		t.Fatal("mixed results/order", calls.Load(), stats)
	}
	for _, x := range []struct{ params, want string }{
		{`{"urls":["https://docs.example.org/json"],"rows_path":"nested","sort_by":"v","limit":1}`, `"v":15`},
		{`{"urls":["https://docs.example.org/embed"],"json_script":"state","rows_path":"foo"}`, `"rows":[3,7]`},
		{`{"urls":["https://docs.example.org/embed"]}`, `"text":"visible"`},
		{`{"urls":["https://docs.example.org/text"],"contains":"public"}`, "中文 public"}} {
		b, _ := json.Marshal(batchRead(args(x.params), read))
		if !strings.Contains(string(b), x.want) {
			t.Fatalf("oracle %s", b)
		}
	}
	before := calls.Load()
	if r := batchRead(args(`{"urls":["https://docs.example.org/text","https://127.0.0.1/x"]}`), read); r != nil || calls.Load() != before {
		t.Fatal("partial unsafe batch")
	}
	t.Logf("real local TLS responses=%d; CSV rows=16000; stable ties, no redirect, private batch rejected before first request", calls.Load())
}
func TestStaticMirror(t *testing.T) {
	data := []byte(`<title>SECRET</title><meta http-equiv=refresh content="0;url=/gone"><body><a href='/next' onclick='bad()'>next</a><a href='https://other.example.org/x'>off</a><a href='javascript:alert(1)'>bad</a><img src='https://other.example.org/load'><form action='/drop'><input value='password'></form><script>secret()</script><table><tr><td>42</td></tr></table></body>`)
	b, d := prepareDocument(resource{"https://docs.example.org/a", "text/html", data})
	if d == nil || len(d.links) != 1 || d.links[0].URL != "https://docs.example.org/next" || len(d.rows) != 1 || d.rows[0][0] != "42" {
		t.Fatal("wrong selected DOM")
	}
	for _, s := range []string{"onclick", "href=", "src=", "<form", "password", "<script", "<meta", "SECRET", "secret()"} {
		if strings.Contains(string(b), s) {
			t.Fatal("unsafe rendered source")
		}
	}
	hits := 0
	fetch := func(_ string, _ bool) resource { hits++; return resource{} }
	for _, x := range []string{`{"ref":"bogus","url":"https://docs.example.org/next"}`, fmt.Sprintf(`{"ref":%q,"url":"https://other.example.org/x"}`, d.links[0].Ref)} {
		if handle(request{V: 1, ID: "a", Name: "browser_click", Args: args(x)}, &d, fetch) != nil || hits != 0 {
			t.Fatal("mismatched click followed")
		}
	}
}
