package execution

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func permit(context.Context, Request) bool { return true }
func setup(t *testing.T, c Config) *Executor {
	t.Helper()
	if c.Root == "" {
		c.Root = t.TempDir()
	}
	if c.SessionID == "" {
		c.SessionID = "s"
	}
	x, e := New(c)
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { x.Close() })
	return x
}
func call(id, n string, a M) M { return M{"id": id, "name": n, "args": a} }
func kind(m M) string          { r, _ := m["recovery"].(M); s, _ := r["kind"].(string); return s }
func TestSharedDiskOracle(t *testing.T) {
	var f struct {
		Path  string
		Steps []struct {
			ID, Name, File, Kind string
			Args                 M
			Text                 *string
			Blocked, ReadOnly    bool
		}
	}
	b, e := os.ReadFile("testdata/workspace.json")
	if e != nil {
		t.Fatal(e)
	}
	if e = json.Unmarshal(b, &f); e != nil {
		t.Fatal(e)
	}
	if len(f.Steps) != 16 {
		t.Fatal(len(f.Steps))
	}
	dir := t.TempDir()
	cfg := Config{Root: dir, Allowed: []string{"read", "write", "edit", "ls"}, Authorize: permit}
	x := setup(t, cfg)
	cfg.ReadOnly = true
	ro := setup(t, cfg)
	ctx := context.Background()
	for _, s := range f.Steps {
		v := x
		if s.ReadOnly {
			v = ro
		}
		r := v.Execute(ctx, call(s.ID, s.Name, s.Args))
		if r["toolCallId"] != s.ID || r["toolName"] != s.Name || r["isError"] != (s.Kind != "") || kind(r) != s.Kind || (r["blocked"] == true) != s.Blocked {
			t.Fatalf("%s: %#v", s.ID, r)
		}
		if s.Text != nil && r["content"].([]any)[0].(M)["text"] != *s.Text {
			t.Fatalf("%s text %#v", s.ID, r["content"])
		}
		disk, e := os.ReadFile(filepath.Join(dir, f.Path))
		if e != nil || string(disk) != s.File {
			t.Fatal(s.ID, e, string(disk))
		}
	}
}
func TestFrozenAndUnknownCannotWrite(t *testing.T) {
	dir := t.TempDir()
	if e := os.WriteFile(filepath.Join(dir, "input.txt"), []byte("frozen"), 0600); e != nil {
		t.Fatal(e)
	}
	x := setup(t, Config{Root: dir, Allowed: []string{"write"}, ProtectedPaths: []string{"input.txt"}, Authorize: permit})
	ctx := context.Background()
	for _, p := range []string{"input.txt", "../outside.txt", "C:\\Windows\\file", ".git/config", "alternate:stream"} {
		r := x.Execute(ctx, call("a", "write", M{"path": p, "content": "no"}))
		if kind(r) != "permission" {
			t.Fatal(p, r)
		}
	}
	b, e := os.ReadFile(filepath.Join(dir, "input.txt"))
	if e != nil || string(b) != "frozen" {
		t.Fatal(e, string(b))
	}
	if x.Execute(ctx, call("a", "shell", M{}))["isError"] != true {
		t.Fatal("unregistered capability")
	}
}
func TestForegroundBoundOnce(t *testing.T) {
	var executed atomic.Int32
	var nonces = map[string]bool{}
	mu := sync.Mutex{}
	permitNew := func(ctx context.Context, r Request) (Decision, error) {
		mu.Lock()
		defer mu.Unlock()
		if nonces[r.Nonce] {
			t.Fatal("reused approval nonce")
		}
		nonces[r.Nonce] = true
		return Decision{SessionID: r.SessionID, CallID: r.CallID, Nonce: r.Nonce, Allow: r.CallID != "denied"}, nil
	}
	fg := map[string]Foreground{"foreground_probe": {Description: "synthetic no-op", Parameters: M{"type": "object"}, Validate: func(a M) error {
		if len(a) > 0 {
			return errors.New("unexpected")
		}
		return nil
	}, Run: func(context.Context, Request) (string, error) { executed.Add(1); return "ok", nil }}}
	ctx := context.Background()
	cfg := Config{Allowed: []string{"foreground_probe"}, Authorize: permit, Approve: permitNew, Foreground: fg}
	x := setup(t, cfg)
	for i, c := range []struct {
		id    string
		want  string
		count int32
	}{{"denied", "permission", 0}, {"allowed", "", 1}, {"allowed", "loop", 1}, {"second", "", 2}} {
		r := x.Execute(ctx, call(c.id, "foreground_probe", M{}))
		if kind(r) != c.want || executed.Load() != c.count {
			t.Fatal(i, r, executed.Load())
		}
	}
	if len(nonces) != 3 {
		t.Fatal("fresh approval missing")
	}
	cfg.Approve = func(_ context.Context, r Request) (Decision, error) {
		return Decision{CallID: r.CallID, SessionID: "another", Nonce: r.Nonce, Allow: true}, nil
	}
	y := setup(t, cfg)
	if kind(y.Execute(ctx, call("x", "foreground_probe", M{}))) != "permission" || executed.Load() != 2 {
		t.Fatal("foreign allowance accepted")
	}
	wait := make(chan struct{})
	release := make(chan struct{})
	cfg.Approve = func(_ context.Context, r Request) (Decision, error) {
		close(wait)
		<-release
		return Decision{CallID: r.CallID, SessionID: r.SessionID, Nonce: r.Nonce, Allow: true}, nil
	}
	z := setup(t, cfg)
	cctx, cancel := context.WithCancel(ctx)
	result := make(chan M)
	go func() { result <- z.Execute(cctx, call("z", "foreground_probe", M{})) }()
	<-wait
	cancel()
	close(release)
	if kind(<-result) != "aborted" || executed.Load() != 2 {
		t.Fatal("late approval after cancellation")
	}
}
func TestConcurrentTasksIndependentReadback(t *testing.T) {
	dir := t.TempDir()
	x := setup(t, Config{Root: dir, Allowed: []string{"read", "write", "ls", "edit"}, Authorize: permit})
	ctx := context.Background()
	var wg sync.WaitGroup
	for k := 0; k < 32; k++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			p := fmt.Sprintf("task-%02d/report.md", k)
			v := "amount " + strconv.Itoa(k)
			r := x.ExecuteBatch(ctx, []M{call("w"+p, "write", M{"path": p, "content": v}), call("r"+p, "read", M{"path": p}), call("l"+p, "ls", M{"path": filepath.Dir(p)}), call("e"+p, "edit", M{"path": p, "oldText": v, "newText": v + " verified"})})
			for _, o := range r {
				if o["isError"] == true {
					t.Errorf("%d: %#v", k, o)
				}
			}
		}()
	}
	wg.Wait()
	for k := 0; k < 32; k++ {
		b, e := os.ReadFile(filepath.Join(dir, fmt.Sprintf("task-%02d/report.md", k)))
		if e != nil || string(b) != "amount "+strconv.Itoa(k)+" verified" {
			t.Fatal(k, e, string(b))
		}
	}
}
func TestDurableFenceAndPostCommitFailure(t *testing.T) {
	root := t.TempDir()
	saved := map[string]bool{}
	journal := func(_ context.Context, r Request) error {
		if saved[r.CallID] {
			return errors.New("already seen")
		}
		saved[r.CallID] = true
		return nil
	}
	c := Config{Root: root, Allowed: []string{"write"}, Authorize: permit, Journal: journal, AfterWrite: func(context.Context, Request) error { return errors.New("record unavailable") }}
	a := setup(t, c)
	cmd := call("x", "write", M{"path": "payload", "content": "delivered"})
	r := a.Execute(context.Background(), cmd)
	if kind(r) != "execution" || r["recovery"].(M)["executed"] != true {
		t.Fatal(r)
	}
	b, e := os.ReadFile(filepath.Join(root, "payload"))
	if e != nil || string(b) != "delivered" {
		t.Fatal(e, string(b))
	}
	again := setup(t, c)
	if r = again.Execute(context.Background(), cmd); kind(r) != "loop" {
		t.Fatal(r)
	}
}
func TestExplicitCapabilitiesAndSessionIsolation(t *testing.T) {
	c := Config{Allowed: []string{"write", "read", "global_admin"}}
	x := setup(t, c)
	if len(x.Specs()) != 1 || x.Specs()[0]["name"] != "read" {
		t.Fatal(x.Specs())
	}
	c.Authorize = permit
	c.ReadOnly = true
	y := setup(t, c)
	if !reflect.DeepEqual(x.Specs(), y.Specs()) {
		t.Fatal("readonly specs changed")
	}
	ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	if kind(x.Execute(ctx, call("a", "read", M{"path": "none"}))) != "aborted" {
		t.Fatal("expired call ran")
	}
}
