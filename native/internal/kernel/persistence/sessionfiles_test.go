package persistence

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestRegisteredInputAndWorkingFileBackup(t *testing.T) {
	base := t.TempDir()
	p := func(n string) string { return filepath.Join(base, filepath.FromSlash(n)) }
	require(t, os.MkdirAll(p("live/data"), 0700))
	require(t, os.WriteFile(p("live/data/fusion.db"), nil, 0600))
	require(t, os.WriteFile(p("live/data/kernel.db"), nil, 0600))
	k, e := OpenExclusive(p("live/data/kernel.db"))
	require(t, e)
	require(t, k.MigrateKernel())
	require(t, k.Close())
	d, e := OpenExclusive(p("live/data/fusion.db"))
	require(t, e)
	require(t, d.MigrateBusiness())
	files := map[string][]byte{"s1/inputs/原始.csv": []byte("a,b\n1,2\n"), "s1/工作稿.md": []byte("draft"), "s2/inputs/原始.csv": []byte("private-to-other-session")}
	for name, data := range files {
		sid := name[:2]
		rel := name[3:]
		_, e = d.query("INSERT INTO harness_files(session_id,file_id,path,tags_json) VALUES(?,?,?,?)", sid, rel, rel, "[]")
		require(t, e)
		f := p("live/harness/files/" + name)
		require(t, os.MkdirAll(filepath.Dir(f), 0700))
		require(t, os.WriteFile(f, data, 0600))
	}
	require(t, d.Close())
	m, e := BackupQuiescent(t.Context(), p("live"), p("safe"))
	require(t, e)
	if len(m.SessionFiles) != 3 {
		t.Fatal(m.SessionFiles)
	}
	require(t, RestoreRecoverySet(t.Context(), p("safe"), p("reopened")))
	for name, want := range files {
		if !bytes.Equal(read(t, p("reopened/harness/files/"+name)), want) {
			t.Fatal("restored wrong session file")
		}
	}
	require(t, os.Remove(p("safe/harness/files/s1/工作稿.md")))
	if RestoreRecoverySet(t.Context(), p("safe"), p("incomplete")) == nil {
		t.Fatal("missing working file accepted")
	}
	if _, e = os.Stat(p("incomplete/" + recoveryMarker)); !os.IsNotExist(e) {
		t.Fatal("incomplete restore marked complete")
	}
	require(t, os.Remove(p("live/harness/files/s2/inputs/原始.csv")))
	if _, e = BackupQuiescent(t.Context(), p("live"), p("missing")); e == nil {
		t.Fatal("missing source attachment silently omitted")
	}
}
