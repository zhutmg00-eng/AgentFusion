package sessionflow

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

func (v *Server) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	p := strings.Split(strings.Trim(req.URL.Path, "/"), "/")
	if isArtifactRoute(p) {
		v.serveArtifacts(w, req, p)
		return
	}
	var b M
	if req.Method != "GET" {
		bodyLimit := int64(2 << 20)
		if req.Method == "POST" && (req.URL.Path == "/api/sessions" || len(p) == 4 && p[0] == "api" && p[1] == "sessions" && p[3] == "messages") {
			bodyLimit = 10 << 20
		}
		r := http.MaxBytesReader(w, req.Body, bodyLimit)
		dec := json.NewDecoder(r)
		if e := dec.Decode(&b); e != nil && !errors.Is(e, io.EOF) {
			var maxErr *http.MaxBytesError
			if errors.As(e, &maxErr) {
				fail(w, bad(413, "请求内容过大"))
				return
			}
			fail(w, bad(400, "请求内容无效"))
			return
		}
		var more any
		if e := dec.Decode(&more); !errors.Is(e, io.EOF) {
			fail(w, bad(400, "多余的请求内容"))
			return
		}
	}
	var n int
	var body any
	var e error
	if v.desktop != nil && req.URL.Path == "/api/stats" {
		if req.Method != http.MethodGet {
			fail(w, bad(405, "GET required"))
			return
		}
		result, err := v.desktopStats(req.Context())
		if err != nil {
			fail(w, err)
			return
		}
		reply(w, 200, result)
		return
	}
	if v.desktop != nil && desktopRoute(req.URL.Path) {
		n, body, e = v.desktopAPI(req, b)
	} else if req.URL.Path == "/api/automation/status" || req.URL.Path == "/api/automation/kill" {
		n, body, e = v.routeAutomation(req, b)
	} else {
		n, body, e = v.dispatch(req, b)
	}
	if e != nil {
		fail(w, e)
		return
	}
	reply(w, n, body)
}
func (v *Server) dispatch(req *http.Request, b M) (int, any, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.closing {
		return 0, nil, bad(503, "试用服务已关闭")
	}
	if rc, x, ok := v.routeApproval(req, b); ok {
		return rc, x, nil
	}
	p := strings.Split(strings.Trim(req.URL.Path, "/"), "/")
	if len(p) < 2 || p[0] != "api" || p[1] != "sessions" {
		return 0, nil, bad(404, "unknown pilot route")
	}
	if len(p) == 2 {
		switch req.Method {
		case "GET":
			q := req.URL.Query().Get("project_id")
			rows := []M{}
			for _, sid := range sortedIDs(v.records) {
				r := v.records[sid]
				if q == "" || q == r.Project {
					rows = append(rows, v.snapshot(r, false))
				}
			}
			if v.legacy != nil {
				for _, scope := range v.legacy.scopes {
					if q != "" && q != scope.pid {
						continue
					}
					a, e := legacyView(scope, false)
					if e != nil {
						return 0, nil, e
					}
					rows = append(rows, a)
				}
			}
			return 200, M{"sessions": rows, "active_project_id": v.activeProject()}, nil
		case "POST":
			ticket, e := v.claim(req, "create:"+s(b["request_id"]))
			if e != nil {
				return 0, nil, e
			}
			if _, ok := b["images"]; ok && v.desktop == nil {
				return 0, nil, bad(422, "试用宿主未启用图片")
			}
			pid := v.activeProject()
			if x, ok := b["project_id"]; ok {
				pid = s(x)
			}
			if v.projectRoot(pid) == "" {
				return 0, nil, bad(422, "请先选择当前已绑定的工作区")
			}
			r, t, e := v.startDesktopAware(b, v.gw.Selected(), pid)
			if e != nil {
				return 0, nil, e
			}
			if v.legacyFor(r.ID) != nil {
				return 0, nil, bad(409, "不能覆盖正在检查的旧库会话")
			}
			r.Protocol = v.protocol
			if prev, ok := v.records[r.ID]; ok {
				if prev.RequestHash != r.RequestHash {
					return 0, nil, bad(409, "请求编号已被不同内容占用")
				}
				return 200, v.snapshot(prev, true), nil
			}
			if v.desktop != nil {
				r.Aux.AutoName = s(b["title"]) == "" && b["markdown_input"] == nil
				cfg := v.desktop.profile
				if cfg.Model == "" {
					return 0, nil, bad(409, "请先在设置中连接模型")
				}
				if _, explicit := o(b["settings"])["allow_browser"]; !explicit && v.external.hasBrowser() {
					r.BrowserEnabled = true
				}
				r.Source = cfg.source()
				r.Protocol = s(cfg.selected()["api"])
			}
			if gone, e := v.db.PilotDeleted(r.ID); e != nil {
				return 0, nil, e
			} else if gone {
				return 0, nil, bad(410, "已删除的会话拒绝重放")
			}
			if t != "" {
				e = v.launch(r, t, s(b["thinking_level"]))
			} else {
				e = v.save(r)
			}
			if e != nil {
				return 0, nil, e
			}
			ticket.bind(v.records[r.ID])
			return 201, v.snapshot(v.records[r.ID], true), nil
		}
		return 0, nil, bad(405, "unsupported method")
	}
	sid := p[2]
	// Wait for this session's in-flight journal write (releases v.mu), then
	// re-check shutdown: every mutation below reads the settled record.
	v.quiesce(sid)
	// End has committed the terminal snapshot but the last events can still
	// be draining. Do not expose "idle" and then reject the very next input.
	if a := v.runs[sid]; v.desktop != nil && a != nil && v.records[sid].Active == "" {
		v.mu.Unlock()
		select {
		case <-a.done:
		case <-req.Context().Done():
		}
		v.mu.Lock()
		if req.Context().Err() != nil {
			return 0, nil, bad(409, "请求已取消")
		}
		v.quiesce(sid)
	}
	if v.closing {
		return 0, nil, bad(503, "试用服务已关闭")
	}
	r, ok := v.records[sid]
	if !ok && validID.MatchString(sid) {
		if sc := v.legacyFor(sid); sc != nil {
			return v.readLegacyRoute(req, p, *sc)
		}
	}
	if !ok || !validID.MatchString(sid) {
		return 0, nil, bad(404, "session not found")
	}
	if len(p) == 3 {
		switch req.Method {
		case "GET":
			return 200, v.snapshot(r, true), nil
		case "PATCH", "PUT":
			if e := checkedKeys(b, "title", "read_only", "task_file_write"); e != nil {
				return 0, nil, e
			}
			if r.Active != "" {
				return 0, nil, bad(409, "请等待当前回合结束")
			}
			if x, ok := b["read_only"]; ok {
				sc, e := ro(x, false)
				if e != nil {
					return 0, nil, e
				}
				r.SessionRO = sc == "session"
			}
			if x, ok := b["task_file_write"]; ok {
				v, ok := x.(bool)
				if !ok {
					return 0, nil, bad(400, "任务写权限须为布尔值")
				}
				r.TaskWrite = v
				r.TurnWrite = v
			}
			if x, ok := b["title"]; ok {
				t := strings.TrimSpace(s(x))
				if t == "" || len([]rune(t)) > 160 {
					return 0, nil, bad(400, "标题为空或过长")
				}
				r.Title = t
				r.Aux.AutoName = false
				r.Aux.Revision++
			}
			r.Updated = now()
			if e := v.save(r); e != nil {
				return 0, nil, e
			}
			return 200, v.snapshot(r, true), nil
		case "DELETE":
			return v.deleteSessionLocked(req, r, b)
		}
		return 0, nil, bad(405, "unsupported method")
	}
	if len(p) == 5 && p[3] == "swarm" && p[4] == "restore" && req.Method == "POST" {
		v.mu.Unlock()
		out, e := v.restoreSwarm(sid)
		v.mu.Lock()
		if e != nil {
			return 0, nil, e
		}
		return 200, out, nil
	}
	if v.desktop != nil && len(p) >= 4 && p[3] == "recap" {
		if len(p) == 4 && req.Method == "GET" {
			return 200, v.recapView(r, req.URL.Query().Get("manual") == "1"), nil
		}
		if len(p) == 5 && p[4] == "ack" && req.Method == "POST" {
			if e := checkedKeys(b, "shown", "recap_id"); e != nil {
				return 0, nil, e
			}
			shown, ok := b["shown"].(bool)
			if !ok {
				return 0, nil, bad(400, "缺少回顾展示状态")
			}
			if shown {
				if r.Aux.Recap == nil || r.Aux.Recap.ID != s(b["recap_id"]) {
					return 0, nil, bad(409, "回顾版本已变更")
				}
				r.Aux.Shown = r.Aux.Recap.ID
			}
			r.Aux.Opened = time.Now().UTC()
			if e := v.save(r); e != nil {
				return 0, nil, e
			}
			return 200, M{"ok": true}, nil
		}
	}
	if len(p) == 4 {
		switch p[3] {
		case "messages":
			if req.Method == "POST" {
				ticket, e := v.claim(req, "send:"+sid)
				if e != nil {
					return 0, nil, e
				}
				out, e := startTurn(v, r, b)
				if e == nil {
					ticket.bind(v.records[sid])
				}
				return 202, out, e
			}
			if req.Method == "GET" {
				q := req.URL.Query()
				before, limit := 0, 200
				var e error
				if val := q.Get("before"); val != "" {
					before, e = strconv.Atoi(val)
					if e != nil || before < 0 {
						return 0, nil, bad(400, "before 无效")
					}
				}
				if val := q.Get("limit"); val != "" {
					limit, e = strconv.Atoi(val)
					if e != nil || limit < 1 {
						return 0, nil, bad(400, "limit 无效")
					}
					limit = min(500, limit)
				}
				ls := []M{}
				for _, m := range r.Messages {
					n := seq(m["seq"])
					if before == 0 || n < before {
						ls = append(ls, m)
					}
				}
				more := len(ls) > limit
				if more {
					ls = ls[len(ls)-limit:]
				}
				var prev any
				if before != 0 {
					prev = before
				}
				var next any
				if more {
					next = ls[0]["seq"]
				}
				return 200, M{"session_id": sid, "limit": limit, "before": prev, "next_before": next, "has_more": more, "messages": ls}, nil
			}
		case "files":
			if req.Method == "GET" {
				return 200, M{"files": filesOf(r)}, nil
			}
		case "abort":
			if req.Method == "POST" {
				if e := checkedKeys(b, "turn_id", "round_id"); e != nil {
					return 0, nil, e
				}
				want, provided := b["turn_id"]
				if !provided {
					want, provided = b["round_id"]
				}
				a := v.runs[sid]
				aborted := a != nil && r.Active == a.id && (!provided || want == nil || s(want) == a.id)
				if aborted {
					a.stop()
				}
				return 200, M{"ok": true, "session_id": sid, "aborted": aborted}, nil
			}
		case "steer":
			if req.Method == "POST" {
				a := v.runs[sid]
				if a != nil && a.id == b["turn_id"] && a.runner.Steer(s(b["content"])) {
					return 202, M{"ok": true, "session_id": sid, "turn_id": a.id}, nil
				}
				return 0, nil, bad(409, "当前回合无法接收指令")
			}
		case "accept":
			if req.Method == "POST" {
				out, e := accept(v, r, b)
				return 200, out, e
			}
		case "context":
			if req.Method == "GET" {
				return 200, M{"session_id": sid, "source": "unavailable", "members": []any{}}, nil
			}
		}
	}
	if len(p) == 6 && p[3] == "asks" && p[5] == "answer" && req.Method == "POST" {
		if e := checkedKeys(b, "text"); e != nil {
			return 0, nil, e
		}
		t := strings.TrimSpace(s(b["text"]))
		if t == "" || len(t) > 16000 {
			return 0, nil, bad(400, "回答为空或过长")
		}
		a := v.runs[sid]
		if a == nil || a.ask[p[4]] == nil || a.ask[p[4]].closed {
			return 0, nil, bad(409, "提问已失效")
		}
		q := a.ask[p[4]]
		q.closed = true
		delete(a.ask, p[4])
		q.answer <- t
		return 200, M{"ok": true, "session_id": sid, "ask": M{"id": q.id, "question": q.text, "options": q.opts, "created_at": q.created, "answer": t}}, nil
	}
	if len(p) == 5 && p[3] == "files" && req.Method == "GET" {
		if im, ok := findImage(r, p[4]); ok {
			m := im.public()
			m["binary"] = true
			m["size"] = im.Bytes
			m["session_id"] = sid
			return 200, m, nil
		}
		if f, ok := findInput(r, p[4]); ok {
			return 200, inputPreview(sid, f), nil
		}
		for _, f := range r.Files {
			if f.ID == p[4] {
				t, tr, bin := preview(f.Name, []byte(f.Content))
				return 200, M{"ok": true, "session_id": sid, "file_id": f.ID, "content": t, "path": f.Name, "binary": bin, "truncated": tr}, nil
			}
		}
		return 0, nil, bad(404, "file not found")
	}
	return 0, nil, bad(501, "此操作不在已验证的迁移试用范围内")
}
func seq(v any) int {
	switch n := v.(type) {
	case int:
		return n
	case float64:
		return int(n)
	}
	return 0
}

// WaitIdle is for controlled acceptance and never implicitly starts a turn.
func (v *Server) WaitIdle(ctx context.Context, sid string) error {
	v.mu.Lock()
	a := v.runs[sid]
	v.mu.Unlock()
	if a == nil {
		return nil
	}
	select {
	case <-a.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
