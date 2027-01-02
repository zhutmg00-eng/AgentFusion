package extensions

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"unicode/utf16"
)

type sources struct {
	Skills, Profiles, Plugins [][]string
	ExpectedIndex             string
}

func sourceVector(t *testing.T) sources {
	t.Helper()
	raw, e := os.ReadFile("testdata/phase2_sources.json")
	if e != nil {
		t.Fatal(e)
	}
	var f sources
	if e = json.Unmarshal(raw, &f); e != nil {
		t.Fatal(e)
	}
	return f
}
func decodeText(t *testing.T, s string) string {
	b, e := base64.StdEncoding.DecodeString(s)
	if e != nil || len(b)%2 != 0 {
		t.Fatal("bad UTF16")
	}
	u := make([]uint16, len(b)/2)
	for i := range u {
		u[i] = binary.LittleEndian.Uint16(b[2*i:])
	}
	return string(utf16.Decode(u))
}
func TestOrdinaryHintsScopeAndIndex(t *testing.T) {
	f := sourceVector(t)
	skills := []map[string]string{}
	for _, r := range f.Skills {
		skills = append(skills, map[string]string{"name": r[1], "description": r[2]})
	}
	rows := []map[string]any{{"scope": "room", "room": "A", "content": "a-item", "pinned": false}, {"scope": "room", "room": "B", "content": "b-item", "pinned": false}, {"scope": "global", "room": "", "content": "global-token", "pinned": true}}
	for _, tc := range []struct {
		s, role string
		want    []string
	}{{"A", "main", []string{"a-item", "global-token"}}, {"B", "main", []string{"b-item", "global-token"}}, {"A", "subagent", nil}} {
		payload, _ := json.Marshal(map[string]any{"session": tc.s, "role": tc.role, "budget": 2000, "skills": skills, "rows": rows})
		raw, e := RenderHints(context.Background(), payload)
		if e != nil {
			t.Fatal(e)
		}
		var out struct {
			Index16  string
			Blocks16 []string
		}
		if e = json.Unmarshal(raw, &out); e != nil || decodeText(t, out.Index16) != f.ExpectedIndex {
			t.Fatalf("index mismatch %v", e)
		}
		if len(tc.want) != len(out.Blocks16) {
			t.Fatal("scope count")
		}
		for i, v := range tc.want {
			got := decodeText(t, out.Blocks16[i])
			if !strings.Contains(got, v) || !strings.HasSuffix(got, note) || strings.Contains(got, "b-item") && (tc.s != "B") || strings.Contains(got, "a-item") && (tc.s != "A") {
				t.Fatal("scope/notes")
			}
		}
	}
	// Exact JS slice at a surrogate boundary: an isolated high surrogate is preserved on the wire.
	raw, _ := json.Marshal(map[string]any{"session": "A", "role": "main", "budget": 2000, "skills": []map[string]string{{"name": "s", "description": strings.Repeat("a", 88) + "🚀22"}}})
	out, e := RenderHints(context.Background(), raw)
	if e != nil {
		t.Fatal(e)
	}
	var got map[string]any
	json.Unmarshal(out, &got)
	b, _ := base64.StdEncoding.DecodeString(got["index16"].(string))
	if binary.LittleEndian.Uint16(b[len(b)-4:len(b)-2]) != 0xd83d || binary.LittleEndian.Uint16(b[len(b)-2:]) != 0x2026 {
		t.Fatal("UTF16 truncation")
	}
}
func TestSharedProjectRulesAndPluginSelection(t *testing.T) {
	f := sourceVector(t)
	d := t.TempDir()
	dirs := map[string]string{"user": filepath.Join(d, "user"), "builtin": filepath.Join(d, "builtin"), "global": filepath.Join(d, "global"), "A": filepath.Join(d, "projectA"), "B": filepath.Join(d, "projectB")}
	for _, r := range f.Profiles {
		put(t, dirs[r[0]], "agents/m13lane.md", "---\nname: m13lane\ndescription: "+r[2]+"\ntools: "+r[3]+"\nread_only: "+r[4]+"\nmodel_id: "+r[5]+"\n---\nbody")
	}
	for _, r := range f.Plugins {
		id := strings.TrimPrefix(r[1], ".")
		raw := "invalid"
		if r[3] == "valid" {
			b, _ := json.Marshal(map[string]any{"id": id, "name": "Synthetic", "version": r[2], "entry": "./unused.mjs", "permissions": []string{}})
			raw = string(b)
		}
		put(t, dirs[r[0]], "plugins/"+r[1]+"/fusion-plugin.json", raw)
	}
	for _, id := range []string{"A", "B", "A"} {
		scope := Scope{SessionID: "s", Role: "main", ProjectID: id, Root: dirs[id], TrustedProject: true, ProfileRoots: []Source{{"user", filepath.Join(dirs["user"], "agents")}, {"project", filepath.Join(dirs[id], "agents")}}, PluginEnabled: map[string]bool{"common": false}, PluginRoots: []Source{{"builtin", filepath.Join(dirs["builtin"], "plugins")}, {"global", filepath.Join(dirs["global"], "plugins")}, {"project", filepath.Join(dirs[id], "plugins")}}}
		ss, e := Load(scope)
		if e != nil {
			t.Fatal(e)
		}
		p, ok := ss.EffectiveProfile("m13lane", []string{"read", "write", "subagent"}, false, map[string]bool{"read": true})
		want := []string{"read", "write"}
		if id == "A" {
			want = []string{"read"}
		}
		if !ok || p.Model != id+"-model" || p.ReadOnly != (id == "A") || !reflect.DeepEqual(p.Tools, want) {
			t.Fatal("profile alias or permitted set", p)
		}
		v := "3.0.0"
		if id == "A" {
			v = "2.0.0"
		}
		ps := ss.Plugins()
		if len(ps) != 1 || ps[0].Version != v || ps[0].Enabled || ps[0].State != "disabled" {
			t.Fatal("plugin precedence, hidden, disable", ps)
		}
		if (len(ss.Diagnostics()) > 0) != (id == "A") {
			t.Fatal("malformed plugin error isolation")
		}
	}
}
