package persistence

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

type ArtifactVersion struct {
	ArtifactID string
	Version    int64
	Path       string
	Hash       string
	Size       int64
}

func (db *DB) SnapshotRefs() ([]ArtifactVersion, error) {
	db.mu.Lock()
	defer db.mu.Unlock()
	rows, e := db.query("SELECT artifact_id,version,storage_path,content_hash,size FROM artifact_versions ORDER BY artifact_id,version")
	if e != nil {
		return nil, e
	}
	out := make([]ArtifactVersion, 0, len(rows))
	for _, r := range rows {
		v, e := strconv.ParseInt(r[1].s, 10, 64)
		if e != nil {
			return nil, e
		}
		s, e := strconv.ParseInt(r[4].s, 10, 64)
		if e != nil {
			return nil, e
		}
		out = append(out, ArtifactVersion{r[0].s, v, r[2].s, r[3].s, s})
	}
	return out, nil
}

// VerifySnapshots only reads paths relative to an OS-enforced root. It
// verifies all versions, not just whichever version is currently displayed.
func VerifySnapshots(root string, refs []ArtifactVersion) error {
	rt, err := os.OpenRoot(root)
	if err != nil {
		return err
	}
	defer rt.Close()
	for _, ref := range refs {
		if !fs.ValidPath(ref.Path) || strings.ContainsAny(ref.Path, "\\:") || !strings.HasPrefix(ref.Path, ref.ArtifactID+"/") || ref.Size < 0 || ref.Version < 1 || len(ref.Hash) != 64 {
			return errors.New("invalid artifact reference")
		}
		f, e := rt.Open(filepath.FromSlash(ref.Path))
		if e != nil {
			return errors.New("artifact snapshot unavailable")
		}
		st, se := f.Stat()
		if se != nil || !st.Mode().IsRegular() || st.Size() != ref.Size {
			f.Close()
			return errors.New("artifact size/type mismatch")
		}
		h := sha256.New()
		n, e := io.Copy(h, io.LimitReader(f, st.Size()+1))
		ce := f.Close()
		if e != nil || ce != nil || n != ref.Size || !strings.EqualFold(hex.EncodeToString(h.Sum(nil)), ref.Hash) {
			return errors.New("artifact hash mismatch")
		}
	}
	return nil
}
