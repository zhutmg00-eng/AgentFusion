package contextview

import (
	"context"
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"
)

func TestOwnedPrepareLongLineages(t *testing.T) {
	var f struct {
		Entries  []Object
		Branches []struct {
			Leaf, KeepFrom, Allowed, Forbidden string
			Tail, IDs                          []string
		}
		Expected struct {
			RetainedCount, Estimated, Displaced, First, Window, Output int
			System                                                     string
		}
	}
	data, e := os.ReadFile("testdata/phase2-long.json")
	if e != nil {
		t.Fatal(e)
	}
	if e = json.Unmarshal(data, &f); e != nil {
		t.Fatal(e)
	}
	for _, row := range f.Branches {
		t.Run(row.Leaf, func(t *testing.T) {
			br, e := BranchForLeaf(f.Entries, "fixture", row.Leaf)
			if e != nil {
				t.Fatal(e)
			}
			snap, e := ReplayBranch(br, nil)
			if e != nil {
				t.Fatal(e)
			}
			if len(snap.Messages) != f.Expected.RetainedCount {
				t.Fatal("unexpected selected history size")
			}
			w := ownedInput{Version: 1, Mode: "plan", System: f.Expected.System, Messages: snap.Messages, Model: Object{"id": "model"}, Leaf: row.Leaf, Keep: 4, MinSteps: 2, Budget: Budget{f.Expected.Window, f.Expected.Output, 0, .8}}
			for _, entry := range br {
				msg := obj(obj(entry["payload"])["message"])
				id := st(entry["entryId"])
				w.Branch = append(w.Branch, ownedHead{id, st(entry["kind"]), st(msg["role"]), msg["synthetic"] == true})
				w.EntryIDs = append(w.EntryIDs, id)
			}
			raw, _ := json.Marshal(w)
			answer, e := HandlePrepare(context.Background(), raw)
			if e != nil {
				t.Fatal(e)
			}
			var out ownedOutput
			if e = json.Unmarshal(answer, &out); e != nil {
				t.Fatal(e)
			}
			if out.Reason != "ready" || out.First != f.Expected.First || out.Displaced != f.Expected.Displaced || out.Measurement.EstimatedTokens != f.Expected.Estimated || out.KeepFrom != row.KeepFrom || len(out.Patches) != 0 {
				t.Fatalf("read-only plan mismatch: %+v", out)
			}
			// Readback oracle: compress exactly as proposed. Retained tool results must still match their caller.
			if !reflect.DeepEqual(w.EntryIDs[out.First:], row.Tail) {
				t.Fatal("split or wrong-branch tool batch")
			}
			q, _ := json.Marshal(w.Messages[:out.First])
			if !strings.Contains(string(q), row.Allowed) || strings.Contains(string(q), row.Forbidden) {
				t.Fatal("incorrect sibling lineage")
			}
			cp := Object{"entryId": "compacted", "kind": "compaction", "createdAt": "2027-01-01T00:00:00Z", "payload": Object{"summary": "ready", "keepFromEntryId": out.KeepFrom}}
			post, e := ReplayBranch(append(br, cp), nil)
			if e != nil {
				t.Fatal(e)
			}
			for i, id := range row.IDs {
				if obj(array(post.Messages[1]["content"])[i])["id"] != id || post.Messages[i+2]["toolCallId"] != id {
					t.Fatal("tool-call/result pair split")
				}
			}
			if len(post.Messages) != 6 || post.Messages[5]["synthetic"] != true {
				t.Fatal("continuation lost")
			}
			w.Budget.ContextWindow = 8192
			raw, _ = json.Marshal(w)
			answer, e = HandlePrepare(context.Background(), raw)
			if e != nil {
				t.Fatal(e)
			}
			if e = json.Unmarshal(answer, &out); e != nil || out.Reason != "below_threshold" || out.Measurement.EstimatedTokens != f.Expected.Estimated {
				t.Fatal("high-window mismatch")
			}
		})
	}
}
func TestOwnedPrepareRejectsBadInputAndCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, e := HandlePrepare(ctx, []byte("{}")); e != context.Canceled {
		t.Fatal(e)
	}
	w := ownedInput{Version: 1, Mode: "plan", Messages: Messages{{"role": "user", "content": "synthetic"}}, Keep: 4, Leaf: "leaf", Budget: Budget{100, 10, 0, .8}, Branch: []ownedHead{{"leaf", "message", "user", false}}, EntryIDs: []string{"other"}}
	raw, _ := json.Marshal(w)
	if _, e := HandlePrepare(context.Background(), raw); e == nil {
		t.Fatal("invalid cross-branch entry accepted")
	}
	w.EntryIDs = []string{"leaf", "leaf"}
	raw, _ = json.Marshal(w)
	if _, e := HandlePrepare(context.Background(), raw); e == nil {
		t.Fatal("duplicate entry accepted")
	}
	w.EntryIDs = []string{"leaf"}
	w.Leaf = "stale"
	raw, _ = json.Marshal(w)
	if _, e := HandlePrepare(context.Background(), raw); e == nil {
		t.Fatal("wrong leaf accepted")
	}
}
func TestCompressionSuspensionIsScopedToItsOwningBranch(t *testing.T) {
	b := Budget{1000, 0, 0, .8}
	br := []Object{entry("before", Object{"role": "user", "content": strings.Repeat("a", 3250)})}
	s, e := ReplayBranch(br, nil)
	if e != nil {
		t.Fatal(e)
	}
	r := Prepare(Input{Snapshot: s, Budget: &b, Suspension: Object{"entryId": "sibling-compaction", "baselineTokens": 810, "contextWindow": 1000}})
	if r.Measurement.Suspended {
		t.Fatal("sibling's suspension suppressed this branch")
	}
}

// The owner may charge for a locally-held image. It may not interpret arbitrary
// wire data as an image, or accept a reference for a different position.
func TestScopedImageFrameValidation(t *testing.T) {
	frame := func(block Object) []byte {
		item := ownedInput{Version: 1, Mode: "view", MediaRefs: true, Messages: Messages{{"role": "user", "content": []any{block}}},
			Budget: Budget{100000, 128, 0, .8}}
		raw, err := json.Marshal(item)
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	good := Object{"type": "image", "ref": 0, "cost": 2734}
	result, err := HandlePrepare(context.Background(), frame(good))
	if err != nil {
		t.Fatal(err)
	}
	var parsed ownedOutput
	if json.Unmarshal(result, &parsed) != nil || !parsed.MediaRefs || parsed.Measurement.EstimatedTokens != 2738 {
		t.Fatal("unexpected trusted cost projection")
	}
	for _, v := range []Object{{"type": "image", "ref": 0, "cost": 2734, "data": "synthetic"}, {"type": "image", "ref": 1, "cost": 2734}, {"type": "image", "ref": 0, "cost": -1}, {"type": "image", "ref": 0, "cost": 800.5}, {"type": "image", "ref": 0, "cost": 2147483648}} {
		if _, err := HandlePrepare(context.Background(), frame(v)); err == nil {
			t.Fatal("malformed scoped image accepted")
		}
	}
}
