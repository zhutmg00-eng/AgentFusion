package persistence

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"testing"
)

func materialize041(t *testing.T) string {
	t.Helper()
	var f struct {
		SourceCommit, SHA256, SQLiteGzip string
		Expected                         json.RawMessage
		Snapshots                        map[string]string
	}
	require(t, json.Unmarshal(read(t, "testdata/legacy041.json"), &f))
	if f.SourceCommit != "836aaf3e6747931ae6983418a12e3ae8dc0eb70c" {
		t.Fatal("unexpected historical reference")
	}
	z, e := base64.StdEncoding.DecodeString(f.SQLiteGzip)
	require(t, e)
	gz, e := gzip.NewReader(bytes.NewReader(z))
	require(t, e)
	b, e := io.ReadAll(io.LimitReader(gz, 2<<20))
	require(t, e)
	require(t, gz.Close())
	h := sha256.Sum256(b)
	if hex.EncodeToString(h[:]) != f.SHA256 {
		t.Fatal("frozen synthetic database changed")
	}
	dir := t.TempDir()
	require(t, os.WriteFile(filepath.Join(dir, "reference.db"), b, 0600))
	require(t, os.WriteFile(filepath.Join(dir, "expected.json"), f.Expected, 0600))
	require(t, os.MkdirAll(filepath.Join(dir, "snapshots", "doc"), 0700))
	for _, rel := range []string{"doc/v1.md", "doc/v2.md"} {
		b, e := base64.StdEncoding.DecodeString(f.Snapshots[rel])
		require(t, e)
		require(t, os.WriteFile(filepath.Join(dir, "snapshots", filepath.FromSlash(rel)), b, 0600))
	}
	return dir
}

func TestPublished041StoreAndHarnessManager(t *testing.T) {
	dir := materialize041(t)
	checkLegacyViews(t, dir, true)
	// Upgrade a clone twice; the original stays readable byte-for-byte. The newer
	// optional goal table starts empty, not populated by invented criteria.
	copy := filepath.Join(dir, "upgraded.db")
	require(t, Backup(t.Context(), filepath.Join(dir, "reference.db"), copy))
	for n := 0; n < 2; n++ {
		w, e := OpenExclusive(copy)
		require(t, e)
		require(t, w.MigrateBusiness())
		require(t, w.Integrity())
		require(t, w.Close())
	}
	r, e := OpenReadOnly(copy)
	require(t, e)
	defer r.Close()
	v, e := r.ReadLegacySession("alpha", "p", 3)
	require(t, e)
	if v.Goal != nil || len(v.Artifacts) != 1 || len(v.Versions["doc"]) != 2 || v.ApprovalMode != "ask" {
		t.Fatal("historical data changed during upgrade")
	}
}
