//go:build windows && m16edge

package external

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"path/filepath"

	"strings"
	"sync/atomic"
	"testing"
)

func TestNativeEdgeReader(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		hits.Add(1)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, `<body>测试-&#52;2<script>document.body.textContent="bad"</script></body>`)
	}))
	defer srv.Close()
	dir := t.TempDir()
	exe := filepath.Join(dir, "driver.exe")
	if b, e := exec.Command("go", "test", "-c", "-o", exe, "./cmd/edge").CombinedOutput(); e != nil {
		t.Fatal(e, string(b))
	}
	f := NativeFactory(dir, []NativeSpec{{Kind: Browser, Program: exe, SHA256: digest(readt(t, exe))}})
	var tools []Tool
	p := Policy{Tools: map[string]bool{}, Browser: true}
	for _, name := range []string{"browser_open", "browser_snapshot", "browser_find", "browser_close"} {
		tools = append(tools, Tool{Name: name, Kind: Browser, AlwaysAsk: true})
		p.Tools[name] = true
	}
	asks := 0
	s, e := New(tools, f, func(_ context.Context, i Invocation) (bool, error) { asks++; return i.ID != "denied", nil })
	must(t, e)
	defer s.Close()
	must(t, s.Configure("edge", p))
	open := fmt.Sprintf(`{"url":%q}`, srv.URL)
	if _, e = s.Invoke(t.Context(), call("edge", "denied", "browser_open", open)); e != ErrDenied || hits.Load() != 0 {
		t.Fatal("unauthorized load")
	}
	for _, x := range []struct{ name, args, want string }{
		{"browser_open", open, "测试-42"},
		{"browser_snapshot", "{}", "测试-42"},
		{"browser_find", `{"text":"测试-42"}`, `"found":true`},
		{"browser_close", "{}", `"closed":true`},
	} {
		var result json.RawMessage
		result, e = s.Invoke(t.Context(), call("edge", x.name, x.name, x.args))
		if e != nil || !strings.Contains(string(result), x.want) {
			t.Fatalf("failed %s: error=%v, hits=%d", x.name, e, hits.Load())
		}
	}
	if _, e = s.Invoke(t.Context(), call("edge", "again", "browser_snapshot", "{}")); e == nil {
		t.Fatal("page retained")
	}
	if hits.Load() != 1 || asks != 6 {
		t.Fatal("bad approval/request count", hits.Load(), asks)
	}
}
