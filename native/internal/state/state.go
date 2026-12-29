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
)

// SessionSummary is the session list row.
type SessionSummary struct {
	SessionID    string          `json:"session_id"`
	ID           string          `json:"id"`
	Title        string          `json:"title"`
	State        string          `json:"state"`
	ActiveTurnID string          `json:"active"`
	Busy         bool            `json:"busy"`
	ProjectID    *string         `json:"project_id"`
	UpdatedAt    string          `json:"updated_at"`
	LastPreview  string          `json:"last_preview"`
	MessageCount int             `json:"message_count"`
	Raw          json.RawMessage `json:"-"`
}

// TimelineItem is one block of a message or of a live turn.
type TimelineItem struct {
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
	Key        StreamKey
	Text       string // open text buffer (deltas since the last seal)
	Thinking   string // open thinking buffer
	Sealed     []string
	Timeline   []TimelineItem
	Generation uint64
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
	// deltas for those turns are dropped.
	EndedTurns map[string]bool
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
	// A fresh snapshot supersedes any live placeholder for this session.
	next.Live = filterLive(next.Live, func(k StreamKey) bool { return k.SessionID != sess.SessionID })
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
	if ev.ID != "" && sessionID == s.CurrentSessionID {
		next := s.clone()
		next.Mark = s.Mark + 1
		next = applySessionEvent(next, sessionID, kind, ev.Payload)
		return next
	}
	next := s.clone()
	return applySessionEvent(next, sessionID, kind, ev.Payload)
}

func applySessionEvent(s Snapshot, sessionID, kind string, payload json.RawMessage) Snapshot {
	switch kind {
	case "turn_event":
		return applyTurnEvent(s, sessionID, payload)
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
		next := s.cloneWithTurns()
		next.ActiveTurns[sessionID] = body.TurnID
		delete(next.EndedTurns, turnKey(sessionID, body.TurnID))
		return next
	case "turn_completed":
		var body struct {
			TurnID string `json:"turn_id"`
			State  string `json:"state"`
		}
		if json.Unmarshal(payload, &body) != nil {
			return s
		}
		next := s.cloneWithTurns()
		if body.TurnID != "" {
			next.EndedTurns[turnKey(sessionID, body.TurnID)] = true
			if next.ActiveTurns[sessionID] == body.TurnID {
				delete(next.ActiveTurns, sessionID)
			}
			next.Live = filterLive(next.Live, func(k StreamKey) bool {
				return !(k.SessionID == sessionID && k.TurnID == body.TurnID)
			})
		}
		if body.State != "" {
			next = updateSessionState(next, sessionID, body.State, "")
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
		next := updateSessionState(s, sessionID, body.State, body.Error)
		if isTerminalState(body.State) {
			next = next.cloneWithTurns()
			if body.TurnID != "" {
				next.EndedTurns[turnKey(sessionID, body.TurnID)] = true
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
		summary.Raw = append(json.RawMessage(nil), payload...)
		next := s.clone()
		next.Sessions = upsertSession(next.Sessions, summary)
		// The session list is ordered by recent activity (docs/API.md).
		sort.SliceStable(next.Sessions, func(i, j int) bool {
			return next.Sessions[i].UpdatedAt > next.Sessions[j].UpdatedAt
		})
		return next
	case "deleted":
		next := s.clone()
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
		next := s.clone()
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
		next := s.clone()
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

// TurnEventPayload is the ephemeral session.<id>.turn_event payload.
type TurnEventPayload struct {
	Type        string          `json:"type"`
	Kind        string          `json:"kind"`
	TurnID      string          `json:"turn_id"`
	RunID       string          `json:"run_id"`
	Delta       string          `json:"delta"`
	Text        string          `json:"text"`
	Tool        string          `json:"tool"`
	ToolCallID  string          `json:"toolCallId"`
	ToolCallID2 string          `json:"tool_call_id"`
	Args        json.RawMessage `json:"args"`
	Error       any             `json:"error"`
	MS          int             `json:"ms"`
	Agent       string          `json:"agent"`
	Task        string          `json:"task"`
}

func applyTurnEvent(s Snapshot, sessionID string, payload json.RawMessage) Snapshot {
	var p TurnEventPayload
	if json.Unmarshal(payload, &p) != nil || p.Type == "" {
		return s
	}
	if p.TurnID != "" && s.EndedTurns[turnKey(sessionID, p.TurnID)] {
		// Late delta for a finished turn: ignore.
		return s
	}
	toolCallID := p.ToolCallID
	if toolCallID == "" {
		toolCallID = p.ToolCallID2
	}
	key := StreamKey{SessionID: sessionID, TurnID: p.TurnID, RunID: p.RunID}
	next := s.clone()
	idx := -1
	for i := range next.Live {
		if next.Live[i].Key == key {
			idx = i
			break
		}
	}
	if idx < 0 {
		next.Live = append(next.Live, LiveTurn{Key: key})
		idx = len(next.Live) - 1
	}
	live := next.Live[idx]
	switch p.Type {
	case "stream":
		switch p.Kind {
		case "thinking":
			live.Thinking += p.Delta
		default:
			live.Text += p.Delta
		}
	case "text_segment":
		// Seals the buffered text: the segment is authoritative, later deltas
		// start a new buffer.
		text := strings.TrimSpace(p.Text)
		if text != "" {
			live.Timeline = append(live.Timeline, TimelineItem{Type: "text", Text: text})
			live.Sealed = append(live.Sealed, text)
		}
		live.Text = ""
		live.Thinking = ""
	case "tool_start":
		live.Timeline = append(live.Timeline, TimelineItem{
			Type: "tool", ToolCallID: toolCallID, Name: p.Tool,
			ArgsPreview: previewJSON(p.Args), Done: false,
		})
	case "tool_end":
		for i := len(live.Timeline) - 1; i >= 0; i-- {
			item := &live.Timeline[i]
			if item.ToolCallID != toolCallID || item.Done {
				continue
			}
			ok := p.Error == nil
			if ok {
				// `error: null` and a missing field both mean success.
				ok = isEmptyJSON(p.Error)
			}
			item.OK = &ok
			item.MS = p.MS
			item.Done = true
			break
		}
	case "subagent_started":
		live.Timeline = append(live.Timeline, TimelineItem{
			Type: "subagent", ToolCallID: toolCallID, RunID: p.RunID,
			Name: p.Agent, Text: p.Task, Done: false,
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
			item.MS = p.MS
			break
		}
	default:
		// subagent_activity and unknown types do not change the minimal state.
	}
	next.Live[idx] = live
	return next
}

// appendMessage stores a persisted message and removes the live placeholder it
// replaces, so the text is never appended twice.
func (s Snapshot) appendMessage(sessionID string, msg Message) Snapshot {
	next := s.clone()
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
	return next
}

func (s Snapshot) cloneWithTurns() Snapshot {
	next := s.clone()
	if next.ActiveTurns == nil {
		next.ActiveTurns = map[string]string{}
	}
	if next.EndedTurns == nil {
		next.EndedTurns = map[string]bool{}
	}
	return next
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

func updateSessionState(s Snapshot, sessionID, state, errText string) Snapshot {
	next := s.clone()
	for i := range next.Sessions {
		if next.Sessions[i].SessionID != sessionID {
			continue
		}
		next.Sessions[i].State = state
		next.Sessions[i].Busy = state == "running" || state == "queued"
		if errText != "" {
			next.Sessions[i].Raw = append(json.RawMessage(nil), next.Sessions[i].Raw...)
		}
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
