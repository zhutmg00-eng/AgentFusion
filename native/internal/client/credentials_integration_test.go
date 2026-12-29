package client_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"agentfusion/native/internal/client"
	"agentfusion/native/internal/host"
	"agentfusion/native/internal/platform"
)

// platformCrypto adapts platform.Protect/Unprotect to host.Crypto, the same
// way cmd/agentfusion does (DESKTOP_PROTOCOL §8).
type platformCrypto struct{}

func (platformCrypto) Protect(plain []byte) ([]byte, error) {
	out, err := platform.Protect(plain)
	if err != nil {
		if errors.Is(err, platform.ErrUnsupported) {
			return nil, fmt.Errorf("%w: %v", host.ErrCryptoUnsupported, err)
		}
		return nil, err
	}
	return out, nil
}

func (platformCrypto) Unprotect(sealed []byte) ([]byte, error) {
	out, err := platform.Unprotect(sealed)
	if err != nil {
		if errors.Is(err, platform.ErrUnsupported) {
			return nil, fmt.Errorf("%w: %v", host.ErrCryptoUnsupported, err)
		}
		return nil, err
	}
	return out, nil
}

// TestCredentialBridgeDPAPIRoundTrip is the W2 end-to-end check: the real
// Node desktop entry asks the Go host (stdin/stdout crypto frames), the host
// answers with current-user DPAPI (platform), the sealed value is persisted by
// the vault, and a fresh service instance decrypts it on startup.
func TestCredentialBridgeDPAPIRoundTrip(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test launches real Node processes")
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
	if err := os.MkdirAll(filepath.Join(repoRoot, "temp"), 0o755); err != nil {
		t.Fatal(err)
	}
	dataRoot, err := os.MkdirTemp(filepath.Join(repoRoot, "temp"), "w2-cred-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dataRoot) })

	launch := func(crypto host.Crypto) (*host.Instance, *client.Client) {
		ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
		defer cancel()
		inst, err := host.Launch(ctx, host.Options{
			EntryScript: entry,
			InstallDir:  repoRoot,
			DataRoot:    dataRoot,
			Crypto:      crypto,
		})
		if err != nil {
			t.Fatalf("Launch: %v", err)
		}
		c, err := client.New(inst.BaseURL, inst.Token)
		if err != nil {
			_ = inst.Kill()
			t.Fatalf("client.New: %v", err)
		}
		return inst, c
	}
	settings := func(c *client.Client) map[string]any {
		raw, err := c.Do(context.Background(), "GET", "/api/settings", nil)
		if err != nil {
			t.Fatalf("GET /api/settings: %v", err)
		}
		var out map[string]any
		if err := json.Unmarshal(raw, &out); err != nil {
			t.Fatalf("settings JSON: %v (%s)", err, raw)
		}
		return out
	}

	const secret = "sk-dpapi-roundtrip-7f3a9c"
	if !platformCryptoAvailable() {
		t.Skip("platform DPAPI unavailable on this OS")
	}

	// 1) Save a key through the bridge: vault must report OS persistence.
	inst, c := launch(platformCrypto{})
	raw, err := c.Do(context.Background(), "PUT", "/api/settings", map[string]any{"api_key": secret})
	if err != nil {
		_ = inst.Shutdown()
		t.Fatalf("PUT /api/settings: %v", err)
	}
	if bytes.Contains(raw, []byte(secret)) {
		t.Fatalf("settings response leaked the plaintext key")
	}
	got := settings(c)
	if got["api_key_configured"] != true {
		_ = inst.Shutdown()
		t.Fatalf("api_key_configured = %v", got["api_key_configured"])
	}
	if got["credential_persistence"] != "os" {
		_ = inst.Shutdown()
		t.Fatalf("credential_persistence = %v, want os", got["credential_persistence"])
	}
	if err := inst.Shutdown(); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
	if tail := inst.StderrTail(); strings.Contains(tail, secret) {
		t.Fatalf("stderr tail leaked the plaintext key")
	}

	// 2) The data root must not contain the plaintext anywhere (DB, KV, logs).
	err = filepath.WalkDir(dataRoot, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		info, statErr := d.Info()
		if statErr != nil || info.Size() > 64<<20 {
			return statErr
		}
		buf, readErr := os.ReadFile(path)
		if readErr != nil {
			return readErr
		}
		if bytes.Contains(buf, []byte(secret)) {
			t.Errorf("plaintext key found on disk in %s", path)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk data root: %v", err)
	}

	// 3) Restart: the fresh service instance must decrypt the stored key with
	// the same user's DPAPI and report it configured with OS persistence.
	inst2, c2 := launch(platformCrypto{})
	defer func() { _ = inst2.Kill() }()
	got2 := settings(c2)
	if got2["api_key_configured"] != true || got2["credential_persistence"] != "os" {
		t.Fatalf("after restart: configured=%v persistence=%v", got2["api_key_configured"], got2["credential_persistence"])
	}
	if err := inst2.Shutdown(); err != nil {
		t.Fatalf("Shutdown 2: %v", err)
	}

	// 4) A host without Crypto (nil) must answer unavailable, so the vault
	// falls back to session-only and the plaintext never reaches the disk.
	freshRoot, err := os.MkdirTemp(filepath.Join(repoRoot, "temp"), "w2-cred-nocrypto-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(freshRoot) })
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	inst3, err := host.Launch(ctx, host.Options{EntryScript: entry, InstallDir: repoRoot, DataRoot: freshRoot})
	if err != nil {
		t.Fatalf("Launch (no crypto): %v", err)
	}
	c3, err := client.New(inst3.BaseURL, inst3.Token)
	if err != nil {
		_ = inst3.Kill()
		t.Fatalf("client.New (no crypto): %v", err)
	}
	if _, err := c3.Do(context.Background(), "PUT", "/api/settings", map[string]any{"api_key": secret}); err != nil {
		_ = inst3.Kill()
		t.Fatalf("PUT without crypto: %v", err)
	}
	raw3, err := c3.Do(context.Background(), "GET", "/api/settings", nil)
	if err != nil {
		_ = inst3.Kill()
		t.Fatalf("GET without crypto: %v", err)
	}
	var s3 map[string]any
	if err := json.Unmarshal(raw3, &s3); err != nil {
		t.Fatal(err)
	}
	if s3["credential_persistence"] == "os" {
		t.Errorf("without Crypto the vault must not claim OS persistence: %v", s3["credential_persistence"])
	}
	_ = inst3.Shutdown()
	err = filepath.WalkDir(freshRoot, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		info, statErr := d.Info()
		if statErr != nil || info.Size() > 64<<20 {
			return statErr
		}
		buf, readErr := os.ReadFile(path)
		if readErr != nil {
			return readErr
		}
		if bytes.Contains(buf, []byte(secret)) {
			t.Errorf("plaintext key written without Crypto in %s", path)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk fresh data root: %v", err)
	}
}

func platformCryptoAvailable() bool {
	_, err := platform.Protect([]byte("probe"))
	return err == nil
}
