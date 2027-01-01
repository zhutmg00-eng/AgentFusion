package persistence

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestPilotDeletionRollbackAndScopedFiles(t *testing.T) {
	for _, erase := range []bool{false, true} {
		name := "detach"
		if erase {
			name = "erase"
		}
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			snap := filepath.Join(root, "artifacts")
			require(t, os.Mkdir(snap, 0700))
			d, e := OpenPilotBusiness(filepath.Join(root, "go-pilot.db"))
			require(t, e)
			defer d.Close()
			for _, sid := range []string{"one", "two"} {
				require(t, d.SavePilotSession(sid, json.RawMessage(`{"Project":"p","active":false}`)))
			}
			add := func(s string) string {
				v, e := d.CommitPilotDelivery(context.Background(), snap, Delivery{ProjectID: "p", ProjectRoot: root, ProjectName: "test", SessionID: s, FileID: "file-" + s, ArtifactID: "art-" + s, Title: "a.txt", Path: "a.txt", At: "2027-01-01", EventKey: "evt-" + s}, []byte("payload "+s), func(result DeliveryResult) (json.RawMessage, error) { return json.RawMessage(`{"binding":1}`), nil })
				require(t, e)
				return filepath.Join(snap, filepath.FromSlash(v.StoragePath))
			}
			one, two := add("one"), add("two")
			keep := filepath.Join(filepath.Dir(one), "not-an-artifact.txt")
			require(t, os.WriteFile(keep, []byte("not owned by the DB"), 0600))
			require(t, d.exec("CREATE TRIGGER fixture_failure BEFORE DELETE ON kv BEGIN SELECT RAISE(ABORT,'injected storage failure'); END"))
			if _, e := d.DeletePilotOwned(context.Background(), snap, "p", "one", erase); e == nil {
				t.Fatal("transaction failure hidden")
			}
			saved, e := d.LoadPilotSessions()
			require(t, e)
			if len(saved) != 2 {
				t.Fatal("uncommitted session loss")
			}
			for _, path := range []string{one, two, keep} {
				if _, e := os.Stat(path); e != nil {
					t.Fatal("failure deleted file")
				}
			}
			deleted, e := d.PilotDeleted("one")
			require(t, e)
			if deleted {
				t.Fatal("uncommitted tombstone")
			}
			require(t, d.exec("DROP TRIGGER fixture_failure"))
			v, e := d.DeletePilotOwned(context.Background(), snap, "p", "one", erase)
			require(t, e)
			if len(v.IDs) != 1 || v.RetainedFiles != 0 {
				t.Fatal(v)
			}
			saved, e = d.LoadPilotSessions()
			require(t, e)
			if len(saved) != 1 || saved["two"] == nil {
				t.Fatal("deleted wrong session")
			}
			deleted, e = d.PilotDeleted("one")
			require(t, e)
			if !deleted {
				t.Fatal("no tombstone")
			}
			a, e := os.ReadFile(one)
			if erase && !os.IsNotExist(e) || !erase && (e != nil || string(a) != "payload one") {
				t.Fatal("wrong owned snapshot disposition")
			}
			for _, path := range []string{two, keep} {
				if _, e := os.Stat(path); e != nil {
					t.Fatal("touched unrelated file")
				}
			}
		})
	}
}
func TestPilotDeletionBrokenSnapshotKeepsSession(t *testing.T) {
	root := t.TempDir()
	snap := filepath.Join(root, "artifacts")
	require(t, os.Mkdir(snap, 0700))
	d, e := OpenPilotBusiness(filepath.Join(root, "go-pilot.db"))
	require(t, e)
	defer d.Close()
	require(t, d.SavePilotSession("sid", json.RawMessage(`{"Project":"p"}`)))
	v, e := d.CommitPilotDelivery(context.Background(), snap, Delivery{ProjectID: "p", ProjectRoot: root, SessionID: "sid", FileID: "file", ArtifactID: "art", Path: "x.txt", At: "t", EventKey: "k"}, []byte("trusted"), func(DeliveryResult) (json.RawMessage, error) { return json.RawMessage(`{}`), nil })
	require(t, e)
	require(t, os.WriteFile(filepath.Join(snap, filepath.FromSlash(v.StoragePath)), []byte("changed"), 0600))
	if _, e = d.DeletePilotOwned(context.Background(), snap, "p", "sid", false); e == nil {
		t.Fatal("broken detach reported success")
	}
	present, e := d.LoadPilotSessions()
	require(t, e)
	if present["sid"] == nil {
		t.Fatal("failed detach dropped session")
	}
}

func TestEmptyPilotDeletionNeedsBoundProject(t *testing.T) {
	root := t.TempDir()
	d, e := OpenPilotBusiness(filepath.Join(root, "go-pilot.db"))
	require(t, e)
	defer d.Close()
	require(t, d.SavePilotSession("empty", json.RawMessage(`{"ID":"empty","Project":"one"}`)))
	if _, e = d.DeletePilotOwned(context.Background(), root, "other", "empty", false); e != ErrScope {
		t.Fatalf("unbound deletion: %v", e)
	}
	if v, e := d.LoadPilotSessions(); e != nil || v["empty"] == nil {
		t.Fatal("denied action changed state")
	}
	_, e = d.DeletePilotOwned(context.Background(), root, "one", "empty", false)
	require(t, e)
}
