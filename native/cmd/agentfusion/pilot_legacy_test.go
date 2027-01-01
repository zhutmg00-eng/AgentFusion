//go:build windows

package main

import (
	"agentfusion/native/internal/client"
	"agentfusion/native/internal/migrationhost"
	"bytes"
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestExplicitLegacyScopeAtLauncher(t *testing.T) {
	for _, x := range []string{"../x=p", "alpha=D:\\data", "alpha=p,alpha=q", "alpha=pilot-project", "alpha==p", "alpha=x "} {
		if _, e := parseLegacyScope(x); e == nil {
			t.Fatalf("accepted invalid scope %q", x)
		}
	}
	if _, e := parseLegacyScope("alpha=p,beta=q"); e != nil {
		t.Fatal(e)
	}
	root := filepath.Join(t.TempDir(), "go-migration-pilot-legacy")
	if _, e := migrationhost.PrepareRoot(root); e != nil {
		t.Fatal(e)
	}
	src := filepath.Join(t.TempDir(), "legacy-fixture")
	node, e := exec.LookPath("node")
	if e != nil {
		t.Skip("old synthetic DB generation requires Node")
	}
	cmd := exec.CommandContext(t.Context(), node, "../../internal/kernel/persistence/testdata/views_fixture.mjs", src)
	if out, e := cmd.CombinedOutput(); e != nil {
		t.Fatalf("fixture failed: %s %s", e, out)
	}
	copyDir := filepath.Join(root, "legacy-copy")
	for _, d := range []string{filepath.Join(copyDir, "data"), filepath.Join(copyDir, "harness")} {
		if e = os.MkdirAll(d, 0700); e != nil {
			t.Fatal(e)
		}
	}
	db := filepath.Join(copyDir, "data", "fusion.db")
	b, e := os.ReadFile(filepath.Join(src, "reference.db"))
	if e != nil {
		t.Fatal(e)
	}
	if e = os.WriteFile(db, b, 0600); e != nil {
		t.Fatal(e)
	}
	snap := filepath.Join(copyDir, "harness", "artifacts")
	if e = os.CopyFS(snap, os.DirFS(filepath.Join(src, "snapshots"))); e != nil {
		t.Fatal(e)
	}
	svc := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.URL.Path != "/v1/models" {
			t.Fatal("legacy access generated model traffic")
		}
		w.Header().Set("X-AgentFusion-Pilot-Fixture", "1")
		fmt.Fprint(w, `{"data":[{"id":"pilot-chat"}]}`)
	}))
	defer svc.Close()
	open := func(scope string) (*client.Client, func(), error) {
		_, launch, e := backendFor(flags{nativePilot: true, pilotEndpoint: svc.URL + "/v1", dataRoot: root, pilotLegacyScope: scope})
		if e != nil {
			return nil, nil, e
		}
		v, e := launch(t.Context())
		if e != nil {
			return nil, nil, e
		}
		c, e := client.New(v.BaseURL, v.Token)
		return c, func() { v.Shutdown() }, e
	}
	c, done, e := open("")
	if e != nil {
		t.Fatal(e)
	}
	if _, e = c.Session(t.Context(), "alpha"); e == nil {
		t.Fatal("ambient legacy scope unexpectedly visible")
	}
	done()
	if c, bad, e := open("alpha=wrong"); e == nil {
		bad()
		t.Fatal("accepted wrong project", c)
	}
	c, done, e = open("alpha=p")
	if e != nil {
		t.Fatal(e)
	}
	defer done()
	s, e := c.Session(t.Context(), "alpha")
	if e != nil || s.ProjectID == nil || *s.ProjectID != "p" || len(s.Messages) == 0 || s.Busy || s.PlanPending || s.PendingReview != nil {
		t.Fatal("bad scoped session", s, e)
	}
	vs, e := c.ArtifactVersions(t.Context(), "doc")
	if e != nil || len(vs.Versions) != 2 {
		t.Fatal(vs, e)
	}
	for _, v := range vs.Versions {
		raw, e := c.ArtifactRaw(t.Context(), "doc", v.Version)
		ref, er := os.ReadFile(filepath.Join(snap, filepath.FromSlash(v.StoragePath)))
		original, origErr := os.ReadFile(filepath.Join(src, "snapshots", filepath.FromSlash(v.StoragePath)))
		if e != nil || er != nil || origErr != nil || !bytes.Equal(raw, ref) || !bytes.Equal(ref, original) {
			t.Fatal("reference bytes mismatch", e, er)
		}
	}
	if _, e = c.ProjectArtifacts(t.Context(), "wrong", 0, 4, ""); e == nil {
		t.Fatal("wrong project read allowed")
	}
	if _, e = c.SendMessage(t.Context(), "alpha", "do not execute", "", ""); e == nil {
		t.Fatal("old session executed")
	}
	if e = c.DeleteSession(t.Context(), "alpha"); e == nil {
		t.Fatal("old session deletion allowed")
	}
	a, e := os.ReadFile(db)
	if e != nil || sha256.Sum256(a) != sha256.Sum256(b) {
		t.Fatal("old fixture changed", e)
	}
}
