package contextview

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"
)

func TestSummaryAndCache(t *testing.T) {
	raw, _ := os.ReadFile("testdata/contract.json")
	var f struct {
		Summaries    []struct{ Name, Summary, Previous, Expected string }
		PrefixOrders []struct {
			Names   []string
			Indices []int
		}
	}
	if e := json.Unmarshal(raw, &f); e != nil {
		t.Fatal(e)
	}
	for _, r := range f.Summaries {
		if g := FinalizeSummary(r.Summary, r.Previous, 10000); g != r.Expected {
			t.Errorf("%s whitespace/section contract mismatch: %q", r.Name, g)
		}
	}
	for _, r := range f.PrefixOrders {
		list := make([]any, len(r.Names))
		for i, n := range r.Names {
			list[i] = Object{"name": n, "index": i}
		}
		var got []int
		for _, x := range CanonicalizeToolSpecs(list) {
			got = append(got, obj(x)["index"].(int))
		}
		if !reflect.DeepEqual(got, r.Indices) {
			t.Error("canonical tool order", got, r.Indices)
		}
	}
}
func TestCompactTransaction(t *testing.T) {
	raw, _ := os.ReadFile("testdata/contract.json")
	var f struct {
		Decisions []struct {
			Name, Mode, Want string
			Commits          int
		}
	}
	if e := json.Unmarshal(raw, &f); e != nil {
		t.Fatal(e)
	}
	for _, row := range f.Decisions {
		t.Run(row.Name, func(t *testing.T) {
			br := []Object{entry("a", Object{"role": "user", "content": "do not upload\n" + strings.Repeat("notes ", 140)}), entry("b", Object{"role": "assistant", "content": "past"}), entry("c", Object{"role": "user", "content": "next"})}
			s, _ := ReplayBranch(br, nil)
			b := Budget{2048, 0, 0, .8}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			calls, commits := 0, 0
			leaf := "c"
			sum := func(ctx context.Context, prefix Messages, limit int, reason string) (string, Object, error) {
				calls++
				switch row.Mode {
				case "error":
					return "", nil, errors.New("synthetic")
				case "cancel":
					cancel()
				case "stale":
					leaf = "d"
				case "empty":
					return "", nil, nil
				}
				return "summary", nil, nil
			}
			commit := func(ctx context.Context, want string, payload Object) (Snapshot, error) {
				if ctx.Err() != nil {
					return Snapshot{}, ctx.Err()
				}
				if want != leaf {
					return Snapshot{}, ErrStale
				}
				commits++
				return ReplayBranch(append(br, Object{"kind": "compaction", "entryId": "cp", "payload": payload}), nil)
			}
			result := Compact(ctx, Input{Snapshot: s, Budget: &b, KeepRecent: 1, Force: row.Mode != "normal"}, sum, commit)
			if result.Reason != row.Want || commits != row.Commits || calls > 1 {
				t.Errorf("reason %q, commits %d, calls %d", result.Reason, commits, calls)
			}
			if commits > 0 && result.Payload["summary"] != "summary\n历史用户要求摘录（后续变更优先）\ndo not upload" {
				t.Error("summary or preserved constraints changed")
			}
		})
	}
}
