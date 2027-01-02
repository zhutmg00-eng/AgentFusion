package persistence

import (
	"context"
	"errors"
)

// Read the same receipt rows written on completed model responses; no other
// ledger (e.g. child task snapshots, auxiliary budgets, SSE) is added again.
func (d *DB) DesktopLedgerTotals(ctx context.Context) (map[string]any, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if e := ctx.Err(); e != nil {
		return nil, e
	}
	rows, e := d.maps("SELECT count(*) AS calls,coalesce(sum(input_tokens),0) AS prompt,coalesce(sum(output_tokens),0) AS completion,coalesce(sum(cache_read_tokens),0) AS cache_read,coalesce(sum(cache_write_tokens),0) AS cache_write FROM usage")
	if e != nil {
		return nil, e
	}
	if len(rows) != 1 {
		return nil, errors.New("missing model totals")
	}
	return rows[0], nil
}
