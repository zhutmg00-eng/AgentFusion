package app

import (
	"time"

	"agentfusion/native/internal/client"
	"agentfusion/native/internal/views"
)

// viewSwarm 把服务端的看板读模型投影成界面快照（docs/SWARM.md）。
func viewSwarm(sw *client.Swarm, now time.Time) *views.SwarmView {
	if sw == nil || sw.ID == "" {
		return nil
	}
	out := &views.SwarmView{
		ID: sw.ID, Title: sw.Title, Objective: sw.Objective,
		Status: views.SwarmStatus(sw.Status), PostCount: sw.PostCount,
		Summary: deref(sw.Summary), StopReason: deref(sw.StopReason),
		Isolated: sw.Isolation == "worktree",
		Drafts:   sw.Isolation == "drafts",
	}
	if l := sw.Landing; l != nil {
		out.Landing = &views.SwarmLanding{
			OK: l.OK, Stopped: l.Stopped, Files: len(l.Files), Added: l.Added, Removed: l.Removed, PatchPath: deref(l.PatchPath),
			Drafts: l.Mode == "drafts", Restorable: l.Restorable, Restored: l.Restored,
		}
	}
	for _, m := range sw.Members {
		out.Members = append(out.Members, views.SwarmMember{
			Name: m.Name, Role: m.Role, State: m.State, Brief: m.Brief, Model: deref(m.Model),
			Owns: append([]string(nil), m.Owns...), Activity: deref(m.Activity), Turns: m.Turns, LastSeq: m.LastSeq,
			Workdir: deref(m.Workdir), Merges: m.Merges, DraftsDir: deref(m.Drafts),
		})
	}
	for _, p := range sw.Posts {
		post := views.SwarmPost{
			Seq: p.Seq, From: p.From, Kind: p.Kind, Body: p.Body,
			Mentions: append([]string(nil), p.Mentions...), Verdict: deref(p.Verdict), Time: timeLabel(p.CreatedAt, now),
		}
		if p.ReplyTo != nil {
			post.ReplyTo = *p.ReplyTo
		}
		out.Posts = append(out.Posts, post)
	}
	return out
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// actionRestoreSwarm 还原最近一次（分稿模式）swarm 改动过的项目文件；看板随服务端的
// swarm_updated 事件刷新。
func (c *Controller) actionRestoreSwarm() {
	c.mu.Lock()
	api, sel := c.api, c.selected
	c.mu.Unlock()
	if api == nil || sel == "" {
		return
	}
	go func() {
		ctx, cancel := c.reqCtx()
		defer cancel()
		if err := api.RestoreSwarm(ctx, sel); err != nil {
			msg := friendlyError(err)
			c.postToMain(func() { c.model.SessionError.Set(msg) })
		}
	}()
}
