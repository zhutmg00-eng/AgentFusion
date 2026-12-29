package client_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"agentfusion/native/internal/client"
	"agentfusion/native/internal/host"
)

// TestRealDesktopEntry launches the real Node desktop entry (W1-A) through the
// Go host (W1-B) and verifies the HTTP client can reach the authenticated API.
// It skips when node or the entry script is unavailable.
func TestRealDesktopEntry(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test launches a real Node process")
	}
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node not on PATH")
	}
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	repoRoot := filepath.Clean(filepath.Join(wd, "..", "..", ".."))
	entry := filepath.Join(repoRoot, "src", "desktop", "entry.js")
	if _, err := os.Stat(entry); err != nil {
		t.Skipf("desktop entry not present: %v", err)
	}
	pkgRaw, err := os.ReadFile(filepath.Join(repoRoot, "package.json"))
	if err != nil {
		t.Fatal(err)
	}
	var pkg struct {
		Version string `json:"version"`
	}
	if err := json.Unmarshal(pkgRaw, &pkg); err != nil {
		t.Fatal(err)
	}

	// Keep the data root on the same drive as the checkout (C: is rejected by
	// the desktop data-root policy) and inside the git-ignored temp/ directory.
	tempBase := filepath.Join(repoRoot, "temp")
	if err := os.MkdirAll(tempBase, 0o755); err != nil {
		t.Fatal(err)
	}
	dataRoot, err := os.MkdirTemp(tempBase, "w1-e2e-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dataRoot) })

	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()

	inst, err := host.Launch(ctx, host.Options{
		EntryScript: entry,
		InstallDir:  repoRoot,
		DataRoot:    dataRoot,
	})
	if err != nil {
		t.Fatalf("Launch: %v", err)
	}
	stopped := false
	t.Cleanup(func() {
		if !stopped {
			_ = inst.Kill()
		}
	})

	if inst.Port <= 0 || inst.Port > 65535 {
		t.Fatalf("port = %d", inst.Port)
	}
	if inst.InstanceID == "" {
		t.Fatal("instanceId is empty")
	}
	if inst.Version != pkg.Version {
		t.Fatalf("version = %q, want %q", inst.Version, pkg.Version)
	}
	if inst.BaseURL != "http://127.0.0.1:"+itoa(inst.Port) {
		t.Fatalf("baseURL = %q", inst.BaseURL)
	}
	if len(inst.Token) != 64 {
		t.Fatalf("token length = %d", len(inst.Token))
	}

	c, err := client.New(inst.BaseURL, inst.Token)
	if err != nil {
		t.Fatalf("client.New: %v", err)
	}
	health, err := c.Health(ctx)
	if err != nil {
		t.Fatalf("Health: %v", err)
	}
	if !strings.EqualFold(filepath.Clean(health.DataRoot), filepath.Clean(dataRoot)) &&
		!samePath(health.DataRoot, dataRoot) {
		t.Fatalf("health.data_root = %q, want %q", health.DataRoot, dataRoot)
	}
	if health.Version != pkg.Version {
		t.Fatalf("health.version = %q, want %q", health.Version, pkg.Version)
	}

	// A wrong token must be rejected as unauthorized.
	bad, err := client.New(inst.BaseURL, strings.Repeat("0", 64))
	if err != nil {
		t.Fatalf("client.New(bad): %v", err)
	}
	if _, err := bad.Health(ctx); err == nil {
		t.Fatal("Health with wrong token succeeded")
	} else {
		var ce *client.Error
		if !errors.As(err, &ce) || ce.Kind != client.KindUnauthorized {
			t.Fatalf("wrong token error = %v (kind %v)", err, ce)
		}
	}

	if err := inst.Shutdown(); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
	stopped = true
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	return string(buf[i:])
}

func samePath(a, b string) bool {
	ca := strings.ToLower(filepath.Clean(a))
	cb := strings.ToLower(filepath.Clean(b))
	return ca == cb
}
