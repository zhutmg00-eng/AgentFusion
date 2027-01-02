package swarmfs

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"

	"agentfusion/native/internal/kernel/execution"
)

// DraftsFolder is the hidden folder inside the project that holds members'
// drafts (the file tools are confined to the project root). It is moved out
// of the project when the swarm ends.
const DraftsFolder = ".swarm-drafts"

// Scope is what one member may write in drafts mode.
type Scope struct {
	Name, Role   string
	Owns, Avoid  []string
	Active, Gone bool
}

// Drafts is the persisted drafts-mode state of one swarm.
type Drafts struct {
	Project string `json:"project"`
	// Root holds the backups (outside the project), the manifest and, after
	// the end, the members' drafts.
	Root string `json:"root"`
	ID   string `json:"id"`
	// Files maps each project file the swarm wrote (slash path) to whether it
	// existed before the first write.
	Files     map[string]bool `json:"files"`
	Finalized bool            `json:"finalized,omitempty"`
	Restored  bool            `json:"restored,omitempty"`
	mu        sync.Mutex
}

// NewDrafts starts drafts mode for project; root is this swarm's data folder.
func NewDrafts(project, root, id string) *Drafts {
	p, _ := filepath.Abs(project)
	r, _ := filepath.Abs(root)
	return &Drafts{Project: p, Root: r, ID: id, Files: map[string]bool{}}
}

// MemberDir creates a member's drafts folder and returns it relative to the project (slash form).
func (d *Drafts) MemberDir(name string) string {
	rel := path.Join(DraftsFolder, d.ID, name)
	_ = os.MkdirAll(filepath.Join(d.Project, filepath.FromSlash(rel)), 0o755)
	return rel
}

func (d *Drafts) draftsRoot() string { return path.Join(DraftsFolder, d.ID) }

// rel normalizes a tool path to a slash path relative to the project; ok is
// false when it leaves the project.
func (d *Drafts) rel(p string) (string, bool) {
	p = strings.TrimSpace(p)
	if p == "" {
		return "", false
	}
	if filepath.IsAbs(p) {
		r, e := filepath.Rel(d.Project, p)
		if e != nil {
			return "", false
		}
		p = r
	}
	p = path.Clean(filepath.ToSlash(p))
	if p == ".." || strings.HasPrefix(p, "../") || p == "." {
		return "", false
	}
	return p, true
}

var (
	globMu    sync.Mutex
	globCache = map[string]*regexp.Regexp{}
)

func globRe(g string) *regexp.Regexp {
	globMu.Lock()
	defer globMu.Unlock()
	if re, ok := globCache[g]; ok {
		return re
	}
	var b strings.Builder
	b.WriteString("^")
	for i := 0; i < len(g); i++ {
		c := g[i]
		switch {
		case c == '*' && i+1 < len(g) && g[i+1] == '*':
			b.WriteString(".*")
			i++
			if i+1 < len(g) && g[i+1] == '/' {
				i++
				b.WriteString("/?")
			}
		case c == '*':
			b.WriteString("[^/]*")
		case c == '?':
			b.WriteString("[^/]")
		default:
			b.WriteString(regexp.QuoteMeta(string(c)))
		}
	}
	b.WriteString("$")
	re := regexp.MustCompile(b.String())
	globCache[g] = re
	return re
}

// MatchesScope reports whether rel (a slash path inside the project) falls
// under one of the scope entries: a file, a directory, or a glob (*, **, ?).
func MatchesScope(rel string, scope []string) bool {
	for _, raw := range scope {
		g := strings.TrimSuffix(path.Clean(filepath.ToSlash(strings.TrimSpace(raw))), "/")
		g = strings.TrimPrefix(g, "./")
		if g == "" || g == "." {
			continue
		}
		if strings.ContainsAny(g, "*?") {
			if globRe(g).MatchString(rel) {
				return true
			}
			continue
		}
		if rel == g || strings.HasPrefix(rel, g+"/") {
			return true
		}
	}
	return false
}

func refuse(format string, a ...any) error {
	return &execution.Refusal{Reason: fmt.Sprintf(format, a...)}
}

// Check returns a *execution.Refusal when member may not write p.
func (d *Drafts) Check(member Scope, members []Scope, p string) error {
	rel, ok := d.rel(p)
	if !ok {
		return refuse("只能写项目目录里的文件。")
	}
	own := path.Join(d.draftsRoot(), member.Name)
	if rel == own || strings.HasPrefix(rel, own+"/") {
		return nil
	}
	if rel == DraftsFolder || strings.HasPrefix(rel, DraftsFolder+"/") {
		return refuse("那是其他成员的草稿区，只能读。请写进你自己的草稿区 %s。", own)
	}
	if member.Role == "verifier" || member.Role == "scout" {
		return refuse("验证者和侦察员不改项目文件；需要记录的内容写进你的草稿区 %s。", own)
	}
	if MatchesScope(rel, member.Avoid) {
		return refuse("%s 在你的「不要改动」范围里。", rel)
	}
	for _, m := range members {
		if m.Name == member.Name || m.Gone || m.Role == "coordinator" {
			continue
		}
		if MatchesScope(rel, m.Owns) {
			return refuse("%s 由 @%s 负责。把你的内容写进草稿区 %s，再在结果里点名 @%s 合并。", rel, m.Name, own, m.Name)
		}
	}
	if len(member.Owns) > 0 && !MatchesScope(rel, member.Owns) {
		return refuse("你只负责 %s。其他内容先写进草稿区 %s；需要扩大范围请在结果里说明。", strings.Join(member.Owns, "、"), own)
	}
	return nil
}

func (d *Drafts) backupDir() string { return filepath.Join(d.Root, "backup") }

// Backup copies p to the backup folder before the swarm first writes it.
func (d *Drafts) Backup(p string) error {
	rel, ok := d.rel(p)
	if !ok || rel == DraftsFolder || strings.HasPrefix(rel, DraftsFolder+"/") {
		return nil
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if _, seen := d.Files[rel]; seen {
		return nil
	}
	src := filepath.Join(d.Project, filepath.FromSlash(rel))
	st, e := os.Stat(src)
	switch {
	case e == nil && st.Mode().IsRegular():
		if e := copyFile(src, filepath.Join(d.backupDir(), filepath.FromSlash(rel))); e != nil {
			return e
		}
		d.Files[rel] = true
	case e == nil:
		return refuse("%s 不是普通文件。", rel)
	case errors.Is(e, os.ErrNotExist):
		d.Files[rel] = false
	default:
		return e
	}
	return d.writeManifest()
}

func (d *Drafts) writeManifest() error {
	if e := os.MkdirAll(d.Root, 0o755); e != nil {
		return e
	}
	raw, _ := json.MarshalIndent(d, "", "  ")
	return os.WriteFile(filepath.Join(d.Root, "manifest.json"), raw, 0o644)
}

// Changed lists the project files the swarm wrote (slash paths, sorted).
func (d *Drafts) Changed() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.changed()
}

func (d *Drafts) changed() []string {
	out := make([]string, 0, len(d.Files))
	for f := range d.Files {
		if _, e := os.Stat(filepath.Join(d.Project, filepath.FromSlash(f))); e == nil || d.Files[f] {
			out = append(out, f)
		}
	}
	sort.Strings(out)
	return out
}

// Finish moves the drafts out of the project (into Root/drafts) and returns the landing.
func (d *Drafts) Finish(stopped bool) Landing {
	d.mu.Lock()
	defer d.mu.Unlock()
	if !d.Finalized {
		d.Finalized = true
		src := filepath.Join(d.Project, DraftsFolder, d.ID)
		if _, e := os.Stat(src); e == nil {
			dst := filepath.Join(d.Root, "drafts")
			_ = os.MkdirAll(d.Root, 0o755)
			if os.Rename(src, dst) != nil {
				_ = copyTree(src, dst)
				_ = os.RemoveAll(src)
			}
		}
		top := filepath.Join(d.Project, DraftsFolder)
		if ents, e := os.ReadDir(top); e == nil && len(ents) == 0 {
			_ = os.Remove(top)
		}
		_ = d.writeManifest()
	}
	files := d.changed()
	return Landing{Mode: "drafts", OK: true, Stopped: stopped, Stat: Stat{Files: files}, Backup: d.backupDir(), Restorable: len(files) > 0 && !d.Restored, Restored: d.Restored}
}

// RestoreResult counts what Restore did.
type RestoreResult struct {
	Restored int      `json:"restored"`
	Removed  int      `json:"removed"`
	Failed   []string `json:"failed"`
	Already  bool     `json:"already,omitempty"`
}

// Restore puts back every file the swarm changed and deletes the files it
// created. Idempotent.
func (d *Drafts) Restore() RestoreResult {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.Restored {
		return RestoreResult{Already: true, Failed: []string{}}
	}
	res := RestoreResult{Failed: []string{}}
	for rel, existed := range d.Files {
		dst := filepath.Join(d.Project, filepath.FromSlash(rel))
		if existed {
			if copyFile(filepath.Join(d.backupDir(), filepath.FromSlash(rel)), dst) != nil {
				res.Failed = append(res.Failed, rel)
				continue
			}
			res.Restored++
			continue
		}
		if e := os.Remove(dst); e == nil {
			res.Removed++
		} else if !errors.Is(e, os.ErrNotExist) {
			res.Failed = append(res.Failed, rel)
		}
	}
	sort.Strings(res.Failed)
	if len(res.Failed) == 0 {
		d.Restored = true
	}
	_ = d.writeManifest()
	return res
}

func copyFile(src, dst string) error {
	in, e := os.Open(src)
	if e != nil {
		return e
	}
	defer in.Close()
	if e := os.MkdirAll(filepath.Dir(dst), 0o755); e != nil {
		return e
	}
	tmp := dst + ".swarm-tmp"
	out, e := os.Create(tmp)
	if e != nil {
		return e
	}
	if _, e = io.Copy(out, in); e != nil {
		out.Close()
		os.Remove(tmp)
		return e
	}
	if e = out.Close(); e != nil {
		os.Remove(tmp)
		return e
	}
	return os.Rename(tmp, dst)
}

func copyTree(src, dst string) error {
	return filepath.WalkDir(src, func(p string, de os.DirEntry, e error) error {
		if e != nil {
			return e
		}
		rel, _ := filepath.Rel(src, p)
		if de.IsDir() {
			return os.MkdirAll(filepath.Join(dst, rel), 0o755)
		}
		if de.Type().IsRegular() {
			return copyFile(p, filepath.Join(dst, rel))
		}
		return nil
	})
}

// Snapshot is a copy safe to serialize while members keep writing.
func (d *Drafts) Snapshot() *Drafts {
	d.mu.Lock()
	defer d.mu.Unlock()
	c := &Drafts{Project: d.Project, Root: d.Root, ID: d.ID, Files: make(map[string]bool, len(d.Files)), Finalized: d.Finalized, Restored: d.Restored}
	for k, v := range d.Files {
		c.Files[k] = v
	}
	return c
}

// LoadDrafts reads the manifest under root (the freshest record of backups);
// fallback is used when it cannot be read.
func LoadDrafts(root string, fallback *Drafts) *Drafts {
	raw, e := os.ReadFile(filepath.Join(root, "manifest.json"))
	if e == nil {
		var d Drafts
		if json.Unmarshal(raw, &d) == nil && d.Project != "" && d.Files != nil {
			return &d
		}
	}
	if fallback == nil {
		return nil
	}
	return fallback.Snapshot()
}
