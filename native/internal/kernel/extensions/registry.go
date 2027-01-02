// Package extensions snapshots trusted, scoped metadata. It does not import
// extension code, start external runtimes, grant write access or open a DB.
package extensions

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"
)

type Source struct{ Kind, Dir string }
type Scope struct {
	ReadTools                        []string // Explicit host-owned pilot whitelist; nil exposes no extension tools.
	ProjectID, Root, SessionID, Role string
	TrustedProject, GlobalMemory     bool
	// SkillRoots follow Node's first-found priorities (user, shared, repo, builtin).
	// PluginRoots follow last-found priorities (builtin, global, trusted project).
	SkillRoots, PluginRoots, ProfileRoots []Source
	DisabledSkills                        map[string]bool
	PluginEnabled                         map[string]bool
	PluginGrants                          map[string][]string
	Memory                                []MemoryRow
}
type Skill struct {
	Name, Description, Body, Path, Source string
	AllowedTools                          []string
	Disabled, DisableModelInvocation      bool
}
type Profile struct {
	Name, Description, Body, Model, ThinkingLevel, Source string
	Tools                                                 []string
	InheritTools, ReadOnly                                bool
}
type Diagnostic struct{ Kind, Source, Reason string }
type Snapshot struct {
	scope    Scope
	skills   map[string]Skill
	profiles map[string]Profile
	plugins  map[string]Plugin
	issues   []Diagnostic
}

var fm = regexp.MustCompile("(?s)^---\\r?\\n(.*?)\\r?\\n---\\r?\\n?")
var profileName = regexp.MustCompile("^[a-zA-Z][a-zA-Z0-9_-]{0,39}$")

func Frontmatter(doc string) (map[string]string, string) {
	doc = strings.TrimPrefix(doc, "\ufeff")
	out := map[string]string{}
	m := fm.FindStringSubmatchIndex(doc)
	if m == nil {
		return out, doc
	}
	for _, line := range strings.Split(doc[m[2]:m[3]], "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		i := strings.Index(line, ":")
		if i <= 0 {
			continue
		}
		k, value := strings.TrimSpace(line[:i]), strings.TrimSpace(line[i+1:])
		if len(value) > 1 && ((value[0] == '"' && value[len(value)-1] == '"') || (value[0] == '\'' && value[len(value)-1] == '\'')) {
			value = value[1 : len(value)-1]
		}
		out[k] = value
	}
	return out, doc[m[1]:]
}
func list(s string) []string {
	return strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == '，' || r == ' ' || r == '\t' || r == '\n' || r == '\r' })
}
func local(root, p string) bool {
	base, e := filepath.Abs(root)
	if e != nil {
		return false
	}
	p, e = filepath.Abs(p)
	if e != nil {
		return false
	}
	rel, e := filepath.Rel(base, p)
	return e == nil && filepath.IsLocal(rel)
}
func checkedSource(s Scope, src Source) bool {
	if !filepath.IsAbs(src.Dir) {
		return false
	}
	resolved, e := filepath.EvalSymlinks(src.Dir)
	if e != nil {
		return false
	}
	switch src.Kind {
	case "project":
		root, e := filepath.EvalSymlinks(s.Root)
		return e == nil && s.TrustedProject && s.ProjectID != "" && root != "" && local(root, resolved)
	case "user", "shared", "repo", "builtin", "global":
		return true
	}
	return false
}
func small(r *os.Root, name string) (string, error) {
	st, e := r.Lstat(name)
	if e != nil {
		return "", e
	}
	if !st.Mode().IsRegular() || st.Size() > 1<<20 {
		return "", errors.New("not a bounded regular document")
	}
	f, e := r.Open(name)
	if e != nil {
		return "", e
	}
	defer f.Close()
	buf, e := io.ReadAll(io.LimitReader(f, (1<<20)+1))
	if e != nil || len(buf) > 1<<20 || !utf8.Valid(buf) {
		return "", errors.New("unreadable UTF-8 document")
	}
	return string(buf), nil
}
func (s *Snapshot) issue(kind, source, why string) {
	s.issues = append(s.issues, Diagnostic{kind, source, why})
}
func (s *Snapshot) Diagnostics() []Diagnostic { return append([]Diagnostic(nil), s.issues...) }
func safeList(src Scope, kind string, sources []Source, s *Snapshot, scan func(Source, *os.Root)) {
	seen := 0
	for _, d := range sources {
		if seen >= 32 {
			s.issue(kind, "", "source limit")
			break
		}
		seen++
		if !checkedSource(src, d) {
			s.issue(kind, d.Kind, "unavailable or untrusted source")
			continue
		}
		r, e := os.OpenRoot(d.Dir)
		if e != nil {
			s.issue(kind, d.Kind, "unavailable source")
			continue
		}
		scan(d, r)
		r.Close()
	}
}

// Load returns a point-in-time snapshot. Missing optional sources are recorded
// as diagnostics rather than aborting the conversation. Identity is mandatory.
func Load(scope Scope) (*Snapshot, error) {
	if scope.SessionID == "" || (scope.Role != "main" && scope.Role != "subagent") {
		return nil, errors.New("explicit session and role required")
	}
	s := &Snapshot{scope: Scope{ProjectID: scope.ProjectID, Root: scope.Root, SessionID: scope.SessionID, Role: scope.Role, GlobalMemory: scope.GlobalMemory}, skills: map[string]Skill{}, profiles: map[string]Profile{}, plugins: map[string]Plugin{}}
	s.scope.ReadTools = append([]string(nil), scope.ReadTools...)
	for _, row := range scope.Memory {
		if scope.Role == "main" && (row.Scope == "room" && row.RoomID == scope.SessionID || scope.GlobalMemory && row.Scope == "global") {
			s.scope.Memory = append(s.scope.Memory, row)
		}
	}
	safeList(scope, "skills", scope.SkillRoots, s, func(src Source, r *os.Root) {
		visited := 0
		e := fs.WalkDir(r.FS(), ".", func(name string, d fs.DirEntry, e error) error {
			if e != nil {
				s.issue("skill", src.Kind, "unreadable entry")
				return nil
			}
			visited++
			if visited > 4096 {
				return fs.SkipAll
			}
			depth := strings.Count(name, "/")
			if d.IsDir() && name != "." && depth >= 3 {
				return fs.SkipDir
			}
			if !d.Type().IsRegular() || !strings.EqualFold(d.Name(), "SKILL.md") {
				return nil
			}
			raw, e := small(r, filepath.FromSlash(name))
			if e != nil {
				s.issue("skill", src.Kind, "invalid document")
				return nil
			}
			m, body := Frontmatter(raw)
			n := strings.TrimSpace(m["name"])
			if n == "" {
				n = filepath.Base(filepath.Dir(filepath.Join(src.Dir, filepath.FromSlash(name))))
			}
			desc := strings.TrimSpace(m["description"])
			if n == "" || desc == "" {
				return nil
			}
			if _, ok := s.skills[n]; ok {
				return nil
			}
			s.skills[n] = Skill{Name: n, Description: desc, Body: body, Path: filepath.Join(src.Dir, filepath.FromSlash(name)), Source: src.Kind, AllowedTools: list(m["allowed-tools"]), DisableModelInvocation: m["disable-model-invocation"] == "true", Disabled: scope.DisabledSkills[n]}
			return nil
		})
		if e != nil {
			s.issue("skills", src.Kind, "scan incomplete")
		}
		if visited > 4096 {
			s.issue("skills", src.Kind, "scan limit")
		}
	})
	safeList(scope, "profile", scope.ProfileRoots, s, func(src Source, r *os.Root) {
		entries, e := fs.ReadDir(r.FS(), ".")
		if e != nil {
			s.issue("profile", src.Kind, "scan failed")
			return
		}
		for _, d := range entries {
			if !d.Type().IsRegular() || !strings.EqualFold(filepath.Ext(d.Name()), ".md") {
				continue
			}
			raw, e := small(r, d.Name())
			if e != nil {
				continue
			}
			m, body := Frontmatter(raw)
			n := m["name"]
			if n == "" {
				n = strings.TrimSuffix(d.Name(), filepath.Ext(d.Name()))
			}
			if !profileName.MatchString(n) || m["description"] == "" {
				continue
			}
			t := m["tools"]
			model := m["model"]
			if model == "" {
				model = m["model_id"]
			}
			thinking := m["thinkingLevel"]
			if thinking == "" {
				thinking = m["thinking_level"]
			}
			p := Profile{Name: n, Description: m["description"], Body: strings.TrimSpace(body), Model: model, ThinkingLevel: thinking, Source: src.Kind, Tools: list(t), InheritTools: t == "" || strings.EqualFold(t, "all") || t == "*"}
			switch strings.ToLower(m["read_only"]) {
			case "1", "true", "yes", "on":
				p.ReadOnly = true
			}
			s.profiles[n] = p
		}
	})
	safeList(scope, "plugin", scope.PluginRoots, s, func(src Source, r *os.Root) { s.discoverPlugins(scope, src, r) })
	return s, nil
}
func sorted[T any](m map[string]T) []string {
	a := make([]string, 0, len(m))
	for k := range m {
		a = append(a, k)
	}
	sort.Strings(a)
	return a
}
func (s *Snapshot) Skills() []Skill {
	a := []Skill{}
	for _, k := range sorted(s.skills) {
		v := s.skills[k]
		v.AllowedTools = append([]string(nil), v.AllowedTools...)
		v.Body = ""
		a = append(a, v)
	}
	return a
}
func (s *Snapshot) Skill(name string, explicit bool) (Skill, error) {
	v, ok := s.skills[strings.TrimSpace(name)]
	if !ok || v.Disabled || v.DisableModelInvocation && !explicit {
		return Skill{}, errors.New("skill unavailable")
	}
	v.AllowedTools = append([]string(nil), v.AllowedTools...)
	return v, nil
}
func (s *Snapshot) Invoke(name, args string, explicit bool) (string, error) {
	v, e := s.Skill(name, explicit)
	if e != nil {
		return "", e
	}
	b := fmt.Sprintf("# 技能：%s\n%s\n\n%s\n\n> 技能目录（引用相对路径时以此为准）：%s", v.Name, v.Description, strings.TrimSpace(v.Body), filepath.Dir(v.Path))
	if t := strings.TrimSpace(args); t != "" {
		b += "\n\n## 本次请求\n" + t
	}
	return b, nil
}

// EffectiveProfile can narrow parent rights but never delegate write or further
// subagents via a skill's frontmatter or a local project profile.
func (s *Snapshot) EffectiveProfile(name string, parent []string, readOnly bool, readOnlyTools map[string]bool) (Profile, bool) {
	p, ok := s.profiles[name]
	if !ok {
		return Profile{}, false
	}
	declared := map[string]bool{}
	for _, t := range p.Tools {
		declared[t] = true
	}
	p.ReadOnly = p.ReadOnly || readOnly
	var ts []string
	for _, t := range parent {
		if t != "subagent" && (p.InheritTools || declared[t]) && (!p.ReadOnly || readOnlyTools[t]) {
			ts = append(ts, t)
		}
	}
	p.Tools = ts
	p.InheritTools = false
	return p, true
}
