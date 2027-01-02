package orchestration

import (
	"agentfusion/native/internal/kernel/persistence"
	"context"
	"encoding/json"
	"errors"
	"strings"
)

// SessionRecords is a presentation-only query: use both the owner ID and
// project bound by the host, never a user-selected path or a caller's guess.
func (m *Manager) SessionRecords(ctx context.Context, project, session string) ([]Record, error) {
	if strings.TrimSpace(project) == "" || session == "" {
		return nil, errors.New("missing ledger scope")
	}
	rows := []Record{}
	e := m.DB.KernelLedgerTx(ctx, func(tx *persistence.LedgerTx) error {
		rr, e := tx.Query("SELECT id,lane,status,description,meta_json FROM kernel_tasks WHERE thread_id=? ORDER BY created_at,id LIMIT 1001", session)
		if e != nil {
			return e
		}
		if len(rr) > 1000 {
			return errors.New("subrun view exceeds limit")
		}
		for _, v := range rr {
			var meta metadata
			if json.Unmarshal([]byte(st(v["meta_json"])), &meta) != nil || meta.Version != 1 || meta.Project != project {
				continue
			}
			if meta.Receipt != nil {
				r := *meta.Receipt
				r.Recovered = true
				rows = append(rows, r)
			} else {
				rows = append(rows, Record{ID: st(v["id"]), Agent: st(v["lane"]), Task: st(v["description"]), Status: st(v["status"]), Recovered: true})
			}
		}
		return nil
	})
	return rows, e
}
