// Package persistence provides a narrow storage boundary for the migration candidate.
// It does not select a production writer. Callers must own the host data-root lock
// and stop the previous writer before acquiring an exclusive SQLite connection.
package persistence

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"unsafe"

	"github.com/ebitengine/purego"
)

type library struct {
	open         func(string, *uintptr, int32, uintptr) int32
	close        func(uintptr) int32
	exec         func(uintptr, string, uintptr, uintptr, uintptr) int32
	prepare      func(uintptr, string, int32, *uintptr, uintptr) int32
	bindText     func(uintptr, int32, string, int32, uintptr) int32
	bindInt      func(uintptr, int32, int64) int32
	bindDouble   func(uintptr, int32, float64) int32
	columnName   func(uintptr, int32) string
	columnInt    func(uintptr, int32) int64
	columnDouble func(uintptr, int32) float64
	countBind    func(uintptr) int32
	bindNull     func(uintptr, int32) int32
	step         func(uintptr) int32
	finalize     func(uintptr) int32
	columns      func(uintptr) int32
	typ          func(uintptr, int32) int32
	data         func(uintptr, int32) *byte
	length       func(uintptr, int32) int32
	version      func() string
	backupInit   func(uintptr, string, uintptr, string) uintptr
	backupStep   func(uintptr, int32) int32
	backupFinish func(uintptr) int32
	errcode      func(uintptr) int32
}

var getLibrary = sync.OnceValues(func() (lib *library, err error) {
	h, err := loadLibrary()
	if err != nil {
		return nil, fmt.Errorf("SQLite system runtime unavailable: %w", err)
	}
	defer func() {
		if recover() != nil {
			lib = nil
			err = errors.New("required SQLite system API unavailable")
		}
	}()
	a := new(library)
	for sym, fn := range map[string]any{"open_v2": &a.open, "close_v2": &a.close, "exec": &a.exec, "prepare_v2": &a.prepare, "bind_text": &a.bindText, "bind_int64": &a.bindInt, "bind_null": &a.bindNull, "bind_double": &a.bindDouble, "column_name": &a.columnName, "column_int64": &a.columnInt, "column_double": &a.columnDouble, "bind_parameter_count": &a.countBind, "step": &a.step, "finalize": &a.finalize, "column_count": &a.columns, "column_type": &a.typ, "column_text": &a.data, "column_bytes": &a.length, "libversion": &a.version, "backup_init": &a.backupInit, "backup_step": &a.backupStep, "backup_finish": &a.backupFinish, "errcode": &a.errcode} {
		purego.RegisterLibFunc(fn, h, "sqlite3_"+sym)
	}
	return a, nil
})

const (
	row  = int32(100)
	done = int32(101)
)

type SQLError struct {
	Op   string
	Code int32
}

func (e *SQLError) Error() string { return fmt.Sprintf("sqlite %s: code %d", e.Op, e.Code) }
func ck(op string, n int32) error {
	if n == 0 {
		return nil
	}
	return &SQLError{op, n}
}

var ErrClosed = errors.New("sqlite connection closed")

type DB struct {
	mu       sync.Mutex
	a        *library
	h        uintptr
	writable bool
}

func Version() (string, error) {
	a, err := getLibrary()
	if err != nil {
		return "", err
	}
	return a.version(), nil
}
func open(path string, write bool) (*DB, error) {
	return openDatabase(path, write, false)
}

// immutable must only be used with a frozen standalone database. SQLite
// must not create -shm or -wal files while inspecting the supplied copy.
func openDatabase(path string, write, immutable bool) (*DB, error) {
	if !filepath.IsAbs(path) || strings.IndexByte(path, 0) >= 0 {
		return nil, errors.New("absolute local database path required")
	}
	fi, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, errors.New("not a regular database file")
	}
	a, err := getLibrary()
	if err != nil {
		return nil, err
	}
	flags := int32(1)
	if write {
		flags = 2
	}
	if immutable {
		if write {
			return nil, errors.New("immutable writer rejected")
		}
		local := filepath.ToSlash(path)
		if filepath.VolumeName(path) != "" {
			local = "/" + local
		}
		path = (&url.URL{Scheme: "file", Path: local, RawQuery: "mode=ro&immutable=1"}).String()
		flags |= 0x40 // SQLITE_OPEN_URI
	}
	var h uintptr
	if err = ck("open", a.open(path, &h, flags|0x10000, 0)); err != nil {
		if h != 0 {
			a.close(h)
		}
		return nil, err
	}
	db := &DB{a: a, h: h, writable: write}
	if err = db.exec("PRAGMA trusted_schema=OFF; PRAGMA busy_timeout=100"); err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}
func OpenReadOnly(path string) (*DB, error) { return open(path, false) }

// OpenExclusive never creates or truncates a file. For new databases create a
// private file with O_CREATE|O_EXCL first. Lock acquisition is non-destructive.
func OpenExclusive(path string) (*DB, error) {
	db, err := open(path, true)
	if err != nil {
		return nil, err
	}
	if err = db.exec("PRAGMA locking_mode=EXCLUSIVE; BEGIN EXCLUSIVE; COMMIT"); err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}
func (db *DB) Close() error {
	db.mu.Lock()
	defer db.mu.Unlock()
	if db.h == 0 {
		return nil
	}
	err := ck("close", db.a.close(db.h))
	if err == nil {
		db.h = 0
	}
	return err
}
func (db *DB) exec(s string) error {
	if db.h == 0 {
		return ErrClosed
	}
	return ck("exec", db.a.exec(db.h, s, 0, 0, 0))
}

type cell struct {
	s     string
	name  string
	value any
	null  bool
}

func (db *DB) query(s string, args ...any) ([][]cell, error) {
	if db.h == 0 {
		return nil, ErrClosed
	}
	a := db.a
	var st uintptr
	if err := ck("prepare", a.prepare(db.h, s, -1, &st, 0)); err != nil {
		return nil, err
	}
	defer a.finalize(st)
	if int(a.countBind(st)) != len(args) {
		return nil, errors.New("sqlite binding count mismatch")
	}
	for i, v := range args {
		j := int32(i + 1)
		var n int32
		switch x := v.(type) {
		case nil:
			n = a.bindNull(st, j)
		case string:
			if len(x) > 1<<30 {
				return nil, errors.New("text field exceeds limit")
			}
			n = a.bindText(st, j, x, int32(len(x)), ^uintptr(0))
		case int:
			n = a.bindInt(st, j, int64(x))
		case int64:
			n = a.bindInt(st, j, x)
		case bool:
			var b int64
			if x {
				b = 1
			}
			n = a.bindInt(st, j, b)
		case float64:
			n = a.bindDouble(st, j, x)
		default:
			return nil, errors.New("unsupported sqlite binding")
		}
		if e := ck("bind", n); e != nil {
			return nil, e
		}
	}
	var out [][]cell
	names := make([]string, a.columns(st))
	for i := range names {
		names[i] = a.columnName(st, int32(i))
	}
	for {
		n := a.step(st)
		if n == done {
			return out, nil
		}
		if n != row {
			return nil, ck("step", n)
		}
		r := make([]cell, a.columns(st))
		for i := range r {
			j := int32(i)
			r[i].name = names[i]
			kind := a.typ(st, j)
			if kind == 5 {
				r[i].null = true
				continue
			}
			p := a.data(st, j)
			l := a.length(st, j)
			if l < 0 || p == nil {
				return nil, errors.New("column read failed")
			}
			r[i].s = string(unsafe.Slice(p, int(l)))
			switch kind {
			case 1:
				r[i].value = a.columnInt(st, j)
			case 2:
				r[i].value = a.columnDouble(st, j)
			case 3:
				r[i].value = r[i].s
			case 4:
				r[i].value = []byte(r[i].s)
			default:
				return nil, errors.New("unsupported sqlite column type")
			}
		}
		out = append(out, r)
	}
}
func (db *DB) tx(f func() error) (err error) {
	if !db.writable {
		return errors.New("read-only database")
	}
	if err = db.exec("BEGIN IMMEDIATE"); err != nil {
		return err
	}
	committed := false
	defer func() {
		if !committed {
			_ = db.exec("ROLLBACK")
		}
	}()
	if err = f(); err != nil {
		return err
	}
	err = db.exec("COMMIT")
	committed = err == nil
	return err
}
func (db *DB) integrity() error {
	r, e := db.query("PRAGMA integrity_check")
	if e != nil {
		return e
	}
	if len(r) != 1 || r[0][0].s != "ok" {
		return errors.New("sqlite integrity check failed")
	}
	return nil
}
func (db *DB) Integrity() error { db.mu.Lock(); defer db.mu.Unlock(); return db.integrity() }

// Backup uses SQLite's online backup API, including committed pages in WAL.
// Source is read-only; destination must not exist. A verified temporary
// database is published by a no-overwrite hard link only after close.
// Hard links require a supported destination volume; never fall back to
// a truncating overwrite or a blind copy of the main file.
func Backup(ctx context.Context, source, dest string) error {
	if ctx == nil || !filepath.IsAbs(dest) {
		return errors.New("absolute destination and context required")
	}
	if e := ctx.Err(); e != nil {
		return e
	}
	src, e := OpenReadOnly(source)
	if e != nil {
		return e
	}
	defer src.Close()
	return backupFrom(ctx, src, dest)
}
func backupFrom(ctx context.Context, src *DB, dest string) error {
	f, e := os.CreateTemp(filepath.Dir(dest), ".fusion-backup-*.tmp")
	if e != nil {
		return e
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	if e = f.Close(); e != nil {
		return e
	}
	dst, e := open(tmp, true)
	if e != nil {
		return e
	}
	defer dst.Close()
	a := src.a
	b := a.backupInit(dst.h, "main", src.h, "main")
	if b == 0 {
		if n := a.errcode(dst.h); n != 0 {
			return ck("backup-init", n)
		}
		return errors.New("sqlite backup initialization failed")
	}
	var stepErr error
	for {
		if stepErr = ctx.Err(); stepErr != nil {
			break
		}
		n := a.backupStep(b, 64)
		if n == done {
			break
		}
		if n != 0 {
			stepErr = ck("backup-step", n)
			break
		}
	}
	finishErr := ck("backup-finish", a.backupFinish(b))
	if stepErr != nil {
		return stepErr
	}
	if finishErr != nil {
		return finishErr
	}
	// Drop inherited WAL mode on the NEW backup only: the published object
	// must be a standalone portable database with no associated WAL or SHM.
	if e = dst.exec("PRAGMA journal_mode=DELETE"); e != nil {
		return e
	}
	if e = dst.integrity(); e != nil {
		return e
	}
	if e = dst.Close(); e != nil {
		return e
	}
	if e = ctx.Err(); e != nil {
		return e
	}
	return os.Link(tmp, dest)
}
