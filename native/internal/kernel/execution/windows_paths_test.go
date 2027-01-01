package execution

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestOnSystemDriveNormalizesPrefixes(t *testing.T) {
	for p, want := range map[string]bool{
		`C:\data`: true, `c:/data`: true, `\\?\C:\data`: true, `\\?\c:\x`: true, `\\.\C:\x`: true, `\??\C:\x`: true, `//?/C:/x`: true,
		`D:\data`: false, `\\?\D:\x`: false, `/home/c:`: false, `\\server\share`: false, ``: false,
	} {
		if got := onSystemDrive(p); got != want {
			t.Errorf("%q: got %v", p, got)
		}
	}
}

func TestShortNameAliasesRejected(t *testing.T) {
	dir := t.TempDir()
	if e := os.MkdirAll(filepath.Join(dir, "GIT~1"), 0700); e != nil {
		t.Fatal(e)
	}
	old := rejectShortNames
	rejectShortNames = true
	defer func() { rejectShortNames = old }()
	x := setup(t, Config{Root: dir, Allowed: []string{"write", "read"}, Authorize: permit})
	for _, p := range []string{"GIT~1/config", "agentf~1/state", "a/PROGRA~2/x"} {
		if r := x.Execute(context.Background(), call("w-"+p, "write", M{"path": p, "content": "no"})); kind(r) != "permission" {
			t.Fatal(p, r)
		}
	}
	if _, e := os.Stat(filepath.Join(dir, "GIT~1", "config")); !os.IsNotExist(e) {
		t.Fatal("write through short name")
	}
	// A tilde not followed by a digit is an ordinary name.
	if r := x.Execute(context.Background(), call("ok", "write", M{"path": "notes~draft.txt", "content": "ok"})); r["isError"] == true {
		t.Fatal(r)
	}
}

// Any spelling that resolves to the root's .git is refused by identity.
func TestReservedAliasByIdentity(t *testing.T) {
	dir := t.TempDir()
	for _, d := range []string{".git", "other"} {
		if e := os.Mkdir(filepath.Join(dir, d), 0700); e != nil {
			t.Fatal(e)
		}
	}
	x := setup(t, Config{Root: dir, Allowed: []string{"read"}, Authorize: permit})
	git, _ := os.Lstat(filepath.Join(dir, ".git"))
	other, _ := os.Lstat(filepath.Join(dir, "other"))
	if !x.reservedAlias(git) || x.reservedAlias(other) {
		t.Fatal("identity check")
	}
}

// Search skips reserved directories case-insensitively (NTFS is case-blind).
func TestSearchSkipsReservedDirsAnyCase(t *testing.T) {
	dir := t.TempDir()
	for _, d := range []string{".GIT", ".AgentFusion", "Node_Modules", "src"} {
		if e := os.MkdirAll(filepath.Join(dir, d), 0700); e != nil {
			t.Fatal(e)
		}
		if e := os.WriteFile(filepath.Join(dir, d, "needle.txt"), []byte("needle"), 0600); e != nil {
			t.Fatal(e)
		}
	}
	x := setup(t, Config{Root: dir, ReadOnly: true, Allowed: []string{"find"}})
	r := x.Execute(context.Background(), call("f", "find", M{"pattern": "**/needle.txt"}))
	out := fmt.Sprint(r["content"])
	if !strings.Contains(out, "src/needle.txt") || strings.Contains(strings.ToLower(out), ".git") || strings.Contains(strings.ToLower(out), "agentfusion") || strings.Contains(strings.ToLower(out), "node_modules") {
		t.Fatal(out)
	}
}
