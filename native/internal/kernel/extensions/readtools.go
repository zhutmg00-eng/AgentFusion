package extensions

import (
	"context"
	"errors"
	"sort"
	"strings"
)

func (s *Snapshot) ReadToolNames(project, session, role string) []string {
	if s == nil || role != "main" || project != s.scope.ProjectID || session != s.scope.SessionID || role != s.scope.Role {
		return nil
	}
	allow := map[string]bool{}
	for _, k := range s.scope.ReadTools {
		switch k {
		case "skill_list", "skill_invoke", "memory":
			allow[k] = true
		}
	}
	return sorted(allow)
}
func (s *Snapshot) ReadCall(ctx context.Context, project, session, role, name string, args map[string]any) (string, map[string]any, error) {
	allowed := false
	for _, n := range s.ReadToolNames(project, session, role) {
		allowed = allowed || n == name
	}
	if !allowed || ctx.Err() != nil {
		return "", nil, errors.New("read-only extension not granted for this session")
	}
	switch name {
	case "skill_list":
		if len(args) != 0 {
			return "", nil, errors.New("skill_list accepts no arguments")
		}
		var lines []string
		items := []map[string]any{}
		for _, x := range s.Skills() {
			if x.Disabled || x.DisableModelInvocation {
				continue
			}
			lines = append(lines, "- "+x.Name+"："+x.Description)
			items = append(items, map[string]any{"name": x.Name, "description": x.Description})
		}
		if len(lines) == 0 {
			lines = append(lines, "（暂无技能）")
		}
		return strings.Join(lines, "\n"), map[string]any{"skills": items}, nil
	case "skill_invoke":
		n, ok := args["name"].(string)
		if !ok || len(args) != 1 {
			return "", nil, errors.New("expected only a skill name")
		}
		v, e := s.Skill(n, false)
		if e != nil {
			return "", nil, e
		}
		return "技能 " + v.Name + " 的指令：\n\n" + v.Body, map[string]any{"name": v.Name}, nil
	case "memory":
		if args["action"] != "list" {
			return "", nil, errors.New("only read-only list is supported in this pilot")
		}
		for k, v := range args {
			switch k {
			case "action", "scope", "target":
				if _, ok := v.(string); !ok {
					return "", nil, errors.New("invalid memory argument")
				}
			default:
				return "", nil, errors.New("invalid memory argument")
			}
		}
		scope := strVal(args["scope"])
		if scope == "" || scope == "session" {
			scope = "room"
		}
		if scope != "room" && (scope != "global" || !s.scope.GlobalMemory) {
			return "", nil, errors.New("memory scope not granted")
		}
		target := strVal(args["target"])
		if target == "" {
			target = "memory"
		}
		if target != "memory" && target != "user" {
			return "", nil, errors.New("unknown memory target")
		}
		var rows []MemoryRow
		for _, r := range s.scope.Memory {
			t := r.Target
			if t == "" {
				t = "memory"
			}
			if t == target && r.Scope == scope && (scope != "room" || r.RoomID == session) {
				rows = append(rows, r)
			}
		}
		sort.SliceStable(rows, func(i, j int) bool {
			a, b := rows[i], rows[j]
			if a.Pinned != b.Pinned {
				return a.Pinned
			}
			if a.UpdatedAt != b.UpdatedAt {
				return a.UpdatedAt > b.UpdatedAt
			}
			return a.Seq > b.Seq
		})
		if len(rows) > 20 {
			rows = rows[:20]
		}
		entries := []map[string]any{}
		var lines []string
		for _, r := range rows {
			pin := ""
			if r.Pinned {
				pin = "[置顶] "
			}
			line := clip(r.Content, 4000)
			lines = append(lines, "- ["+r.ID+"] "+pin+line)
			entries = append(entries, map[string]any{"id": r.ID, "content": line, "scope": r.Scope, "target": target, "pinned": r.Pinned})
		}
		if len(lines) == 0 {
			lines = []string{"（暂无记忆）"}
		}
		return strings.Join(lines, "\n"), map[string]any{"entries": entries}, nil
	}
	return "", nil, errors.New("unsupported read capability")
}
