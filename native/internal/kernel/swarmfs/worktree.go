// Package swarmfs isolates what /swarm members write (docs/SWARM.md).
//
// Worktree: when the project is a git work tree each worker edits its own
// detached git worktree; a worker's result merges its delta into an
// integration worktree (where verifiers review), and a passing finish applies
// the integrated patch to the project in one step. Stopping early never
// touches the project; the integrated work is kept as a patch file.
//
// The starting snapshot includes uncommitted edits and untracked, non-ignored
// files (temporary index + commit-tree): the user's index, branches and stash
// are never touched. No branches are created; worktrees are removed and
// pruned at the end.
//
// Drafts (drafts.go): folders that are not git work trees (office documents)
// keep members inside their scope, give each a drafts folder and back up
// project files before their first write so the swarm can be restored.
//
// The state types are plain JSON so the host can persist them with the board.
package swarmfs

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"
)

const gitTimeout = 2 * time.Minute

var identity = []string{"-c", "user.name=AgentFusion Swarm", "-c", "user.email=swarm@agentfusion.local", "-c", "commit.gpgsign=false"}

// sharedDeps are git-ignored dependency folders linked into each worktree
// (junctions on Windows) so members need not reinstall them.
var sharedDeps = []string{"node_modules", ".venv", "venv", "__pypackages__"}

type gitResult struct {
	ok       bool
	out, err string
}

func git(dir string, hooks string, env []string, input string, args ...string) gitResult {
	ctx, cancel := context.WithTimeout(context.Background(), gitTimeout)
	defer cancel()
	pre := []string{"-c", "core.autocrlf=false", "-c", "core.safecrlf=false"}
	if hooks != "" {
		pre = append(pre, "-c", "core.hooksPath="+hooks)
	}
	cmd := exec.CommandContext(ctx, "git", append(pre, args...)...)
	cmd.Dir = dir
	cmd.Env = append(append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "LC_ALL=C"), env...)
	hideWindow(cmd)
	if input != "" {
		cmd.Stdin = strings.NewReader(input)
	}
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	e := cmd.Run()
	r := gitResult{ok: e == nil, out: strings.TrimSpace(out.String()), err: strings.TrimSpace(errb.String())}
	if e != nil && r.err == "" {
		r.err = e.Error()
	}
	return r
}

func must(r gitResult, what string) (string, error) {
	if !r.ok {
		return "", fmt.Errorf("%s失败：%s", what, firstLines(r.err, 3))
	}
	return r.out, nil
}

func firstLines(s string, n int) string {
	ls := strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n")
	if len(ls) > n {
		ls = ls[:n]
	}
	return strings.Join(ls, "\n")
}

// Stat is a diff summary.
type Stat struct {
	Files   []string `json:"files"`
	Added   int      `json:"added"`
	Removed int      `json:"removed"`
}

// String is the board wording: "3 个文件 +40 −2".
func (s Stat) String() string {
	return fmt.Sprintf("%d 个文件 +%d −%d", len(s.Files), s.Added, s.Removed)
}

var numstatLine = regexp.MustCompile(`^(\d+|-)\t(\d+|-)\t(.+)$`)

func numstat(text string) Stat {
	st := Stat{Files: []string{}}
	for _, line := range strings.Split(text, "\n") {
		m := numstatLine.FindStringSubmatch(strings.TrimRight(line, "\r"))
		if m == nil {
			continue
		}
		st.Files = append(st.Files, m[3])
		if a, e := strconv.Atoi(m[1]); e == nil {
			st.Added += a
		}
		if d, e := strconv.Atoi(m[2]); e == nil {
			st.Removed += d
		}
	}
	return st
}

var conflictLine = regexp.MustCompile(`(?:^U |conflicts? in |patch failed: |error: )([^:\s][^:]*?)(?::\d+)?(?::|$)`)

func conflictFiles(stderr string) []string {
	seen := map[string]bool{}
	out := []string{}
	for _, line := range strings.Split(stderr, "\n") {
		m := conflictLine.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		f := strings.TrimSpace(m[1])
		low := strings.ToLower(f)
		if f == "" || seen[f] || strings.HasPrefix(low, "patch") || strings.HasPrefix(low, "while") || strings.HasPrefix(low, "could not") {
			continue
		}
		seen[f] = true
		out = append(out, f)
	}
	if len(out) > 20 {
		out = out[:20]
	}
	return out
}

// Member is one worker's worktree and its last merge point.
type Member struct {
	Dir  string `json:"dir"`
	Base string `json:"base"`
}

// Worktree is the persisted state of one swarm's worktrees.
type Worktree struct {
	RepoRoot    string            `json:"repo_root"`
	Subdir      string            `json:"subdir,omitempty"`
	Root        string            `json:"root"`
	Base        string            `json:"base"`
	Integration string            `json:"integration"`
	Members     map[string]Member `json:"members"`
	Deps        []string          `json:"deps,omitempty"`
	Links       []string          `json:"links,omitempty"`
	Disposed    bool              `json:"disposed,omitempty"`
}

// Detect returns a Worktree for cwd when it is inside a non-bare git work tree
// and git is available; nil otherwise. root holds this swarm's worktrees.
func Detect(cwd, root string) *Worktree {
	if cwd == "" || root == "" {
		return nil
	}
	if st, e := os.Stat(cwd); e != nil || !st.IsDir() {
		return nil
	}
	top := git(cwd, "", nil, "", "rev-parse", "--show-toplevel")
	if !top.ok || top.out == "" {
		return nil
	}
	if git(cwd, "", nil, "", "rev-parse", "--is-bare-repository").out == "true" {
		return nil
	}
	repo, _ := filepath.Abs(filepath.FromSlash(top.out))
	abs, _ := filepath.Abs(cwd)
	rel, e := filepath.Rel(repo, abs)
	if e != nil || strings.HasPrefix(rel, "..") || rel == "." {
		rel = ""
	}
	r, _ := filepath.Abs(root)
	return &Worktree{RepoRoot: repo, Subdir: rel, Root: r, Members: map[string]Member{}}
}

func (w *Worktree) hooks() string { return filepath.Join(w.Root, ".no-hooks") }

func (w *Worktree) g(dir string, args ...string) gitResult {
	return git(dir, w.hooks(), nil, "", args...)
}

func (w *Worktree) cwdIn(dir string) string {
	if w.Subdir == "" {
		return dir
	}
	return filepath.Join(dir, w.Subdir)
}

// Prepare snapshots the user's working tree and creates the integration worktree.
func (w *Worktree) Prepare() error {
	if e := os.MkdirAll(w.hooks(), 0o755); e != nil {
		return e
	}
	head := w.g(w.RepoRoot, "rev-parse", "--verify", "-q", "HEAD")
	index := filepath.Join(w.Root, ".snapshot-index")
	env := []string{"GIT_INDEX_FILE=" + index}
	_ = os.Remove(index)
	defer os.Remove(index)
	if head.ok {
		if _, e := must(git(w.RepoRoot, w.hooks(), env, "", "read-tree", "HEAD"), "读取当前提交"); e != nil {
			return e
		}
	}
	if _, e := must(git(w.RepoRoot, w.hooks(), env, "", "add", "-A", "--", "."), "快照工作区"); e != nil {
		return e
	}
	tree, e := must(git(w.RepoRoot, w.hooks(), env, "", "write-tree"), "写入快照")
	if e != nil {
		return e
	}
	args := append(append([]string{}, identity...), "commit-tree", tree)
	if head.ok {
		args = append(args, "-p", head.out)
	}
	args = append(args, "-m", "swarm: starting snapshot")
	if w.Base, e = must(w.g(w.RepoRoot, args...), "创建起点快照"); e != nil {
		return e
	}
	w.Deps = w.sharedDeps()
	w.Integration = filepath.Join(w.Root, "_integration")
	return w.addWorktree(w.Integration, w.Base)
}

func (w *Worktree) sharedDeps() []string {
	out := []string{}
	bases := []string{""}
	if w.Subdir != "" {
		bases = append(bases, w.Subdir)
	}
	for _, b := range bases {
		for _, d := range sharedDeps {
			rel := d
			if b != "" {
				rel = filepath.Join(b, d)
			}
			if st, e := os.Stat(filepath.Join(w.RepoRoot, rel)); e != nil || !st.IsDir() {
				continue
			}
			if w.g(w.RepoRoot, "check-ignore", "-q", "--", filepath.ToSlash(rel)).ok {
				out = append(out, rel)
			}
		}
	}
	return out
}

func (w *Worktree) addWorktree(dir, commit string) error {
	_ = os.RemoveAll(dir)
	if _, e := must(w.g(w.RepoRoot, "worktree", "add", "--detach", "-q", dir, commit), "创建工作副本"); e != nil {
		return e
	}
	for _, rel := range w.Deps {
		link := filepath.Join(dir, rel)
		if _, e := os.Lstat(link); e == nil {
			continue
		}
		_ = os.MkdirAll(filepath.Dir(link), 0o755)
		if linkDir(filepath.Join(w.RepoRoot, rel), link) == nil {
			w.Links = append(w.Links, link)
		}
	}
	return nil
}

func (w *Worktree) cleanExclude() []string {
	args := make([]string, 0, len(w.Deps)*2+2)
	for _, rel := range w.Deps {
		args = append(args, "-e", "/"+filepath.ToSlash(rel))
	}
	return append(args, "--", ".")
}

func (w *Worktree) depPaths() []string {
	if len(w.Deps) == 0 {
		return nil
	}
	out := make([]string, 0, len(w.Deps))
	for _, rel := range w.Deps {
		out = append(out, filepath.ToSlash(rel))
	}
	return out
}

// IntegrationCwd is where verifiers review (keeps the session subdirectory).
func (w *Worktree) IntegrationCwd() string { return w.cwdIn(w.Integration) }

// AddMember creates a worker's worktree from the integration copy's current state.
func (w *Worktree) AddMember(name string) (string, error) {
	if w.Integration == "" {
		return "", errors.New("工作副本尚未初始化")
	}
	head, e := must(w.g(w.Integration, "rev-parse", "HEAD"), "读取集成副本")
	if e != nil {
		return "", e
	}
	dir := filepath.Join(w.Root, name)
	if e := w.addWorktree(dir, head); e != nil {
		return "", e
	}
	w.Members[name] = Member{Dir: dir, Base: head}
	return w.cwdIn(dir), nil
}

// Merge is the outcome of merging one member.
type Merge struct {
	Stat
	OK        bool     `json:"ok"`
	Empty     bool     `json:"empty,omitempty"`
	Conflicts []string `json:"conflicts,omitempty"`
	Error     string   `json:"error,omitempty"`
}

func (w *Worktree) resetIntegration() {
	w.g(w.Integration, "reset", "-q", "--hard", "HEAD")
	w.g(w.Integration, append([]string{"clean", "-q", "-fd"}, w.cleanExclude()...)...)
}

// Integrate merges a member's changes since its last merge into the integration copy.
// A conflict leaves the integration copy as it was.
func (w *Worktree) Integrate(name string) Merge {
	m, ok := w.Members[name]
	if !ok || w.Integration == "" {
		return Merge{Error: "没有这名成员的工作副本"}
	}
	w.resetIntegration() // 验证者不改文件；合入的前提是集成副本干净
	if _, e := must(w.g(m.Dir, "add", "-A", "--", "."), "暂存成员改动"); e != nil {
		return Merge{Error: e.Error()}
	}
	if deps := w.depPaths(); len(deps) > 0 {
		w.g(m.Dir, append([]string{"reset", "-q", m.Base, "--"}, deps...)...)
	}
	st := numstat(w.g(m.Dir, "diff", "--cached", "--numstat", m.Base).out)
	if len(st.Files) == 0 {
		return Merge{OK: true, Empty: true, Stat: st}
	}
	patch, e := must(w.g(m.Dir, "diff", "--cached", "--binary", "--full-index", m.Base), "导出成员改动")
	if e != nil {
		return Merge{Stat: st, Error: e.Error()}
	}
	applied := git(w.Integration, w.hooks(), nil, patch+"\n", "apply", "--3way", "--index", "--binary", "--whitespace=nowarn", "-")
	if !applied.ok {
		w.resetIntegration()
		return Merge{Stat: st, Conflicts: conflictFiles(applied.err), Error: firstLines(applied.err, 6)}
	}
	if _, e := must(w.g(w.Integration, append(append([]string{}, identity...), "commit", "-q", "--no-verify", "-m", "swarm: merge @"+name)...), "提交集成副本"); e != nil {
		return Merge{Stat: st, Error: e.Error()}
	}
	if _, e := must(w.g(m.Dir, append(append([]string{}, identity...), "commit", "-q", "--no-verify", "-m", "swarm: @"+name+" merged")...), "记录成员合入点"); e != nil {
		return Merge{Stat: st, Error: e.Error()}
	}
	if head, e := must(w.g(m.Dir, "rev-parse", "HEAD"), "读取成员合入点"); e == nil {
		m.Base = head
		w.Members[name] = m
	}
	return Merge{OK: true, Stat: st}
}

// Integrated is the integration copy's change since the starting snapshot.
func (w *Worktree) Integrated() Stat {
	if w.Integration == "" || w.Base == "" {
		return Stat{Files: []string{}}
	}
	return numstat(w.g(w.Integration, "diff", "--numstat", w.Base, "HEAD").out)
}

func (w *Worktree) patch() (string, error) {
	return must(w.g(w.Integration, "diff", "--binary", "--full-index", w.Base, "HEAD"), "导出集成补丁")
}

// SavePatch writes the integrated patch next to the worktrees and returns its path.
func (w *Worktree) SavePatch() (string, error) {
	body, e := w.patch()
	if e != nil || body == "" {
		return "", e
	}
	file := w.Root + ".patch"
	if e := os.MkdirAll(filepath.Dir(file), 0o755); e != nil {
		return "", e
	}
	return file, os.WriteFile(file, []byte(body+"\n"), 0o644)
}

// Landing is where the integrated changes went.
type Landing struct {
	Stat
	Mode       string `json:"mode"` // worktree | drafts
	OK         bool   `json:"ok"`
	Stopped    bool   `json:"stopped,omitempty"`
	PatchPath  string `json:"patch_path,omitempty"`
	Error      string `json:"error,omitempty"`
	Backup     string `json:"backup,omitempty"`
	Restorable bool   `json:"restorable,omitempty"`
	Restored   bool   `json:"restored,omitempty"`
}

// Land applies the integrated changes to the project. When the project changed
// meanwhile and the patch does not apply, nothing is overwritten and the patch is saved.
func (w *Worktree) Land() Landing {
	st := w.Integrated()
	l := Landing{Mode: "worktree", Stat: st}
	if len(st.Files) == 0 {
		l.OK = true
		return l
	}
	body, e := w.patch()
	if e != nil {
		l.Error = e.Error()
		return l
	}
	applied := git(w.RepoRoot, w.hooks(), nil, body+"\n", "apply", "--binary", "--whitespace=nowarn", "-")
	if !applied.ok {
		if retry := git(w.RepoRoot, w.hooks(), nil, body+"\n", "apply", "--3way", "--binary", "--whitespace=nowarn", "-"); retry.ok {
			applied = retry
		}
	}
	if !applied.ok {
		l.Error = firstLines(applied.err, 6)
		l.PatchPath, _ = w.SavePatch()
		return l
	}
	l.OK = true
	return l
}

// Keep records an early stop: the project stays untouched and the integrated work becomes a patch.
func (w *Worktree) Keep() *Landing {
	st := w.Integrated()
	if len(st.Files) == 0 {
		return nil
	}
	p, _ := w.SavePatch()
	return &Landing{Mode: "worktree", Stat: st, Stopped: true, PatchPath: p}
}

// Dispose removes every worktree of this swarm (links first, never following them). Idempotent.
func (w *Worktree) Dispose() {
	if w.Disposed {
		return
	}
	w.Disposed = true
	for _, l := range w.Links {
		if os.Remove(l) != nil && runtime.GOOS == "windows" {
			_ = os.Remove(l)
		}
	}
	dirs := []string{}
	for _, m := range w.Members {
		dirs = append(dirs, m.Dir)
	}
	if w.Integration != "" {
		dirs = append(dirs, w.Integration)
	}
	for _, d := range dirs {
		w.g(w.RepoRoot, "worktree", "remove", "--force", d)
		_ = os.RemoveAll(d)
	}
	w.g(w.RepoRoot, "worktree", "prune")
	_ = os.RemoveAll(w.Root)
}

// Clone is a deep copy safe to serialize.
func (w *Worktree) Clone() *Worktree {
	if w == nil {
		return nil
	}
	c := *w
	c.Members = make(map[string]Member, len(w.Members))
	for k, v := range w.Members {
		c.Members[k] = v
	}
	c.Deps = append([]string(nil), w.Deps...)
	c.Links = append([]string(nil), w.Links...)
	return &c
}
