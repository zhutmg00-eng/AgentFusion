package persistence

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
)

// RehearsalReport contains no paths, row values, identifiers or credentials.
// A missing optional table is distinct from a table containing zero rows.
type RehearsalReport struct {
	Stage         string           `json:"stage"`
	Table         string           `json:"checking_table,omitempty"`
	Rows          map[string]int64 `json:"rows"`
	LastEvent     int64            `json:"last_event"`
	EventSequence int64            `json:"event_sequence"`
	Files         int              `json:"session_files"`
	Versions      int              `json:"versions"`
	Differences   []string         `json:"differences"`
}

var rehearsalTables = []struct {
	name   string
	kernel bool
	tables []string
}{
	{"fusion.db", false, []string{
		"harness_sessions", "harness_messages", "harness_files", "harness_subruns", "harness_goal_checklists",
		"projects", "usage", "events", "appr_requests", "appr_audit", "appr_cache", "appr_settings",
		"artifacts", "artifact_versions", "artifact_events", "kv", "sqlite_sequence",
	}},
	{"kernel.db", true, []string{
		"kernel_sessions", "kernel_entries", "kernel_tasks", "agent_missions", "agent_runs", "agent_handoffs",
		"mission_sprints", "sprint_contracts", "sprint_evaluations", "swarms", "swarm_members", "swarm_posts", "sqlite_sequence",
	}},
}

// RehearseMigration is deliberately offline. It never opens the source
// read-write or promotes a candidate. The operator must supply an already
// stopped, checkpointed COPY. No sidecar, alias or in-place fallback.
func RehearseMigration(ctx context.Context, source, output string) (r RehearsalReport, err error) {
	r = RehearsalReport{Stage: "preflight", Rows: map[string]int64{}, Differences: []string{}}
	if ctx == nil || ctx.Err() != nil {
		return r, errors.New("active context required")
	}
	for _, p := range []string{source, output} {
		if !filepath.IsAbs(p) || filepath.Clean(p) != p || runtime.GOOS == "windows" && (len(filepath.VolumeName(p)) != 2 || strings.EqualFold(filepath.VolumeName(p), "C:")) {
			return r, errors.New("absolute local non-system paths required")
		}
	}
	for _, p := range []string{source, filepath.Dir(output)} {
		real, e := filepath.EvalSymlinks(p)
		if e != nil || (real != p && (runtime.GOOS != "windows" || !strings.EqualFold(real, p))) {
			return r, errors.New("rehearsal paths must not resolve through links")
		}
	}
	src, dst, e := roots(source, output)
	if e != nil {
		return r, e
	}
	defer src.Close()
	defer dst.Close()
	source, output = src.Name(), dst.Name()
	before, e := frozenFiles(ctx, src)
	if e != nil {
		return r, e
	}
	bundle := filepath.Join(output, "backup")
	candidate := filepath.Join(output, "candidate")
	rollback := filepath.Join(output, "rollback")
	r.Stage = "backup"
	manifest, e := snapshotDatabases(ctx, source, bundle, openFrozen)
	if e != nil {
		return r, e
	}
	r.Files = len(manifest.SessionFiles)
	r.Versions = manifest.Versions
	r.Stage = "restore"
	if e = RestoreRecoverySet(ctx, bundle, candidate); e != nil {
		return r, e
	}
	if e = r.verify(ctx, source, candidate); e != nil {
		return r, e
	}

	// A mutable database is never published as a verified recovery set.
	if e = dst.Remove(filepath.Join("candidate", recoveryMarker)); e != nil {
		return r, e
	}
	for _, db := range rehearsalTables {
		r.Stage = "upgrade-" + db.name
		if e = ctx.Err(); e != nil {
			return r, e
		}
		if e = upgradeCopy(filepath.Join(candidate, "data", db.name), db.kernel); e != nil {
			return r, e
		}
	}
	r.Stage = "reopen"
	if e = r.verify(ctx, source, candidate); e != nil {
		return r, e
	}
	r.Stage = "rollback"
	if e = RestoreRecoverySet(ctx, bundle, rollback); e != nil {
		return r, e
	}
	if e = r.verify(ctx, source, rollback); e != nil {
		return r, e
	}
	r.Stage = "check-source"
	after, e := frozenFiles(ctx, src)
	if e != nil {
		return r, e
	}
	if !maps.Equal(before, after) {
		return r, errors.New("source changed during rehearsal")
	}
	for rel, want := range manifest.SessionFiles {
		got, e := digest(ctx, src, rel)
		if e != nil || got != want {
			return r, errors.New("source attachment changed")
		}
	}
	r.Stage = "complete"
	return r, nil
}

func openFrozen(p string) (*DB, error) {
	for _, suffix := range []string{"-journal", "-wal", "-shm"} {
		if _, e := os.Lstat(p + suffix); !os.IsNotExist(e) {
			return nil, errors.New("offline database must have no sidecars")
		}
	}
	return openDatabase(p, false, true)
}

func frozenFiles(ctx context.Context, root *os.Root) (map[string]FileDigest, error) {
	files := map[string]FileDigest{}
	for _, db := range rehearsalTables {
		rel := "data/" + db.name
		if e := checkPlainPath(root, rel); e != nil {
			return nil, e
		}
		h, e := digest(ctx, root, rel)
		if e != nil || h.Size < 100 {
			return nil, errors.New("invalid database file")
		}
		files[rel] = h
		d, e := openFrozen(filepath.Join(root.Name(), filepath.FromSlash(rel)))
		if e != nil {
			return nil, e
		}
		if e = d.Integrity(); e == nil {
			e = d.checkKind(db.kernel)
		}
		if e == nil {
			for _, table := range db.tables[:2] {
				if ok, te := d.hasTable(table); te != nil || !ok {
					e = errors.New("missing required session table")
					break
				}
			}
		}
		ce := d.Close()
		if e != nil {
			return nil, e
		}
		if ce != nil {
			return nil, ce
		}
	}
	return files, nil
}

func upgradeCopy(p string, kernel bool) error {
	d, e := OpenExclusive(p)
	if e != nil {
		return e
	}
	defer d.Close()
	other, e := OpenExclusive(p)
	if e == nil {
		other.Close()
		return errors.New("second writer acquired database")
	}
	var sqlErr *SQLError
	if !errors.As(e, &sqlErr) || sqlErr.Code != 5 && sqlErr.Code != 6 {
		return e
	}
	if kernel {
		e = d.MigrateKernel()
	} else {
		e = d.MigrateBusiness()
	}
	if e != nil {
		return e
	}
	if e = d.Integrity(); e != nil {
		return e
	}
	return d.Close()
}

func (r *RehearsalReport) verify(ctx context.Context, source, copyDir string) error {
	for _, db := range rehearsalTables {
		a, e := openFrozen(filepath.Join(source, "data", db.name))
		if e != nil {
			return e
		}
		defer a.Close()
		b, e := OpenReadOnly(filepath.Join(copyDir, "data", db.name))
		if e != nil {
			return e
		}
		defer b.Close()
		if e = b.Integrity(); e != nil {
			return e
		}
		if db.kernel {
			// Every parent precedes its child. This also rules out cycles
			// on abandoned branches, not just those at the selected leaf.
			for _, q := range []string{
				"SELECT 1 FROM kernel_sessions s LEFT JOIN kernel_entries e ON s.session_id=e.session_id AND s.leaf_entry_id=e.entry_id WHERE s.leaf_entry_id IS NOT NULL AND e.seq IS NULL LIMIT 1",
				"SELECT 1 FROM kernel_entries e LEFT JOIN kernel_sessions s ON e.session_id=s.session_id LEFT JOIN kernel_entries p ON p.session_id=e.session_id AND p.entry_id=e.parent_id WHERE s.session_id IS NULL OR (e.parent_id IS NOT NULL AND (p.seq IS NULL OR p.seq>=e.seq)) LIMIT 1",
			} {
				if rows, e := b.query(q); e != nil || len(rows) > 0 {
					return errors.New("invalid session tree")
				}
			}
		}
		for _, table := range db.tables {
			r.Table = db.name + "/" + table
			ok, e := a.hasTable(table)
			if e != nil {
				return e
			}
			if !ok {
				continue
			}
			n, e := compareRows(ctx, a, b, table)
			if e != nil {
				r.Differences = append(r.Differences, r.Table)
				return e
			}
			r.Rows[r.Table] = n
			if table == "events" {
				last, e := b.query("SELECT COALESCE(MAX(seq),0) FROM events")
				if e != nil {
					return e
				}
				seq, ok := last[0][0].value.(int64)
				if !ok || seq < 0 {
					return errors.New("invalid event sequence")
				}
				r.LastEvent = seq
				next, e := b.query("SELECT COALESCE(MAX(seq),0) FROM sqlite_sequence WHERE name='events'")
				if e != nil {
					return e
				}
				high, ok := next[0][0].value.(int64)
				if !ok || high < seq {
					return errors.New("invalid event high-water mark")
				}
				r.EventSequence = high
			}
		}
		r.Table = ""
	}
	return nil
}

// Read the exact old columns, preserving SQLite types, NULLs, embedded NULs,
// row order and gaps. Newly added columns are not part of the old contract.
func compareRows(ctx context.Context, a, b *DB, table string) (int64, error) {
	info, e := a.query("PRAGMA table_info(" + table + ")")
	if e != nil {
		return 0, e
	}
	columns := []string{"rowid"}
	for _, row := range info {
		if strings.EqualFold(row[1].s, "rowid") {
			return 0, errors.New("ambiguous rowid column")
		}
		columns = append(columns, `t."`+strings.ReplaceAll(row[1].s, `"`, `""`)+`"`)
	}
	prefix := "SELECT " + strings.Join(columns, ",") + " FROM " + table + " AS t "
	var count int64
	var args []any
	for {
		if e = ctx.Err(); e != nil {
			return count, e
		}
		q := prefix
		if len(args) > 0 {
			q += " WHERE rowid>?"
		}
		q += " ORDER BY rowid LIMIT 64"
		left, e := a.query(q, args...)
		if e != nil {
			return count, e
		}
		right, e := b.query(q, args...)
		if e != nil {
			return count, e
		}
		if !reflect.DeepEqual(left, right) {
			return count, fmt.Errorf("row mismatch in batch starting at %d", count)
		}
		count += int64(len(left))
		if len(left) < 64 {
			return count, nil
		}
		args = []any{left[len(left)-1][0].value}
	}
}
