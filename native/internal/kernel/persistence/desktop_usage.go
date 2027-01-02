package persistence

import (
	"agentfusion/native/internal/kernel/usage"
	"context"
)

func (d *DB) RecordDesktopUsage(ctx context.Context, sid, actor, model, ts string, ms int64, u usage.Usage) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.tx(func() error {
		if e := ctx.Err(); e != nil {
			return e
		}
		if e := d.checkPilot(); e != nil {
			return e
		}
		_, e := d.query("INSERT INTO usage(room_id,bot_id,model,input_tokens,output_tokens,cache_read_tokens,cache_write_tokens,ms,ts) VALUES(?,?,?,?,?,?,?,?,?)", sid, actor, model, u.Input, u.Output, u.CacheRead, u.CacheWrite, ms, ts)
		if e != nil {
			return e
		}
		return ctx.Err()
	})
}

func (d *DB) DesktopUsage(sid string) map[string]any {
	d.mu.Lock()
	defer d.mu.Unlock()
	rows, e := d.maps("SELECT COUNT(*) AS calls, COALESCE(SUM(input_tokens),0) AS input_tokens, COALESCE(SUM(output_tokens),0) AS output_tokens, COALESCE(SUM(cache_read_tokens),0) AS cache_read_tokens, COALESCE(SUM(cache_write_tokens),0) AS cache_write_tokens FROM usage WHERE room_id=?", sid)
	if e != nil || len(rows) != 1 {
		return nil
	}
	return rows[0]
}
