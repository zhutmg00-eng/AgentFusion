package execution

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
)

// ApprovalBroker is an in-memory once-only broker for an explicitly selected
// pilot. Authenticated HTTP is supplied by the outer host. No incoming call can
// create an approval through HTTP; only the authorized execution path can Ask.
type ApprovalBroker struct {
	mu          sync.Mutex
	rows        map[string]*approvalItem
	order       []string
	keys        map[string]bool
	audit       []M
	serial      int64
	appendAudit func(M) error
	auditFailed bool
	ttl         time.Duration
	closed      bool
}
type approvalItem struct {
	preview                                                 json.RawMessage
	id, session, turn, call, name, status, decision, reason string
	at, expires                                             time.Time
	ready                                                   chan struct{}
	ctx                                                     context.Context
	consumed                                                bool
}
type ApprovalNotify func(topic string, payload M)

func NewApprovalBroker(ttl time.Duration) *ApprovalBroker {
	if ttl <= 0 {
		ttl = 10 * time.Minute
	}
	if ttl > time.Hour {
		ttl = time.Hour
	}
	return &ApprovalBroker{ttl: ttl, rows: map[string]*approvalItem{}, keys: map[string]bool{}}
}

// AttachAudit restores history only. Neither outstanding prompts nor usable
// approvals can be restored from an audit row. Configure once, before serving.
func (b *ApprovalBroker) AttachAudit(prior []M, appendRow func(M) error) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed || b.appendAudit != nil || len(b.rows) > 0 || len(prior) > 1000 || appendRow == nil {
		return errors.New("invalid approval journal")
	}
	var seq int64
	rows := make([]M, 0, len(prior))
	for _, r := range prior {
		s, ok := r["id"].(string)
		n, e := strconv.ParseInt(s, 10, 64)
		if !ok || e != nil || n <= seq {
			return errors.New("invalid approval history order")
		}
		seq = n
		rows = append(rows, shallow(r))
	}
	b.audit = rows
	b.serial = seq
	b.appendAudit = appendRow
	return nil
}
func cleanID(s string) bool {
	if s == "" || len(s) > 256 {
		return false
	}
	return !strings.ContainsFunc(s, unicode.IsControl)
}
func iso(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05.000Z") }
func (b *ApprovalBroker) row(a *approvalItem) M {
	return M{"id": a.id, "tool": a.name, "session_id": a.session, "room_id": a.session, "bot_id": "main", "status": a.status, "decision": a.decision, "reason": a.reason, "once_only": true, "input": M{}, "pattern_key": "once", "created_at": iso(a.at), "expires_at": iso(a.expires), "ttl_ms": b.ttl.Milliseconds()}
}
func (b *ApprovalBroker) settle(a *approvalItem, status, decision, by string) {
	old := a.status
	if old != "pending" && !(old == "approved" && !a.consumed && (status == "aborted" || status == "expired")) {
		return
	}
	b.serial++
	record := M{"id": strconv.FormatInt(b.serial, 10), "request_id": a.id, "tool": a.name, "decision": decision, "scope": "once", "by": by, "status": status, "room_id": a.session, "session_id": a.session, "bot_id": "main", "reason": a.reason, "ts": iso(time.Now())}
	if b.appendAudit != nil {
		if b.auditFailed || b.appendAudit(shallow(record)) != nil {
			b.auditFailed = true
			status = "aborted"
			decision = "deny"
			record["status"] = status
			record["decision"] = decision
			record["by"] = "system"
		}
	}
	a.preview = nil
	a.status = status
	a.decision = decision
	b.audit = append(b.audit, record)
	if old == "pending" {
		close(a.ready)
	}
}
func (b *ApprovalBroker) refresh(a *approvalItem) {
	if a.ctx == nil || a.consumed {
		return
	}
	if b.closed || a.ctx.Err() != nil {
		b.settle(a, "aborted", "deny", "system")
	} else if !time.Now().Before(a.expires) {
		b.settle(a, "expired", "deny", "system")
	}
}

// prune forgets once-only requests that were consumed and whose TTL has
// passed a second time. Without it every request stays in memory and the 4096
// cap eventually refuses all further approvals. Audit history is kept.
func (b *ApprovalBroker) prune(now time.Time) {
	keep := b.order[:0]
	for _, id := range b.order {
		a := b.rows[id]
		if a != nil && a.consumed && !now.Before(a.expires.Add(b.ttl)) {
			delete(b.rows, id)
			delete(b.keys, a.session+"\x00"+a.turn+"\x00"+a.call)
			continue
		}
		keep = append(keep, id)
	}
	clear(b.order[len(keep):])
	b.order = keep
}
func (b *ApprovalBroker) Ask(ctx context.Context, sid, tid, id, name, summary string) (bool, error) {
	return b.AskNotify(ctx, sid, tid, id, name, summary, nil)
}
func (b *ApprovalBroker) AskNotify(ctx context.Context, sid, tid, call, name, _ string, notify ApprovalNotify) (bool, error) {
	return b.AskExternal(ctx, sid, tid, call, name, nil, notify)
}

// AskExternal keeps the host-provided preview in memory only while pending.
// Neither the event journal, the audit, nor the resolved request includes it.
func (b *ApprovalBroker) AskExternal(ctx context.Context, sid, tid, call, name string, preview M, notify ApprovalNotify) (bool, error) {
	var raw json.RawMessage
	if preview != nil {
		data, e := json.Marshal(preview)
		if e != nil {
			return false, errors.New("invalid approval preview")
		}
		if len(data) > 8192 {
			compact := M{"truncated": true}
			for _, k := range []string{"path", "command", "member", "role", "url", "review_note"} {
				if v, ok := preview[k].(string); ok && v != "" {
					if len(v) > 512 {
						v = strings.ToValidUTF8(v[:512], "") + "…"
					}
					compact[k] = v
				}
			}
			data, e = json.Marshal(compact)
			if e != nil || len(data) > 8192 {
				return false, errors.New("invalid approval preview")
			}
		}
		raw = data
	}
	if b == nil || ctx == nil || ctx.Err() != nil || !cleanID(sid) || !cleanID(tid) || !cleanID(call) || !cleanID(name) {
		return false, errors.New("invalid approval context")
	}
	var token [16]byte
	if _, e := rand.Read(token[:]); e != nil {
		return false, e
	}
	now := time.Now()
	id := "ap-" + hex.EncodeToString(token[:])
	reason := "仅允许本次已登记的操作"
	if name == "browser_close" {
		reason = "关闭本次试验的隔离浏览器会话"
	}
	a := &approvalItem{preview: raw, id: id, session: sid, turn: tid, call: call, name: name, reason: reason, status: "pending", at: now, expires: now.Add(b.ttl), ready: make(chan struct{}), ctx: ctx}
	key := sid + "\x00" + tid + "\x00" + call
	b.mu.Lock()
	b.prune(now)
	if b.closed || b.auditFailed || len(b.rows) >= 4096 || b.keys[key] {
		b.mu.Unlock()
		return false, errors.New("approval unavailable or duplicated")
	}
	b.rows[id] = a
	b.order = append(b.order, id)
	b.keys[key] = true
	pending := b.row(a)
	b.mu.Unlock()
	// Never pass raw input, caller-controlled summary or credential to the UI/audit.
	if notify != nil {
		notify("approval_requested", pending)
	}
	timer := time.NewTimer(time.Until(a.expires))
	defer timer.Stop()
	select {
	case <-ctx.Done():
	case <-timer.C:
	case <-a.ready:
	}
	b.mu.Lock()
	b.refresh(a)
	if a.status == "pending" {
		b.settle(a, "aborted", "deny", "system")
	}
	approved := !b.closed && ctx.Err() == nil && time.Now().Before(a.expires) && a.status == "approved" && !a.consumed
	a.consumed = true
	a.ctx = nil
	status := a.status
	b.mu.Unlock()
	if notify != nil {
		outcome := "deny"
		if approved {
			outcome = "allow"
		}
		notify("approval_resolved", M{"id": a.id, "requestId": a.id, "outcome": outcome, "status": status})
	}
	if !approved && status != "denied" {
		return false, fmt.Errorf("approval %s", status)
	}
	return approved, nil
}
func (b *ApprovalBroker) CancelTurn(session, turn string) {
	if b == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, a := range b.rows {
		if a.session == session && a.turn == turn {
			b.settle(a, "aborted", "deny", "system")
		}
	}
}
func (b *ApprovalBroker) Close() {
	if b == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.closed = true
	for _, a := range b.rows {
		b.settle(a, "aborted", "deny", "system")
	}
}
func queryLimit(q url.Values, def, max int) int {
	x, e := strconv.Atoi(q.Get("limit"))
	if e != nil {
		return def
	}
	if x < 1 {
		return 1
	}
	if x > max {
		return max
	}
	return x
}
func shallow(v M) M {
	o := M{}
	for k, x := range v {
		o[k] = x
	}
	return o
}

// HTTP handles only display/individual decision for once-only requests. The
// once-only pilot never changes global modes or creates session/always grants.
func (b *ApprovalBroker) HTTP(method, path string, q url.Values, body M) (int, any, bool) {
	if path != "/api/approval/mode" && path != "/api/approvals" && !strings.HasPrefix(path, "/api/approvals/") {
		return 0, nil, false
	}
	if b == nil {
		return 503, M{"ok": false, "error": "approval broker unavailable"}, true
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, a := range b.rows {
		b.refresh(a)
	}
	b.prune(time.Now())
	conflict := func(why string) (int, any, bool) { return 409, M{"ok": false, "error": why}, true }
	if path == "/api/approval/mode" {
		if method == "GET" {
			return 200, M{"mode": "ask"}, true
		}
		return conflict("isolated pilot uses once-only approval")
	}
	if path == "/api/approvals/clear" {
		return conflict("cannot clear once-only active requests")
	}
	sid := q.Get("session_id")
	if sid == "" {
		sid = q.Get("room_id")
	}
	bot := q.Get("bot_id")
	match := func(a *approvalItem) bool { return (sid == "" || sid == a.session) && (bot == "" || bot == "main") }
	stats := M{"pending": 0, "approved": 0, "denied": 0, "expired": 0, "aborted": 0, "total": len(b.rows)}
	for _, a := range b.rows {
		stats[a.status] = stats[a.status].(int) + 1
	}
	if method == "GET" && path == "/api/approvals/stats" {
		return 200, stats, true
	}
	if method == "GET" && path == "/api/approvals/audit" {
		limit := queryLimit(q, 100, 1000)
		items := []M{}
		for i := len(b.audit) - 1; i >= 0 && len(items) < limit; i-- {
			a := b.audit[i]
			if (sid == "" || a["session_id"] == sid) && (bot == "" || bot == "main") {
				items = append(items, shallow(a))
			}
		}
		return 200, M{"audit": items}, true
	}
	if method == "GET" && path == "/api/approvals" {
		all := q.Get("status") == "all"
		limit := queryLimit(q, 50, 500)
		items := []M{}
		for i := 0; i < len(b.order) && len(items) < limit; i++ {
			j := i
			if all {
				j = len(b.order) - 1 - i
			}
			a := b.rows[b.order[j]]
			if (all || a.status == "pending") && match(a) {
				row := b.row(a)
				if a.status == "pending" && len(a.preview) > 0 {
					row["input"] = append(json.RawMessage(nil), a.preview...)
				}
				items = append(items, row)
			}
		}
		return 200, M{"approvals": items, "mode": "ask", "stats": stats}, true
	}
	if method == "POST" && strings.HasPrefix(path, "/api/approvals/") {
		id := strings.TrimPrefix(path, "/api/approvals/")
		a := b.rows[id]
		if a == nil || b.closed || !match(a) {
			return conflict("unknown or closed approval")
		}
		if a.status != "pending" {
			return 409, M{"ok": false, "error": "already_resolved", "status": a.status}, true
		}
		decision, _ := body["decision"].(string)
		scope, ok := body["scope"]
		if ok && scope != "once" {
			return conflict("only once scope is accepted")
		}
		if actor, ok := body["by"]; ok && actor != "user" {
			return conflict("only a user may decide")
		}
		if owner, ok := body["session_id"]; ok && owner != a.session {
			return conflict("approval scope mismatch")
		}
		if decision != "allow" && decision != "deny" {
			return conflict("invalid decision")
		}
		status := "denied"
		if decision == "allow" {
			status = "approved"
		}
		b.settle(a, status, decision, "user")
		if b.auditFailed {
			return 503, M{"ok": false, "error": "approval journal unavailable; action not authorized"}, true
		}
		return 200, M{"ok": true, "approval": b.row(a), "status": status}, true
	}
	return 404, M{"error": "unknown approval route"}, true
}
