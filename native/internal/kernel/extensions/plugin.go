package extensions

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

type Plugin struct {
	ID, Name, Version, Source, ManifestDigest, Entry, SkillsDir, State string
	Enabled                                                            bool
	Permissions, Hooks, Tools                                          []string
}
type PluginTicket struct{ ProjectID, SessionID, Role, ID, Version, Source, ManifestDigest, Tool string }
type PluginRun func(context.Context, PluginTicket, map[string]any) (map[string]any, error)

// Dispatcher is a host capability. It checks the *actual code identity*,
// current session grant/read-only status and cancellation. A manifest digest is
// NOT a signature or a proof that changed module bytes are trusted.
type Dispatcher interface {
	Allow(ctx context.Context, t PluginTicket, args map[string]any) bool
	Run(ctx context.Context, t PluginTicket, args map[string]any) (map[string]any, error)
}

var pid = regexp.MustCompile("^[a-z0-9][a-z0-9._-]{0,63}$")
var semver = regexp.MustCompile("^\\d+\\.\\d+\\.\\d+(?:-[0-9A-Za-z.-]+)?(?:\\+[a-zA-Z0-9.-]+)?$")
var badSegment = regexp.MustCompile("[^a-zA-Z0-9_-]+")

func segment(v string) string {
	s := strings.Trim(badSegment.ReplaceAllString(strings.TrimSpace(v), "_"), "_")
	if s == "" {
		return "unknown"
	}
	return s
}
func validRel(p string) bool {
	if p == "" {
		return true
	}
	if strings.Contains(p, ":") || strings.HasPrefix(p, "/") || strings.HasPrefix(p, "\\") {
		return false
	}
	clean := strings.ReplaceAll(p, "\\", "/")
	if clean == "." || clean == "" {
		return false
	}
	for _, x := range strings.Split(clean, "/") {
		if x == ".." {
			return false
		}
	}
	return filepath.IsLocal(filepath.FromSlash(clean))
}
func enum(v any, opts map[string]bool, sortIt bool) ([]string, bool) {
	if v == nil {
		return []string{}, true
	}
	a, ok := v.([]any)
	if !ok {
		return nil, false
	}
	seen := map[string]bool{}
	out := []string{}
	for _, x := range a {
		s, ok := x.(string)
		if !ok || !opts[s] {
			return nil, false
		}
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	if sortIt {
		sort.Strings(out)
	}
	return out, true
}
func ParseManifest(raw string) (Plugin, error) {
	var m map[string]any
	if json.Unmarshal([]byte(raw), &m) != nil || m == nil {
		return Plugin{}, errors.New("invalid JSON")
	}
	p := Plugin{ID: strings.TrimSpace(strVal(m["id"])), Name: strings.TrimSpace(strVal(m["name"])), Version: strings.TrimSpace(strVal(m["version"])), Enabled: true}
	if !pid.MatchString(p.ID) || !semver.MatchString(p.Version) || p.Name == "" {
		return Plugin{}, errors.New("invalid plugin identity")
	}
	if x, given := m["enabled"]; given {
		var yes bool
		p.Enabled, yes = x.(bool)
		if !yes {
			return Plugin{}, errors.New("invalid enabled")
		}
	}
	if _, ok := m["description"]; ok {
		if _, ok := m["description"].(string); !ok {
			return Plugin{}, errors.New("invalid description")
		}
	}
	for _, k := range []string{"entry", "skillsDir"} {
		x := m[k]
		if x == nil {
			continue
		}
		v, ok := x.(string)
		if !ok {
			return Plugin{}, errors.New("invalid manifest path")
		}
		v = strings.TrimSpace(v)
		if !validRel(v) {
			return Plugin{}, errors.New("nonlocal manifest path")
		}
		if k == "entry" {
			p.Entry = v
		} else {
			p.SkillsDir = v
		}
	}
	var ok bool
	p.Permissions, ok = enum(m["permissions"], map[string]bool{"fs": true, "shell": true, "network": true, "browser": true, "mcp": true}, true)
	if !ok {
		return Plugin{}, errors.New("invalid permissions")
	}
	p.Hooks, ok = enum(m["hooks"], map[string]bool{"before_tool_call": true, "after_tool_call": true, "on_turn_start": true, "on_turn_end": true, "on_message": true}, false)
	if !ok {
		return Plugin{}, errors.New("invalid hooks")
	}
	if a, found := m["tools"]; found {
		ts, ok := a.([]any)
		if !ok {
			return Plugin{}, errors.New("invalid tools")
		}
		for _, v := range ts {
			name, ok := v.(string)
			if !ok {
				if o, ok := v.(map[string]any); ok {
					name = strVal(o["name"])
				}
			}
			name = strings.TrimSpace(name)
			if name == "" {
				return Plugin{}, errors.New("invalid tool name")
			}
			qualified := "plugin__" + segment(p.ID) + "__"
			if strings.HasPrefix(name, "plugin__") {
				if !strings.HasPrefix(name, qualified) {
					return Plugin{}, errors.New("foreign plugin namespace")
				}
			} else {
				name = qualified + segment(name)
			}
			p.Tools = append(p.Tools, name)
		}
	}
	servers := 0
	if a, found := m["mcpServers"]; found {
		o, ok := a.(map[string]any)
		if !ok {
			return Plugin{}, errors.New("invalid mcpServers")
		}
		for n, v := range o {
			srv, ok := v.(map[string]any)
			if !ok || strings.TrimSpace(n) == "" || strVal(srv["command"]) == "" && strVal(srv["url"]) == "" {
				return Plugin{}, errors.New("invalid MCP declaration")
			}
			servers++
		}
	}
	if p.Entry == "" && p.SkillsDir == "" && servers == 0 {
		return Plugin{}, errors.New("no plugin component")
	}
	h := sha256.Sum256([]byte(raw))
	p.ManifestDigest = hex.EncodeToString(h[:])
	return p, nil
}
func (s *Snapshot) discoverPlugins(scope Scope, src Source, r *os.Root) {
	es, e := fs.ReadDir(r.FS(), ".")
	if e != nil {
		s.issue("plugin", src.Kind, "scan failed")
		return
	}
	for i, entry := range es {
		if i >= 4096 {
			s.issue("plugin", src.Kind, "scan limit")
			break
		}
		if !entry.IsDir() || strings.HasPrefix(entry.Name(), ".") {
			continue
		}
		var raw string
		for _, n := range []string{"fusion-plugin.json", "plugin.json"} {
			raw, e = small(r, filepath.Join(entry.Name(), n))
			if !errors.Is(e, fs.ErrNotExist) {
				break
			}
		}
		if e != nil {
			s.issue("plugin", src.Kind, "unreadable manifest")
			continue
		}
		p, e := ParseManifest(raw)
		if e != nil {
			s.issue("plugin", src.Kind, e.Error())
			continue
		}
		p.Source = src.Kind
		if enabled, ok := scope.PluginEnabled[p.ID]; ok {
			p.Enabled = enabled
		}
		p.State = "discovered"
		if !p.Enabled {
			p.State = "disabled"
		} else {
			// Grants bind to this reviewed manifest and source; project-local shadowing
			// cannot inherit a same-name global plugin's permissions.
			key := p.Source + ":" + p.ID + "@" + p.Version + "#" + p.ManifestDigest
			if grants, granted := scope.PluginGrants[key]; granted {
				allow := map[string]bool{}
				for _, g := range grants {
					allow[g] = true
				}
				ok := true
				for _, perm := range p.Permissions {
					ok = ok && allow[perm]
				}
				if ok {
					p.State = "declared"
				}
			}
		}
		s.plugins[p.ID] = p
	}
}
func (s *Snapshot) Plugins() []Plugin {
	out := []Plugin{}
	for _, k := range sorted(s.plugins) {
		p := s.plugins[k]
		p.Tools = append([]string(nil), p.Tools...)
		p.Hooks = append([]string(nil), p.Hooks...)
		p.Permissions = append([]string(nil), p.Permissions...)
		out = append(out, p)
	}
	return out
}

// Dispatch transfers only to a host-authorized supervisor, never an entry path.
func (s *Snapshot) Dispatch(ctx context.Context, project, session, role, id, tool string, args map[string]any, host Dispatcher) (result map[string]any, err error) {
	defer func() {
		if recover() != nil {
			result = nil
			err = errors.New("extension runtime failed")
		}
	}()
	if s == nil || s.scope.ProjectID != project || s.scope.SessionID != session || s.scope.Role != role || host == nil || ctx.Err() != nil {
		return nil, errors.New("plugin scope unavailable")
	}
	p, ok := s.plugins[id]
	if !ok || !p.Enabled || p.State != "declared" {
		return nil, errors.New("plugin absent or ungranted")
	}
	found := false
	for _, n := range p.Tools {
		if n == tool {
			found = true
			break
		}
	}
	if !found {
		return nil, errors.New("undeclared plugin tool")
	}
	t := PluginTicket{project, session, role, id, p.Version, p.Source, p.ManifestDigest, tool}
	// Freeze arguments before the authority check; policy callbacks cannot mutate
	// another request or broaden the arguments actually passed to the runtime.
	if args == nil {
		args = map[string]any{}
	}
	b, e := json.Marshal(args)
	if e != nil || len(b) > 1<<20 {
		return nil, errors.New("invalid plugin input")
	}
	copyArgs := func() map[string]any { var m map[string]any; json.Unmarshal(b, &m); return m }
	if !host.Allow(ctx, t, copyArgs()) || ctx.Err() != nil {
		return nil, errors.New("plugin action denied")
	}
	result, e = host.Run(ctx, t, copyArgs())
	if e != nil {
		return nil, errors.New("plugin action failed; check status before retrying")
	}
	return result, nil
}
