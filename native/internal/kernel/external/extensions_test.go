package external

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func must(t *testing.T, e error) {
	t.Helper()
	if e != nil {
		t.Fatal(e)
	}
}
func readt(t *testing.T, path string) []byte {
	t.Helper()
	b, e := os.ReadFile(path)
	must(t, e)
	return b
}
func digest(b []byte) string { return fmt.Sprintf("%x", sha256.Sum256(b)) }
func call(s, id, n string, args string) Invocation {
	return Invocation{id, s, n, json.RawMessage(args)}
}
func TestRealOptionalAdaptersAndShutdown(t *testing.T) {
	t.Setenv("FUSION_SYNTHETIC_SECRET", "must-not-be-visible")
	root, e := filepath.Abs("../../../..")
	must(t, e)
	data := t.TempDir()
	node, e := exec.LookPath("node")
	must(t, e)
	plugin := readt(t, "testdata/plugin.mjs")
	manifest := readt(t, "testdata/plugin.json")
	dir := filepath.Join(data, "plugins", "migrationtest")
	must(t, os.MkdirAll(dir, 0700))
	must(t, os.WriteFile(filepath.Join(dir, "fixture.mjs"), plugin, 0600))
	must(t, os.WriteFile(filepath.Join(dir, "fusion-plugin.json"), manifest, 0600))
	script := "native/internal/kernel/external/testdata/tiny-mcp.mjs"
	var stateMu sync.Mutex
	started := map[Kind][]int{}
	stopped := map[Kind][]int{}
	factory, e := BridgeFactory(BridgeConfig{root, node, data, []Target{{Name: "browser_close", Kind: Browser}, {Name: "mcp__fixture__echo", Kind: MCP, Server: "fixture", Tool: "echo", Script: script, SHA256: digest(readt(t, "testdata/tiny-mcp.mjs"))}, {Name: "plugin__migrationtest__echo", Kind: Plugin, PluginID: "migrationtest", Tool: "plugin__migrationtest__echo", SHA256: digest(plugin), ManifestSHA256: digest(manifest)}}, func(k Kind, p int) { stateMu.Lock(); started[k] = append(started[k], p); stateMu.Unlock() }, func(k Kind, p int) { stateMu.Lock(); stopped[k] = append(stopped[k], p); stateMu.Unlock() }})
	must(t, e)
	allow := false
	approvals := 0
	s, e := New([]Tool{{Name: "browser_close", Kind: Browser, AlwaysAsk: true}, {Name: "mcp__fixture__echo", Kind: MCP, ReadOnly: true}, {Name: "plugin__migrationtest__echo", Kind: Plugin, ReadOnly: true, Required: []string{"fixture-read"}}}, factory, func(ctx context.Context, m Invocation) (bool, error) { approvals++; return allow, nil })
	must(t, e)
	defer s.Close()
	p := Policy{Browser: true, MCP: true, Plugin: true, Tools: map[string]bool{"browser_close": true, "mcp__fixture__echo": true, "plugin__migrationtest__echo": true}, Grants: map[string]bool{"fixture-read": true}}
	must(t, s.Configure("test", p))
	if !s.Available("test", "browser_close") || len(started) != 0 {
		t.Fatal("listing spawned helper")
	}
	_, e = s.Invoke(t.Context(), call("test", "denied", "browser_close", "{}"))
	if !errors.Is(e, ErrDenied) || len(started) != 0 {
		t.Fatal("denial spawned helper", e)
	}
	allow = true
	for i := 1; i <= 2; i++ {
		r, e := s.Invoke(t.Context(), call("test", fmt.Sprint(i), "browser_close", "{}"))
		must(t, e)
		if !strings.Contains(string(r), `"closed":true`) {
			t.Fatal("browser manager did not confirm close")
		}
	}
	if approvals != 3 || len(started[Browser]) != 1 {
		t.Fatal("per-call approval/reuse mismatch")
	}
	var fixture struct {
		State struct {
			Pid, Calls    int
			SecretVisible bool
		} `json:"structuredContent"`
	}
	for i := 1; i <= 2; i++ {
		r, e := s.Invoke(t.Context(), call("test", fmt.Sprintf("m%d", i), "mcp__fixture__echo", `{"text":"合成"}`))
		must(t, e)
		must(t, json.Unmarshal(r, &fixture))
		if fixture.State.Calls != i || fixture.State.Pid == 0 || fixture.State.SecretVisible {
			t.Fatal("MCP result or environment mismatch", string(r))
		}
	}
	r, e := s.Invoke(t.Context(), call("test", "p1", "plugin__migrationtest__echo", `{"text":"ok"}`))
	must(t, e)
	if !strings.Contains(string(r), `"text":"ok"`) {
		t.Fatal("plugin result", string(r))
	}
	_, e = s.Invoke(t.Context(), call("test", "p1", "plugin__migrationtest__echo", `{"text":"ok"}`))
	if !errors.Is(e, ErrDuplicate) {
		t.Fatal("replay accepted")
	}
	// A real, dedicated MCP subprocess is waiting; emergency stop must cancel
	// this specific worker and its child without touching unrelated processes.
	startedCall := make(chan struct{})
	finished := make(chan error, 1)
	go func() {
		close(startedCall)
		_, e := s.Invoke(t.Context(), call("test", "wait", "mcp__fixture__echo", `{"wait":true}`))
		finished <- e
	}()
	<-startedCall
	readyDeadline := time.Now().Add(4 * time.Second)
	for {
		b, err := os.ReadFile(filepath.Join(data, "m16-inflight.txt"))
		if err == nil && string(b) == fmt.Sprint(fixture.State.Pid) {
			break
		}
		if time.Now().After(readyDeadline) {
			t.Fatal("external MCP never confirmed in-flight call")
		}
		time.Sleep(8 * time.Millisecond)
	}
	must(t, s.EmergencyStop())
	select {
	case e = <-finished:
		if e == nil {
			t.Fatal("stopped operation succeeded")
		}
	case <-time.After(4 * time.Second):
		t.Fatal("cancel not propagated")
	}
	for _, k := range []Kind{Browser, MCP, Plugin} {
		if len(started[k]) != 1 || len(stopped[k]) != 1 {
			t.Fatal("lifecycle mismatch", k, started, stopped)
		}
		if processAlive(started[k][0]) {
			t.Fatal("bridge remains", k)
		}
	}
	deadline := time.Now().Add(2 * time.Second)
	for processAlive(fixture.State.Pid) && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if processAlive(fixture.State.Pid) {
		t.Fatal("fixture descendant remains")
	}
	if e = s.Configure("new", p); !errors.Is(e, ErrStopped) {
		t.Fatal(e)
	}
	must(t, s.Reset())
	if s.Available("test", "browser_close") {
		t.Fatal("old grant restored without approval")
	}
}
func TestReadOnlyMissingRuntimeAndLateApproval(t *testing.T) {
	calls := atomic.Int32{}
	ready := make(chan struct{})
	release := make(chan struct{})
	cfg := func(ctx context.Context, id string, k Kind) (Worker, error) { calls.Add(1); return nil, ErrUnavailable }
	s, e := New([]Tool{{Name: "browser_eval", Kind: Browser}, {Name: "write", Kind: Plugin}, {Name: "view", Kind: MCP, ReadOnly: true}, {Name: "permission", Kind: Plugin, ReadOnly: true, Required: []string{"files"}}}, cfg, func(ctx context.Context, i Invocation) (bool, error) { close(ready); <-release; return true, nil })
	must(t, e)
	defer s.Close()
	p := Policy{Browser: true, MCP: true, Plugin: true, ReadOnly: true, Tools: map[string]bool{"browser_eval": true, "write": true, "view": true, "permission": true}}
	must(t, s.Configure("r", p))
	for _, key := range []string{"browser_eval", "write", "permission", "unknown"} {
		_, e = s.Invoke(t.Context(), call("r", "r"+key, key, "{}"))
		if !errors.Is(e, ErrDenied) {
			t.Fatalf("%s: %v", key, e)
		}
	}
	if calls.Load() != 0 {
		t.Fatal("early spawn")
	}
	if !s.Available("r", "view") {
		t.Fatal("trusted read operation missing")
	}
	p.ReadOnly = false
	p.Subagent = true
	must(t, s.Configure("r", p))
	if s.Available("r", "browser_eval") {
		t.Fatal("child browser capability leaked")
	}
	p.Subagent = false
	must(t, s.Configure("r", p))
	end := make(chan error, 1)
	go func() { _, e := s.Invoke(t.Context(), call("r", "approval1", "browser_eval", "{}")); end <- e }()
	<-ready
	p.Browser = false
	must(t, s.Configure("r", p))
	close(release)
	e = <-end
	if e == nil || calls.Load() != 0 {
		t.Fatal("revoked approval started helper")
	}
	// Missing Node affects an external call only.
	fac, e := BridgeFactory(BridgeConfig{InstallDir: t.TempDir(), DataRoot: t.TempDir(), Targets: []Target{{Name: "browser_close", Kind: Browser}}})
	must(t, e)
	_, e = fac(t.Context(), "s", Browser)
	if !errors.Is(e, ErrUnavailable) {
		t.Fatal(e)
	}
}
