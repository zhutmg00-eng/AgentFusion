package sessionflow

import (
	"agentfusion/native/internal/client"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
)

type artFixture struct {
	Name     string
	Versions []string
	Draft    string
	Excluded [][]string
}

func readAF(t *testing.T) artFixture {
	t.Helper()
	raw, e := os.ReadFile("testdata/approved_artifacts.json")
	if e != nil {
		t.Fatal(e)
	}
	var f artFixture
	if e = json.Unmarshal(raw, &f); e != nil {
		t.Fatal(e)
	}
	return f
}
func TestFormalAdmission(t *testing.T) {
	f := readAF(t)
	for _, x := range f.Excluded {
		if admit(x[0], x[1]) {
			t.Fatalf("published blocked type: %s", x[0])
		}
	}
	if admit("bad.pdf", "hello") || !admit(f.Name, f.Versions[0]) || !admit("object.json", "{}") {
		t.Fatal("admission shape")
	}
}
func TestMyGoCatalogAndVersionBytes(t *testing.T) {
	c := context.Background()
	root := t.TempDir()
	f := readAF(t)
	var remote atomic.Int64
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		remote.Add(1)
		var q M
		_ = json.NewDecoder(r.Body).Decode(&q)
		m := ""
		tools := 0
		for _, mm := range q["messages"].([]any) {
			a := o(mm)
			if a["role"] == "user" {
				m = s(a["content"])
				tools = 0
			}
			if a["role"] == "tool" {
				tools++
			}
		}
		msg := M{"role": "assistant", "content": "complete"}
		finish := "stop"
		if tools == 0 {
			content := f.Draft
			deliver := false
			switch m {
			case "v1":
				content = f.Versions[0]
				deliver = true
			case "v2", "same":
				content = f.Versions[1]
				deliver = true
			}
			args, _ := json.Marshal(M{"name": f.Name, "content": content, "deliver": deliver})
			finish = "tool_calls"
			msg = M{"role": "assistant", "content": nil, "tool_calls": []any{M{"type": "function", "id": "deliver", "function": M{"name": "task_file_save", "arguments": string(args)}}}}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(M{"choices": []any{M{"message": msg, "finish_reason": finish}}})
	}))
	defer mock.Close()
	v, e := Open(c, root, mock.URL, nil)
	if e != nil {
		t.Fatal(e)
	}
	defer v.Close()
	httpd := httptest.NewServer(v)
	defer httpd.Close()
	cli, e := client.New(httpd.URL, "synthetic")
	if e != nil {
		t.Fatal(e)
	}
	sid := "owner"
	p := "/api/sessions/" + sid
	wire(t, v, "POST", "/api/sessions", M{"session_id": sid, "prompt": "/goal v1"}, 201)
	one := idle(t, v, sid)
	a := o(one["pending_review"])
	aid := s(a["artifact_id"])
	fid := s(a["file_id"])
	if aid == "" || fid == "" {
		t.Fatalf("delivery not registered (%v,%v)", one["state"], one["error"])
	}
	for _, m := range []string{"v2", "same", "draft"} {
		wire(t, v, "POST", p+"/messages", M{"content": m}, 202)
		idle(t, v, sid)
	}
	// Everything below until restart is pure local reading: no further model network.
	expected := remote.Load()
	home, e := cli.Artifacts(c)
	if e != nil || len(home.Groups) != 1 || home.Groups[0].Total != 1 || home.Groups[0].Latest[0].ArtifactID != aid {
		t.Fatal("home", home, e)
	}
	project, e := cli.ProjectArtifacts(c, "pilot-project", 0, 1, "报告")
	if e != nil || project.Total != 1 || len(project.Artifacts) != 1 || project.Artifacts[0].CurrentVersion != 2 {
		t.Fatal("project", project, e)
	}
	none, e := cli.ProjectArtifacts(c, "pilot-project", 0, 1, "no-match")
	if e != nil || none.Total != 0 {
		t.Fatal("search")
	}
	if _, e = cli.ProjectArtifacts(c, "unauthorized-project", 0, 1, ""); e == nil {
		t.Fatal("foreign project")
	}
	versions, e := cli.ArtifactVersions(c, aid)
	if e != nil || len(versions.Versions) != 2 {
		t.Fatal("version count", versions, e)
	}
	for i, tgt := range f.Versions {
		pr, e := cli.ArtifactPreview(c, aid, i+1)
		if e != nil || pr.Binary || pr.Truncated || pr.Content != tgt || pr.Version.ContentHash == "" {
			t.Fatal("preview", i, e)
		}
		b, e := cli.ArtifactRaw(c, aid, i+1)
		if e != nil || string(b) != tgt {
			t.Fatal("raw", i, e)
		}
	}
	file, e := cli.FilePreview(c, sid, fid)
	if e != nil || file.Content != f.Draft {
		t.Fatal("live draft should stay separate from immutable artifact", e)
	}
	if _, e := cli.ArtifactPreview(c, aid, 9); e == nil {
		t.Fatal("not-found version presented as success")
	}
	wire(t, v, "POST", "/api/sessions", M{"session_id": "other", "allow_empty": true}, 201)
	if stream, e := cli.PreviewStream(c, "other", fid, 0); e == nil {
		stream.Close()
		t.Fatal("foreign session file")
	}
	if remote.Load() != expected {
		t.Fatal("read-only preview booted the model")
	}
	httpd.Close()
	if e = v.Close(); e != nil {
		t.Fatal(e)
	}
	v, e = Open(c, root, mock.URL, nil)
	if e != nil {
		t.Fatal(e)
	}
	defer v.Close()
	httpd = httptest.NewServer(v)
	defer httpd.Close()
	cli, e = client.New(httpd.URL, "fixture")
	if e != nil {
		t.Fatal(e)
	}
	if b, e := cli.ArtifactRaw(c, aid, 2); e != nil || string(b) != f.Versions[1] {
		t.Fatal("reopen dropped version", e)
	}
	// Equal length tampering must not be silently accepted. The prior immutable
	// snapshot remains available; an explicit corrupt version is never substituted.
	target := filepath.Join(v.snapshotRoot(), filepath.FromSlash(versions.Versions[1].StoragePath))
	bad := []byte(f.Versions[1])
	bad[0] ^= 1
	if e = os.WriteFile(target, bad, 0600); e != nil {
		t.Fatal(e)
	}
	if _, e = cli.ArtifactRaw(c, aid, 2); e == nil {
		t.Fatal("corrupt explicit version accepted")
	}
	pr, e := cli.ArtifactPreview(c, aid, 0)
	if e != nil || !pr.Fallback || pr.AvailableVersion != 1 || pr.Content != f.Versions[0] {
		t.Fatal("fallback", pr, e)
	}
	if e = cli.ArtifactRemove(c, aid); e == nil {
		t.Fatal("unsupported removal unexpectedly succeeded")
	}
	if remote.Load() != expected {
		t.Fatal("reopened preview re-issued a generation")
	}
	if e = os.WriteFile(target, []byte(f.Versions[1]), 0600); e != nil {
		t.Fatal(e)
	}
	// Default detach keeps formal project outputs, but no longer exposes a removed
	// session's editable file space or accepts a replayed request ID.
	wire(t, v, "DELETE", p, nil, 200)
	if b, e := cli.ArtifactRaw(c, aid, 1); e != nil || string(b) != f.Versions[0] {
		t.Fatal("detached snapshot vanished", e)
	}
	if _, e := cli.Session(c, sid); e == nil {
		t.Fatal("deleted session visible")
	}
	wire(t, v, "POST", "/api/sessions", M{"session_id": sid, "prompt": "v1"}, 410)
}

var _ = fmt.Sprint
