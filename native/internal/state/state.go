// Package state is pure state and merge logic for the native shell. It does no
// I/O, imports neither host nor client and knows nothing about the UI: callers
// hand it immutable data and get a new immutable Snapshot back.
//
// The semantics follow docs/MYGO_DESKTOP.md §4 ("一条流，两个层次"):
// persistent events advance a global cursor and are deduplicated by their id,
// ephemeral turn events are merged per session_id + turn_id + run_id, a
// text_segment seals the live text buffer, tool calls pair by toolCallId, the
// final persisted message replaces the live placeholder, and late deltas for a
// finished turn are ignored.
package state

import (
	"encoding/json"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// SessionSummary is the session list row.
type SessionSummary struct {
	SessionID    string  `json:"session_id"`
	ID           string  `json:"id"`
	Title        string  `json:"title"`
	State        string  `json:"state"`
	ActiveTurnID string  `json:"active"`
	Busy         bool    `json:"busy"`
	ProjectID    *string `json:"project_id"`
	UpdatedAt    string  `json:"updated_at"`
	LastPreview  string  `json:"last_preview"`
	MessageCount int     `json:"message_count"`
}

// TimelineItem is one block of a message or of a live turn.
type TimelineItem struct {
	// Display metadata from existing subagent events. Never persisted.
	Mode, Activity, Result, Model, Status string `json:"-"`

	Type        string `json:"type"` // text | tool | subagent
	Text        string `json:"text"`
	ToolCallID  string `json:"tool_call_id"`
	RunID       string `json:"run_id"`
	Name        string `json:"name"`
	ArgsPreview string `json:"args_preview"`
	OK          *bool  `json:"ok"`
	MS          int    `json:"ms"`
	Done        bool   `json:"done"`
}

// Message is one persisted timeline message. Live is true for the placeholder
// that a final persisted message replaces.
type Message struct {
	Seq      int             `json:"seq"`
	Speaker  string          `json:"speaker"`
	Kind     string          `json:"kind"`
	Content  string          `json:"content"`
	TS       string          `json:"ts"`
	TurnID   string          `json:"turn_id"`
	Live     bool            `json:"live"`
	Timeline []TimelineItem  `json:"timeline"`
	Meta     json.RawMessage `json:"-"`
}

// StreamKey separates live content per session, turn and run.
type StreamKey struct {
	SessionID string
	TurnID    string
	RunID     string
}

// LiveTurn is the in-flight content of one stream key.
type LiveTurn struct {
	Key               StreamKey
	Text              string // open text buffer (deltas since the last seal)
	Thinking          string // open thinking buffer for the current step
	ThinkingStartedAt int64  // UnixMilli when the open thinking buffer began
	ThinkingSeq       int    // increments each time a thinking segment seals
	Sealed            []string
	Timeline          []TimelineItem
	Generation        uint64
}

// Approval is one pending approval.
type Approval struct {
	ID        string `json:"id"`
	Tool      string `json:"tool"`
	SessionID string `json:"session_id"`
	Status    string `json:"status"`
	Reason    string `json:"reason"`
}

// Snapshot is the immutable shell state. Every Apply* method returns a new
// Snapshot; the receiver is never modified and its slices are never shared with
// the result.
type Snapshot struct {
	Sessions         []SessionSummary
	CurrentSessionID string
	Messages         []Message
	Live             []LiveTurn
	PendingApprovals []Approval
	// ActiveTurns maps session id -> running turn id.
	ActiveTurns map[string]string
	// EndedTurns holds "session\x00turn" keys of finished turns; late ephemeral
	// deltas for those turns are dropped. Only the most recent
	// maxEndedTurnsPerSession finished turns per session are kept.
	EndedTurns map[string]bool
	// endedOrder tracks the per-session end order of EndedTurns so the oldest
	// entries can be evicted once a session passes the window.
	endedOrder map[string][]string
	// Mark counts applied persistent events for the current session. A snapshot
	// fetch that started before a newer event is discarded (see LoadToken).
	Mark uint64
	// NoCurrentProject mirrors active_project_id from GET /api/sessions.
	NoCurrentProject string
}

// Event is one SSE frame payload as delivered by the client.
type Event struct {
	// ID is the frame's explicit id ("" for ephemeral frames).
	ID      string
	Topic   string
	Sender  string
	Payload json.RawMessage
}

// Dedupe remembers which persistent event ids have already been applied.
// It is a cursor, not part of the immutable snapshot.
type Dedupe struct {
	mu      sync.Mutex
	max     int
	order   []string
	seen    map[string]struct{}
	lastNum uint64
	hasNum  bool
}

// NewDedupe returns a deduplicator that keeps at most max non-numeric ids.
func NewDedupe(max int) *Dedupe {
	if max <= 0 {
		max = 2048
	}
	return &Dedupe{max: max, seen: make(map[string]struct{})}
}

// Accept reports whether id should be applied. Persistent SSE ids are sequence
// numbers, so a numeric high-water mark drops both exact replays and anything
// the stream already passed; other ids fall back to a bounded window.
func (d *Dedupe) Accept(id string) bool {
	if d == nil || id == "" {
		return true
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if n, err := strconv.ParseUint(id, 10, 64); err == nil {
		if d.hasNum && n <= d.lastNum {
			return false
		}
		d.lastNum = n
		d.hasNum = true
		return true
	}
	if _, dup := d.seen[id]; dup {
		return false
	}
	d.seen[id] = struct{}{}
	d.order = append(d.order, id)
	for len(d.order) > d.max {
		delete(d.seen, d.order[0])
		d.order = d.order[1:]
	}
	return true
}

// Generation hands out request epochs; a response fetched with an older epoch
// is stale and must be dropped.
type Generation struct {
	n uint64
}

// Next starts a new request epoch.
func (g *Generation) Next() uint64 {
	g.n++
	return g.n
}

// Current returns the latest epoch.
func (g *Generation) Current() uint64 { return g.n }

// Stale reports whether gen belongs to a superseded epoch.
func (g *Generation) Stale(gen uint64) bool { return gen < g.n }

// LoadToken captures everything needed to decide whether a session snapshot
// response is still usable.
type LoadToken struct {
	Gen  uint64
	Mark uint64
}

// LoadToken starts a snapshot load and records the epoch and event mark.
func (s Snapshot) LoadToken(g *Generation) LoadToken {
	var gen uint64
	if g != nil {
		gen = g.Next()
	}
	return LoadToken{Gen: gen, Mark: s.Mark}
}

// SessionSnapshot is a fetched GET /api/sessions/:id projection.
type SessionSnapshot struct {
	SessionID string
	Summary   SessionSummary
	Messages  []Message
}

// ApplyCurrentSnapshot installs a fetched session snapshot. It returns
// (snapshot, true) on success, or (s, false) when the response is stale: either
// the epoch moved on or a persistent event arrived for the current session
// while the request was in flight (the caller must refetch).
func (s Snapshot) ApplyCurrentSnapshot(sess SessionSnapshot, tok LoadToken, g *Generation) (Snapshot, bool) {
	if g != nil && g.Stale(tok.Gen) {
		return s, false
	}
	if s.Mark != tok.Mark {
		return s, false
	}
	next := s.clone()
	next.Sessions = upsertSession(next.Sessions, sess.Summary)
	next.CurrentSessionID = sess.SessionID
	next.Messages = cloneMessages(sess.Messages)
	// A busy snapshot only contains persisted messages. A refresh (including
	// one triggered by another session) cannot recover the in-flight text.
	next.Live = filterLive(next.Live, func(k StreamKey) bool {
		return k.SessionID != sess.SessionID || (sess.Summary.Busy &&
			(sess.Summary.ActiveTurnID == "" || k.TurnID == sess.Summary.ActiveTurnID))
	})
	return next, true
}

// ApplySessions installs a session list refresh (GET /api/sessions).
func (s Snapshot) ApplySessions(list []SessionSummary, activeProjectID string) Snapshot {
	next := s.clone()
	sessions := make([]SessionSummary, 0, len(list))
	sessions = append(sessions, list...)
	sort.SliceStable(sessions, func(i, j int) bool { return sessions[i].UpdatedAt > sessions[j].UpdatedAt })
	next.Sessions = sessions
	next.NoCurrentProject = activeProjectID
	return next
}

// ApplyApprovals installs a pending approval refresh (GET /api/approvals).
func (s Snapshot) ApplyApprovals(list []Approval) Snapshot {
	next := s.clone()
	next.PendingApprovals = append([]Approval(nil), list...)
	return next
}

// Apply merges one SSE frame. Persistent frames are deduplicated by ID when a
// Dedupe is supplied; ephemeral frames are merged into the live streams.
func (s Snapshot) Apply(ev Event, d *Dedupe) Snapshot {
	if ev.ID != "" && d != nil && !d.Accept(ev.ID) {
		return s
	}
	sessionID, kind, ok := splitSessionTopic(ev.Topic)
	if !ok {
		// harness.* and any unknown topic: not part of the minimal snapshot.
		return s
	}
	next := s
	if ev.ID != "" && sessionID == s.CurrentSessionID {
		next.Mark++
	}
	if kind == "turn_event" {
		next.Live, _ = s.MergeLive(sessionID, ev.Payload)
		return next
	}
	return applySessionEvent(next.clone(), sessionID, kind, ev.Payload)
}

// applySessionEvent owns the clone made by Apply.
func applySessionEvent(s Snapshot, sessionID, kind string, payload json.RawMessage) Snapshot {
	switch kind {
	case "message":
		var body struct {
			Message struct {
				Seq     int             `json:"seq"`
				Speaker string          `json:"speaker"`
				Kind    string          `json:"kind"`
				Content string          `json:"content"`
				TS      string          `json:"ts"`
				Meta    json.RawMessage `json:"meta"`
			} `json:"message"`
		}
		if json.Unmarshal(payload, &body) != nil {
			return s
		}
		msg := Message{
			Seq: body.Message.Seq, Speaker: body.Message.Speaker, Kind: body.Message.Kind,
			Content: body.Message.Content, TS: body.Message.TS, Meta: body.Message.Meta,
			TurnID: metaTurnID(body.Message.Meta),
		}
		return s.appendMessage(sessionID, msg)
	case "turn_started":
		var body struct {
			TurnID string `json:"turn_id"`
		}
		if json.Unmarshal(payload, &body) != nil || body.TurnID == "" {
			return s
		}
		next := s.withTurnMaps()
		next.ActiveTurns[sessionID] = body.TurnID
		delete(next.EndedTurns, turnKey(sessionID, body.TurnID))
		next.endedOrder[sessionID] = dropEndedTurn(next.endedOrder[sessionID], body.TurnID)
		return next
	case "turn_completed":
		var body struct {
			TurnID string `json:"turn_id"`
			State  string `json:"state"`
		}
		if json.Unmarshal(payload, &body) != nil {
			return s
		}
		next := s.withTurnMaps()
		if body.TurnID != "" {
			if next.ActiveTurns[sessionID] == body.TurnID {
				delete(next.ActiveTurns, sessionID)
			}
			next.Live = filterLive(next.Live, func(k StreamKey) bool {
				return !(k.SessionID == sessionID && k.TurnID == body.TurnID)
			})
			next = markTurnEnded(next, sessionID, body.TurnID)
		}
		if body.State != "" {
			next = updateSessionState(next, sessionID, body.State)
		}
		return next
	case "state_changed":
		var body struct {
			State  string `json:"state"`
			Error  string `json:"error"`
			TurnID string `json:"turn_id"`
		}
		if json.Unmarshal(payload, &body) != nil {
			return s
		}
		next := updateSessionState(s, sessionID, body.State)
		if isTerminalState(body.State) {
			next = next.withTurnMaps()
			if body.TurnID != "" {
				next = markTurnEnded(next, sessionID, body.TurnID)
			}
			if active := next.ActiveTurns[sessionID]; active != "" && (body.TurnID == "" || body.TurnID == active) {
				next.Live = filterLive(next.Live, func(k StreamKey) bool {
					return !(k.SessionID == sessionID && k.TurnID == active)
				})
				delete(next.ActiveTurns, sessionID)
			}
		}
		return next
	case "updated":
		var summary SessionSummary
		if json.Unmarshal(payload, &summary) != nil || (summary.SessionID == "" && summary.ID == "") {
			return s
		}
		if summary.SessionID == "" {
			summary.SessionID = summary.ID
		}
		next := s
		next.Sessions = upsertSession(next.Sessions, summary)
		// The session list is ordered by recent activity (docs/API.md).
		sort.SliceStable(next.Sessions, func(i, j int) bool {
			return next.Sessions[i].UpdatedAt > next.Sessions[j].UpdatedAt
		})
		return next
	case "deleted":
		next := s
		kept := make([]SessionSummary, 0, len(next.Sessions))
		for _, item := range next.Sessions {
			if item.SessionID != sessionID {
				kept = append(kept, item)
			}
		}
		next.Sessions = kept
		if next.CurrentSessionID == sessionID {
			next.CurrentSessionID = ""
			next.Messages = nil
		}
		next.Live = filterLive(next.Live, func(k StreamKey) bool { return k.SessionID != sessionID })
		delete(next.ActiveTurns, sessionID)
		for key := range next.EndedTurns {
			if strings.HasPrefix(key, sessionID+"\x00") {
				delete(next.EndedTurns, key)
			}
		}
		delete(next.endedOrder, sessionID)
		return next
	case "approval_requested":
		var body struct {
			ID     string `json:"id"`
			Tool   string `json:"tool"`
			Reason string `json:"reason"`
			Status string `json:"status"`
		}
		if json.Unmarshal(payload, &body) != nil || body.ID == "" {
			return s
		}
		next := s
		next.PendingApprovals = upsertApproval(next.PendingApprovals, Approval{
			ID: body.ID, Tool: body.Tool, SessionID: sessionID, Status: body.Status, Reason: body.Reason,
		})
		return next
	case "approval_resolved":
		var body struct {
			RequestID string `json:"requestId"`
			ID        string `json:"id"`
			Outcome   string `json:"outcome"`
		}
		if json.Unmarshal(payload, &body) != nil {
			return s
		}
		id := body.RequestID
		if id == "" {
			id = body.ID
		}
		if id == "" {
			return s
		}
		next := s
		kept := make([]Approval, 0, len(next.PendingApprovals))
		for _, item := range next.PendingApprovals {
			if item.ID != id {
				kept = append(kept, item)
			}
		}
		next.PendingApprovals = kept
		return next
	default:
		return s
	}
}

// ChildEvent is the public activity log. Use only display events, never raw provider frames.
type ChildEvent struct {
	Partial bool            `json:"partial"`
	Type    string          `json:"type"`
	Tool    string          `json:"tool"`
	Model   string          `json:"model"`
	Call    string          `json:"toolCallId"`
	Args    json.RawMessage `json:"args"`
	Error   json.RawMessage `json:"error"`
	Result  json.RawMessage `json:"result"`
	Text    string          `json:"text"`
	Note    string          `json:"note"`
	MS      int             `json:"ms"`
}

// TurnEventPayload is the ephemeral session.<id>.turn_event payload.
type TurnEventPayload struct {
	Offset   *int            `json:"offset"`
	Mode     string          `json:"mode"`
	Status   string          `json:"status"`
	Model    string          `json:"model"`
	Result   json.RawMessage `json:"result"`
	Event    ChildEvent      `json:"event"`
	Activity []ChildEvent    `json:"activity"`
	Context  struct {
		Input  int    `json:"total_prompt_tokens"`
		Output int    `json:"output_tokens"`
		Limit  int    `json:"context_window_tokens"`
		Model  string `json:"model"`
	} `json:"context"`

	Type        string          `json:"type"`
	Kind        string          `json:"kind"`
	TurnID      string          `json:"turn_id"`
	RunID       string          `json:"run_id"`
	Delta       string          `json:"delta"`
	Text        string          `json:"text"`
	Tool        string          `json:"tool"`
	ToolCallID  string          `json:"toolCallId"`
	ToolCallID2 string          `json:"tool_call_id"`
	Target      string          `json:"target"`
	Args        json.RawMessage `json:"args"`
	Error       any             `json:"error"`
	MS          int             `json:"ms"`
	Agent       string          `json:"agent"`
	Task        string          `json:"task"`
}

// MergeLive returns only the replacement live slice and the changed index
// (-1 for no change). Ephemeral frames never change history or the cursor.
// This avoids copying the entire session history for each incoming token.
func (s Snapshot) MergeLive(sessionID string, payload json.RawMessage) ([]LiveTurn, int) {
	var p TurnEventPayload
	if json.Unmarshal(payload, &p) != nil || p.Type == "" {
		return s.Live, -1
	}
	return s.MergeTurn(sessionID, p)
}

func (s Snapshot) TurnEnded(sessionID, turnID string) bool {
	return turnID != "" && s.EndedTurns[turnKey(sessionID, turnID)]
}

func (s Snapshot) MergeTurn(sessionID string, p TurnEventPayload) ([]LiveTurn, int) {
	if s.TurnEnded(sessionID, p.TurnID) {
		// Late delta for a finished turn: ignore.
		return s.Live, -1
	}
	switch p.Type {
	case "stream":
		if p.Delta == "" {
			return s.Live, -1
		}
	case "subagent_activity":
		if p.RunID == "" || p.Event.Tool == "" || p.Event.Type != "tool_start" {
			return s.Live, -1
		}
	case "steering", "steered", "text_segment", "tool_start", "tool_end", "subagent_started", "subagent_finished":
	default:
		return s.Live, -1
	}
	toolCallID := p.ToolCallID
	if toolCallID == "" {
		toolCallID = p.ToolCallID2
	}
	key := StreamKey{SessionID: sessionID, TurnID: p.TurnID, RunID: p.RunID}
	idx := len(s.Live)
	for i := range s.Live {
		if s.Live[i].Key == key {
			idx = i
			break
		}
	}
	// Text and thinking only change strings. Copy nested slices only for
	// structural events on this turn, leaving other timelines shared.
	next := make([]LiveTurn, max(len(s.Live), idx+1))
	copy(next, s.Live)
	live := &next[idx]
	live.Key = key
	if p.Type != "stream" {
		live.Timeline = append([]TimelineItem(nil), live.Timeline...)
		if p.Type == "text_segment" {
			live.Sealed = append([]string(nil), live.Sealed...)
		}
	}
	sealThinking := func() {
		txt := strings.TrimSpace(live.Thinking)
		if txt != "" {
			var ms int
			if live.ThinkingStartedAt > 0 {
				if d := time.Now().UnixMilli() - live.ThinkingStartedAt; d > 0 {
					ms = int(d)
				}
			}
			live.Timeline = append(live.Timeline, TimelineItem{
				Type: "thinking", Text: txt, MS: ms, Done: true,
			})
		}
		if live.Thinking != "" {
			live.Thinking = ""
			live.ThinkingStartedAt = 0
			live.ThinkingSeq++
		}
	}
	switch p.Type {
	case "stream":
		switch p.Kind {
		case "thinking":
			if live.Thinking == "" {
				live.ThinkingStartedAt = time.Now().UnixMilli()
			}
			live.Thinking += p.Delta
		default:
			live.Text += p.Delta
		}
	case "steering":
		live.Timeline = append(live.Timeline, TimelineItem{Type: "steering", Text: p.Text})
	case "steered":
		for i := range live.Timeline {
			item := &live.Timeline[i]
			if item.Type == "steering" && !item.Done && item.Text == p.Text {
				item.Done = true
				return next, idx
			}
		}
		live.Timeline = append(live.Timeline, TimelineItem{Type: "steering", Text: p.Text, Done: true})
	case "text_segment":
		// Seals the buffered text: the segment is authoritative, later deltas
		// start a new buffer.
		text := strings.TrimSpace(p.Text)
		if text != "" {
			live.Timeline = append(live.Timeline, TimelineItem{Type: "text", Text: text})
			live.Sealed = append(live.Sealed, text)
		}
		live.Text = ""
		if live.Thinking != "" {
			live.Thinking = ""
			live.ThinkingStartedAt = 0
			live.ThinkingSeq++
		}
	case "tool_start":
		sealThinking()
		preview := previewJSON(p.Args)
		if preview == "" && strings.TrimSpace(p.Target) != "" {
			preview = strings.TrimSpace(p.Target)
		}
		live.Timeline = append(live.Timeline, TimelineItem{
			Type: "tool", ToolCallID: toolCallID, Name: p.Tool,
			ArgsPreview: preview, Done: false,
		})
	case "tool_end":
		for i := len(live.Timeline) - 1; i >= 0; i-- {
			item := &live.Timeline[i]
			if item.Type != "tool" || item.ToolCallID != toolCallID || item.Done {
				continue
			}
			ok := isEmptyJSON(p.Error)
			item.OK = &ok
			item.MS = p.MS
			item.Done = true
			break
		}
	case "subagent_activity":
		for i := range live.Timeline {
			item := &live.Timeline[i]
			if item.Type == "subagent" && item.RunID == p.RunID && !item.Done {
				item.Activity = p.Event.Tool
				return next, idx
			}
		}
		return s.Live, -1
	case "subagent_started":
		for _, item := range live.Timeline {
			if p.RunID != "" && item.Type == "subagent" && item.RunID == p.RunID {
				return s.Live, -1
			}
		}
		sealThinking()
		live.Timeline = append(live.Timeline, TimelineItem{
			Type: "subagent", ToolCallID: toolCallID, RunID: p.RunID,
			Name: p.Agent, Text: p.Task, Mode: p.Mode, Done: false,
		})
	case "subagent_finished":
		for i := len(live.Timeline) - 1; i >= 0; i-- {
			item := &live.Timeline[i]
			if item.Type != "subagent" || item.Done {
				continue
			}
			if p.RunID != "" && item.RunID != p.RunID {
				continue
			}
			ok := isEmptyJSON(p.Error)
			item.OK = &ok
			item.Done = true
			item.Status, item.Model = p.Status, p.Model
			_ = json.Unmarshal(p.Result, &item.Result)
			if msg, ok := p.Error.(string); ok && msg != "" {
				item.Result = msg
			}
			item.MS = p.MS
			break
		}
	}
	return next, idx
}

// appendMessage stores a persisted message and removes the live placeholder it
// replaces, so the text is never appended twice.
func (s Snapshot) appendMessage(sessionID string, msg Message) Snapshot {
	next := s
	if sessionID != "" && msg.TurnID != "" {
		next.Live = filterLive(next.Live, func(k StreamKey) bool {
			return !(k.SessionID == sessionID && k.TurnID == msg.TurnID)
		})
	} else if sessionID != "" {
		if active := next.ActiveTurns[sessionID]; active != "" {
			next.Live = filterLive(next.Live, func(k StreamKey) bool {
				return !(k.SessionID == sessionID && k.TurnID == active)
			})
		}
	}
	// Sequence numbers are only unique within one session.
	if sessionID != s.CurrentSessionID {
		return next
	}
	// Replace an existing message with the same seq instead of duplicating it.
	for i := range next.Messages {
		if msg.Seq != 0 && next.Messages[i].Seq == msg.Seq {
			next.Messages[i] = msg
			return next
		}
	}
	next.Messages = append(next.Messages, msg)
	return next
}

// LiveFor returns the live turns of one session in insertion order.
func (s Snapshot) LiveFor(sessionID string) []LiveTurn {
	out := make([]LiveTurn, 0, len(s.Live))
	for _, live := range s.Live {
		if live.Key.SessionID == sessionID {
			out = append(out, live)
		}
	}
	return out
}

// PendingApprovalCount is the badge number in the shell.
func (s Snapshot) PendingApprovalCount() int { return len(s.PendingApprovals) }

func (s Snapshot) clone() Snapshot {
	next := s
	next.Sessions = append([]SessionSummary(nil), s.Sessions...)
	next.Messages = append([]Message(nil), s.Messages...)
	next.Live = cloneLive(s.Live)
	next.PendingApprovals = append([]Approval(nil), s.PendingApprovals...)
	next.ActiveTurns = copyMap(s.ActiveTurns)
	next.EndedTurns = copyBoolMap(s.EndedTurns)
	next.endedOrder = copyEndedOrder(s.endedOrder)
	return next
}

func (s Snapshot) withTurnMaps() Snapshot {
	next := s
	if next.ActiveTurns == nil {
		next.ActiveTurns = map[string]string{}
	}
	if next.EndedTurns == nil {
		next.EndedTurns = map[string]bool{}
	}
	if next.endedOrder == nil {
		next.endedOrder = map[string][]string{}
	}
	return next
}

// maxEndedTurnsPerSession bounds the finished-turn window per session: once a
// session ends more turns, the oldest entries are evicted and very late
// deltas for those turns are accepted again. Reviving a turn id
// (turn_started) keeps working at any time.
const maxEndedTurnsPerSession = 64

// markTurnEnded records a finished turn and evicts the entries that fell out
// of the per-session window. Stale order entries (revived turns) are dropped
// on the way so the window counts only live keys.
func markTurnEnded(s Snapshot, sessionID, turnID string) Snapshot {
	if s.EndedTurns == nil {
		s.EndedTurns = map[string]bool{}
	}
	if s.endedOrder == nil {
		s.endedOrder = map[string][]string{}
	}
	s.EndedTurns[turnKey(sessionID, turnID)] = true
	order := make([]string, 0, len(s.endedOrder[sessionID])+1)
	for _, id := range s.endedOrder[sessionID] {
		if id != turnID && s.EndedTurns[turnKey(sessionID, id)] {
			order = append(order, id)
		}
	}
	order = append(order, turnID)
	if overflow := len(order) - maxEndedTurnsPerSession; overflow > 0 {
		for _, id := range order[:overflow] {
			delete(s.EndedTurns, turnKey(sessionID, id))
		}
		order = order[overflow:]
	}
	s.endedOrder[sessionID] = order
	return s
}

// dropEndedTurn removes one turn from a session's end order (revival path).
func dropEndedTurn(order []string, turnID string) []string {
	out := make([]string, 0, len(order))
	for _, id := range order {
		if id != turnID {
			out = append(out, id)
		}
	}
	return out
}

func copyEndedOrder(in map[string][]string) map[string][]string {
	if in == nil {
		return nil
	}
	out := make(map[string][]string, len(in))
	for k, v := range in {
		out[k] = append([]string(nil), v...)
	}
	return out
}

func cloneMessages(in []Message) []Message {
	out := make([]Message, len(in))
	for i, m := range in {
		m.Timeline = append([]TimelineItem(nil), m.Timeline...)
		out[i] = m
	}
	return out
}

func cloneLive(in []LiveTurn) []LiveTurn {
	out := make([]LiveTurn, len(in))
	for i, live := range in {
		live.Timeline = append([]TimelineItem(nil), live.Timeline...)
		live.Sealed = append([]string(nil), live.Sealed...)
		out[i] = live
	}
	return out
}

func copyMap(in map[string]string) map[string]string {
	if in == nil {
		return nil
	}
	out := make(map[string]string, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

func copyBoolMap(in map[string]bool) map[string]bool {
	if in == nil {
		return nil
	}
	out := make(map[string]bool, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

func filterLive(in []LiveTurn, keep func(StreamKey) bool) []LiveTurn {
	out := make([]LiveTurn, 0, len(in))
	for _, live := range in {
		if keep(live.Key) {
			out = append(out, live)
		}
	}
	return out
}

func upsertSession(list []SessionSummary, summary SessionSummary) []SessionSummary {
	out := make([]SessionSummary, 0, len(list)+1)
	replaced := false
	for _, item := range list {
		if item.SessionID == summary.SessionID {
			out = append(out, summary)
			replaced = true
			continue
		}
		out = append(out, item)
	}
	if !replaced {
		out = append(out, summary)
	}
	return out
}

// updateSessionState patches one session row's state (and busy flag). The
// state_changed payload's error text is not part of the summary the shell
// renders, so it is not persisted here.
func updateSessionState(s Snapshot, sessionID, state string) Snapshot {
	next := s
	for i := range next.Sessions {
		if next.Sessions[i].SessionID != sessionID {
			continue
		}
		next.Sessions[i].State = state
		next.Sessions[i].Busy = state == "running" || state == "queued"
	}
	return next
}

func upsertApproval(list []Approval, approval Approval) []Approval {
	out := make([]Approval, 0, len(list)+1)
	replaced := false
	for _, item := range list {
		if item.ID == approval.ID {
			out = append(out, approval)
			replaced = true
			continue
		}
		out = append(out, item)
	}
	if !replaced {
		out = append(out, approval)
	}
	return out
}

// splitSessionTopic splits session.<id>.<kind>. Returns ok=false for topics
// that are not session topics.
func splitSessionTopic(topic string) (sessionID, kind string, ok bool) {
	const prefix = "session."
	if !strings.HasPrefix(topic, prefix) {
		return "", "", false
	}
	rest := topic[len(prefix):]
	idx := strings.LastIndexByte(rest, '.')
	if idx <= 0 || idx == len(rest)-1 {
		return "", "", false
	}
	return rest[:idx], rest[idx+1:], true
}

func turnKey(sessionID, turnID string) string { return sessionID + "\x00" + turnID }

func isTerminalState(state string) bool {
	switch state {
	case "ready", "attention", "interrupted", "accepted", "idle":
		return true
	default:
		return false
	}
}

func isEmptyJSON(v any) bool {
	if v == nil {
		return true
	}
	switch t := v.(type) {
	case string:
		return strings.TrimSpace(t) == ""
	case bool:
		return !t
	case json.RawMessage:
		return len(t) == 0 || string(t) == "null"
	case map[string]any:
		return len(t) == 0
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return false
	}
	s := strings.TrimSpace(string(raw))
	return s == "" || s == "null" || s == "false" || s == `""` || s == "{}"
}

func metaTurnID(meta json.RawMessage) string {
	if len(meta) == 0 {
		return ""
	}
	var body struct {
		TurnID string `json:"turn_id"`
	}
	if json.Unmarshal(meta, &body) != nil {
		return ""
	}
	return body.TurnID
}

func previewJSON(raw json.RawMessage) string {
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	s := strings.Join(strings.Fields(string(raw)), " ")
	if len(s) > 300 {
		s = s[:300]
	}
	return s
}
