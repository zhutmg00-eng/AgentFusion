package persistence

import (
	"context"
	"encoding/json"
	"errors"
)

// UpdatePilotAux is the sole atomic read/modify/write of the bounded aux
// allowance ledger. Passing nil output performs just a read. It cannot open a
// second handle or act on an arbitrary business database or arbitrary key.
func (d *DB) UpdatePilotAux(ctx context.Context, f func(json.RawMessage) (json.RawMessage, error)) error {
	if ctx == nil || f == nil {
		return errors.New("aux transaction requires context and callback")
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	const k = "agentfusion/go-pilot-aux-budget/v1"
	return d.tx(func() error {
		if e := ctx.Err(); e != nil {
			return e
		}
		if e := d.checkPilot(); e != nil {
			return e
		}
		rs, e := d.query("SELECT v FROM kv WHERE k=?", k)
		if e != nil {
			return e
		}
		var old json.RawMessage
		if len(rs) == 1 {
			old = json.RawMessage(rs[0][0].s)
			if len(old) > 8<<20 || !json.Valid(old) {
				return errors.New("invalid stored aux ledger")
			}
		}
		next, e := f(old)
		if e != nil {
			return e
		}
		if e = ctx.Err(); e != nil {
			return e
		}
		if next == nil {
			return nil
		}
		if len(next) > 8<<20 || !json.Valid(next) {
			return errors.New("invalid/oversized aux ledger write")
		}
		_, e = d.query("INSERT INTO kv(k,v) VALUES(?,?) ON CONFLICT(k) DO UPDATE SET v=excluded.v", k, string(next))
		if e != nil {
			return e
		}
		return ctx.Err()
	})
}
