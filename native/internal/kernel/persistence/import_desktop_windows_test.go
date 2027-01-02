package persistence

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func seedImport(t *testing.T, src string) {
	t.Helper()
	seedRehearsal(t, src)
	d, e := OpenExclusive(filepath.Join(src, "data", "fusion.db"))
	require(t, e)
	require(t, d.exec("UPDATE harness_messages SET seq=50 WHERE session_id='alpha' AND seq=5; INSERT INTO usage(room_id,input_tokens,output_tokens) VALUES('beta',555,555)"))
	require(t, d.Close())
	require(t, os.WriteFile(filepath.Join(src, "harness", "files", "alpha", "inputs", "source.txt"), []byte{0xff, 0x00, 0x72, 0xfe}, 0600))
	k, e := OpenExclusive(filepath.Join(src, "data", "kernel.db"))
	require(t, e)
	defer k.Close()
	key := "kernel:alpha:main"
	require(t, k.CreateSession(key, "", "", nil, "fixed"))
	a, b := "forkA", "root"
	_ = a
	for _, x := range []struct {
		id, role, txt string
		parent        *string
	}{{"root", "user", "kept-root", nil}, {"forkA", "assistant", "not-live-sibling", &b}, {"forkB", "assistant", "kept-branch", &b}} {
		raw, _ := json.Marshal(map[string]any{"message": map[string]any{"role": x.role, "content": x.txt}})
		require(t, k.AppendEntries(key, []EntryInput{{ID: x.id, ParentID: x.parent, Kind: "message", CreatedAt: "2027-01-01T00:00:00Z", Payload: raw}}, "fixed"))
	}
}
func importArgs(base string) DesktopImportOptions {
	return DesktopImportOptions{Project: "p", Provider: "custom", Endpoint: base, Model: "new-model", Protocol: "openai-completions"}
}

func TestImportWindowsRefusalAndRollback(t *testing.T) {
	for _, mode := range []string{"writer", "owner", "unknown-schema", "missing-file", "bad-kernel-tree", "journal", "cancel", "existing-output"} {
		t.Run(mode, func(t *testing.T) {
			root := t.TempDir()
			s := filepath.Join(root, "source")
			seedImport(t, s)
			o := filepath.Join(root, "out")
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			switch mode {
			case "writer":
				d, e := OpenExclusive(filepath.Join(s, "data", "fusion.db"))
				require(t, e)
				defer d.Close()
			case "owner":
				f, e := os.OpenFile(filepath.Join(s, ".agentfusion.lock"), os.O_CREATE|os.O_RDWR, 0600)
				require(t, e)
				defer f.Close()
			case "unknown-schema":
				d, e := OpenExclusive(filepath.Join(s, "data", "fusion.db"))
				require(t, e)
				require(t, d.exec("PRAGMA user_version=999"))
				require(t, d.Close())
			case "bad-kernel-tree":
				d, e := OpenExclusive(filepath.Join(s, "data", "kernel.db"))
				require(t, e)
				require(t, d.exec("UPDATE kernel_entries SET parent_id='forkB' WHERE session_id='kernel:alpha:main' AND entry_id='root'"))
				require(t, d.Close())
			case "missing-file":
				require(t, os.Remove(filepath.Join(s, "harness", "files", "alpha", "inputs", "source.txt")))
			case "journal":
				require(t, os.WriteFile(filepath.Join(s, "data", "fusion.db-wal"), []byte("unknown"), 0600))
			case "existing-output":
				require(t, os.Mkdir(o, 0700))
				require(t, os.WriteFile(filepath.Join(o, "keep"), []byte("keep"), 0600))
			case "cancel":
				cancel()
			}
			r, e := ImportOfflineDesktop(ctx, s, o, importArgs("http://127.0.0.1:1/v1"))
			if e == nil || r.Stage == "complete" {
				t.Fatal("unsafe input activated")
			}
			if _, e = os.Stat(filepath.Join(o, "desktop")); !os.IsNotExist(e) {
				t.Fatal("published a partial root")
			}
		})
	}
}

func TestImportWindowsCrashCut(t *testing.T) {
	if s := os.Getenv("AF_M14_CHILD_FIXTURE"); s != "" {
		o := os.Getenv("AF_M14_CHILD_OUT")
		_, _ = importOfflineDesktop(t.Context(), s, o, importArgs("http://127.0.0.1:1/v1"), func() error { os.Exit(91); return nil })
		os.Exit(2)
	}
	root := t.TempDir()
	s := filepath.Join(root, "source")
	seedImport(t, s)
	out := filepath.Join(root, "out")
	cmd := exec.Command(os.Args[0], "-test.run=^TestImportWindowsCrashCut$")
	cmd.Env = append(os.Environ(), "AF_M14_CHILD_FIXTURE="+s, "AF_M14_CHILD_OUT="+out)
	e := cmd.Run()
	var ex *exec.ExitError
	if !errors.As(e, &ex) || ex.ExitCode() != 91 {
		t.Fatal("did not cut private publication boundary", e)
	}
	if _, e = os.Stat(filepath.Join(out, "desktop")); !os.IsNotExist(e) {
		t.Fatal("published partial root")
	}
	if e = RestoreRecoverySet(t.Context(), filepath.Join(out, "backup"), filepath.Join(root, "independent-rollback")); e != nil {
		t.Fatal(e)
	}
	r, e := ImportOfflineDesktop(t.Context(), s, filepath.Join(root, "retry"), importArgs("http://127.0.0.1:1/v1"))
	if e != nil || r.Sessions != 2 || r.Messages != 10 || r.Files != 4 || r.Versions != 2 || r.Usage != 1 || r.Cursor != 110 || r.ActiveBranches != 1 {
		t.Fatal("retry", r, e)
	}
	if r, e := ImportOfflineDesktop(t.Context(), s, filepath.Join(root, "retry"), importArgs("http://127.0.0.1:1/v1")); e == nil || r.Stage == "complete" {
		t.Fatal("reimport reused published destination")
	}
}

var importSample = flag.String("import-sample", "", "另存 0.4.1+分支合成旧库到全新绝对路径，仅供跨包端到端导入验收")

func TestSeedImportSample(t *testing.T) {
	if *importSample == "" {
		return
	}
	seedImport(t, *importSample)
}
