package persistence

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// The released 0.4.1 store fixture has metadata for six synthetic files.
// Supply the corresponding file bodies and the independently specified
// approval/usage/event rows below. No fixture generation runtime is needed.
func seedRehearsal(t *testing.T, root string) {
	t.Helper()
	dir := materialize041(t)
	require(t, os.MkdirAll(filepath.Join(root, "data"), 0700))
	for _, s := range []string{"alpha", "beta", "crashed"} {
		files := filepath.Join(root, "harness", "files", s)
		require(t, os.MkdirAll(filepath.Join(files, "inputs"), 0700))
		require(t, os.WriteFile(filepath.Join(files, "inputs", "source.txt"), []byte("input:"+s), 0600))
		require(t, os.WriteFile(filepath.Join(files, "报告.md"), []byte("output:"+s), 0600))
	}
	require(t, os.Rename(filepath.Join(dir, "snapshots"), filepath.Join(root, "harness", "artifacts")))
	fusion := filepath.Join(root, "data", "fusion.db")
	require(t, os.Rename(filepath.Join(dir, "reference.db"), fusion))
	d, e := OpenExclusive(fusion)
	require(t, e)
	defer d.Close()
	require(t, d.exec(`INSERT INTO appr_settings(scope_key,mode) VALUES('beta','assist');
        INSERT INTO appr_requests(id,tool,status) VALUES('r','write','denied');
        INSERT INTO appr_cache(pattern_key,scope) VALUES('p','once');
        INSERT INTO appr_audit(decision,request_id) VALUES('deny','r');
        INSERT INTO usage(room_id,input_tokens,output_tokens) VALUES('alpha',19,5);
        INSERT INTO events(seq,thread_id,topic) VALUES(7,'session:alpha','message'),(99,'session:alpha','state_changed');
        UPDATE sqlite_sequence SET seq=110 WHERE name='events';`))
	require(t, d.Close())
	k := filepath.Join(root, "data", "kernel.db")
	require(t, os.WriteFile(k, nil, 0600))
	kd, e := OpenExclusive(k)
	require(t, e)
	defer kd.Close()
	require(t, kd.exec(sessionSchema))
	require(t, kd.CreateSession("alpha", "", "", nil, "fixed"))
	var vec struct {
		Seed []struct {
			ID, Kind string
			Parent   *string
			Payload  json.RawMessage
		}
	}
	require(t, json.Unmarshal(read(t, "testdata/vectors.json"), &vec))
	for _, m := range vec.Seed {
		require(t, kd.AppendEntries("alpha", []EntryInput{{ID: m.ID, Kind: m.Kind, CreatedAt: "fixed", ParentID: m.Parent, Payload: m.Payload}}, "fixed"))
	}
	require(t, kd.Close())
}

var rehearsalSample = flag.String("rehearsal-sample", "", "另存固定的合成双库到全新绝对路径，仅供独立演练")

func TestRehearsal(t *testing.T) {
	base := t.TempDir()
	src := filepath.Join(base, "source")
	out := filepath.Join(base, "out")
	seedRehearsal(t, src)
	report, e := RehearseMigration(t.Context(), src, out)
	if e != nil {
		t.Fatal(report, e)
	}
	encoded, e := json.Marshal(report)
	require(t, e)
	t.Log(string(encoded))
	if report.Stage != "complete" || report.LastEvent != 99 || report.EventSequence != 110 || report.Versions != 2 || report.Files != 6 || len(report.Differences) != 0 || bytes.Contains(encoded, []byte("alpha")) {
		t.Fatal("unexpected rehearsal report")
	}
	for tab, n := range map[string]int64{"fusion.db/harness_messages": 15, "fusion.db/appr_requests": 1, "fusion.db/usage": 1, "fusion.db/events": 2, "kernel.db/kernel_entries": 5} {
		if report.Rows[tab] != n {
			t.Fatal(tab, report.Rows[tab])
		}
	}
	for _, part := range []string{"candidate", "rollback"} {
		root := filepath.Join(out, part)
		db, e := OpenReadOnly(filepath.Join(root, "data", "fusion.db"))
		require(t, e)
		defer db.Close()
		v, e := db.ReadLegacySession("beta", "", 5)
		require(t, e)
		if v.ApprovalMode != "assist" || len(v.Messages) != 5 {
			t.Fatal("approval or messages changed")
		}
		if rows := cols(t, db, "SELECT seq FROM sqlite_sequence WHERE name='events'"); rows[0][0].s != "110" {
			t.Fatal("event high-water mark reset")
		}
		require(t, db.Close())
		kd, e := OpenReadOnly(filepath.Join(root, "data", "kernel.db"))
		require(t, e)
		defer kd.Close()
		exists, e := kd.hasTable("kernel_tasks")
		require(t, e)
		if exists != (part == "candidate") {
			t.Fatal("wrong schema after restore")
		}
		branch, e := kd.Branch("alpha", nil, false)
		require(t, e)
		if len(branch) != 4 || branch[1].ID != "fork" || branch[3].ID != "tail" {
			t.Fatal("fork selection changed")
		}
		require(t, kd.Close())
		if string(read(t, filepath.Join(root, "harness", "files", "alpha", "inputs", "source.txt"))) != "input:alpha" {
			t.Fatal("input changed")
		}
	}
	if _, e = RehearseMigration(t.Context(), src, out); e == nil {
		t.Fatal("overwrote existing recovery directory")
	}
	if _, e = RehearseMigration(t.Context(), src, filepath.Join(src, "bad")); e == nil {
		t.Fatal("wrote inside source")
	}
	if _, e = RehearseMigration(t.Context(), src, filepath.Join(base, "next")); e != nil {
		t.Fatal("immutable read created a sidecar", e)
	}
	if path := *rehearsalSample; path != "" {
		if !filepath.IsAbs(path) || filepath.Clean(path) != path || runtime.GOOS == "windows" && (len(filepath.VolumeName(path)) != 2 || strings.EqualFold(filepath.VolumeName(path), "C:")) {
			t.Fatal("expected absolute non-system sample path")
		}
		real, e := filepath.EvalSymlinks(filepath.Dir(path))
		require(t, e)
		if real != filepath.Dir(path) && (runtime.GOOS != "windows" || !strings.EqualFold(real, filepath.Dir(path))) {
			t.Fatal("sample parent must be a real directory")
		}
		// Create the destination exclusively. Never overwrite an existing file.
		require(t, os.Mkdir(path, 0700))
		seedRehearsal(t, path)
	}
}

func TestRehearsalRefusals(t *testing.T) {
	for _, tc := range []string{"sidecar", "missing-input", "broken-snapshot", "broken-tree", "cancelled"} {
		t.Run(tc, func(t *testing.T) {
			base := t.TempDir()
			src := filepath.Join(base, "src")
			out := filepath.Join(base, "out")
			seedRehearsal(t, src)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			switch tc {
			case "sidecar":
				require(t, os.WriteFile(filepath.Join(src, "data", "fusion.db-wal"), []byte("uncheckpointed"), 0600))
			case "missing-input":
				require(t, os.Remove(filepath.Join(src, "harness", "files", "alpha", "inputs", "source.txt")))
			case "broken-snapshot":
				require(t, os.WriteFile(filepath.Join(src, "harness", "artifacts", "doc", "v1.md"), []byte("wrong"), 0600))
			case "broken-tree":
				d, e := OpenExclusive(filepath.Join(src, "data", "kernel.db"))
				require(t, e)
				require(t, d.exec("UPDATE kernel_entries SET parent_id='left' WHERE entry_id='left'"))
				require(t, d.Close())
			case "cancelled":
				cancel()
			}
			r, e := RehearseMigration(ctx, src, out)
			if e == nil || r.Stage == "complete" {
				t.Fatal("invalid copy accepted")
			}
			if _, e = os.Stat(filepath.Join(out, "rollback", recoveryMarker)); !errors.Is(e, os.ErrNotExist) {
				t.Fatal("unexpected rollback marker")
			}
		})
	}
}

// Deliberately leave SQLite with a committed request followed by a dirty
// transaction. Exit bypasses the deferred rollback and normal close paths.
func TestRehearsalCrash(t *testing.T) {
	if len(os.Args) > 2 && os.Args[len(os.Args)-2] == "--crash-rehearsal" {
		db, e := OpenExclusive(os.Args[len(os.Args)-1])
		require(t, e)
		require(t, db.MigrateKernel())
		require(t, db.CreateSession("s", "", "", nil, "ts"))
		require(t, db.AppendEntries("s", []EntryInput{{ID: "committed", Kind: "message", CreatedAt: "ts", Payload: json.RawMessage("1")}}, "ts"))
		require(t, db.exec("PRAGMA cache_size=1; BEGIN IMMEDIATE; UPDATE kernel_sessions SET leaf_entry_id='dirty'; INSERT INTO kernel_entries(session_id,entry_id,kind,payload_json,created_at) VALUES('s','dirty','message',hex(zeroblob(131072)),'ts')"))
		os.Exit(71)
	}
	name := filepath.Join(t.TempDir(), "copy.db")
	require(t, os.WriteFile(name, nil, 0600))
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestRehearsalCrash$", "--", "--crash-rehearsal", name)
	var exit *exec.ExitError
	if e := cmd.Run(); !errors.As(e, &exit) || exit.ExitCode() != 71 {
		t.Fatal("crash fixture did not reach dirty transaction", e)
	}
	db, e := OpenExclusive(name)
	require(t, e)
	defer db.Close()
	require(t, db.Integrity())
	if e = db.AppendEntries("s", []EntryInput{{ID: "committed", Kind: "message", CreatedAt: "ts", Payload: json.RawMessage("1")}}, "ts"); e == nil {
		t.Fatal("replayed committed request")
	}
	branch, e := db.Branch("s", nil, false)
	require(t, e)
	if len(branch) != 1 || branch[0].ID != "committed" || len(cols(t, db, "SELECT seq FROM kernel_entries")) != 1 {
		t.Fatal("incorrect crash recovery")
	}
}

func TestRehearsalDetectsChangedCells(t *testing.T) {
	base := t.TempDir()
	src := filepath.Join(base, "离线 #1 %25")
	seedRehearsal(t, src)
	file := filepath.Join(src, "data", "fusion.db")
	d, e := OpenExclusive(file)
	require(t, e)
	defer d.Close()
	require(t, d.exec(`WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i<130) INSERT INTO usage(room_id,tps) SELECT 'alpha',0.5 FROM n`))
	require(t, d.Close())
	clone := filepath.Join(base, "clone")
	_, e = snapshotDatabases(t.Context(), src, clone, openFrozen)
	require(t, e)
	mut, e := OpenExclusive(filepath.Join(clone, "data", "fusion.db"))
	require(t, e)
	defer mut.Close()
	require(t, mut.exec("UPDATE usage SET output_tokens=0 WHERE id=131"))
	require(t, mut.Close())
	r := RehearsalReport{Rows: map[string]int64{}}
	if e = r.verify(t.Context(), src, clone); e == nil || len(r.Differences) != 1 || r.Differences[0] != "fusion.db/usage" {
		t.Fatal("NULL to zero beyond first page undetected", e, r)
	}
}
