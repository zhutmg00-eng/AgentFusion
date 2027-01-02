package sessionflow

import (
	"context"
	"errors"
	"fmt"
	"path"
	"path/filepath"
	"strings"
	"sync"

	"agentfusion/native/internal/kernel/execution"
	"agentfusion/native/internal/kernel/orchestration"
	"agentfusion/native/internal/kernel/swarmfs"
)

// swarmLive is the in-memory side of a board's file isolation. The board
// persists JSON copies (Worktree / DraftsState); records are cloned through
// JSON, so the live objects are kept here and copied back before each save.
type swarmLive struct {
	mu sync.Mutex
	wt *swarmfs.Worktree
	dr *swarmfs.Drafts
	// effects reserved by writable members (child session, step, call).
	reserved map[string]bool
}

func (v *Server) swarmRoot(id string) string { return filepath.Join(v.workspace, "swarm", id) }

// liveFor returns the live isolation for b, rebuilding it from the board's
// persisted state or preparing it on first use. Call with v.mu held; the
// board is updated in place (the caller saves it).
func (v *Server) liveFor(b *nativeBoard, work string) *swarmLive {
	if v.live == nil {
		v.live = map[string]*swarmLive{}
	}
	if l := v.live[b.ID]; l != nil {
		return l
	}
	l := &swarmLive{wt: b.Worktree.Clone(), reserved: map[string]bool{}}
	if b.DraftsState != nil {
		l.dr = swarmfs.LoadDrafts(b.DraftsState.Root, b.DraftsState)
	}
	if l.wt == nil && l.dr == nil && work != "" && b.Status == "running" {
		root := v.swarmRoot(b.ID)
		if wt := swarmfs.Detect(work, root); wt != nil {
			if e := wt.Prepare(); e == nil {
				l.wt = wt
			} else {
				wt.Dispose()
				b.post("system", "system", "没能创建工作副本（"+firstLine(e.Error())+"），改用分稿模式。", "", 0)
			}
		}
		if l.wt == nil {
			l.dr = swarmfs.NewDrafts(work, root, b.ID)
		}
	}
	switch {
	case l.wt != nil:
		b.Isolation = "worktree"
	case l.dr != nil:
		b.Isolation = "drafts"
	}
	l.snapshotInto(b)
	v.live[b.ID] = l
	return l
}

// snapshotInto copies the live state onto the board for saving. Call with l.mu
// held, or before any member runs.
func (l *swarmLive) snapshotInto(b *nativeBoard) {
	b.Worktree = l.wt.Clone()
	b.DraftsState = nil
	if l.dr != nil {
		b.DraftsState = l.dr.Snapshot()
	}
}

func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}

func stringsOf(x any) []string {
	out := []string{}
	switch t := x.(type) {
	case []string:
		return append(out, t...)
	case []any:
		for _, v := range t {
			if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
				out = append(out, strings.TrimSpace(s))
			}
		}
	}
	return out
}

func (b *nativeBoard) scopes() []swarmfs.Scope {
	out := make([]swarmfs.Scope, 0, len(b.Members))
	for _, m := range b.Members {
		out = append(out, swarmfs.Scope{Name: s(m["name"]), Role: s(m["role"]), Owns: stringsOf(m["owns"]), Avoid: stringsOf(m["avoid"]), Active: m["state"] == "active", Gone: m["state"] == "killed"})
	}
	return out
}

// closeFS lands (finished) or keeps (stopped / failed) the board's changes,
// records the landing and posts what happened. Call with v.mu held.
func (v *Server) closeFS(b *nativeBoard, finished bool) {
	if b == nil || (b.Isolation != "worktree" && b.Isolation != "drafts") || b.Landing != nil {
		return
	}
	l := v.liveFor(b, "")
	l.mu.Lock()
	defer l.mu.Unlock()
	var landing *swarmfs.Landing
	switch {
	case l.wt != nil && finished:
		x := l.wt.Land()
		landing = &x
		if x.OK && len(x.Files) > 0 {
			b.post("system", "system", "集成后的改动已应用到项目目录（"+x.Stat.String()+"）。", "", 0)
		} else if !x.OK {
			msg := "改动没能自动应用到项目目录（项目在 swarm 期间被改过）"
			if x.PatchPath != "" {
				msg += "，补丁保存在 " + x.PatchPath
			}
			b.post("system", "system", msg+"。", "", 0)
		}
		l.wt.Dispose()
	case l.wt != nil:
		landing = l.wt.Keep()
		if landing != nil {
			b.post("system", "system", "已停止：项目目录没有被改动；集成副本里的改动（"+landing.Stat.String()+"）保存为补丁 "+landing.PatchPath+"。", "", 0)
		}
		l.wt.Dispose()
	case l.dr != nil:
		x := l.dr.Finish(!finished)
		landing = &x
		if n := len(x.Files); n > 0 {
			b.post("system", "system", fmt.Sprintf("项目里有 %d 个文件被改动（%s），原文件都已备份，可以在看板上一键还原。", n, strings.Join(head(x.Files, 6), "、")), "", 0)
		}
	}
	b.Landing = landing
	l.snapshotInto(b)
	delete(v.live, b.ID)
	v.clearSwarmBoardActivity(b.ID)
}

func head(xs []string, n int) []string {
	if len(xs) > n {
		return append(append([]string{}, xs[:n]...), "…")
	}
	return xs
}

// restoreSwarm puts back the files the session's finished drafts-mode swarm changed.
func (v *Server) restoreSwarm(sid string) (M, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.quiesce(sid)
	r, ok := v.records[sid]
	if !ok {
		return nil, bad(404, "会话不存在")
	}
	b := r.Board
	switch {
	case b == nil:
		return nil, bad(409, "这个会话没有 swarm")
	case b.Status == "running":
		return nil, bad(409, "swarm 还在进行，结束后才能还原")
	case b.DraftsState == nil || b.Landing == nil || b.Landing.Mode != "drafts":
		return nil, bad(409, "只有分稿模式的 swarm 可以还原")
	}
	r = clone(r)
	b = r.Board
	res := b.DraftsState.Restore()
	if !res.Already {
		b.Landing.Restored = len(res.Failed) == 0
		b.Landing.Restorable = !b.Landing.Restored
		msg := fmt.Sprintf("已还原 swarm 改动过的文件：恢复 %d 个，删除新建的 %d 个。", res.Restored, res.Removed)
		if len(res.Failed) > 0 {
			msg += "没能还原：" + strings.Join(head(res.Failed, 6), "、") + "。"
		}
		b.post("system", "system", msg, "", 0)
		if e := v.save(r); e != nil {
			return nil, e
		}
		v.notify(sid, "swarm_updated", M{"session_id": sid}, true)
	}
	return M{"ok": true, "session_id": sid, "restored": res.Restored, "removed": res.Removed, "failed": res.Failed, "already": res.Already}, nil
}

/* ---------------------------------------------------------------- effects */

// childEffects lets one writable swarm member write; it travels in the
// context of that member's child run only. Children without it stay read-only.
type childEffects struct {
	authorize func(context.Context) bool
	reserve   func(key string) error
	approve   func(context.Context, execution.Request) (bool, error)
	guard     func(execution.Request) error
	before    func(execution.Request) error
}

type effectsKey struct{}

func withEffects(ctx context.Context, fx *childEffects) context.Context {
	return context.WithValue(ctx, effectsKey{}, fx)
}

func effectsOf(ctx context.Context) *childEffects {
	fx, _ := ctx.Value(effectsKey{}).(*childEffects)
	return fx
}

// bindWriters wires the writable-member hooks into the child worker.
func bindWriters(w *orchestration.NativeWorker) {
	w.Authorize = func(ctx context.Context, _ orchestration.Child, _ execution.Request) bool {
		fx := effectsOf(ctx)
		return fx != nil && fx.authorize(ctx)
	}
	w.ReserveEffect = func(ctx context.Context, c orchestration.Child, q execution.Request) error {
		fx := effectsOf(ctx)
		if fx == nil {
			return errors.New("side effect not authorized")
		}
		return fx.reserve(fmt.Sprintf("%s:%d:%s", c.SessionID, q.Step, q.CallID))
	}
	w.Approve = func(ctx context.Context, _ orchestration.Child, q execution.Request) (execution.Decision, error) {
		d := execution.Decision{SessionID: q.SessionID, CallID: q.CallID, Nonce: q.Nonce}
		fx := effectsOf(ctx)
		if fx == nil || fx.approve == nil {
			return d, errors.New("no approval channel")
		}
		ok, e := fx.approve(ctx, q)
		d.Allow = ok && e == nil
		return d, e
	}
	w.Guard = func(ctx context.Context, _ orchestration.Child, q execution.Request) error {
		if fx := effectsOf(ctx); fx != nil && fx.guard != nil {
			return fx.guard(q)
		}
		return nil
	}
	w.BeforeWrite = func(ctx context.Context, _ orchestration.Child, q execution.Request) error {
		if fx := effectsOf(ctx); fx != nil && fx.before != nil {
			return fx.before(q)
		}
		return nil
	}
}

const writerLane = "swarm-writer"

// runMember runs one swarm member as a child task rooted at root. A writable
// member gets file tools and the effects in ctx; everyone else is read-only.
func (c *childService) runMember(ctx context.Context, project, sid, tid, root, lane string, fx *childEffects, call M) M {
	if call["name"] != "subagent" || s(call["id"]) == "" {
		return toolResult(call, "invalid subagent identity", true)
	}
	p := orchestration.Parent{ProjectID: project, SessionID: sid, TurnID: tid, Root: root, Model: c.selected(), Allowed: []string{"subagent", "read", "read_document", "ls", "grep", "find"}, ReadOnly: true, MaxSteps: 256, Step: execution.StepOf(ctx)}
	if fx != nil {
		ctx = withEffects(ctx, fx)
		p.Allowed = []string{"subagent", "read", "read_document", "ls", "grep", "find", "write", "edit"}
		p.ReadOnly = false
		lane = writerLane
	}
	args := o(call["args"])
	args["agent"] = lane
	out, e := c.manager.Run(ctx, p, s(call["id"]), args)
	if e != nil {
		return toolResult(call, e.Error(), true)
	}
	res := out.ToolResult()
	res["toolCallId"], res["toolName"] = call["id"], call["name"]
	return res
}

// memberPlace decides where a member works and what it may write. It returns
// the child's root, the write effects (nil = read-only) and a note for its brief.
func (v *Server) memberPlace(ctx context.Context, sid, tid string, l *swarmLive, member, role, work string) (string, *childEffects, string, error) {
	switch {
	case l.wt != nil && role == "worker":
		l.mu.Lock()
		dir, e := l.wt.AddMember(member)
		l.mu.Unlock()
		if e != nil {
			return "", nil, "", e
		}
		return dir, v.effects(sid, tid, l, member, nil), "你在自己的 git 工作副本里工作（" + dir + "），改动不会影响别人；交回结果后系统会自动合入集成副本。只改与你的任务相关的文件。", nil
	case l.wt != nil && role == "verifier":
		return l.wt.IntegrationCwd(), nil, "你在集成副本里复核（" + l.wt.IntegrationCwd() + "），这里是所有已合入成员改动的合并结果。只读。", nil
	case l.dr != nil && role == "worker":
		drafts := l.dr.MemberDir(member)
		return work, v.effects(sid, tid, l, member, l.dr), "分稿模式：你只能写自己负责的文件；别人负责的文件会被拦下。草稿、中间稿和给别人的材料写进你的草稿区 " + drafts + "（其他成员可以读）。项目文件第一次被改前会自动备份。", nil
	}
	return work, nil, "", nil
}

// effects builds the write hooks of one writable member.
func (v *Server) effects(sid, tid string, l *swarmLive, member string, dr *swarmfs.Drafts) *childEffects {
	active := func() (record, bool) {
		v.mu.Lock()
		defer v.mu.Unlock()
		r := v.records[sid]
		ok := !v.closing && r.Active == tid && r.Board != nil && r.Board.Status == "running"
		if ok {
			m := r.Board.member(member)
			ok = m != nil && m["state"] == "active"
		}
		return r, ok
	}
	fx := &childEffects{
		authorize: func(ctx context.Context) bool {
			_, ok := active()
			return ok && ctx.Err() == nil
		},
		reserve: func(key string) error {
			l.mu.Lock()
			defer l.mu.Unlock()
			if l.reserved[key] {
				return errors.New("side effect already reserved")
			}
			l.reserved[key] = true
			return nil
		},
	}
	if v.desktop != nil && v.approvals != nil {
		fx.approve = func(ctx context.Context, q execution.Request) (bool, error) {
			preview := M{"member": member}
			for k, x := range q.Args {
				if text, ok := x.(string); ok && len(text) > 1024 {
					x = strings.ToValidUTF8(text[:1024], "") + "…"
					preview["bytes"] = len(text)
				}
				preview[k] = x
			}
			v.mu.Lock()
			task := ""
			if r := v.records[sid]; r.Board != nil {
				if m := r.Board.member(member); m != nil {
					task = s(m["brief"])
				}
			}
			v.mu.Unlock()
			return v.approve(ctx, approvalAsk{sid: sid, tid: tid, call: fmt.Sprintf("swarm:%s:%d:%s", member, q.Step, q.CallID), name: q.Name, preview: preview, inside: true, actor: "swarm 成员 @" + member, task: task})
		}
	} else {
		fx.approve = func(context.Context, execution.Request) (bool, error) { return true, nil }
	}
	if dr != nil {
		fx.guard = func(q execution.Request) error {
			r, ok := active()
			if !ok {
				return &execution.Refusal{Reason: "协作已停止。"}
			}
			scopes := r.Board.scopes()
			var me swarmfs.Scope
			for _, sc := range scopes {
				if sc.Name == member {
					me = sc
				}
			}
			p, _ := q.Args["path"].(string)
			return dr.Check(me, scopes, p)
		}
		fx.before = func(q execution.Request) error {
			p, _ := q.Args["path"].(string)
			return dr.Backup(p)
		}
	}
	return fx
}

// memberWhere is what the board shows about where a member works.
func memberWhere(l *swarmLive, member, role, root, work string) M {
	switch {
	case l.wt != nil && root != work:
		return M{"workdir": root}
	case l.dr != nil && role == "worker":
		return M{"drafts": path.Join(swarmfs.DraftsFolder, l.dr.ID, member)}
	}
	return nil
}
