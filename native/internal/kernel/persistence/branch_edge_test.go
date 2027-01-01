package persistence

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestBranchFallbackCorruptionAndChunkedRead(t *testing.T) {
	p := filepath.Join(t.TempDir(), "kernel.db")
	require(t, os.WriteFile(p, nil, 0600))
	d, e := OpenExclusive(p)
	require(t, e)
	defer d.Close()
	require(t, d.MigrateKernel())
	require(t, d.CreateSession("s", "", "", nil, "t"))
	for _, x := range []EntryInput{{ID: "a", Kind: "message", Payload: json.RawMessage("1"), CreatedAt: "t"}, {ID: "b", Kind: "compaction", Payload: json.RawMessage(`{"keepFromEntryId":"missing"}`), CreatedAt: "t"}, {ID: "c", Kind: "message", Payload: json.RawMessage("3"), CreatedAt: "t"}} {
		require(t, d.AppendEntries("s", []EntryInput{x}, "t"))
	}
	r, e := d.Branch("s", nil, true)
	require(t, e)
	if len(r) != 3 || r[0].ID != "a" {
		t.Fatal(r)
	}
	require(t, d.exec("UPDATE kernel_entries SET parent_id='c' WHERE entry_id='a'"))
	if _, e = d.Branch("s", nil, true); e == nil {
		t.Fatal("cycle silently truncated")
	}
	require(t, d.exec("UPDATE kernel_entries SET parent_id='gone' WHERE entry_id='a'"))
	if _, e = d.Branch("s", nil, false); e == nil {
		t.Fatal("missing parent hidden")
	}
}
func TestPayloadChunkBoundariesWithRetainedAnchor(t *testing.T) {
	f := filepath.Join(t.TempDir(), "kernel.db")
	require(t, os.WriteFile(f, nil, 0600))
	d, e := OpenExclusive(f)
	require(t, e)
	defer d.Close()
	require(t, d.MigrateKernel())
	require(t, d.CreateSession("long", "", "", nil, "t"))
	entries := make([]EntryInput, 513)
	for i := range entries {
		entries[i] = EntryInput{ID: fmt.Sprintf("n%04d", i), Kind: "message", CreatedAt: "t", Payload: json.RawMessage(fmt.Sprint(i))}
	}
	entries[509].Kind = "compaction"
	entries[509].Payload = json.RawMessage(`{"keepFromEntryId":"n0507"}`)
	require(t, d.AppendEntries("long", entries, "t"))
	for _, tc := range []struct {
		ctx   bool
		start int
	}{{false, 0}, {true, 507}} {
		out, e := d.Branch("long", nil, tc.ctx)
		require(t, e)
		if len(out) != 513-tc.start {
			t.Fatal(len(out))
		}
		for i, v := range out {
			j := tc.start + i
			if v.ID != entries[j].ID || string(v.Payload) != string(entries[j].Payload) {
				t.Fatal("batch order or payload mismatch")
			}
		}
	}
}
