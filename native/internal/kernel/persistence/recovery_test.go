package persistence

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

func TestBundleAndDelivery(t *testing.T) {
	base := t.TempDir()
	p := func(s string) string { return filepath.Join(base, filepath.FromSlash(s)) }
	require(t, os.MkdirAll(p("live/data"), 0700))
	require(t, os.MkdirAll(p("live/harness"), 0700))
	frozen := materialize041(t)
	for _, s := range []string{"alpha", "beta", "crashed"} {
		files := p("live/harness/files/" + s)
		require(t, os.MkdirAll(filepath.Join(files, "inputs"), 0700))
		require(t, os.WriteFile(filepath.Join(files, "inputs", "source.txt"), []byte("input:"+s), 0600))
		require(t, os.WriteFile(filepath.Join(files, "报告.md"), []byte("output:"+s), 0600))
	}
	require(t, os.Rename(filepath.Join(frozen, "snapshots"), p("live/harness/artifacts")))
	require(t, os.Rename(filepath.Join(frozen, "reference.db"), p("live/data/fusion.db")))
	require(t, os.WriteFile(p("live/data/kernel.db"), nil, 0600))
	kd, e := OpenExclusive(p("live/data/kernel.db"))
	require(t, e)
	require(t, kd.MigrateKernel())
	require(t, kd.CreateSession("A", "", "", nil, "fixed"))
	require(t, kd.Close())
	d, e := OpenExclusive(p("live/data/fusion.db"))
	require(t, e)
	require(t, d.MigrateBusiness())
	defer d.Close()
	d2 := Delivery{ArtifactID: "two", SessionID: "A", ProjectID: "P", FileID: "f2", At: "fixed", Title: "report", Path: "report.md", EventKey: "evt-v1"}
	r, e := d.CommitApprovedDelivery(p("live/harness/artifacts"), d2, []byte("version one"))
	require(t, e)
	if r.Version != 1 {
		t.Fatal(r)
	}
	repeat, e := d.CommitApprovedDelivery(p("live/harness/artifacts"), d2, []byte("version one"))
	require(t, e)
	if !repeat.Duplicate {
		t.Fatal("missing event deduplication")
	}
	d2.ExpectedVersion = 1
	d2.EventKey = "evt-same"
	repeat, e = d.CommitApprovedDelivery(p("live/harness/artifacts"), d2, []byte("version one"))
	require(t, e)
	if !repeat.Unchanged {
		t.Fatal("identical content created version")
	}
	d2.EventKey = "evt-v2"
	d2.ExpectedVersion = 0
	_, e = d.CommitApprovedDelivery(p("live/harness/artifacts"), d2, []byte("version two"))
	if !errors.Is(e, ErrVersionConflict) {
		t.Fatal(e)
	}
	d2.ExpectedVersion = 1
	foreign := d2
	foreign.ProjectID = "another"
	_, e = d.CommitApprovedDelivery(p("live/harness/artifacts"), foreign, []byte("version two"))
	if !errors.Is(e, ErrScope) {
		t.Fatal("foreign write", e)
	}
	require(t, d.exec("CREATE TRIGGER synthetic_delivery_failure BEFORE INSERT ON artifact_versions BEGIN SELECT RAISE(ABORT,'injected'); END"))
	_, e = d.CommitApprovedDelivery(p("live/harness/artifacts"), d2, []byte("version two"))
	if e == nil {
		t.Fatal("missing injected failure")
	}
	h, e := os.ReadDir(p("live/harness/artifacts/two"))
	require(t, e)
	if len(h) != 1 {
		t.Fatal("orphan or deleted version", len(h))
	}
	if s := cols(t, d, "SELECT current_version,version_count FROM artifacts WHERE artifact_id='two'"); s[0][0].s != "1" || s[0][1].s != "1" {
		t.Fatal("rollback lost version")
	}
	require(t, d.exec("DROP TRIGGER synthetic_delivery_failure"))
	r, e = d.CommitApprovedDelivery(p("live/harness/artifacts"), d2, []byte("version two"))
	require(t, e)
	if r.Version != 2 {
		t.Fatal(r)
	}
	// 12 concurrent attempts for a single next slot: exactly one owns a
	// committed version. Contents and all old snapshots are checked later.
	var wg sync.WaitGroup
	var mu sync.Mutex
	ok, conflict := 0, 0
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			v := d2
			v.ExpectedVersion = 2
			v.EventKey = fmt.Sprintf("evt-race-%d", i)
			_, e := d.CommitApprovedDelivery(p("live/harness/artifacts"), v, []byte(fmt.Sprintf("race:%d", i)))
			mu.Lock()
			defer mu.Unlock()
			if e == nil {
				ok++
			} else if errors.Is(e, ErrVersionConflict) {
				conflict++
			} else {
				t.Error(e)
			}
		}()
	}
	wg.Wait()
	if ok != 1 || conflict != 11 {
		t.Fatalf("success=%d conflict=%d", ok, conflict)
	}
	if _, e = BackupQuiescent(t.Context(), p("live"), p("held")); e == nil {
		t.Fatal("recovery set acquired while writer owned database")
	}
	if _, e = os.Stat(p("held/" + recoveryMarker)); !os.IsNotExist(e) {
		t.Fatal("failed backup marked usable")
	}
	require(t, d.Close())
	m, e := BackupQuiescent(t.Context(), p("live"), p("bundle"))
	require(t, e)
	if m.Versions != 5 || len(m.Databases) != 2 {
		t.Fatal(m)
	}
	require(t, RestoreRecoverySet(t.Context(), p("bundle"), p("restored")))
	for _, n := range []string{"data/fusion.db", "data/kernel.db", recoveryMarker} {
		if !bytes.Equal(read(t, p("bundle/"+n)), read(t, p("restored/"+n))) {
			t.Fatal("restored bytes differ", n)
		}
	}
	if e = RestoreRecoverySet(t.Context(), p("bundle"), p("live")); e == nil {
		t.Fatal("overwrote live root")
	}
	// Node can resume against restored old copies; no unsupported downgrade
	// of a new schema or mutation of a running project is involved.
	db, e := OpenReadOnly(p("restored/data/fusion.db"))
	require(t, e)
	refs, e := db.SnapshotRefs()
	require(t, e)
	require(t, db.Close())
	require(t, VerifySnapshots(p("restored/harness/artifacts"), refs))
	require(t, os.WriteFile(p("bundle/harness/artifacts/doc/v1.md"), []byte("DAMAGED"), 0600))
	if e = RestoreRecoverySet(t.Context(), p("bundle"), p("failed-restore")); e == nil {
		t.Fatal("corrupt recovery set restored")
	}
	if _, e = os.Stat(p("failed-restore/" + recoveryMarker)); !os.IsNotExist(e) {
		t.Fatal("failed restore marked complete")
	}
}
func TestMigrationIsAtomicOnUnexpectedOldSchema(t *testing.T) {
	f := filepath.Join(t.TempDir(), "incompatible.db")
	require(t, os.WriteFile(f, nil, 0600))
	d, e := OpenExclusive(f)
	require(t, e)
	defer d.Close()
	require(t, d.exec("CREATE TABLE artifacts(artifact_id TEXT PRIMARY KEY,title TEXT); INSERT INTO artifacts VALUES('one','keep')"))
	if d.MigrateBusiness() == nil {
		t.Fatal("unsupported schema migrated")
	}
	r := cols(t, d, "SELECT name FROM sqlite_master WHERE type='table'")
	if len(r) != 1 || r[0][0].s != "artifacts" {
		t.Fatal("partly applied schema")
	}
	if r = cols(t, d, "SELECT title FROM artifacts"); r[0][0].s != "keep" {
		t.Fatal("legacy row changed")
	}
}
func TestKernelLargeInterleavedRollback(t *testing.T) {
	f := filepath.Join(t.TempDir(), "many.db")
	require(t, os.WriteFile(f, nil, 0600))
	d, e := OpenExclusive(f)
	require(t, e)
	defer d.Close()
	require(t, d.MigrateKernel())
	for i := 0; i < 12; i++ {
		sid := fmt.Sprintf("s%d", i)
		require(t, d.CreateSession(sid, "", "", nil, "t"))
		rows := make([]EntryInput, 128)
		for j := range rows {
			rows[j] = EntryInput{ID: fmt.Sprintf("n%03d", j), Kind: "message", CreatedAt: "t", Payload: json.RawMessage(fmt.Sprintf(`{"owner":%d,"ix":%d}`, i, j))}
		}
		require(t, d.AppendEntries(sid, rows, "t"))
		if e := d.AppendEntries(sid, rows, "t"); e == nil {
			t.Fatal("duplicate batch succeeded")
		}
		rr, e := d.Branch(sid, nil, false)
		require(t, e)
		if len(rr) != len(rows) {
			t.Fatal(len(rr))
		}
		for j, x := range rr {
			if x.ID != rows[j].ID || !bytes.Equal(x.Payload, rows[j].Payload) {
				t.Fatal("wrong scoped row", i, j)
			}
		}
	}
	require(t, d.Integrity())
}
