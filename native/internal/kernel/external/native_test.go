package external

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func readt(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	must(t, err)
	return b
}

func digest(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

func call(session, id, name, args string) Invocation {
	return Invocation{ID: id, Session: session, Name: name, Args: json.RawMessage(args)}
}

func TestNativeBoundRuntime(t *testing.T) {
	root := t.TempDir()
	exe := filepath.Join(root, "runtime.exe")
	if b, e := exec.Command("go", "build", "-o", exe, "./testdata/stdio").CombinedOutput(); e != nil {
		t.Fatal(e, string(b))
	}
	t.Setenv("FUSION_SYNTHETIC_SECRET", "must not inherit")
	script := filepath.Join(root, "fixture.script")
	must(t, os.WriteFile(script, []byte("fixed"), 0600))
	file := filepath.Join(root, "tools.json")
	hash := digest(readt(t, exe))
	schema := map[string]any{"type": "object", "additionalProperties": false}
	specs := []NativeSpec{
		{Kind: MCP, Program: exe, SHA256: hash, Tools: []NativeTool{{Name: "mcp__test__echo", Method: "echo", Description: "fixture", Parameters: schema}}},
		{Kind: Plugin, Program: exe, SHA256: hash, Script: script, ScriptSHA256: digest(readt(t, script)), Tools: []NativeTool{{Name: "plugin__test__echo", Description: "fixture", Parameters: schema}}},
		{Kind: Browser, Program: exe, SHA256: hash, Tools: []NativeTool{{Name: "browser_eval", Description: "fixture", Parameters: schema}}},
	}
	write := func() { b, e := json.Marshal(manifest{1, specs}); must(t, e); must(t, os.WriteFile(file, b, 0600)) }
	write()
	cfg, e := LoadNative(file)
	must(t, e)
	for _, bad := range []string{"write", "browser_unknown", "__init__"} {
		specs[2].Tools[0].Name = bad
		write()
		if _, e = LoadNative(file); !errors.Is(e, ErrDenied) {
			t.Fatal("disallowed registration", bad, e)
		}
	}
	fac := NativeFactory(root, cfg)
	var tools []Tool
	policy := Policy{Browser: true, MCP: true, Plugin: true, Tools: map[string]bool{}}
	for _, s := range cfg {
		n := s.Tools[0].Name
		tools = append(tools, Tool{Name: n, Kind: s.Kind, AlwaysAsk: true})
		policy.Tools[n] = true
	}
	allowed := false
	approvals := 0
	sup, e := New(tools, fac, func(context.Context, Invocation) (bool, error) { approvals++; return allowed, nil })
	must(t, e)
	defer sup.Close()
	must(t, sup.Configure("s", policy))
	for _, x := range tools {
		_, e = sup.Invoke(t.Context(), call("s", "deny-"+x.Name, x.Name, "{}"))
		if !errors.Is(e, ErrDenied) {
			t.Fatal(e)
		}
	}
	profiles := func() []string { p, e := filepath.Glob(filepath.Join(root, ".external-*")); must(t, e); return p }
	if len(profiles()) != 0 {
		t.Fatal("denial started a worker")
	}
	allowed = true
	type data struct {
		PID, Child int
		Script     bool
	}
	var pids []int
	for _, x := range tools {
		var first int
		for _, id := range []string{"a", "b"} {
			b, e := sup.Invoke(t.Context(), call("s", id+x.Name, x.Name, "{}"))
			must(t, e)
			var d data
			if x.Kind == MCP {
				var r struct{ StructuredContent data }
				must(t, json.Unmarshal(b, &r))
				d = r.StructuredContent
			} else {
				must(t, json.Unmarshal(b, &d))
			}
			if d.PID == 0 || d.Child == 0 || d.Script != (x.Kind == Plugin) || first != 0 && first != d.PID {
				t.Fatal("bad driver state", d)
			}
			if first == 0 {
				pids = append(pids, d.PID, d.Child)
				first = d.PID
			}
			_, e = sup.Invoke(t.Context(), call("s", id+x.Name, x.Name, "{}"))
			if !errors.Is(e, ErrDuplicate) {
				t.Fatal("replayed", e)
			}
		}
	}
	if approvals != 9 || len(profiles()) != 3 {
		t.Fatal("wrong number of approvals or processes")
	}
	done := make(chan error, 1)
	go func() { _, e := sup.Invoke(t.Context(), call("s", "hang", tools[0].Name, `{"wait":true}`)); done <- e }()
	deadline := time.Now().Add(5 * time.Second)
	for {
		hits, e := filepath.Glob(filepath.Join(root, ".external-*", "waiting"))
		must(t, e)
		if len(hits) == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("not in flight")
		}
		time.Sleep(10 * time.Millisecond)
	}
	must(t, sup.EmergencyStop())
	if <-done == nil {
		t.Fatal("late result")
	}
	for _, pid := range pids {
		for processAlive(pid) && time.Now().Before(deadline) {
			time.Sleep(10 * time.Millisecond)
		}
		if processAlive(pid) {
			t.Fatal("orphaned helper")
		}
	}
	if len(profiles()) != 0 {
		t.Fatal("profile left behind")
	}
	must(t, sup.Reset())
	if sup.Available("s", tools[0].Name) {
		t.Fatal("restored old grant")
	}
	must(t, sup.Configure("fresh", policy))
	_, e = sup.Invoke(t.Context(), call("fresh", "bad", tools[0].Name, `{"mismatch":true}`))
	if !errors.Is(e, ErrProtocol) {
		t.Fatal("bad rpc id accepted", e)
	}
	must(t, os.WriteFile(script, []byte("changed"), 0600))
	_, e = sup.Invoke(t.Context(), call("fresh", "edited", tools[1].Name, "{}"))
	if !errors.Is(e, ErrUnavailable) {
		t.Fatal("script changed", e)
	}
	cfg[0].SHA256 = strings.Repeat("0", 64)
	_, e = NativeFactory(root, cfg)(t.Context(), "blocked", MCP)
	if !errors.Is(e, ErrUnavailable) {
		t.Fatal("wrong binary hash", e)
	}
}

func TestNativeRoutedMultipleRuntimes(t *testing.T) {
	root := t.TempDir()
	exe := filepath.Join(root, "runtime.exe")
	if b, e := exec.Command("go", "build", "-o", exe, "./testdata/stdio").CombinedOutput(); e != nil {
		t.Fatal(e, string(b))
	}
	scriptA := filepath.Join(root, "plugin-a.script")
	scriptB := filepath.Join(root, "plugin-b.script")
	must(t, os.WriteFile(scriptA, []byte("plugin-a"), 0600))
	must(t, os.WriteFile(scriptB, []byte("plugin-b"), 0600))
	hash := digest(readt(t, exe))
	schema := map[string]any{"type": "object", "additionalProperties": false}
	file := filepath.Join(root, "multi-tools.json")
	write := func(specs []NativeSpec) {
		b, e := json.Marshal(manifest{1, specs})
		must(t, e)
		must(t, os.WriteFile(file, b, 0600))
	}

	// Reject >1 browser runtime.
	write([]NativeSpec{
		{Kind: Browser, Program: exe, SHA256: hash, Tools: []NativeTool{{Name: "browser_open", Description: "b1", Parameters: schema}}},
		{Kind: Browser, Program: exe, SHA256: hash, Tools: []NativeTool{{Name: "browser_close", Description: "b2", Parameters: schema}}},
	})
	if _, e := LoadNative(file); !errors.Is(e, ErrDenied) {
		t.Fatalf("expected second browser runtime rejected, got %v", e)
	}

	// Reject >4 MCP runtimes.
	fiveMCP := make([]NativeSpec, 5)
	for i := range fiveMCP {
		fiveMCP[i] = NativeSpec{
			Kind: MCP, Program: exe, SHA256: hash,
			Tools: []NativeTool{{Name: "mcp__srv" + string(rune('a'+i)) + "__echo", Method: "echo", Description: "m", Parameters: schema}},
		}
	}
	write(fiveMCP)
	if _, e := LoadNative(file); !errors.Is(e, ErrDenied) {
		t.Fatalf("expected fifth MCP runtime rejected, got %v", e)
	}

	// Valid multi-runtime manifest: 2 MCP + 2 Plugin runtimes.
	specs := []NativeSpec{
		{Kind: MCP, Program: exe, SHA256: hash, Tools: []NativeTool{{Name: "mcp__alpha__echo", Method: "echo", Description: "a", Parameters: schema}}},
		{Kind: MCP, Program: exe, SHA256: hash, Tools: []NativeTool{{Name: "mcp__beta__echo", Method: "echo", Description: "b", Parameters: schema}}},
		{Kind: Plugin, Program: exe, SHA256: hash, Script: scriptA, ScriptSHA256: digest(readt(t, scriptA)), Tools: []NativeTool{{Name: "plugin__alpha__echo", Description: "pa", Parameters: schema}}},
		{Kind: Plugin, Program: exe, SHA256: hash, Script: scriptB, ScriptSHA256: digest(readt(t, scriptB)), Tools: []NativeTool{{Name: "plugin__beta__echo", Description: "pb", Parameters: schema}}},
	}
	write(specs)
	cfg, e := LoadNative(file)
	must(t, e)

	var tools []Tool
	policy := Policy{MCP: true, Plugin: true, Tools: map[string]bool{}}
	for _, s := range cfg {
		for _, tl := range s.Tools {
			tools = append(tools, Tool{Name: tl.Name, Kind: s.Kind, AlwaysAsk: true})
			policy.Tools[tl.Name] = true
		}
	}
	sup, e := New(tools, NativeFactory(root, cfg), func(context.Context, Invocation) (bool, error) { return true, nil })
	must(t, e)
	defer sup.Close()
	must(t, sup.Configure("multi", policy))

	profiles := func() []string {
		p, e := filepath.Glob(filepath.Join(root, ".external-*"))
		must(t, e)
		return p
	}
	type data struct {
		PID, Child int
		Script     bool
	}
	parseMCP := func(raw json.RawMessage) data {
		var r struct{ StructuredContent data }
		must(t, json.Unmarshal(raw, &r))
		return r.StructuredContent
	}
	parsePlugin := func(raw json.RawMessage) data {
		var d data
		must(t, json.Unmarshal(raw, &d))
		return d
	}

	// Lazy start: calling alpha MCP starts only 1 worker, and second call reuses it.
	b, e := sup.Invoke(t.Context(), call("multi", "m-a-1", "mcp__alpha__echo", "{}"))
	must(t, e)
	da1 := parseMCP(b)
	if da1.PID == 0 || da1.Child == 0 || len(profiles()) != 1 {
		t.Fatalf("expected 1 lazy MCP worker, got %+v profiles=%d", da1, len(profiles()))
	}
	b, e = sup.Invoke(t.Context(), call("multi", "m-a-2", "mcp__alpha__echo", "{}"))
	must(t, e)
	da2 := parseMCP(b)
	if da2.PID != da1.PID || len(profiles()) != 1 {
		t.Fatalf("expected MCP alpha reused, got pid1=%d pid2=%d profiles=%d", da1.PID, da2.PID, len(profiles()))
	}

	// Calling beta MCP starts a separate worker process.
	b, e = sup.Invoke(t.Context(), call("multi", "m-b-1", "mcp__beta__echo", "{}"))
	must(t, e)
	db1 := parseMCP(b)
	if db1.PID == 0 || db1.Child == 0 || db1.PID == da1.PID || len(profiles()) != 2 {
		t.Fatalf("expected distinct beta MCP worker, got %+v vs %+v profiles=%d", db1, da1, len(profiles()))
	}

	// Calling plugin alpha succeeds; tampering plugin beta script fails without starting beta.
	b, e = sup.Invoke(t.Context(), call("multi", "p-a-1", "plugin__alpha__echo", "{}"))
	must(t, e)
	dpa := parsePlugin(b)
	if dpa.PID == 0 || dpa.Child == 0 || !dpa.Script || len(profiles()) != 3 {
		t.Fatalf("expected plugin alpha worker, got %+v profiles=%d", dpa, len(profiles()))
	}
	must(t, os.WriteFile(scriptB, []byte("tampered"), 0600))
	if _, e = sup.Invoke(t.Context(), call("multi", "p-b-1", "plugin__beta__echo", "{}")); !errors.Is(e, ErrUnavailable) {
		t.Fatalf("expected tampered plugin beta unavailable, got %v", e)
	}
	// Note: supervisor closes the Plugin kind slot after an error, so plugin alpha's profile is reclaimed.
	if len(profiles()) != 2 {
		t.Fatalf("expected only 2 MCP profiles left after plugin slot reset, got %d", len(profiles()))
	}

	// Re-start plugin alpha so we have 3 live workers across 2 kinds (2 MCP + 1 Plugin) before EmergencyStop.
	b, e = sup.Invoke(t.Context(), call("multi", "p-a-2", "plugin__alpha__echo", "{}"))
	must(t, e)
	dpa2 := parsePlugin(b)
	if len(profiles()) != 3 {
		t.Fatalf("expected 3 active profiles before emergency stop, got %d", len(profiles()))
	}

	// Hang MCP beta, then EmergencyStop must terminate all live workers and children.
	done := make(chan error, 1)
	go func() {
		_, err := sup.Invoke(t.Context(), call("multi", "m-b-hang", "mcp__beta__echo", `{"wait":true}`))
		done <- err
	}()
	deadline := time.Now().Add(5 * time.Second)
	for {
		hits, e := filepath.Glob(filepath.Join(root, ".external-*", "waiting"))
		must(t, e)
		if len(hits) == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("routed worker hang not observed")
		}
		time.Sleep(10 * time.Millisecond)
	}
	must(t, sup.EmergencyStop())
	if <-done == nil {
		t.Fatal("expected emergency stop error for hanging call")
	}
	for _, pid := range []int{da1.PID, da1.Child, db1.PID, db1.Child, dpa.PID, dpa.Child, dpa2.PID, dpa2.Child} {
		for processAlive(pid) && time.Now().Before(deadline) {
			time.Sleep(10 * time.Millisecond)
		}
		if processAlive(pid) {
			t.Fatalf("orphaned process pid=%d after routed EmergencyStop", pid)
		}
	}
	if len(profiles()) != 0 {
		t.Fatalf("expected all temp profiles cleaned after EmergencyStop, left=%v", profiles())
	}
}
