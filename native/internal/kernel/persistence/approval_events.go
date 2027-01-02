package persistence

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"unicode"
)

// This is a display/reconnect index, not an approval store or capability.
// It contains only the request id, thread and seq. No arguments or decision
// are recovered from it. Unresolvable pending cards expire on host restart.
type PendingApprovalEvent struct{ Thread, ID string }

// Build the index ONCE for old v1 journals (including approvals outside the SSE
// replay window). DDL and population are one transaction; every subsequent
// journal write/deletion maintains it in that event's own transaction.
func (d *DB) ensureApprovalIndex() error {
	rows, e := d.query("SELECT name FROM sqlite_master WHERE type='table' AND name='pending_approval_event'")
	if e != nil || len(rows) != 0 {
		return e
	}
	return d.tx(func() error {
		if e := d.exec("CREATE TABLE pending_approval_event(thread TEXT NOT NULL, request_id TEXT NOT NULL, seq INTEGER NOT NULL UNIQUE, PRIMARY KEY(thread, request_id))"); e != nil {
			return e
		}
		return d.exec(`WITH scoped AS (
 SELECT thread,seq,json_extract(wire,'$.topic') AS topic,
 COALESCE(json_extract(wire,'$.payload.requestId'), json_extract(wire,'$.payload.id')) AS rid
 FROM event_log WHERE wire IS NOT NULL AND substr(thread,1,8)='session:'
 ), ranked AS (
 SELECT *,row_number() over(partition by thread,rid order by seq desc) AS n FROM scoped
 WHERE topic IN ('session.'||substr(thread,9)||'.approval_requested','session.'||substr(thread,9)||'.approval_resolved') AND rid IS NOT NULL
 ) INSERT INTO pending_approval_event(thread,request_id,seq)
 SELECT thread,rid,seq FROM ranked WHERE n=1 AND topic='session.'||substr(thread,9)||'.approval_requested';`)
	})
}

func validApprovalID(id string) bool {
	return id != "" && len(id) <= 256 && !strings.ContainsFunc(id, unicode.IsControl)
}

// Caller holds the event transaction. Tombstoning the thread also retires its
// open projection. Go-emitted topics are canonical and only two need parsing.
func (d *DB) trackApprovalEvent(row JournalEntry) error {
	if row.Deleted {
		_, e := d.query("DELETE FROM pending_approval_event WHERE thread=?", row.Thread)
		return e
	}
	if !strings.HasPrefix(row.Thread, "session:") || (!bytes.Contains(row.Wire, []byte(`.approval_requested"`)) && !bytes.Contains(row.Wire, []byte(`.approval_resolved"`))) {
		return nil
	}
	var m struct {
		Topic   string
		Payload json.RawMessage
	}
	if e := json.Unmarshal(row.Wire, &m); e != nil {
		return e
	}
	prefix := "session." + strings.TrimPrefix(row.Thread, "session:") + "."
	if m.Topic != prefix+"approval_requested" && m.Topic != prefix+"approval_resolved" {
		return nil
	}
	var p struct{ ID, RequestId string }
	if e := json.Unmarshal(m.Payload, &p); e != nil {
		return e
	}
	rid := p.ID
	if m.Topic == prefix+"approval_resolved" && p.RequestId != "" {
		rid = p.RequestId
	}
	if !validApprovalID(rid) {
		return errors.New("invalid approval event identity")
	}
	if m.Topic == prefix+"approval_resolved" {
		_, e := d.query("DELETE FROM pending_approval_event WHERE thread=? AND request_id=?", row.Thread, rid)
		return e
	}
	_, e := d.query("INSERT INTO pending_approval_event(thread,request_id,seq) VALUES(?,?,?)", row.Thread, rid, int64(row.Seq))
	return e
}

func (j *EventJournal) PendingApprovalEvents(ctx context.Context) ([]PendingApprovalEvent, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	j.db.mu.Lock()
	defer j.db.mu.Unlock()
	rows, e := j.db.query("SELECT thread, request_id FROM pending_approval_event ORDER BY seq LIMIT 32")
	if e != nil {
		return nil, e
	}
	out := make([]PendingApprovalEvent, 0, len(rows))
	for _, row := range rows {
		thread, id := row[0].s, row[1].s
		if !strings.HasPrefix(thread, "session:") || !validApprovalID(id) {
			return nil, errors.New("invalid approval recovery entry")
		}
		out = append(out, PendingApprovalEvent{thread, id})
	}
	return out, nil
}
