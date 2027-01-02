package sessionflow

import (
	"agentfusion/native/internal/kernel/persistence"
	"context"
	"errors"
)

// Native equivalent of the legacy stats accounting subset. A grouping query
// counts runs, not calls: one worker may have zero or many model receipts.
func (v *Server) desktopStats(ctx context.Context) (M, error) {
	v.mu.Lock()
	if v.closing {
		v.mu.Unlock()
		return nil, bad(503, "service stopping")
	}
	projects := make(map[string]string, len(v.records))
	states := map[string]int{}
	for id, r := range v.records {
		projects[id] = r.Project
		states[r.State]++
	}
	children := v.children
	v.mu.Unlock()
	sums, e := v.db.DesktopLedgerTotals(ctx)
	if e != nil {
		return nil, bad(503, "usage ledger unavailable")
	}
	subruns := int64(0)
	if children != nil {
		e = children.db.KernelLedgerTx(ctx, func(tx *persistence.LedgerTx) error {
			rows, e := tx.Query("SELECT thread_id, json_extract(meta_json,'$.Project') AS project, count(*) AS n FROM kernel_tasks WHERE json_extract(meta_json,'$.goMissionVersion')=1 GROUP BY thread_id,project")
			if e != nil {
				return e
			}
			for _, row := range rows {
				id, _ := row["thread_id"].(string)
				p, ok := projects[id]
				if !ok || row["project"] != p {
					continue
				}
				n, ok := row["n"].(int64)
				if !ok {
					return errors.New("invalid task count")
				}
				subruns += n
			}
			return nil
		})
		if e != nil {
			return nil, bad(503, "child ledger unavailable")
		}
	}
	calls := sums["calls"]
	delete(sums, "calls")
	return M{"tokens": sums, "counts": M{"sessions": len(projects), "sessions_by_state": states, "subruns": subruns, "model_calls": calls}, "scope": "main_child_and_imported_usage", "auxiliary_budget": "/api/settings", "version": "go-stats-v1"}, nil
}
