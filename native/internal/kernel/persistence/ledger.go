package persistence

import (
	"context"
	"errors"
	"strings"
	"sync"
)

// LedgerTx accepts only constant SQL from trusted in-process kernel code, NEVER
// model/tool/user SQL. Bound values preserve SQLite NULL, integer, real, text.
// The handle expires synchronously when the callback returns.
type LedgerTx struct {
	mu  sync.Mutex
	d   *DB
	ctx context.Context
}

func (tx *LedgerTx) Query(q string, args ...any) ([]map[string]any, error) {
	tx.mu.Lock()
	defer tx.mu.Unlock()
	if tx.d == nil {
		return nil, errors.New("expired ledger transaction")
	}
	if e := tx.ctx.Err(); e != nil {
		return nil, e
	}
	s := strings.TrimSpace(q)
	s = strings.TrimSuffix(s, ";")
	verb := strings.Fields(s)
	if len(verb) == 0 || strings.Contains(s, ";") {
		return nil, errors.New("single ledger DML statement required")
	}
	switch strings.ToUpper(verb[0]) {
	case "SELECT", "INSERT", "UPDATE", "DELETE":
	default:
		return nil, errors.New("ledger DML only")
	}
	rows, e := tx.d.query(s, args...)
	if e != nil {
		return nil, e
	}
	out := make([]map[string]any, len(rows))
	for i, r := range rows {
		out[i] = map[string]any{}
		for _, v := range r {
			if _, dup := out[i][v.name]; dup {
				return nil, errors.New("ambiguous result column")
			}
			out[i][v.name] = v.value
		}
	}
	return out, nil
}
func (tx *LedgerTx) Exec(q string, args ...any) error { _, e := tx.Query(q, args...); return e }
func (d *DB) KernelLedgerTx(ctx context.Context, f func(*LedgerTx) error) error {
	if ctx == nil || f == nil {
		return errors.New("kernel ledger context and operation required")
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.tx(func() error {
		if e := ctx.Err(); e != nil {
			return e
		}
		r, e := d.query("SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name IN('kernel_tasks','kernel_sessions','agent_missions')")
		if e != nil {
			return e
		}
		if r[0][0].s != "3" {
			return errors.New("not a migrated kernel ledger")
		}
		tx := &LedgerTx{d: d, ctx: ctx}
		defer func() { tx.mu.Lock(); tx.d = nil; tx.mu.Unlock() }()
		if e = f(tx); e != nil {
			return e
		}
		return ctx.Err()
	})
}
