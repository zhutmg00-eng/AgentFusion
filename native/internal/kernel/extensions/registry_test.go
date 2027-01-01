package extensions

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestSharedVectors(t *testing.T) {
	var f struct {
		Frontmatter []struct {
			Raw, Body string
			Meta      map[string]string
		}
		Manifests []struct {
			Raw          map[string]any
			Valid        bool
			ID           string
			Perms, Tools []string
		}
		Memory struct {
			Session string
			Rows    []MemoryRow
			Blocks  []string
		}
	}
	b, e := os.ReadFile("testdata/vectors.json")
	if e != nil {
		t.Fatal(e)
	}
	if e = json.Unmarshal(b, &f); e != nil {
		t.Fatal(e)
	}
	if len(f.Manifests) != 7 || len(f.Frontmatter) != 3 {
		t.Fatal("missing cases")
	}
	for _, v := range f.Frontmatter {
		meta, body := Frontmatter(v.Raw)
		if body != v.Body || !reflect.DeepEqual(meta, v.Meta) {
			t.Fatal(meta, body)
		}
	}
	for _, v := range f.Manifests {
		raw, _ := json.Marshal(v.Raw)
		m, e := ParseManifest(string(raw))
		if (e == nil) != v.Valid {
			t.Fatal(v.Raw, e)
		}
		if e == nil && (m.ID != v.ID || strings.Join(m.Permissions, "|") != strings.Join(v.Perms, "|") || strings.Join(m.Tools, "|") != strings.Join(v.Tools, "|")) {
			t.Fatal(m)
		}
	}
	c := Scope{SessionID: f.Memory.Session, ProjectID: "p", Role: "main", Memory: f.Memory.Rows, GlobalMemory: true}
	s, e := Load(c)
	if e != nil {
		t.Fatal(e)
	}
	_, blocks, e := s.Prepare("p", "r1", "main", 2000)
	if e != nil || len(blocks) != 2 {
		t.Fatal(e, blocks)
	}
	for i, want := range f.Memory.Blocks {
		if blocks[i] != want+note {
			t.Fatalf("%q != %q", blocks[i], want+note)
		}
	}
	if _, _, e = s.Prepare("p", "r2", "main", 2000); e == nil {
		t.Fatal("cross-thread snapshot")
	}
	c.Role = "subagent"
	sub, _ := Load(c)
	if len(sub.MemoryBlocks(2000)) != 0 {
		t.Fatal("parent memory disclosed to child")
	}
	c.Role = "main"
	c.GlobalMemory = false
	room, _ := Load(c)
	if len(room.MemoryBlocks(2)) != 1 || length(strings.TrimSuffix(room.MemoryBlocks(2)[0], note)) > 2 {
		t.Fatal("budget/scope")
	}
}
func put(t *testing.T, dir, p, raw string) {
	t.Helper()
	p = filepath.Join(dir, p)
	if e := os.MkdirAll(filepath.Dir(p), 0700); e != nil {
		t.Fatal(e)
	}
	if e := os.WriteFile(p, []byte(raw), 0600); e != nil {
		t.Fatal(e)
	}
}

type probe struct {
	n            int
	allowed, bad bool
}

func (p *probe) Allow(_ context.Context, _ PluginTicket, args map[string]any) bool {
	args["readonly"] = false
	return p.allowed
}
func (p *probe) Run(_ context.Context, _ PluginTicket, args map[string]any) (map[string]any, error) {
	p.n++
	if p.bad {
		panic("simulated")
	}
	return args, nil
}
func TestScopePrecedenceAndNoImplicitExecution(t *testing.T) {
	base := t.TempDir()
	project := filepath.Join(base, "project")
	u := filepath.Join(base, "user")
	ps := filepath.Join(project, "skills")
	pp := filepath.Join(project, "profiles")
	g := filepath.Join(base, "globalPlugins")
	p := filepath.Join(project, "plugins")
	doc := func(n, desc string) string {
		return "---\nname: " + n + "\ndescription: " + desc + "\nallowed-tools: read, write\n---\nbody"
	}
	put(t, u, "review/SKILL.md", doc("review", "user first"))
	put(t, ps, "duplicate/SKILL.md", doc("review", "later"))
	put(t, ps, "scoped/SKILL.md", doc("scoped", "project only"))
	put(t, pp, "reviewer.md", "---\nname: reviewer\ndescription: review\ntools: read, write, subagent\nread_only: true\n---\nrole")
	one := "{\"id\":\"audit.lab\",\"name\":\"Audit\",\"version\":\"1.2.3\",\"entry\":\"i.mjs\",\"permissions\":[\"fs\"],\"tools\":[\"check\"]}"
	put(t, g, "audit/fusion-plugin.json", one)
	put(t, g, "invalid/fusion-plugin.json", "bad")
	put(t, p, "audit/fusion-plugin.json", strings.Replace(one, "1.2.3", "1.2.4", 1))
	m, _ := ParseManifest(one)
	key := "global:audit.lab@1.2.3#" + m.ManifestDigest
	c := Scope{Root: project, SessionID: "s", ProjectID: "P", Role: "main", SkillRoots: []Source{{"user", u}, {"project", ps}}, ProfileRoots: []Source{{"project", pp}}, PluginRoots: []Source{{"global", g}, {"project", p}}, PluginGrants: map[string][]string{key: {"fs"}}}
	s, e := Load(c)
	if e != nil {
		t.Fatal(e)
	}
	if len(s.Skills()) != 1 || len(s.Diagnostics()) == 0 || s.Plugins()[0].State != "declared" {
		t.Fatal(s.Skills(), s.Plugins(), s.Diagnostics())
	}
	handler := &probe{allowed: true}
	tool := m.Tools[0]
	r, e := s.Dispatch(context.Background(), "P", "s", "main", "audit.lab", tool, map[string]any{"readonly": true}, handler)
	if e != nil || r["readonly"] != true || handler.n != 1 {
		t.Fatal(r, e, handler)
	}
	handler.bad = true
	if _, e = s.Dispatch(context.Background(), "P", "s", "main", "audit.lab", tool, nil, handler); e == nil {
		t.Fatal("fault not isolated")
	}
	if _, e = s.Dispatch(context.Background(), "P", "foreign", "main", "audit.lab", tool, nil, handler); e == nil || handler.n != 2 {
		t.Fatal("wrong scope")
	}
	c.TrustedProject = true
	c.DisabledSkills = map[string]bool{"scoped": true}
	s, e = Load(c)
	if e != nil {
		t.Fatal(e)
	}
	i, _, e := s.Prepare("P", "s", "main", 2000)
	if e != nil || i != "# 可用技能\n- review: user first" {
		t.Fatal(i, e)
	}
	if _, e = s.Skill("scoped", true); e == nil {
		t.Fatal("disabled skill")
	}
	profile, ok := s.EffectiveProfile("reviewer", []string{"read", "write", "subagent"}, false, map[string]bool{"read": true})
	if !ok || !profile.ReadOnly || strings.Join(profile.Tools, "|") != "read" {
		t.Fatal(profile)
	}
	if s.Plugins()[0].Version != "1.2.4" || s.Plugins()[0].State == "declared" {
		t.Fatal("global grant inherited by shadowing plugin")
	}
	if _, e = s.Dispatch(context.Background(), "P", "s", "main", "audit.lab", tool, nil, handler); e == nil || handler.n != 2 {
		t.Fatal("untrusted dispatch")
	}
	put(t, u, "review/SKILL.md", doc("review", "changed after snapshot"))
	v, _ := s.Skill("review", false)
	if v.Description != "user first" {
		t.Fatal("snapshot mutated")
	}
}

type sourceProbe struct{ calls []string }

func (p *sourceProbe) MemoryRows(scope, id, bot string) ([]map[string]any, error) {
	p.calls = append(p.calls, scope+":"+id)
	if scope == "global" {
		return nil, errors.New("mock source unavailable")
	}
	return []map[string]any{{"scope": "room", "room_id": "r", "content": "ok", "seq": 1}, {"scope": "room", "room_id": "other", "content": "foreign"}}, nil
}
func TestReaderFailureIsolated(t *testing.T) {
	p := new(sourceProbe)
	s, e := LoadFromReader(Scope{SessionID: "r", Role: "main", GlobalMemory: true}, p)
	if e != nil || !reflect.DeepEqual(p.calls, []string{"room:r", "global:"}) || len(s.Diagnostics()) != 1 {
		t.Fatal(e, p.calls, s.Diagnostics())
	}
	blocks := s.MemoryBlocks(2000)
	if len(blocks) != 1 || !strings.Contains(blocks[0], "- ok") || strings.Contains(blocks[0], "foreign") {
		t.Fatal(blocks)
	}
}
