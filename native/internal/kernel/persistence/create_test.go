package persistence

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// Leftovers of a crash during the former in-place creation must not block
// startup: a zero-byte file and a schema-less SQLite file both open as new.
func TestPilotRecoversBlankLeftovers(t *testing.T) {
	for _, kind := range []string{"zero", "schemaless"} {
		t.Run(kind, func(t *testing.T) {
			f := filepath.Join(t.TempDir(), "go-pilot.db")
			require(t, os.WriteFile(f, nil, 0600))
			if kind == "schemaless" {
				d, e := OpenExclusive(f)
				require(t, e)
				require(t, d.exec("CREATE TABLE x(a); DROP TABLE x"))
				require(t, d.Close())
				if fi, _ := os.Stat(f); fi.Size() == 0 {
					t.Fatal("schemaless fixture is empty")
				}
			}
			d, e := OpenPilotBusiness(f)
			require(t, e)
			require(t, d.SavePilotSession("s", []byte(`{"ok":1}`)))
			require(t, d.Close())
			d, e = OpenPilotBusiness(f)
			require(t, e)
			defer d.Close()
			m, e := d.LoadPilotSessions()
			if e != nil || string(m["s"]) != `{"ok":1}` {
				t.Fatal(m, e)
			}
		})
	}
}

// A failed initializer publishes nothing and leaves no temporary file; a later
// attempt succeeds. An existing file is never overwritten.
func TestCreateFreshIsAllOrNothing(t *testing.T) {
	dir := t.TempDir()
	f := filepath.Join(dir, "go-pilot.db")
	boom := errors.New("crash mid-init")
	if e := CreateFresh(f, func(d *DB) error { require(t, d.MigrateBusiness()); return boom }); !errors.Is(e, boom) {
		t.Fatal(e)
	}
	if _, e := os.Lstat(f); !errors.Is(e, os.ErrNotExist) {
		t.Fatal("partial database published", e)
	}
	// Simulate a stale temp left by a killed process: it is swept.
	stale := filepath.Join(dir, ".go-pilot.db-init-123.tmp")
	require(t, os.WriteFile(stale, []byte("x"), 0600))
	d, e := OpenPilotBusiness(f)
	require(t, e)
	require(t, d.Close())
	left, _ := filepath.Glob(filepath.Join(dir, ".go-pilot.db-init-*"))
	if len(left) != 0 {
		t.Fatal("temporary files left", left)
	}
	if e := CreateFresh(f, func(*DB) error { return nil }); e == nil {
		t.Fatal("overwrote existing database")
	}
	d, e = OpenPilotBusiness(f)
	require(t, e)
	d.Close()
}
