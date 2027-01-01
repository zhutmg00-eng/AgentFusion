package sessionflow

import (
	"agentfusion/native/internal/kernel/extensions"
	"agentfusion/native/internal/kernel/turn"
	"context"
)

func bindExtensionTools(r *turn.Runner, snap *extensions.Snapshot, project, sid string) {
	names := snap.ReadToolNames(project, sid, "main")
	if len(names) == 0 {
		return
	}
	use := map[string]bool{}
	for _, name := range names {
		use[name] = true
		switch name {
		case "skill_list":
			r.Specs = append(r.Specs, spec(name, "列出当前授权技能的名称和说明。", M{}))
		case "skill_invoke":
			r.Specs = append(r.Specs, spec(name, "只读取已授权技能的指令文字，不执行脚本或扩大工具权限。", M{"name": M{"type": "string"}}, "name"))
		case "memory":
			r.Specs = append(r.Specs, spec(name, "只读列出当前会话的记忆；只有明确授权时可查看全局。", M{"action": M{"type": "string", "enum": []string{"list"}}, "scope": M{"type": "string", "enum": []string{"session", "global"}}, "target": M{"type": "string", "enum": []string{"memory", "user"}}}, "action"))
		}
	}
	next := r.Execute
	r.Execute = func(c context.Context, calls []M, scope turn.Scope) ([]M, error) {
		var results []M
		for _, call := range calls {
			if c.Err() != nil {
				// Keep results of calls already executed; the runner marks the rest
				// as aborted and not run.
				return results, c.Err()
			}
			n := s(call["name"])
			if !use[n] {
				b, e := next(c, []M{call}, scope)
				if e != nil {
					return append(results, b...), e
				}
				results = append(results, b...)
				continue
			}
			args, ok := call["args"].(map[string]any)
			if !ok || scope.SessionID != sid {
				results = append(results, toolResult(call, "资料读取未授权或参数无效", true))
				continue
			}
			out, details, e := snap.ReadCall(c, project, sid, "main", n, args)
			if e != nil {
				results = append(results, toolResult(call, e.Error(), true))
				continue
			}
			result := toolResult(call, out, false)
			result["details"] = details
			results = append(results, result)
		}
		return results, nil
	}
}
