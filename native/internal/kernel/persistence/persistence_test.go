package persistence

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

func require(t *testing.T, e error) {
	t.Helper()
	if e != nil {
		t.Fatal(e)
	}
}
func fixture(t *testing.T, mode, r string) []byte {
	t.Helper()
	c := exec.Command("node", "testdata/fixture.mjs", mode, r)
	var errout bytes.Buffer
	c.Stderr = &errout
	b, e := c.Output()
	if e != nil {
		t.Fatalf("synthetic Node %s: %v %s", mode, e, errout.String())
	}
	return b
}
func read(t *testing.T, f string) []byte { t.Helper(); b, e := os.ReadFile(f); require(t, e); return b }
func cols(t *testing.T, d *DB, q string) [][]cell {
	t.Helper()
	v, e := d.query(q)
	require(t, e)
	return v
}

func TestSchemaAndBranchInterop(t *testing.T) {
	root := t.TempDir()
	file := func(s string) string { return filepath.Join(root, s) }
	fixture(t, "seed", root)
	var vec struct {
		Branches []struct {
			Leaf     string
			Context  bool
			Expected []string
		}
	}
	require(t, json.Unmarshal(read(t, "testdata/vectors.json"), &vec))
	require(t, Backup(t.Context(), file("old.db"), file("go-new.db")))
	old := read(t, file("old.db"))
	for i := 0; i < 2; i++ {
		b, e := OpenExclusive(file("go-new.db"))
		require(t, e)
		require(t, b.MigrateBusiness())
		require(t, b.Integrity())
		require(t, b.Close())
	}
	var got, want any
	require(t, json.Unmarshal(fixture(t, "go-summary", root), &got))
	require(t, json.Unmarshal(read(t, file("node-summary.json")), &want))
	if !reflect.DeepEqual(got, want) {
		t.Fatal("Node and Go table/index/retained-row mismatch")
	}
	if !bytes.Equal(read(t, file("old.db")), old) {
		t.Fatal("source changed by replica upgrade")
	}
	// Backup refuses an occupied destination without overwriting its contents.
	if e := Backup(t.Context(), file("go-new.db"), file("old.db")); e == nil || !bytes.Equal(read(t, file("old.db")), old) {
		t.Fatal("backup clobbered destination")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if e := Backup(ctx, file("old.db"), file("cancelled")); !errors.Is(e, context.Canceled) {
		t.Fatalf("cancellation %v", e)
	}
	if _, e := os.Stat(file("cancelled")); !os.IsNotExist(e) {
		t.Fatal("published aborted backup")
	}
	require(t, Backup(t.Context(), file("kernel.db"), file("kernel-copy.db")))
	d, e := OpenExclusive(file("kernel-copy.db"))
	require(t, e)
	defer d.Close()
	require(t, d.MigrateKernel())
	require(t, d.MigrateKernel())
	for _, tc := range vec.Branches {
		rows, e := d.Branch("A", &tc.Leaf, tc.Context)
		require(t, e)
		var ids []string
		for _, x := range rows {
			ids = append(ids, x.ID)
		}
		if !reflect.DeepEqual(ids, tc.Expected) {
			t.Fatalf("branch %s: %v", tc.Leaf, ids)
		}
	}
	if _, e = d.Branch("B", &vec.Branches[0].Leaf, false); e == nil {
		t.Fatal("foreign leaf")
	}
	items := func(ids ...string) []EntryInput {
		out := []EntryInput{}
		for _, id := range ids {
			out = append(out, EntryInput{ID: id, Kind: "message", CreatedAt: "fixed", Payload: json.RawMessage(`{"label":"中文\u0000x"}`)})
		}
		return out
	}
	if e = d.AppendEntries("A", items("partial", "tail"), "t"); e == nil {
		t.Fatal("duplicate must rollback")
	}
	if r := cols(t, d, "SELECT entry_id FROM kernel_entries WHERE entry_id='partial'"); len(r) != 0 {
		t.Fatal("partial transaction escaped")
	}
	p := "not-in-A"
	at := items("bad")
	at[0].ParentID = &p
	if e = d.AppendEntries("A", at, "t"); e == nil {
		t.Fatal("foreign parent accepted")
	}
	require(t, d.AppendEntries("A", items("go1", "go2"), "t"))
	require(t, d.Integrity())
	require(t, d.Close())
	fixture(t, "readback", root)
	// Reopen the clean backup, not an old program writing the migrated replica.
	ro, e := OpenReadOnly(file("old.db"))
	require(t, e)
	defer ro.Close()
	require(t, ro.Integrity())
	if e = ro.MigrateBusiness(); e == nil {
		t.Fatal("read-only migration accepted")
	}
	if r := cols(t, ro, "SELECT COUNT(*) FROM pragma_table_info('artifacts') WHERE name='availability_state'"); r[0][0].s != "0" {
		t.Fatal("old source no longer old")
	}
	a, e := OpenReadOnly(file("artifacts.db"))
	require(t, e)
	refs, e := a.SnapshotRefs()
	require(t, e)
	require(t, a.Close())
	if len(refs) != 1 {
		t.Fatal(len(refs))
	}
	require(t, VerifySnapshots(file("files"), refs))
	invalid := append([]ArtifactVersion(nil), refs...)
	invalid[0].Path = "../escape"
	if VerifySnapshots(file("files"), invalid) == nil {
		t.Fatal("unscoped path accepted")
	}
	require(t, os.WriteFile(file("files/one/v1.txt"), []byte("wrong!\n"), 0600))
	if VerifySnapshots(file("files"), refs) == nil {
		t.Fatal("corrupt snapshot accepted")
	}
}

func TestCommittedWALAndSingleWriterAfterAbruptExit(t *testing.T) {
	root := t.TempDir()
	f := func(n string) string { return filepath.Join(root, n) }
	c := exec.Command("node", "testdata/fixture.mjs", "hold-wal", root)
	c.Stdout = io.Discard
	var er bytes.Buffer
	c.Stderr = &er
	require(t, c.Start())
	stopped := false
	defer func() {
		if !stopped {
			_ = c.Process.Kill()
			_ = c.Wait()
		}
	}()
	deadline := time.Now().Add(15 * time.Second)
	for {
		if _, e := os.Stat(f("ready")); e == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("WAL fixture startup timed out")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if st, e := os.Stat(f("wal.db-wal")); e != nil || st.Size() == 0 {
		t.Fatalf("test has no live WAL: %v", e)
	}
	require(t, Backup(t.Context(), f("wal.db"), f("wal-copy.db")))
	if w, e := OpenExclusive(f("wal.db")); e == nil {
		w.Close()
		t.Fatal("two writers acquired")
	}
	r, e := OpenReadOnly(f("wal-copy.db"))
	require(t, e)
	if n := cols(t, r, "SELECT COUNT(*),MAX(k) FROM probe"); n[0][0].s != "200" || n[0][1].s != "199" {
		t.Fatal("committed WAL missing or uncommitted row leaked")
	}
	require(t, r.Integrity())
	require(t, r.Close())
	require(t, c.Process.Kill())
	_ = c.Wait()
	stopped = true
	w, e := OpenExclusive(f("wal.db"))
	require(t, e)
	defer w.Close()
	if n := cols(t, w, "SELECT COUNT(*) FROM probe"); n[0][0].s != "200" {
		t.Fatal("uncommitted row survived crash")
	}
	if w2, err := OpenExclusive(f("wal.db")); err == nil {
		w2.Close()
		t.Fatal("Go second writer acquired")
	}
	require(t, w.Integrity())
	if e = w.MigrateBusiness(); e == nil {
		t.Fatal("unrecognized DB migrated")
	}
}
func TestVersion(t *testing.T) { v, e := Version(); require(t, e); t.Logf("system sqlite=%s", v) }
func BenchmarkAppendTransaction(b *testing.B) {
	r := b.TempDir()
	p := filepath.Join(r, "b.db")
	if e := os.WriteFile(p, nil, 0600); e != nil {
		b.Fatal(e)
	}
	d, e := OpenExclusive(p)
	if e != nil {
		b.Fatal(e)
	}
	defer d.Close()
	if e = d.MigrateKernel(); e != nil {
		b.Fatal(e)
	}
	if e = d.CreateSession("s", "", "", nil, "t"); e != nil {
		b.Fatal(e)
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		e = d.AppendEntries("s", []EntryInput{{ID: fmt.Sprintf("r%d", i), Kind: "message", CreatedAt: "t", Payload: json.RawMessage("null")}}, "t")
		if e != nil {
			b.Fatal(e)
		}
	}
}
