//go:build windows && packaged

package main

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"agentfusion/native/internal/client"
	"agentfusion/native/internal/host"
)

// Exercise the portable launcher with only a loopback provider and private data.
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
	var posts atomic.Int32
	gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models":
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, `{"data":[{"id":"gpt-5-mock","object":"model"}]}`)
		case "/v1/chat/completions":
			if !strings.HasPrefix(r.UserAgent(), "Go-http-client/") {
				t.Error("portable model request did not use Go")
			}
			posts.Add(1)
			clickReply(w, "openai-completions", 2)
		default:
			w.WriteHeader(404)
		}
	}))
	defer gw.Close()
	dataRoot := t.TempDir()
	svc, err := host.Launch(t.Context(), host.Options{
		NodePath: node, InstallDir: dir, DataRoot: dataRoot, GoModels: true,
		EntryScript: filepath.Join(dir, "src", "desktop", "entry.js"),
		Crypto:      dpapiCrypto{}, ExtraEnv: []string{"FUSION_GATEWAY=" + gw.URL + "/v1"},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := svc.Shutdown(); err != nil {
			t.Error(err)
		}
	}()
	httpClient := http.Client{Timeout: 5 * time.Second}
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
		resp, err := httpClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != check.status {
			t.Errorf("%s: got %d, want %d", check.path, resp.StatusCode, check.status)
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	api, err := client.New(svc.BaseURL, svc.Token)
	if err != nil {
		t.Fatal(err)
	}
	provider, url, model := "custom", gw.URL+"/v1", "gpt-5-mock"
	if _, err = api.UpdateSettings(ctx, client.UpdateSettingsRequest{Provider: &provider, GatewayURL: &url}); err != nil {
		t.Fatal(err)
	}
	if _, err = api.UpdateSettings(ctx, client.UpdateSettingsRequest{Model: &model}); err != nil {
		t.Fatal(err)
	}
	if err = svc.Shutdown(); err != nil {
		t.Fatal(err)
	}

	// Restart with ordinary production flags and the saved synthetic connection.
	f := parseFlagsFrom([]string{"--install-dir", dir, "--data-root", dataRoot, "--packaged"})
	if f.parseErr != nil {
		t.Fatal(f.parseErr)
	}
	_, launch, err := backendFor(f)
	if err != nil {
		t.Fatal(err)
	}
	service, err := launch(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer service.Close()
	defer service.Shutdown()
	api, err = client.New(service.BaseURL, service.Token)
	if err != nil {
		t.Fatal(err)
	}
	health, err := api.Health(ctx)
	if err != nil || health.Gateway.ModelTransport != "go" || health.Gateway.URL != url {
		t.Fatal("portable model settings did not survive restart", err)
	}
	s, err := api.CreateSession(ctx, client.CreateSessionRequest{Prompt: "合成验证", Title: "便携包回归", ReadOnly: "session", Model: model})
	if err != nil {
		t.Fatal(err)
	}
	for ctx.Err() == nil {
		d, err := api.Session(ctx, s.SessionID)
		if err != nil {
			t.Fatal(err)
		}
		if !d.Busy && len(d.Messages) >= 2 && strings.Contains(d.Messages[len(d.Messages)-1].Content, "verified native click") {
			if posts.Load() != 1 {
				t.Fatalf("unexpected POST count: %d", posts.Load())
			}
			return
		}
		time.Sleep(30 * time.Millisecond)
	}
	t.Fatal("portable session did not finish")
}
