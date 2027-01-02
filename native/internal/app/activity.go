package app

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"agentfusion/native/internal/views"
)

type sessionActivity struct {
	SessionID   string
	TurnID      string
	Phase       string
	Step        int
	MaxSteps    int
	Tool        string
	Target      string
	Bytes       int
	Chars       int
	Attempt     int
	MaxAttempts int
	TurnStart   time.Time
	PhaseStart  time.Time
	LastUpdate  time.Time
}

type activityPayload struct {
	TurnID      string `json:"turn_id"`
	Phase       string `json:"phase"`
	Step        int    `json:"step"`
	MaxSteps    int    `json:"max_steps"`
	Tool        string `json:"tool"`
	Target      string `json:"target"`
	Bytes       int    `json:"bytes"`
	Chars       int    `json:"chars"`
	Attempt     int    `json:"attempt"`
	MaxAttempts int    `json:"max_attempts"`
}

func activitySessionID(topic string) (string, bool) {
	rest, ok := strings.CutPrefix(topic, "session.")
	id, act := strings.CutSuffix(rest, ".activity")
	return id, ok && act && id != ""
}

func (a *sessionActivity) view(now time.Time) views.LiveActivity {
	if a == nil || a.Phase == "" {
		return views.LiveActivity{}
	}
	sec := func(since time.Time) int {
		if since.IsZero() {
			return 0
		}
		d := int(now.Sub(since) / time.Second)
		if d < 0 {
			return 0
		}
		return d
	}
	return views.LiveActivity{
		SessionID:   a.SessionID,
		TurnID:      a.TurnID,
		Phase:       a.Phase,
		Step:        a.Step,
		MaxSteps:    a.MaxSteps,
		Tool:        a.Tool,
		Target:      a.Target,
		Bytes:       a.Bytes,
		Chars:       a.Chars,
		Attempt:     a.Attempt,
		MaxAttempts: a.MaxAttempts,
		PhaseSec:    sec(a.PhaseStart),
		TurnSec:     sec(a.TurnStart),
		IdleSec:     sec(a.LastUpdate),
	}
}

func (c *Controller) applyActivityLocked(sid string, raw json.RawMessage) (views.LiveActivity, bool) {
	var p activityPayload
	if json.Unmarshal(raw, &p) != nil || p.Phase == "" {
		return views.LiveActivity{}, false
	}
	if c.snap.TurnEnded(sid, p.TurnID) {
		return views.LiveActivity{}, false
	}
	if c.activities == nil {
		c.activities = map[string]*sessionActivity{}
	}
	now := time.Now()
	cur := c.activities[sid]
	if cur == nil || (p.TurnID != "" && cur.TurnID != p.TurnID) {
		cur = &sessionActivity{
			SessionID:  sid,
			TurnID:     p.TurnID,
			TurnStart:  now,
			PhaseStart: now,
		}
		c.activities[sid] = cur
	}
	phaseChanged := cur.Phase != p.Phase || (p.Step > 0 && cur.Step != p.Step) || (p.Tool != "" && cur.Tool != p.Tool)
	cur.Phase = p.Phase
	if p.Step > 0 {
		cur.Step = p.Step
	}
	if p.MaxSteps > 0 {
		cur.MaxSteps = p.MaxSteps
	}
	switch p.Phase {
	case "tool_generating", "tool_running", "approval_review":
		cur.Tool = p.Tool
		if p.Target != "" {
			cur.Target = p.Target
		} else if phaseChanged {
			cur.Target = ""
		}
		cur.Bytes = p.Bytes
		cur.Chars = 0
	case "thinking", "replying":
		cur.Tool = ""
		cur.Target = ""
		cur.Bytes = 0
		cur.Chars = p.Chars
	case "retrying":
		cur.Attempt = p.Attempt
		cur.MaxAttempts = p.MaxAttempts
	default:
		cur.Tool = ""
		cur.Target = ""
		cur.Bytes = 0
		cur.Chars = 0
	}
	if phaseChanged {
		cur.PhaseStart = now
	}
	cur.LastUpdate = now
	c.ensureActivityClockLocked()
	if sid != c.selected {
		return views.LiveActivity{}, false
	}
	return cur.view(now), true
}

func (c *Controller) touchActivityLocked(sid string) {
	if a := c.activities[sid]; a != nil {
		a.LastUpdate = time.Now()
	}
}

func (c *Controller) clearActivityLocked(sid string) (views.LiveActivity, bool) {
	if c.activities == nil {
		return views.LiveActivity{}, false
	}
	if _, ok := c.activities[sid]; !ok {
		return views.LiveActivity{}, false
	}
	delete(c.activities, sid)
	if len(c.activities) == 0 && c.activityClockStop != nil {
		c.activityClockStop()
		c.activityClockStop = nil
	}
	if sid != c.selected {
		return views.LiveActivity{}, false
	}
	return views.LiveActivity{}, true
}

func (c *Controller) currentActivityLocked(sid string) views.LiveActivity {
	if sid == "" || c.activities == nil {
		return views.LiveActivity{}
	}
	return c.activities[sid].view(time.Now())
}

// ensureActivityClockLocked runs a single 1-second ticker only while at least
// one session has active turn telemetry in a live (Started) controller.
func (c *Controller) ensureActivityClockLocked() {
	if c.dead || c.runCtx == nil || c.activityClockStop != nil || len(c.activities) == 0 {
		return
	}
	ctx, cancel := context.WithCancel(c.runCtx)
	c.activityClockStop = cancel
	go func() {
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case now := <-ticker.C:
				c.mu.Lock()
				if c.dead || len(c.activities) == 0 {
					stop := c.activityClockStop
					c.activityClockStop = nil
					c.mu.Unlock()
					if stop != nil {
						stop()
					}
					return
				}
				sid := c.selected
				a := c.activities[sid]
				view := a.view(now)
				c.mu.Unlock()
				if view.Phase != "" {
					c.postToMain(func() {
						if c.model.Selected.Peek() == sid {
							c.model.SetLiveActivity(view)
						}
					})
				}
			}
		}
	}()
}
