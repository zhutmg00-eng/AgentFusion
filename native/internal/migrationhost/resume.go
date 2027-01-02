package migrationhost

import (
	"agentfusion/native/internal/kernel/persistence"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
)

// Called after deletion reconciliation, before accepting HTTP. The live broker
// has no recoverable pending grants. Send one *invalidation* for each old card,
// never infer either the user's decision or the outcome of an interrupted tool.
func (b *bus) retireApprovalPrompts(ctx context.Context) error {
	for {
		rows, e := b.journal.PendingApprovalEvents(ctx)
		if e != nil {
			return e
		}
		if len(rows) == 0 {
			return nil
		}
		for _, row := range rows {
			sid, ok := sessionThread(row.Thread)
			if !ok || b.retired[row.Thread] {
				return errors.New("approval projection disagrees with session history")
			}
			wire, e := json.Marshal(map[string]any{"topic": "session." + sid + ".approval_resolved", "sender": "server", "payload": map[string]any{"id": row.ID, "requestId": row.ID, "status": "interrupted", "outcome": "unknown", "refresh_required": true}})
			if e != nil {
				return e
			}
			entry := persistence.JournalEntry{Thread: row.Thread, Seq: b.seq + 1, Wire: wire}
			if e = b.journal.Append(entry); e != nil {
				return e
			}
			b.seq++
		}
	}
}

// An imported service cannot replay pre-import journal entries. Do not silently
// clamp an explicit old cursor: it would make unavailable history look complete.
func (b *bus) checkImportedCursor(w http.ResponseWriter, r *http.Request, sse bool) bool {
	if b.journal == nil || b.journal.Base() == 0 {
		return true
	}
	raw := r.URL.Query().Get("after_seq")
	if sse && r.Header.Get("Last-Event-ID") != "" {
		raw = r.Header.Get("Last-Event-ID")
	}
	if raw == "" {
		return true
	}
	n, e := strconv.ParseUint(raw, 10, 53)
	if e != nil {
		reject(w, 400, "invalid event cursor")
		return false
	}
	if n < b.journal.Base() {
		writeJSON(w, http.StatusConflict, map[string]any{"error": "cursor_predates_import", "base_seq": b.journal.Base(), "refresh_required": true})
		return false
	}
	return true
}
