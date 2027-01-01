package sessionflow

import (
	"agentfusion/native/internal/kernel/persistence"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"testing"
)

func TestPilotTransactionBinding(t *testing.T) {
	v, e := Open(context.Background(), t.TempDir(), "http://127.0.0.1:9", nil)
	if e != nil {
		t.Fatal(e)
	}
	defer v.Close()
	wire(t, v, "POST", "/api/sessions", M{"session_id": "probe", "allow_empty": true, "settings": M{"plan_mode": true}}, 201)
	r := clone(v.records["probe"])
	d := persistence.Delivery{ArtifactID: "artifact-fixture", ProjectID: r.Project, ProjectRoot: v.workspace, ProjectName: "迁移试用项目", SessionTitle: r.Title, SessionPreset: r.Preset, SessionID: r.ID, FileID: "file-fixture", Path: "计划.md", Title: "计划.md", Type: "text", Source: "agent", At: now(), TurnID: "tid", EventKind: "deliver", EventKey: "synthetic-event", ExpectedVersion: 0}
	res, e := v.db.CommitPilotDelivery(context.Background(), v.snapshotRoot(), d, []byte("one"), func(x persistence.DeliveryResult) (json.RawMessage, error) { return json.Marshal(&r) })
	if e != nil {
		t.Fatalf("commit error: %T %v", e, e)
	}
	if res.Version != 1 {
		t.Fatal("version")
	}
	h, vs, e := v.db.PilotArtifactCatalog(r.ID, r.Project)
	if e != nil || len(h) != 1 || len(vs[d.ArtifactID]) != 1 {
		t.Fatalf("catalog: %v heads %d rows %d", e, len(h), len(vs[d.ArtifactID]))
	}
	row, b, e := v.db.ReadPilotArtifact(v.snapshotRoot(), r.ID, r.Project, d.ArtifactID, 1)
	if e != nil || string(b) != "one" {
		t.Fatalf("read snapshot: %T %v", e, e)
	}
	r.Files[d.Path] = file{ID: d.FileID, Artifact: d.ArtifactID, Name: d.Path, Version: 1, Content: "one", LatestDigest: fmt.Sprintf("%x", sha256.Sum256(b))}
	ref := &binding{d.ArtifactID, 1, d.FileID, d.Path}
	if !v.verified(r, ref, true) {
		t.Fatalf("verification mismatch: version %T %v, file %v, status %v, data size %v", h[0]["current_version"], h[0]["current_version"], h[0]["file_id"], h[0]["status"], row["size"])
	}
}
