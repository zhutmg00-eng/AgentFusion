package persistence

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

const recoveryMarker = "recovery-set.json"

type FileDigest struct {
	Size int64  `json:"size"`
	SHA  string `json:"sha256"`
}

const maxManifestBytes = 16 << 20

type RecoverySet struct {
	SessionFiles map[string]FileDigest `json:"session_files,omitempty"`
	Format       int                   `json:"format"`
	Databases    map[string]FileDigest `json:"databases"`
	Versions     int                   `json:"artifact_versions"`
}
type ctxReader struct {
	ctx context.Context
	r   io.Reader
}

func (c ctxReader) Read(p []byte) (int, error) {
	if e := c.ctx.Err(); e != nil {
		return 0, e
	}
	return c.r.Read(p)
}
func digest(ctx context.Context, rt *os.Root, rel string) (FileDigest, error) {
	var d FileDigest
	f, e := rt.Open(filepath.FromSlash(rel))
	if e != nil {
		return d, e
	}
	defer f.Close()
	st, e := f.Stat()
	if e != nil {
		return d, e
	}
	if !st.Mode().IsRegular() {
		return d, errors.New("regular recovery file required")
	}
	h := sha256.New()
	n, e := io.Copy(h, ctxReader{ctx, f})
	if e != nil {
		return d, e
	}
	if st.Size() != n {
		return d, errors.New("source changed during recovery")
	}
	return FileDigest{n, hex.EncodeToString(h.Sum(nil))}, nil
}
func copyFile(ctx context.Context, from, to *os.Root, rel string, want FileDigest) error {
	if !fs.ValidPath(rel) || strings.ContainsAny(rel, "\\:") || len(want.SHA) != 64 || want.Size < 0 {
		return errors.New("invalid recovery reference")
	}
	p := filepath.FromSlash(rel)
	if e := to.MkdirAll(filepath.Dir(p), 0700); e != nil {
		return e
	}
	src, e := from.Open(p)
	if e != nil {
		return e
	}
	defer src.Close()
	st, e := src.Stat()
	if e != nil {
		return e
	}
	if !st.Mode().IsRegular() || st.Size() != want.Size {
		return errors.New("source recovery file size/type mismatch")
	}
	out, e := to.OpenFile(p, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if errors.Is(e, fs.ErrExist) {
		actual, e := digest(ctx, to, rel)
		if e == nil && actual == want {
			return nil
		}
		return errors.New("recovery path collision")
	}
	if e != nil {
		return e
	}
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(out, h), ctxReader{ctx, io.LimitReader(src, want.Size+1)})
	if err == nil {
		err = out.Sync()
	}
	ce := out.Close()
	if err != nil {
		return err
	}
	if ce != nil {
		return ce
	}
	if n != want.Size || hex.EncodeToString(h.Sum(nil)) != want.SHA {
		return errors.New("recovery checksum mismatch")
	}
	return nil
}
func roots(source, dest string) (*os.Root, *os.Root, error) {
	if !filepath.IsAbs(source) || !filepath.IsAbs(dest) {
		return nil, nil, errors.New("absolute directories required")
	}
	from, e := filepath.EvalSymlinks(source)
	if e != nil {
		return nil, nil, e
	}
	parent, e := filepath.EvalSymlinks(filepath.Dir(dest))
	if e != nil {
		return nil, nil, e
	}
	into := filepath.Join(parent, filepath.Base(dest))
	rel, e := filepath.Rel(from, into)
	if e == nil && (rel == "." || filepath.IsLocal(rel)) {
		return nil, nil, errors.New("destination cannot be inside source")
	}
	src, e := os.OpenRoot(from)
	if e != nil {
		return nil, nil, e
	}
	if e = os.Mkdir(into, 0700); e != nil {
		src.Close()
		return nil, nil, e
	}
	dst, e := os.OpenRoot(into)
	if e != nil {
		src.Close()
		return nil, nil, e
	}
	return src, dst, nil
}
func localDB(root *os.Root, rel string) (string, error) {
	p := filepath.Join(root.Name(), filepath.FromSlash(rel))
	real, e := filepath.EvalSymlinks(p)
	if e != nil {
		return "", e
	}
	r, e := filepath.Rel(root.Name(), real)
	if e != nil || !filepath.IsLocal(r) || r == "." {
		return "", errors.New("database outside recovery root")
	}
	return real, nil
}
func copyVersions(ctx context.Context, from, to *os.Root, refs []ArtifactVersion) error {
	for _, ref := range refs {
		if !fs.ValidPath(ref.Path) || strings.ContainsAny(ref.Path, "\\:") || ref.ArtifactID == "" || strings.ContainsAny(ref.ArtifactID, "/\\:") || !strings.HasPrefix(ref.Path, ref.ArtifactID+"/") || ref.Version < 1 || ref.Size < 0 || ref.Size > 50<<20 {
			return errors.New("invalid artifact version reference")
		}
		e := copyFile(ctx, from, to, "harness/artifacts/"+ref.Path, FileDigest{ref.Size, strings.ToLower(ref.Hash)})
		if e != nil {
			return e
		}
	}
	return nil
}
func writeManifest(dst *os.Root, m RecoverySet) error {
	// Metadata is published last: a crash while copying cannot make a partial
	// backup look valid. If interrupted, keep partial files for diagnosis.
	b, e := json.Marshal(m)
	if e != nil {
		return e
	}
	if len(b) > maxManifestBytes {
		return errors.New("recovery manifest exceeds validated limit")
	}
	f, e := dst.OpenFile(".recovery.pending", os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if e != nil {
		return e
	}
	_, e = f.Write(b)
	if e == nil {
		e = f.Sync()
	}
	ce := f.Close()
	if e != nil {
		return e
	}
	if ce != nil {
		return ce
	}
	return dst.Rename(".recovery.pending", recoveryMarker)
}

// BackupQuiescent snapshots two SQLite databases and their referenced
// immutable artifact versions. NOT an entire data-root or file-space backup.
// The host must have stopped/drained its existing writers and retain its
// data-root lock for this call; the two SQLite exclusive locks are an extra
// guard against another writer, not a substitute for draining file operations.
func BackupQuiescent(ctx context.Context, source, dest string) (RecoverySet, error) {
	return snapshotDatabases(ctx, source, dest, OpenExclusive)
}

func snapshotDatabases(ctx context.Context, source, dest string, acquire func(string) (*DB, error)) (RecoverySet, error) {
	m := RecoverySet{Format: 2, SessionFiles: map[string]FileDigest{}, Databases: map[string]FileDigest{}}
	if ctx == nil {
		return m, errors.New("context required")
	}
	src, dst, e := roots(source, dest)
	if e != nil {
		return m, e
	}
	defer src.Close()
	defer dst.Close()
	if e = dst.Mkdir("data", 0700); e != nil {
		return m, e
	}
	fixed := []string{"data/fusion.db", "data/kernel.db"}
	handles := map[string]*DB{}
	for _, name := range fixed {
		p, e := localDB(src, name)
		if e != nil {
			return m, e
		}
		d, e := acquire(p)
		if e != nil {
			return m, e
		}
		defer d.Close()
		handles[name] = d
	}
	for _, name := range fixed {
		d := handles[name]
		if e = d.checkKind(name == fixed[1]); e != nil {
			return m, e
		}
		if e = backupFrom(ctx, d, filepath.Join(dst.Name(), filepath.FromSlash(name))); e != nil {
			return m, e
		}
		h, e := digest(ctx, dst, name)
		if e != nil {
			return m, e
		}
		m.Databases[name] = h
	}
	// Very old business databases predate the version table.
	b := handles[fixed[0]]
	t, e := b.query("SELECT 1 FROM sqlite_master WHERE type='table' AND name='artifact_versions'")
	if e != nil {
		return m, e
	}
	if len(t) > 0 {
		refs, e := b.SnapshotRefs()
		if e != nil {
			return m, e
		}
		if e = copyVersions(ctx, src, dst, refs); e != nil {
			return m, e
		}
		m.Versions = len(refs)
	}
	names, e := b.sessionFileRefs()
	if e != nil {
		return m, e
	}
	for _, rel := range names {
		if e = ctx.Err(); e != nil {
			return m, e
		}
		if e = checkPlainPath(src, rel); e != nil {
			return m, e
		}
		h, e := digest(ctx, src, rel)
		if e != nil {
			return m, e
		}
		if e = copyFile(ctx, src, dst, rel, h); e != nil {
			return m, e
		}
		m.SessionFiles[rel] = h
	}
	if e = ctx.Err(); e != nil {
		return m, e
	}
	return m, writeManifest(dst, m)
}

// RestoreRecoverySet creates a NEW root, never overwriting an existing one.
// Verify both DB bytes and their full artifact version set before signalling
// completion. The host, not this package, owns any later path/owner cutover.
func RestoreRecoverySet(ctx context.Context, source, newRoot string) error {
	if ctx == nil {
		return errors.New("context required")
	}
	src, dst, e := roots(source, newRoot)
	if e != nil {
		return e
	}
	defer src.Close()
	defer dst.Close()
	f, e := src.Open(recoveryMarker)
	if e != nil {
		return e
	}
	b, e := io.ReadAll(io.LimitReader(f, maxManifestBytes+1))
	f.Close()
	if e != nil {
		return e
	}
	var m RecoverySet
	if e = json.Unmarshal(b, &m); e != nil {
		return e
	}
	if len(b) > maxManifestBytes || (m.Format != 1 && m.Format != 2) || len(m.Databases) != 2 {
		return errors.New("unsupported recovery manifest")
	}
	for _, name := range []string{"data/fusion.db", "data/kernel.db"} {
		h, ok := m.Databases[name]
		if !ok {
			return errors.New("required recovery database missing")
		}
		if e = copyFile(ctx, src, dst, name, h); e != nil {
			return e
		}
		p, e := localDB(dst, name)
		if e != nil {
			return e
		}
		d, e := OpenReadOnly(p)
		if e != nil {
			return e
		}
		e = d.Integrity()
		if e == nil {
			e = d.checkKind(name == "data/kernel.db")
		}
		if e == nil && name == "data/fusion.db" {
			t, te := d.query("SELECT 1 FROM sqlite_master WHERE type='table' AND name='artifact_versions'")
			e = te
			var refs []ArtifactVersion
			if e == nil && len(t) > 0 {
				refs, e = d.SnapshotRefs()
			}
			if e == nil && len(refs) != m.Versions {
				e = errors.New("recovery version count mismatch")
			}
			if e == nil {
				e = copyVersions(ctx, src, dst, refs)
			}
			if e == nil {
				var wanted []string
				wanted, e = d.sessionFileRefs()
				if e == nil && len(wanted) != len(m.SessionFiles) {
					e = errors.New("session-file manifest mismatch")
				}
				if e == nil {
					for _, rel := range wanted {
						h, ok := m.SessionFiles[rel]
						if !ok {
							e = errors.New("session file missing from manifest")
							break
						}
						if e = checkPlainPath(src, rel); e != nil {
							break
						}
						if e = copyFile(ctx, src, dst, rel, h); e != nil {
							break
						}
					}
				}
			}
		}
		ce := d.Close()
		if e != nil {
			return e
		}
		if ce != nil {
			return ce
		}
	}
	if e = ctx.Err(); e != nil {
		return e
	}
	return writeManifest(dst, m)
}

// Session files are addressed by their DB-registered session and relative path,
// not by arbitrary filesystem enumeration. Include inputs as well as mutable
// task outputs. Refuse missing, ambiguous or link-backed references instead of
// making a backup look complete when only metadata survived.
func (d *DB) sessionFileRefs() ([]string, error) {
	ok, e := d.hasTable("harness_files")
	if e != nil || !ok {
		return nil, e
	}
	r, e := d.query("SELECT DISTINCT session_id,path FROM harness_files ORDER BY session_id,path")
	if e != nil {
		return nil, e
	}
	out := make([]string, 0, len(r))
	for _, x := range r {
		sid, rel := x[0].s, x[1].s
		if !storageID.MatchString(sid) || !fs.ValidPath(rel) || rel == "." || strings.ContainsAny(rel, "\\:") {
			return nil, errors.New("session file outside authorized recovery scope")
		}
		out = append(out, "harness/files/"+sid+"/"+rel)
	}
	return out, nil
}
func checkPlainPath(root *os.Root, rel string) error {
	parts := strings.Split(rel, "/")
	for i := range parts {
		r := filepath.FromSlash(strings.Join(parts[:i+1], "/"))
		st, e := root.Lstat(r)
		if e != nil {
			return e
		}
		if st.Mode()&os.ModeSymlink != 0 || i < len(parts)-1 && !st.IsDir() || i == len(parts)-1 && !st.Mode().IsRegular() {
			return errors.New("session file must be a regular non-link under its session")
		}
	}
	return nil
}
