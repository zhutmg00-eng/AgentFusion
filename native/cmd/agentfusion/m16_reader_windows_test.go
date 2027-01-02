//go:build windows && m16edge

package main

import (
	"agentfusion/native/internal/client"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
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

// Run from the ordinary packaged Go backend selector (no Node in PATH). Only
// the external test driver's fetch is replaced for the loopback-only fixture;
// actual Edge rendering, process containment, HTTP auth and approvals are real.
func TestNativeDesktopReaderWorkflow(t *testing.T) {
	dir := t.TempDir()
	exe := filepath.Join(dir, "edge-test.exe")
	if b, e := exec.Command("go", "test", "-c", "-o", exe, "../../internal/kernel/external/cmd/edge").CombinedOutput(); e != nil {
		t.Fatal(e, string(b))
	}
	rb, e := os.ReadFile("../../internal/kernel/external/testdata/edge-tools.json")
	if e != nil {
		t.Fatal(e)
	}
	type M = map[string]any
	var man M
	if json.Unmarshal(rb, &man) != nil {
		t.Fatal("template")
	}
	spec := man["runtimes"].([]any)[0].(map[string]any)
	b, e := os.ReadFile(exe)
	if e != nil {
		t.Fatal(e)
	}
	spec["program"] = exe
	spec["sha256"] = fmt.Sprintf("%x", sha256.Sum256(b))
	p := filepath.Join(dir, "tools.json")
	b, _ = json.Marshal(man)
	if os.WriteFile(p, b, 0600) != nil {
		t.Fatal("manifest")
	}
	t.Setenv("AGENTFUSION_NODE", filepath.Join(dir, "absent.exe"))
	t.Setenv("PATH", "")
	ctx, cancel := context.WithTimeout(t.Context(), 80*time.Second)
	defer cancel()
	var hits, posts atomic.Int32
	page := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		switch r.URL.Path {
		case "/":
			io.WriteString(w, `<main><a href="/next">public report</a><script>throw "not run"</script></main>`)
		case "/next":
			io.WriteString(w, `<table><tr><td>区域</td><td>份数</td></tr><tr><td>河西</td><td>17</td></tr></table>`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer page.Close()
	var checked atomic.Int32
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/v1/models" {
			io.WriteString(w, `{"data":[{"id":"reader-model"}]}`)
			return
		}
		posts.Add(1)
		var q struct {
			Messages []struct {
				Role    string
				Content json.RawMessage
			}
		}
		if e := json.NewDecoder(r.Body).Decode(&q); e != nil {
			t.Error(e)
			return
		}
		var results []string
		mode := ""
		for _, m := range q.Messages {
			if m.Role == "user" {
				mode = string(m.Content)
			}
			if m.Role == "tool" {
				var s string
				if json.Unmarshal(m.Content, &s) != nil {
					s = string(m.Content)
				}
				results = append(results, s)
			}
		}
		name := ""
		ar := M{}
		if len(results) == 0 {
			name = "browser_open"
			ar["url"] = page.URL + "/"
		} else if strings.Contains(mode, "navigate") {
			last := results[len(results)-1]
			i := strings.Index(last, "{")
			var d struct{ Links []struct{ Ref, URL string } }
			switch len(results) {
			case 1:
				if i < 0 || json.Unmarshal([]byte(last[i:]), &d) != nil || len(d.Links) != 1 || d.Links[0].URL != page.URL+"/next" {
					t.Error("model did not receive link")
					break
				}
				name = "browser_click"
				ar = M{"ref": d.Links[0].Ref, "url": d.Links[0].URL}
			case 2:
				if !strings.Contains(last, "河西") {
					t.Error("wrong destination")
				}
				name = "browser_table_rows"
				ar = M{"offset": 1, "limit": 1}
			case 3:
				if !strings.Contains(last, `["河西","17"]`) {
					t.Error("wrong HTML table window")
				}
				name = "browser_read_pages"
				ar = M{"urls": []string{"https://docs.example.org/fixture.csv"}, "sort_by": "score", "limit": 1}
			case 4:
				if !strings.Contains(last, `"sku":"B"`) || !strings.Contains(last, `"total":3`) {
					t.Error("wrong sorted batch window")
				} else {
					checked.Add(1)
				}
			}
		}
		msg := M{"role": "assistant", "content": "done"}
		finish := "stop"
		if name != "" {
			wire, _ := json.Marshal(ar)
			msg = M{"role": "assistant", "tool_calls": []any{M{"id": fmt.Sprintf("c%d", len(results)), "type": "function", "function": M{"name": name, "arguments": string(wire)}}}}
			finish = "tool_calls"
		}
		_ = json.NewEncoder(w).Encode(M{"choices": []any{M{"index": 0, "message": msg, "finish_reason": finish}}})
	}))
	defer mock.Close()
	root := filepath.Join(dir, "separate")
	a := []string{"--data-root", root, "--go-tools", p}
	if !standaloneBuild {
		a = append(a, "--go-backend")
	}
	fl := parseFlagsFrom(a)
	_, launch, e := backendFor(fl)
	if e != nil {
		t.Fatal(e)
	}
	service, e := launch(ctx)
	if e != nil {
		t.Fatal(e)
	}
	defer func() {
		if service != nil {
			_ = service.Shutdown()
		}
	}()
	if service.PID != os.Getpid() {
		t.Fatal("not in-process")
	}
	c, e := client.New(service.BaseURL, service.Token)
	if e != nil {
		t.Fatal(e)
	}
	provider, base, key := "custom", mock.URL+"/v1", "local-fixture-no-credential"
	cfg, e := c.UpdateSettings(ctx, client.UpdateSettingsRequest{Provider: &provider, GatewayURL: &base, APIKey: &key})
	if e != nil {
		t.Fatal(e)
	}
	profiles := func() int {
		x, e := filepath.Glob(filepath.Join(root, ".external-*"))
		if e != nil {
			t.Fatal(e)
		}
		return len(x)
	}
	var kept, stale string
	for _, mode := range []string{"deny", "cancel", "navigate"} {
		ss, e := c.CreateSession(ctx, client.CreateSessionRequest{Prompt: "fixture-" + mode, Model: cfg.Model})
		if e != nil {
			t.Fatal(e)
		}
		names := []string{"browser_open"}
		if mode == "navigate" {
			names = append(names, "browser_click", "browser_table_rows", "browser_read_pages")
			kept = ss.ID
		}
		for _, name := range names {
			var one string
			for ctx.Err() == nil {
				l, e := c.Approvals(ctx)
				if e != nil {
					t.Fatal(e)
				}
				for _, x := range l.Approvals {
					if x.SessionID == ss.ID && x.Status == "pending" && x.Tool == name {
						if !x.OnceOnly || name == "browser_click" && !bytes.Contains(x.Input, []byte(page.URL+"/next")) || name == "browser_read_pages" && !bytes.Contains(x.Input, []byte("fixture.csv")) {
							t.Fatal("wrong visible grant")
						}
						one = x.ID
						break
					}
				}
				if one != "" {
					break
				}
				s, e := c.Session(ctx, ss.ID)
				if e != nil || !s.Busy {
					t.Fatalf("%s stopped before %s: %v", mode, name, e)
				}
				time.Sleep(15 * time.Millisecond)
			}
			if one == "" {
				t.Fatal(ctx.Err())
			}
			if name == "browser_open" && (hits.Load() != 0 || profiles() != 0) {
				t.Fatal("worker started before permission")
			}
			if mode == "cancel" {
				stale = one
				if _, e = c.AutomationKill(ctx); e != nil {
					t.Fatal(e)
				}
			} else {
				verdict := "allow"
				if mode == "deny" {
					verdict = "deny"
				}
				if _, e = c.DecideApproval(ctx, one, verdict, "once", "user"); e != nil {
					t.Fatal(e)
				}
			}
		}
		for ctx.Err() == nil {
			s, e := c.Session(ctx, ss.ID)
			if e != nil {
				t.Fatal(e)
			}
			if !s.Busy {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		if ctx.Err() != nil {
			t.Fatal(ctx.Err())
		}
		if profiles() != 0 {
			t.Fatal("worker not reclaimed")
		}
		if mode == "cancel" {
			if _, e = c.AutomationResume(ctx); e != nil {
				t.Fatal(e)
			}
			if _, e = c.DecideApproval(ctx, stale, "allow", "once", "user"); e == nil {
				t.Fatal("stale approval")
			}
		}
	}
	if hits.Load() != 2 || checked.Load() != 1 {
		t.Fatalf("unexpected loads %d verified result %d", hits.Load(), checked.Load())
	}
	n := posts.Load()
	before, e := c.Session(ctx, kept)
	if e != nil {
		t.Fatal(e)
	}
	if e = service.Shutdown(); e != nil {
		t.Fatal(e)
	}
	service = nil
	service, e = launch(ctx)
	if e != nil {
		t.Fatal(e)
	}
	c, e = client.New(service.BaseURL, service.Token)
	if e != nil {
		t.Fatal(e)
	}
	after, e := c.Session(ctx, kept)
	if e != nil || after.MessageCount != before.MessageCount || posts.Load() != n || profiles() != 0 {
		t.Fatal("restart replay")
	}
	t.Logf("real Edge navigations=%d; successful grants=4, reject=1, emergency revoke=1, model POST=%d; no restart replay/worker", hits.Load(), n)
}
