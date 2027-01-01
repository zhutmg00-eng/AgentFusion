package execution

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

// Backends that restart call IDs at call_0 every step must not be refused as
// replays; the same ID twice within one step still is.
func TestCallIDDedupIsPerStep(t *testing.T) {
	dir := t.TempDir()
	x := setup(t, Config{Root: dir, Allowed: []string{"write"}, Authorize: permit})
	for step, name := range []string{"a.txt", "b.txt"} {
		ctx := WithStep(context.Background(), step+1)
		if r := x.Execute(ctx, call("call_0", "write", M{"path": name, "content": name})); r["isError"] == true {
			t.Fatal(step, r)
		}
	}
	for _, n := range []string{"a.txt", "b.txt"} {
		if b, e := os.ReadFile(filepath.Join(dir, n)); e != nil || string(b) != n {
			t.Fatal(n, e)
		}
	}
	ctx := WithStep(context.Background(), 2)
	if r := x.Execute(ctx, call("call_0", "write", M{"path": "c.txt", "content": "c"})); kind(r) != "loop" {
		t.Fatal("same-step replay accepted", r)
	}
	if StepOf(context.Background()) != 0 || StepOf(ctx) != 2 {
		t.Fatal("step context")
	}
}
