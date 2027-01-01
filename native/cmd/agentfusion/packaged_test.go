//go:build windows && packaged

package main

import (
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"agentfusion/native/internal/host"
)

// Exercise the real desktop launcher without opening a window or using a model.
func TestPortableHost(t *testing.T) {
	root, err := filepath.Abs("../../..")
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, "dist", "AgentFusion-win64")
	if !fileExists(filepath.Join(dir, "AgentFusion.exe")) {
		t.Fatal("请先运行 npm run build")
	}
	t.Setenv("AGENTFUSION_NODE", "")
	node, err := resolveNode(flags{}, dir)
	if err != nil || node != filepath.Join(dir, "node", "node.exe") {
		t.Fatalf("无法使用随包 Node %q: %v", node, err)
	}
	temp := filepath.Join(root, "temp")
	if err := os.MkdirAll(temp, 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TMP", temp)
	t.Setenv("TEMP", temp)
	svc, err := host.Launch(t.Context(), host.Options{
		NodePath: node, InstallDir: dir, DataRoot: t.TempDir(),
		EntryScript: filepath.Join(dir, "src", "desktop", "entry.js"),
		Crypto:      dpapiCrypto{}, ExtraEnv: []string{"FUSION_GATEWAY=http://127.0.0.1:1/v1"},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := svc.Shutdown(); err != nil {
			t.Error(err)
		}
	}()
	client := http.Client{Timeout: 5 * time.Second}
	for _, check := range []struct {
		path   string
		token  bool
		status int
	}{
		{"/api/health", false, 401},
		{"/api/health", true, 200},
		{"/", true, 404},
		{"/static/app.js", true, 404},
	} {
		req, err := http.NewRequestWithContext(t.Context(), "GET", svc.BaseURL+check.path, nil)
		if err != nil {
			t.Fatal(err)
		}
		if check.token {
			req.Header.Set("Authorization", "Bearer "+svc.Token)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != check.status {
			t.Errorf("%s: got %d, want %d", check.path, resp.StatusCode, check.status)
		}
	}
}
