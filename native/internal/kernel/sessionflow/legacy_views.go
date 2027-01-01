package sessionflow

import (
	"net/http"
	"path"
	"strconv"
	"strings"
)

func (v *Server) legacyFor(sid string) *assetScope {
	if v.legacy == nil {
		return nil
	}
	for _, sc := range v.legacy.scopes {
		if sc.sid == sid {
			c := sc
			return &c
		}
	}
	return nil
}

// An inspected legacy copy is readable, but NEVER runnable. In particular
// a pending plan/acceptance in that DB is not authority to act in the pilot.
func legacyView(a assetScope, full bool) (M, error) {
	lim := 1
	if full {
		lim = 5000
	}
	x, e := a.db.ReadLegacySession(a.sid, a.pid, lim)
	if e != nil {
		return nil, e
	}
	m := M{}
	for _, k := range []string{"title", "preset", "model", "created_at", "updated_at", "last_message_at"} {
		m[k] = x.Session[k]
	}
	m["id"], m["session_id"], m["project_id"] = a.sid, a.sid, a.pid
	m["source"] = "legacy_copy"
	m["read_only"] = "session"
	m["allow_task_file_write"] = false
	m["busy"] = false
	m["active"] = nil
	m["state"] = "idle"
	m["plan_mode"] = x.Reopened["plan_mode"]
	m["goal_mode"] = x.Reopened["goal_mode"]
	m["plan_pending"] = false
	m["pending_review"] = nil
	m["pending_asks"] = []any{}
	m["file_count"] = len(x.Files)
	m["subrun_count"] = len(x.Subruns)
	if len(x.Messages) > 0 {
		last := x.Messages[len(x.Messages)-1]
		m["last_speaker"] = last["speaker"]
		val := []rune(s(last["content"]))
		m["last_preview"] = string(val[:min(140, len(val))])
	}
	if full {
		m["legacy_reopened"] = x.Reopened
		m["legacy_snapshot_only"] = true
		m["messages"] = x.Messages
		m["history_limit"] = lim
		m["history_may_be_truncated"] = len(x.Messages) >= lim
		if len(x.Messages) < lim {
			m["message_count"] = len(x.Messages)
		}
		m["subruns"] = x.Subruns
		m["files"] = legacyFiles(x.Files)
		m["goal_checklist"] = x.Goal
	}
	return m, nil
}
func legacyFiles(ls []M) []M {
	out := make([]M, 0, len(ls))
	for _, r := range ls {
		x := M{}
		for _, k := range []string{"file_id", "path", "description", "tags", "updated_at"} {
			x[k] = r[k]
		}
		x["name"] = path.Base(s(r["path"]))
		out = append(out, x)
	}
	return out
}
func (v *Server) readLegacyRoute(req *http.Request, p []string, sc assetScope) (int, any, error) {
	if req.Method != "GET" {
		return 0, nil, bad(409, "这是只读旧库副本，不可执行、批准或修改")
	}
	if len(p) == 3 {
		m, e := legacyView(sc, true)
		return 200, m, e
	}
	if len(p) == 4 && p[3] == "files" {
		x, e := sc.db.ReadLegacySession(sc.sid, sc.pid, 0)
		if e != nil {
			return 0, nil, e
		}
		return 200, M{"files": legacyFiles(x.Files)}, nil
	}
	if len(p) == 4 && p[3] == "messages" {
		x, e := sc.db.ReadLegacySession(sc.sid, sc.pid, 5000)
		if e != nil {
			return 0, nil, e
		}
		limit := qint(req, "limit", 200, 1, 500)
		before := 0
		if key := req.URL.Query().Get("before"); key != "" {
			before, e = strconv.Atoi(key)
			if e != nil || before < 1 {
				return 0, nil, bad(400, "before 无效")
			}
		}
		ls := []M{}
		for _, m := range x.Messages {
			if before == 0 || numberV(m["seq"]) < before {
				ls = append(ls, m)
			}
		}
		if len(ls) <= limit && len(x.Messages) >= 5000 {
			return 0, nil, bad(422, "只读检查仅含最近 5000 条，无法准确还原更早分页")
		}
		more := len(ls) > limit
		if more {
			ls = ls[len(ls)-limit:]
		}
		var next any
		if more {
			next = ls[0]["seq"]
		}
		return 200, M{"session_id": sc.sid, "limit": limit, "has_more": more, "next_before": next, "messages": ls}, nil
	}
	return 0, nil, bad(501, "旧库副本仅支持已验证只读视图，未载入可变文件空间")
}

var _ = strings.TrimSpace
