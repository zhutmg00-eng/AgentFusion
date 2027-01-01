package persistence

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"testing"
)

func TestLegacyBusinessReadProjection(t *testing.T) {
	root := t.TempDir()
	c := exec.Command("node", "testdata/views_fixture.mjs", root)
	if b, e := c.CombinedOutput(); e != nil {
		t.Fatalf("Node materialization: %v %s", e, b)
	}
	checkLegacyViews(t, root)
}
func checkLegacyViews(t *testing.T, root string, historical ...bool) {
	t.Helper()
	var exp map[string]map[string]any
	require(t, json.Unmarshal(read(t, filepath.Join(root, "expected.json")), &exp))
	srcFile := filepath.Join(root, "reference.db")
	before := read(t, srcFile)
	d, e := OpenReadOnly(srcFile)
	require(t, e)
	defer d.Close()
	for sid, want := range exp {
		pid := "p"
		if sid == "beta" {
			pid = ""
		}
		reader := d.ReadLegacySession
		if len(historical) > 0 && historical[0] {
			reader = d.Read041Session
		}
		v, e := reader(sid, pid, 3)
		require(t, e)
		b, e := json.Marshal(v)
		require(t, e)
		var got map[string]any
		require(t, json.Unmarshal(b, &got))
		for k, w := range want {
			if !reflect.DeepEqual(got[k], w) {
				t.Errorf("Node and Go disagree in %s.%s: Node=%v Go=%v", sid, k, w, got[k])
			}
		}
	}
	if _, e = d.ReadLegacySession("alpha", "another", 3); !errors.Is(e, ErrScope) {
		t.Fatal("cross-project session accessible")
	}
	heads, e := d.ListLegacyArtifacts("p")
	require(t, e)
	if len(heads) != 1 {
		t.Fatal(len(heads))
	}
	for _, v := range []int64{0, 1, 2} {
		ref, b, e := d.ReadLegacyArtifact(filepath.Join(root, "snapshots"), "alpha", "p", "doc", v)
		require(t, e)
		if !bytes.Equal(b, read(t, filepath.Join(root, "snapshots", filepath.FromSlash(ref["storage_path"].(string))))) {
			t.Fatal("version readback mismatch")
		}
	}
	if _, _, e = d.ReadLegacyArtifact(filepath.Join(root, "snapshots"), "alpha", "wrong", "doc", 1); !errors.Is(e, ErrScope) {
		t.Fatal("artifact project widened")
	}
	if !bytes.Equal(before, read(t, srcFile)) {
		t.Fatal("inspector mutated source DB")
	}
}
func TestPilotArtifactAndBindingAtomicity(t *testing.T) {
	root := t.TempDir()
	f := filepath.Join(root, "go-pilot.db")
	d, e := OpenPilotBusiness(f)
	require(t, e)
	defer d.Close()
	initial := json.RawMessage(`{"phase":"idle","Project":"p"}`)
	require(t, d.SavePilotSession("s", initial))
	a := Delivery{ArtifactID: "a", ProjectID: "p", SessionID: "s", FileID: "f", Path: "报告.md", Title: "报告", ProjectRoot: root, ProjectName: "Project", SessionTitle: "First", At: "t", EventKey: "key1"}
	state := func(r DeliveryResult) (json.RawMessage, error) {
		return json.Marshal(map[string]any{"bound": r.Version})
	}
	fail := func(r DeliveryResult) (json.RawMessage, error) { return nil, errors.New("synthetic bind failure") }
	_, e = d.CommitPilotDelivery(t.Context(), root, a, []byte("v1"), fail)
	if e == nil {
		t.Fatal("binding failure ignored")
	}
	m, e := d.LoadPilotSessions()
	require(t, e)
	if string(m["s"]) != string(initial) {
		t.Fatal("old binding changed")
	}
	if len(cols(t, d, "SELECT artifact_id FROM artifacts")) != 0 || len(cols(t, d, "SELECT id FROM projects")) != 0 {
		t.Fatal("partial metadata")
	}
	r, e := d.CommitPilotDelivery(t.Context(), root, a, []byte("v1"), state)
	require(t, e)
	if r.Version != 1 {
		t.Fatal(r)
	}
	r, e = d.CommitPilotDelivery(t.Context(), root, a, []byte("v1"), fail)
	require(t, e)
	if !r.Duplicate {
		t.Fatal(r)
	}
	a.ExpectedVersion = 1
	a.EventKey = "key2"
	_, e = d.CommitPilotDelivery(t.Context(), root, a, []byte("v2"), fail)
	if e == nil {
		t.Fatal("version two failure ignored")
	}
	h, vers, e := d.PilotArtifactCatalog("s", "p")
	require(t, e)
	if len(h) != 1 || len(vers["a"]) != 1 {
		t.Fatal("version rollback failed")
	}
	_, b, e := d.ReadPilotArtifact(root, "s", "p", "a", 0)
	require(t, e)
	if string(b) != "v1" {
		t.Fatal("wrong snapshot")
	}
	m, e = d.LoadPilotSessions()
	require(t, e)
	if string(m["s"]) != `{"bound":1}` {
		t.Fatal("approval lost on failed delivery")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, e = d.CommitPilotDelivery(ctx, root, a, []byte("v2"), state)
	if !errors.Is(e, context.Canceled) {
		t.Fatal(e)
	}
	require(t, d.exec("UPDATE harness_files SET tags_json='[\"input\"]'"))
	if _, e = d.CommitPilotDelivery(t.Context(), root, a, []byte("input-write"), state); !errors.Is(e, ErrScope) {
		t.Fatal("input attachment write admitted")
	}
	require(t, d.exec("UPDATE harness_files SET tags_json='[\"output\"]'"))
	require(t, d.exec("DELETE FROM harness_sessions WHERE session_id='s'; DELETE FROM kv WHERE k='agentfusion/go-pilot-session/s'; INSERT INTO kv(k,v) VALUES('agentfusion/go-pilot-tombstone/s','p')"))
	if e = d.SavePilotSession("s", initial); !errors.Is(e, ErrScope) {
		t.Fatal("late write resurrected deleted session", e)
	}
	heads, e := d.ListPilotArtifacts("p")
	require(t, e)
	if len(heads) != 1 {
		t.Fatal("detached artifact lost")
	}
	h, vers, e = d.PilotArtifactCatalog("s", "p")
	require(t, e)
	if len(h) != 1 || len(vers["a"]) != 1 {
		t.Fatal("detached history lost")
	}
	_, b, e = d.ReadPilotArtifact(root, "s", "p", "a", 1)
	require(t, e)
	if string(b) != "v1" {
		t.Fatal("detached wrong bytes")
	}
	if _, _, e = d.ReadPilotArtifact(root, "s", "q", "a", 1); !errors.Is(e, ErrScope) {
		t.Fatal("wrong project can read tombstone")
	}
	if _, e = d.CommitPilotDelivery(t.Context(), root, a, []byte("tombstone write"), state); !errors.Is(e, ErrScope) {
		t.Fatal("tombstone can write")
	}
	st, e := os.Stat(f)
	require(t, e)
	if st.Size() == 0 {
		t.Fatal("DB was not persisted")
	}
}
