package app

import "strings"

// ActiveTaskCounts reports how many sessions are currently running/queued and
// how many approvals are pending across the shell. Used by exit protection
// (MYGO_NEXT_PROMPT §2.E) without touching any UI widgets.
func (c *Controller) ActiveTaskCounts() (running, pendingApprovals int) {
	c.mu.Lock()
	defer c.mu.Unlock()

	seen := map[string]bool{}
	for _, s := range c.snap.Sessions {
		st := strings.ToLower(strings.TrimSpace(s.State))
		if s.Busy || st == "running" || st == "queued" {
			seen[s.SessionID] = true
		}
	}
	for sid, turnID := range c.snap.ActiveTurns {
		if sid != "" && turnID != "" {
			seen[sid] = true
		}
	}
	for sid, sess := range c.sessions {
		if sess == nil {
			continue
		}
		st := strings.ToLower(strings.TrimSpace(sess.State))
		if sess.Busy || st == "running" || st == "queued" {
			seen[sid] = true
		}
	}
	return len(seen), len(c.snap.PendingApprovals)
}

// HasActiveTasks reports whether exiting right now would interrupt a running
// session or pending approval.
func (c *Controller) HasActiveTasks() bool {
	running, pending := c.ActiveTaskCounts()
	return running > 0 || pending > 0
}

// ShouldConfirmExit decides whether an exit attempt should proceed.
//   - When no task is active (hasActive == false), exit proceeds directly
//     without invoking confirm.
//   - When a task is running or awaiting approval, confirm is called and exit
//     proceeds only if the user explicitly confirms.
func ShouldConfirmExit(hasActive bool, confirm func() bool) bool {
	if !hasActive {
		return true
	}
	if confirm == nil {
		return false
	}
	return confirm()
}
