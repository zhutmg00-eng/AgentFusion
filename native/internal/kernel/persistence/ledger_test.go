package persistence

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestLedgerTransactionLifetimeAndBoundValues(t *testing.T) {
	p := filepath.Join(t.TempDir(), "kernel.db")
	require(t, os.WriteFile(p, nil, 0600))
	d, e := OpenExclusive(p)
	require(t, e)
	defer d.Close()
	require(t, d.MigrateKernel())
	var old *LedgerTx
	ctx, cancel := context.WithCancel(t.Context())
	e = d.KernelLedgerTx(ctx, func(tx *LedgerTx) error {
		old = tx
		r, e := tx.Query("SELECT ? AS t, ? AS i, ? AS n, ? AS f, ? AS b", "one\x00two", int64(9007199254740993), nil, 0.125, true)
		if e != nil {
			return e
		}
		if r[0]["t"] != "one\x00two" || r[0]["i"] != int64(9007199254740993) || r[0]["n"] != nil || r[0]["f"] != 0.125 || r[0]["b"] != int64(1) {
			t.Fatal("lossy SQL binding")
		}
		if e = tx.Exec("INSERT INTO kernel_sessions(session_id,created_at,updated_at) VALUES(?,?,?)", "cancel", "t", "t"); e != nil {
			return e
		}
		cancel()
		return nil
	})
	if !errors.Is(e, context.Canceled) {
		t.Fatal(e)
	}
	if len(cols(t, d, "SELECT session_id FROM kernel_sessions")) != 0 {
		t.Fatal("cancelled transaction committed")
	}
	if _, e = old.Query("SELECT 1"); e == nil {
		t.Fatal("expired handle accepted")
	}
}
