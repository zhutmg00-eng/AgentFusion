package migrationhost

import (
	"agentfusion/native/internal/client"
	"agentfusion/native/internal/kernel/persistence"
	"agentfusion/native/internal/kernel/sessionflow"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestM14OfflineImportActivatesInStandaloneGoDesktop(t *testing.T) {
	t.Setenv("AGENTFUSION_NODE", "not-available")
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
	defer cancel()

	var posts atomic.Int32
	var seenBody atomic.Value
	model := "import-model"
	gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodGet && r.URL.Path == "/v1/models" {
			fmt.Fprintf(w, `{"data":[{"id":%q}]}`, model)
			return
		}
		if r.Method != http.MethodPost || r.URL.Path != "/v1/chat/completions" {
			http.Error(w, "unexpected route", http.StatusBadRequest)
			return
		}
		body, e := io.ReadAll(r.Body)
		if e != nil {
			t.Error(e)
			return
		}
		posts.Add(1)
		seenBody.Store(string(body))
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":    "import-resp",
			"model": model,
			"choices": []any{map[string]any{
				"index":         0,
				"message":       map[string]any{"role": "assistant", "content": "继续完成"},
				"finish_reason": "stop",
			}},
			"usage": map[string]int{"prompt_tokens": 12, "completion_tokens": 4, "total_tokens": 16},
		})
	}))
	defer gw.Close()

	work := t.TempDir()
	src := filepath.Join(work, "legacy-copy")
	out := filepath.Join(work, "imported")
	seedCmd := exec.Command("go", "test", "-count=1", "../kernel/persistence", "-run", "^TestSeedImportSample$", "-args", "-import-sample", src)
	if b, e := seedCmd.CombinedOutput(); e != nil {
		t.Fatalf("seed import sample: %v\n%s", e, b)
	}
	// Verify empty PATH holds for the actual import and standalone desktop boot.
	t.Setenv("PATH", "")
	rep, err := persistence.ImportOfflineDesktop(ctx, src, out, persistence.DesktopImportOptions{
		Project:  "p",
		Provider: "custom",
		Endpoint: gw.URL + "/v1",
		Model:    model,
		Protocol: "openai-completions",
	})
	if err != nil {
		t.Fatalf("ImportOfflineDesktop: %v", err)
	}
	if rep.Stage != "complete" || rep.Sessions != 2 || rep.Cursor != 110 || rep.ActiveBranches != 1 {
		t.Fatalf("unexpected import report: %+v", rep)
	}

	desktopRoot := filepath.Join(out, "desktop")
	o := Options{
		Standalone: true,
		DataRoot:   desktopRoot,
		Version:    "0.4.1",
		Open: func(c context.Context, root, _ string, pub func(string, string, string, any, bool) error) (App, error) {
			return sessionflow.OpenDesktop(c, root, syntheticM15Vault{}, pub)
		},
	}
	var p *Instance
	var c *client.Client
	boot := func() {
		t.Helper()
		p = startStandalone(t, o)
		var e error
		c, e = client.New(p.BaseURL, p.Token)
		if e != nil {
			t.Fatal(e)
		}
	}
	boot()

	// Pre-import cursors must return 409 cursor_predates_import instead of silently clamping.
	for _, check := range []struct {
		path   string
		lastID string
	}{
		{"/api/events?after_seq=1", ""},
		{"/api/events", "1"},
		{"/api/thread/session:alpha/events?after_seq=1", ""},
	} {
		req, e := http.NewRequestWithContext(ctx, http.MethodGet, p.BaseURL+check.path, nil)
		if e != nil {
			t.Fatal(e)
		}
		req.Header.Set("Authorization", "Bearer "+p.Token)
		if check.lastID != "" {
			req.Header.Set("Last-Event-ID", check.lastID)
		}
		resp, e := http.DefaultClient.Do(req)
		if e != nil {
			t.Fatal(e)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusConflict {
			t.Fatalf("%s expected 409, got %d: %s", check.path, resp.StatusCode, body)
		}
		var payload struct {
			Error           string `json:"error"`
			BaseSeq         uint64 `json:"base_seq"`
			RefreshRequired bool   `json:"refresh_required"`
		}
		if json.Unmarshal(body, &payload) != nil || payload.Error != "cursor_predates_import" || payload.BaseSeq != 110 || !payload.RefreshRequired {
			t.Fatalf("%s unexpected conflict body: %s", check.path, body)
		}
	}

	// Cursor at the imported frontier (110) succeeds.
	historyRequest(t, p, "/api/thread/session:alpha/events?after_seq=110", []string{p.Token}, http.StatusOK)

	// Verify imported session metadata and read-only guard.
	rawSession, err := c.Do(ctx, http.MethodGet, "/api/sessions/alpha", nil)
	if err != nil {
		t.Fatal(err)
	}
	var snap struct {
		ID       string `json:"id"`
		Imported bool   `json:"imported"`
		Source   string `json:"source"`
		ReadOnly string `json:"read_only"`
		Files    []struct {
			FileID string `json:"file_id"`
			Path   string `json:"path"`
		} `json:"files"`
	}
	if err := json.Unmarshal(rawSession, &snap); err != nil {
		t.Fatal(err)
	}
	if snap.ID != "alpha" || !snap.Imported || snap.Source != "offline_import" || snap.ReadOnly != "session" {
		t.Fatalf("unexpected imported snapshot: %+v", snap)
	}

	// Binary imported attachment preserves exact bytes via PreviewStream.
	var binID string
	for _, f := range snap.Files {
		if strings.HasSuffix(f.Path, "source.txt") {
			binID = f.FileID
			break
		}
	}
	if binID == "" {
		t.Fatalf("missing imported source.txt attachment in %+v", snap.Files)
	}
	rc, err := c.PreviewStream(ctx, "alpha", binID, 0)
	if err != nil {
		t.Fatal(err)
	}
	gotBin, err := io.ReadAll(rc)
	rc.Close()
	if err != nil || !bytes.Equal(gotBin, []byte{0xff, 0x00, 0x72, 0xfe}) {
		t.Fatalf("binary attachment mismatch: %x err=%v", gotBin, err)
	}

	// Bind credentials and continue the imported session; only active kernel branch is sent.
	prov, base, key := "custom", gw.URL+"/v1", "synthetic-new-key"
	if _, err := c.UpdateSettings(ctx, client.UpdateSettingsRequest{Provider: &prov, GatewayURL: &base, APIKey: &key}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Do(ctx, http.MethodPost, "/api/sessions/alpha/messages", map[string]any{"content": "继续追问"}); err != nil {
		t.Fatal(err)
	}
	for ctx.Err() == nil {
		s, e := c.Session(ctx, "alpha")
		if e != nil {
			t.Fatal(e)
		}
		if !s.Busy {
			if s.Error != nil {
				t.Fatalf("imported continuation failed: %s", *s.Error)
			}
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	wire, _ := seenBody.Load().(string)
	if posts.Load() != 1 || !strings.Contains(wire, "kept-root") || !strings.Contains(wire, "kept-branch") || strings.Contains(wire, "not-live-sibling") {
		t.Fatalf("branch projection mismatch: posts=%d body=%s", posts.Load(), wire)
	}

	// Restart must keep imported session and continuation with zero model replay.
	if err := p.Shutdown(); err != nil {
		t.Fatal(err)
	}
	boot()
	after, err := c.Session(ctx, "alpha")
	if err != nil {
		t.Fatal(err)
	}
	if after.Busy || posts.Load() != 1 {
		t.Fatalf("unexpected post-restart state: busy=%v posts=%d", after.Busy, posts.Load())
	}
}
