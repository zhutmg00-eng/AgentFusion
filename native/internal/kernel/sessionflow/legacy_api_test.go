package sessionflow

import (
	"agentfusion/native/internal/client"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func materializeFrozen041(t *testing.T, dir string) (string, string) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "persistence", "testdata", "legacy041.json"))
	if err != nil {
		t.Fatal(err)
	}
	var f struct {
		SHA256, SQLiteGzip string
		Snapshots          map[string]string
	}
	if err := json.Unmarshal(raw, &f); err != nil {
		t.Fatal(err)
	}
	z, err := base64.StdEncoding.DecodeString(f.SQLiteGzip)
	if err != nil {
		t.Fatal(err)
	}
	gz, err := gzip.NewReader(bytes.NewReader(z))
	if err != nil {
		t.Fatal(err)
	}
	db, err := io.ReadAll(io.LimitReader(gz, 2<<20))
	if err != nil {
		t.Fatal(err)
	}
	_ = gz.Close()
	sum := sha256.Sum256(db)
	if hex.EncodeToString(sum[:]) != f.SHA256 {
		t.Fatal("frozen 0.4.1 fixture digest mismatch")
	}
	if err := os.MkdirAll(filepath.Join(dir, "data"), 0700); err != nil {
		t.Fatal(err)
	}
	sdb := filepath.Join(dir, "data", "fusion.db")
	if err := os.WriteFile(sdb, db, 0600); err != nil {
		t.Fatal(err)
	}
	snap := filepath.Join(dir, "harness", "artifacts")
	if err := os.MkdirAll(filepath.Join(snap, "doc"), 0700); err != nil {
		t.Fatal(err)
	}
	for rel, b64 := range f.Snapshots {
		data, err := base64.StdEncoding.DecodeString(b64)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(snap, filepath.FromSlash(rel)), data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	return sdb, snap
}

func TestMyGoCatalogExplicitLegacyCopy(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "legacy-copy")
	sdb, snap := materializeFrozen041(t, dir)
	db, err := os.ReadFile(sdb)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	v, e := Open(ctx, root, "http://127.0.0.1:9", nil)
	if e != nil {
		t.Fatal(e)
	}
	defer v.Close()
	h := httptest.NewServer(v)
	defer h.Close()
	c, e := client.New(h.URL, "fixture")
	if e != nil {
		t.Fatal(e)
	}
	before, e := c.Artifacts(ctx)
	if e != nil || len(before.Groups) != 0 {
		t.Fatal("ambient data discovered", e)
	}
	if e = v.AttachLegacyCopy(map[string]string{"alpha": "p"}); e != nil {
		t.Fatal(e)
	}
	old, e := c.Session(ctx, "alpha")
	if e != nil || old.ProjectID == nil || *old.ProjectID != "p" || old.Busy || old.PlanPending || old.PendingReview != nil || len(old.Messages) == 0 {
		t.Fatal("old view was not scoped and inspection-only", e)
	}
	wire(t, v, "POST", "/api/sessions/alpha/messages", M{"content": "must not send"}, 409)
	wire(t, v, "POST", "/api/sessions", M{"session_id": "alpha", "allow_empty": true}, 409)
	home, e := c.Artifacts(ctx)
	if e != nil || len(home.Groups) != 1 || home.Groups[0].ProjectID != "p" || home.Groups[0].Total != 1 {
		t.Errorf("old project scope: %#v %v", home, e)
	}
	versions, e := c.ArtifactVersions(ctx, "doc")
	if e != nil || len(versions.Versions) != 2 {
		t.Fatal("old versions absent", e)
	}
	for _, ref := range versions.Versions {
		raw, e := c.ArtifactRaw(ctx, "doc", ref.Version)
		if e != nil {
			t.Fatal(e)
		}
		onDisk, e := os.ReadFile(filepath.Join(snap, filepath.FromSlash(ref.StoragePath)))
		if e != nil || !bytes.Equal(raw, onDisk) {
			t.Fatal("old asset returned wrong file", e)
		}
	}
	if e = v.AttachLegacyCopy(map[string]string{"alpha": "wrong"}); e == nil {
		t.Fatal("wrong scope attached")
	}
	if _, e = c.ProjectArtifacts(ctx, "wrong", 0, 8, ""); e == nil {
		t.Fatal("scope widened")
	}
	if _, e = c.ArtifactClaim(ctx, "doc", client.ArtifactClaimBody{}); e == nil {
		t.Fatal("old scope editable")
	}
	if e = v.AttachLegacyCopy(nil); e != nil {
		t.Fatal(e)
	}
	if _, e = c.ArtifactVersions(ctx, "doc"); e == nil {
		t.Fatal("detached copy still visible")
	}
	after, e := os.ReadFile(sdb)
	if e != nil || sha256.Sum256(db) != sha256.Sum256(after) {
		t.Fatal("old database changed")
	}
}
