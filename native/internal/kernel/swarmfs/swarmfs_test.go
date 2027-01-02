package swarmfs

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"agentfusion/native/internal/kernel/execution"
)

func write(t *testing.T, dir, rel, body string) {
	t.Helper()
	p := filepath.Join(dir, filepath.FromSlash(rel))
	if e := os.MkdirAll(filepath.Dir(p), 0o755); e != nil {
		t.Fatal(e)
	}
	if e := os.WriteFile(p, []byte(body), 0o644); e != nil {
		t.Fatal(e)
	}
}

func read(t *testing.T, dir, rel string) string {
	t.Helper()
	b, e := os.ReadFile(filepath.Join(dir, filepath.FromSlash(rel)))
	if e != nil {
		return "<missing>"
	}
	return string(b)
}

func repo(t *testing.T) string {
	t.Helper()
	if _, e := exec.LookPath("git"); e != nil {
		t.Skip("git not installed")
	}
	dir := t.TempDir()
	run := func(args ...string) {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, e := cmd.CombinedOutput(); e != nil {
			t.Fatalf("git %v: %v\n%s", args, e, out)
		}
	}
	run("init", "-q")
	write(t, dir, "a.txt", "alpha\n")
	write(t, dir, "b.txt", "beta\n")
	write(t, dir, ".gitignore", "node_modules/\n")
	run("add", "-A")
	run("-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "-m", "init")
	return dir
}

func TestWorktreeIntegrateLandAndDispose(t *testing.T) {
	dir := repo(t)
	write(t, dir, "a.txt", "alpha edited but not committed\n") // snapshot keeps uncommitted edits
	write(t, dir, "notes/new.txt", "untracked\n")
	write(t, dir, "node_modules/pkg/index.js", "dep\n")
	root := filepath.Join(t.TempDir(), "swarm", "s1")
	w := Detect(dir, root)
	if w == nil {
		t.Fatal("expected a git work tree")
	}
	if e := w.Prepare(); e != nil {
		t.Fatal(e)
	}
	if got := read(t, w.Integration, "a.txt"); got != "alpha edited but not committed\n" {
		t.Fatalf("snapshot lost uncommitted edit: %q", got)
	}
	if read(t, w.Integration, "notes/new.txt") != "untracked\n" {
		t.Fatal("snapshot lost untracked file")
	}
	one, e := w.AddMember("one")
	if e != nil {
		t.Fatal(e)
	}
	two, e := w.AddMember("two")
	if e != nil {
		t.Fatal(e)
	}
	if read(t, one, "node_modules/pkg/index.js") != "dep\n" {
		t.Fatal("ignored dependency folder is not shared")
	}
	write(t, one, "a.txt", "alpha by one\n")
	write(t, two, "b.txt", "beta by two\n")
	write(t, two, "c.txt", "new by two\n")
	if m := w.Integrate("one"); !m.OK || len(m.Files) != 1 {
		t.Fatalf("merge one: %+v", m)
	}
	if m := w.Integrate("two"); !m.OK || len(m.Files) != 2 {
		t.Fatalf("merge two: %+v", m)
	}
	if m := w.Integrate("two"); !m.OK || !m.Empty {
		t.Fatalf("second merge without changes should be empty: %+v", m)
	}
	// conflict: both change b.txt from different bases
	write(t, one, "b.txt", "beta by one\n")
	if m := w.Integrate("one"); m.OK || len(m.Conflicts) == 0 {
		t.Fatalf("expected a conflict: %+v", m)
	}
	if read(t, w.Integration, "b.txt") != "beta by two\n" {
		t.Fatal("conflict must leave the integration copy as it was")
	}
	if read(t, dir, "a.txt") != "alpha edited but not committed\n" {
		t.Fatal("project touched before landing")
	}
	l := w.Land()
	if !l.OK || len(l.Files) != 3 {
		t.Fatalf("land: %+v", l)
	}
	if read(t, dir, "a.txt") != "alpha by one\n" || read(t, dir, "b.txt") != "beta by two\n" || read(t, dir, "c.txt") != "new by two\n" {
		t.Fatal("landing did not apply the integrated changes")
	}
	w.Dispose()
	if _, e := os.Stat(root); !errors.Is(e, os.ErrNotExist) {
		t.Fatal("worktrees not removed")
	}
	if read(t, dir, "node_modules/pkg/index.js") != "dep\n" {
		t.Fatal("dispose must not follow dependency links")
	}
	out, _ := exec.Command("git", "-C", dir, "worktree", "list").CombinedOutput()
	if strings.Count(strings.TrimSpace(string(out)), "\n") != 0 {
		t.Fatalf("worktrees left registered:\n%s", out)
	}
}

func TestWorktreeKeepSavesPatch(t *testing.T) {
	dir := repo(t)
	root := filepath.Join(t.TempDir(), "swarm", "s2")
	w := Detect(dir, root)
	if e := w.Prepare(); e != nil {
		t.Fatal(e)
	}
	one, _ := w.AddMember("one")
	write(t, one, "a.txt", "changed\n")
	w.Integrate("one")
	l := w.Keep()
	if l == nil || !l.Stopped || l.PatchPath == "" {
		t.Fatalf("keep: %+v", l)
	}
	if b, _ := os.ReadFile(l.PatchPath); !strings.Contains(string(b), "+changed") {
		t.Fatal("patch missing the change")
	}
	if read(t, dir, "a.txt") != "alpha\n" {
		t.Fatal("stopping must not touch the project")
	}
	w.Dispose()
}

func TestDetectPlainFolder(t *testing.T) {
	if Detect(t.TempDir(), t.TempDir()) != nil {
		t.Fatal("a plain folder is not a git work tree")
	}
}

func reason(e error) string {
	var rf *execution.Refusal
	if errors.As(e, &rf) {
		return rf.Reason
	}
	if e != nil {
		return e.Error()
	}
	return ""
}

func TestDraftsScope(t *testing.T) {
	d := NewDrafts(t.TempDir(), t.TempDir(), "s1")
	members := []Scope{
		{Name: "coordinator", Role: "coordinator"},
		{Name: "ch1", Role: "worker", Owns: []string{"ch1.md"}, Avoid: []string{"notes"}},
		{Name: "editor", Role: "worker", Owns: []string{"周报.docx"}},
		{Name: "free", Role: "worker"},
		{Name: "figs", Role: "worker", Owns: []string{"figures/*.png"}},
		{Name: "check", Role: "verifier"},
		{Name: "old", Role: "worker", Owns: []string{"old.md"}, Gone: true},
	}
	by := func(n string) Scope {
		for _, m := range members {
			if m.Name == n {
				return m
			}
		}
		return Scope{}
	}
	own := d.MemberDir("ch1")
	d.MemberDir("editor")
	cases := []struct{ who, path, want string }{
		{"ch1", "ch1.md", ""},
		{"ch1", own + "/draft.md", ""},
		{"ch1", filepath.Join(d.Project, "ch1.md"), ""},
		{"ch1", DraftsFolder + "/s1/editor/x.md", "其他成员的草稿区"},
		{"ch1", "周报.docx", "由 @editor 负责"},
		{"ch1", "notes/a.md", "不要改动"},
		{"ch1", "other.md", "你只负责 ch1.md"},
		{"ch1", "../outside.md", "只能写项目目录"},
		{"free", "other.md", ""},
		{"free", "old.md", ""}, // a stopped member's scope is released
		{"free", "ch1.md", "由 @ch1 负责"},
		{"figs", "figures/f1.png", ""},
		{"figs", "figures/sub/f.png", "你只负责"},
		{"check", "anything.md", "验证者和侦察员不改项目文件"},
	}
	for _, c := range cases {
		got := reason(d.Check(by(c.who), members, c.path))
		if c.want == "" && got != "" || c.want != "" && !strings.Contains(got, c.want) {
			t.Errorf("%s writes %s: got %q, want %q", c.who, c.path, got, c.want)
		}
	}
	if !MatchesScope("docs/a/b.md", []string{"docs/"}) || !MatchesScope("x/y/z.md", []string{"**/*.md"}) {
		t.Error("directory and ** scopes")
	}
}

func TestDraftsBackupFinishRestore(t *testing.T) {
	project := t.TempDir()
	write(t, project, "report.md", "original\n")
	d := NewDrafts(project, filepath.Join(t.TempDir(), "s1"), "s1")
	draft := d.MemberDir("a") + "/draft.md"
	for _, p := range []string{"report.md", "report.md", "new/appendix.md", draft} {
		if e := d.Backup(p); e != nil {
			t.Fatal(e)
		}
	}
	write(t, project, "report.md", "changed\n")
	write(t, project, "new/appendix.md", "appendix\n")
	write(t, project, draft, "scratch\n")
	// a fresh process reads the manifest
	if again := LoadDrafts(d.Root, nil); again == nil || len(again.Files) != 2 {
		t.Fatalf("manifest: %+v", again)
	}
	l := d.Finish(false)
	if l.Mode != "drafts" || !l.Restorable || strings.Join(l.Files, ",") != "new/appendix.md,report.md" {
		t.Fatalf("landing: %+v", l)
	}
	if _, e := os.Stat(filepath.Join(project, DraftsFolder)); !errors.Is(e, os.ErrNotExist) {
		t.Fatal("drafts folder left in the project")
	}
	if read(t, d.Root, "drafts/a/draft.md") != "scratch\n" {
		t.Fatal("drafts not kept with the backup")
	}
	res := d.Restore()
	if res.Restored != 1 || res.Removed != 1 || len(res.Failed) != 0 {
		t.Fatalf("restore: %+v", res)
	}
	if read(t, project, "report.md") != "original\n" || read(t, project, "new/appendix.md") != "<missing>" {
		t.Fatal("restore did not put the folder back")
	}
	if !d.Restore().Already || d.Finish(false).Restorable {
		t.Fatal("restore must be idempotent")
	}
}
