package persistence

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
)

// Atomic creation of a dedicated database.
//
// Creating the file in place and then migrating/marking it is not atomic: a
// crash in between leaves an empty or unmarked file that every later start
// rejects as foreign. CreateFresh instead builds the complete database under a
// temporary name in the same directory (schema, marker, fsync) and publishes it
// with a no-overwrite hard link, exactly like Backup. The published path is
// therefore either absent or a fully initialized, marked database.

func tmpPattern(path string) string { return "." + filepath.Base(path) + "-init-*.tmp" }

// removeStaleInit deletes temporary files a crashed CreateFresh left behind.
func removeStaleInit(path string) {
	matches, _ := filepath.Glob(filepath.Join(filepath.Dir(path), tmpPattern(path)))
	for _, m := range matches {
		if fi, e := os.Lstat(m); e == nil && fi.Mode().IsRegular() {
			for _, suffix := range []string{"-wal", "-shm", "-journal", ""} {
				_ = os.Remove(m + suffix)
			}
		}
	}
}

// Blank reports whether an existing regular file is a leftover of a crashed,
// non-atomic creation: zero bytes, or a SQLite database with no schema at all
// (no tables and user_version 0). Such a file carries no data and may be
// replaced. Anything else, including unreadable files, is not blank.
func Blank(path string) (bool, error) {
	fi, e := os.Lstat(path)
	if e != nil {
		return false, e
	}
	if !fi.Mode().IsRegular() {
		return false, errors.New("not a regular database file")
	}
	if fi.Size() == 0 {
		for _, suffix := range []string{"-wal", "-journal"} {
			if w, e := os.Lstat(path + suffix); e == nil && w.Size() > 0 {
				return false, nil // pending journal content: not provably empty
			}
		}
		return true, nil
	}
	db, e := OpenReadOnly(path)
	if e != nil {
		return false, nil
	}
	defer db.Close()
	v, e := db.query("PRAGMA user_version")
	if e != nil || len(v) != 1 || v[0][0].s != "0" {
		return false, nil
	}
	n, e := db.query("SELECT count(*) FROM sqlite_master")
	if e != nil || len(n) != 1 || n[0][0].s != "0" {
		return false, nil
	}
	return true, nil
}

// ReplaceBlank removes path (and its sidecars) when Blank reports true.
func ReplaceBlank(path string) (bool, error) {
	blank, e := Blank(path)
	if e != nil || !blank {
		return false, e
	}
	for _, suffix := range []string{"-wal", "-shm", "-journal", ""} {
		if e := os.Remove(path + suffix); e != nil && !errors.Is(e, os.ErrNotExist) {
			return false, e
		}
	}
	return true, nil
}

// CreateFresh builds a new database at path with init run on an exclusive
// handle of a temporary file, then publishes it only if path still does not
// exist. It never overwrites an existing file.
func CreateFresh(path string, init func(*DB) error) (err error) {
	if !filepath.IsAbs(path) || strings.IndexByte(path, 0) >= 0 || init == nil {
		return errors.New("absolute database path and initializer required")
	}
	dir := filepath.Dir(path)
	removeStaleInit(path)
	f, err := os.CreateTemp(dir, tmpPattern(path))
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer func() {
		for _, suffix := range []string{"-wal", "-shm", "-journal", ""} {
			_ = os.Remove(tmp + suffix)
		}
	}()
	if err = f.Close(); err != nil {
		return err
	}
	db, err := OpenExclusive(tmp)
	if err != nil {
		return err
	}
	if err = init(db); err != nil {
		db.Close()
		return err
	}
	// Closing the last connection checkpoints WAL into the main file.
	if err = db.Close(); err != nil {
		return err
	}
	if w, e := os.Lstat(tmp + "-wal"); e == nil && w.Size() > 0 {
		return errors.New("database initialization left an un-checkpointed WAL")
	}
	if err = syncFile(tmp); err != nil {
		return err
	}
	if err = os.Link(tmp, path); err != nil {
		return err
	}
	syncDir(dir)
	return nil
}

func syncFile(path string) error {
	f, e := os.OpenFile(path, os.O_RDWR, 0)
	if e != nil {
		return e
	}
	if e = f.Sync(); e != nil {
		f.Close()
		return e
	}
	return f.Close()
}

// syncDir makes the new directory entry durable where the OS supports it.
func syncDir(dir string) {
	if d, e := os.Open(dir); e == nil {
		_ = d.Sync()
		_ = d.Close()
	}
}
