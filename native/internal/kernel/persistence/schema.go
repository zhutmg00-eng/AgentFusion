package persistence

import (
	_ "embed"
	"errors"
	"strings"
)

// These schemas mirror the Node baseline byte-for-byte (LF-normalized).
// migration_storage tests detect drift; they never regenerate the expected bytes.
//
//go:embed business.sql
var businessSchema string

//go:embed session.sql
var sessionSchema string

//go:embed task.sql
var taskSchema string

//go:embed mission.sql
var missionSchema string

func (db *DB) checkKind(kernel bool) error {
	v, e := db.query("PRAGMA user_version")
	if e != nil {
		return e
	}
	if len(v) != 1 || v[0][0].s != "0" {
		return errors.New("unknown schema version; no migration")
	}
	tables, e := db.query("SELECT name FROM sqlite_master WHERE type='table' AND name NOT LIKE 'sqlite_%'")
	if e != nil {
		return e
	}
	found := false
	for _, r := range tables {
		switch r[0].s {
		case "kernel_entries", "kernel_sessions", "kernel_tasks", "agent_missions":
			if !kernel {
				return errors.New("unexpected kernel database")
			}
			found = true
		case "rooms", "harness_sessions", "artifacts", "projects":
			if kernel {
				return errors.New("unexpected business database")
			}
			found = true
		}
	}
	if len(tables) > 0 && !found {
		return errors.New("unrecognized database; refusing migration")
	}
	return nil
}
func (db *DB) migrateTx(f func() error) error {
	// Change persistent journal mode only AFTER the transactional schema check.
	// A failed migration must not partially rewrite an incompatible replica.
	if e := db.tx(f); e != nil {
		return e
	}
	r, e := db.query("PRAGMA journal_mode=WAL")
	if e != nil {
		return e
	}
	if len(r) != 1 || !strings.EqualFold(r[0][0].s, "wal") {
		return errors.New("WAL mode unavailable")
	}
	return db.exec("PRAGMA synchronous=NORMAL")
}
func (db *DB) MigrateKernel() error {
	db.mu.Lock()
	defer db.mu.Unlock()
	return db.migrateTx(func() error {
		if e := db.checkKind(true); e != nil {
			return e
		}
		return db.exec(sessionSchema + "\n" + taskSchema + "\n" + missionSchema)
	})
}
func (db *DB) MigrateBusiness() error {
	db.mu.Lock()
	defer db.mu.Unlock()
	return db.migrateTx(func() error {
		if e := db.checkKind(false); e != nil {
			return e
		}
		if e := db.exec(businessSchema); e != nil {
			return e
		}
		// Only constant table and column identifiers are interpolated.
		type tablecols struct {
			table string
			cols  []string
		}
		for _, t := range []tablecols{
			{"rooms", []string{"settings_json TEXT", "project_id TEXT"}},
			{"usage", []string{"ttft_ms INTEGER NOT NULL DEFAULT 0", "tps REAL NOT NULL DEFAULT 0.0", "cache_read_tokens INTEGER NOT NULL DEFAULT 0", "cache_write_tokens INTEGER NOT NULL DEFAULT 0"}},
			{"harness_sessions", []string{"title_source TEXT DEFAULT 'auto'", "title_revision INTEGER NOT NULL DEFAULT 0", "title_task_json TEXT", "recap_json TEXT", "last_opened_at INTEGER", "last_auto_shown_recap_id TEXT"}},
			{"artifacts", []string{"availability_state TEXT NOT NULL DEFAULT 'unknown'", "available_version INTEGER", "available_storage TEXT", "availability_checked_at TEXT"}},
		} {
			info, e := db.query("PRAGMA table_info(" + t.table + ")")
			if e != nil {
				return e
			}
			has := map[string]bool{}
			for _, r := range info {
				has[r[1].s] = true
			}
			for _, ddl := range t.cols {
				col := strings.Fields(ddl)[0]
				if has[col] {
					continue
				}
				if e = db.exec("ALTER TABLE " + t.table + " ADD COLUMN " + ddl); e != nil {
					return e
				}
				if col == "title_source" {
					if e = db.exec("UPDATE harness_sessions SET title_source='legacy' WHERE TRIM(COALESCE(title,''))!=''"); e != nil {
						return e
					}
				}
			}
		}
		return db.exec("DROP INDEX IF EXISTS idx_artifacts_session_file; CREATE INDEX IF NOT EXISTS idx_artifacts_home ON artifacts(status, availability_state, project_id, last_delivered_at DESC, created_at DESC)")
	})
}
