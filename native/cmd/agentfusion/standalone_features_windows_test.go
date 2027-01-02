//go:build windows

package main

import (
	"agentfusion/native/internal/client"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func syntheticPNG(t *testing.T) ([]byte, string) {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 2, 2))
	img.Set(0, 0, color.RGBA{R: 0x12, G: 0x34, B: 0x56, A: 0xff})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	b := buf.Bytes()
	return b, base64.StdEncoding.EncodeToString(b)
}

func startStandaloneForFeatureTest(t *testing.T, ctx context.Context, root string) (*client.Client, func() error, func() (*client.Client, error)) {
	t.Helper()
	args := []string{"--data-root", root}
	if !standaloneBuild {
		args = append(args, "--go-backend")
	}
	fl := parseFlagsFrom(args)
	if fl.parseErr != nil {
		t.Fatal(fl.parseErr)
	}
	_, launch, err := backendFor(fl)
	if err != nil {
		t.Fatal(err)
	}
	var svc *appServiceHolder
	start := func() (*client.Client, error) {
		s, e := launch(ctx)
		if e != nil {
			return nil, e
		}
		if s.PID != os.Getpid() {
			_ = s.Shutdown()
			t.Fatal("standalone backend not running in-process")
		}
		svc = &appServiceHolder{shutdown: s.Shutdown}
		return client.New(s.BaseURL, s.Token)
	}
	c, err := start()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if svc != nil {
			_ = svc.shutdown()
		}
	})
	shutdown := func() error {
		if svc == nil {
			return nil
		}
		s := svc
		svc = nil
		return s.shutdown()
	}
	return c, shutdown, start
}

type appServiceHolder struct{ shutdown func() error }

func waitSessionIdle(t *testing.T, ctx context.Context, c *client.Client, sid string) *client.Session {
	t.Helper()
	for ctx.Err() == nil {
		s, err := c.Session(ctx, sid)
		if err != nil {
			t.Fatal(err)
		}
		if !s.Busy {
			return s
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("timed out waiting for session idle")
	return nil
}

func TestGoDesktopImagesAndVisionGuard(t *testing.T) {
	t.Setenv("PATH", "")
	t.Setenv("AGENTFUSION_NODE", "not-available")
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
	defer cancel()

	rawPNG, b64PNG := syntheticPNG(t)
	var posts atomic.Int32
	var imageBlocks atomic.Int32
	gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/v1/models" {
			io.WriteString(w, `{"data":[{"id":"plain-text-only"},{"id":"gpt-4o"}]}`)
			return
		}
		body, _ := io.ReadAll(r.Body)
		posts.Add(1)
		if strings.Contains(string(body), "data:image/png;base64,"+b64PNG) {
			imageBlocks.Add(1)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":    "img-resp",
			"model": "ok",
			"choices": []any{map[string]any{
				"index":         0,
				"message":       map[string]any{"role": "assistant", "content": "已收到"},
				"finish_reason": "stop",
			}},
		})
	}))
	defer gw.Close()

	root := filepath.Join(t.TempDir(), "img-desktop")
	c, shutdown, restart := startStandaloneForFeatureTest(t, ctx, root)

	prov, base, key, textModel := "custom", gw.URL+"/v1", "synthetic-img-key", "plain-text-only"
	if _, err := c.UpdateSettings(ctx, client.UpdateSettingsRequest{Provider: &prov, GatewayURL: &base, APIKey: &key, Model: &textModel}); err != nil {
		t.Fatal(err)
	}

	// Non-vision model rejects image upload with 409 VISION_MODEL_REQUIRED and 0 model POSTs.
	reqBody := map[string]any{
		"prompt": "分析这张图",
		"images": []any{map[string]any{"name": "sample.png", "mime_type": "image/png", "data_base64": b64PNG}},
	}
	httpReq, err := c.NewRequest(ctx, http.MethodPost, "/api/sessions", reqBody)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(httpReq)
	if err != nil {
		t.Fatal(err)
	}
	conflictBody, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusConflict || !strings.Contains(string(conflictBody), "VISION_MODEL_REQUIRED") || !strings.Contains(string(conflictBody), "gpt-4o") {
		t.Fatalf("expected 409 VISION_MODEL_REQUIRED with gpt-4o, got %d: %s", resp.StatusCode, conflictBody)
	}
	if posts.Load() != 0 {
		t.Fatalf("expected 0 model POSTs on vision conflict, got %d", posts.Load())
	}

	// strip_images allows continuing on text-only model with 0 image blocks sent.
	reqBody["image_policy"] = "strip_images"
	strippedRaw, err := c.Do(ctx, http.MethodPost, "/api/sessions", reqBody)
	if err != nil {
		t.Fatal(err)
	}
	var stripped struct{ ID string }
	if err := json.Unmarshal(strippedRaw, &stripped); err != nil {
		t.Fatal(err)
	}
	waitSessionIdle(t, ctx, c, stripped.ID)
	if posts.Load() != 1 || imageBlocks.Load() != 0 {
		t.Fatalf("strip_images expected 1 POST and 0 image blocks, got posts=%d img=%d", posts.Load(), imageBlocks.Load())
	}

	// Switch to vision model gpt-4o and send PNG.
	visionModel := "gpt-4o"
	if _, err := c.UpdateSettings(ctx, client.UpdateSettingsRequest{Model: &visionModel}); err != nil {
		t.Fatal(err)
	}
	delete(reqBody, "image_policy")
	visionRaw, err := c.Do(ctx, http.MethodPost, "/api/sessions", reqBody)
	if err != nil {
		t.Fatal(err)
	}
	var created struct{ ID string }
	if err := json.Unmarshal(visionRaw, &created); err != nil {
		t.Fatal(err)
	}
	waitSessionIdle(t, ctx, c, created.ID)
	if posts.Load() != 2 || imageBlocks.Load() != 1 {
		t.Fatalf("vision model expected 2 POSTs and 1 image block, got posts=%d img=%d", posts.Load(), imageBlocks.Load())
	}

	checkImageDownload := func(cl *client.Client) {
		t.Helper()
		rawSnap, err := cl.Do(ctx, http.MethodGet, "/api/sessions/"+created.ID, nil)
		if err != nil {
			t.Fatal(err)
		}
		var snap struct {
			Files []struct {
				FileID string `json:"file_id"`
				Name   string `json:"name"`
			} `json:"files"`
		}
		if err := json.Unmarshal(rawSnap, &snap); err != nil {
			t.Fatal(err)
		}
		if len(snap.Files) != 1 || snap.Files[0].Name != "sample.png" {
			t.Fatalf("unexpected image files metadata: %+v", snap.Files)
		}
		rc, err := cl.PreviewStream(ctx, created.ID, snap.Files[0].FileID, 0)
		if err != nil {
			t.Fatal(err)
		}
		got, err := io.ReadAll(rc)
		rc.Close()
		if err != nil || !bytes.Equal(got, rawPNG) {
			t.Fatalf("downloaded PNG bytes mismatch: len=%d err=%v", len(got), err)
		}
	}
	checkImageDownload(c)

	// Restart preserves image bytes with zero replay.
	if err := shutdown(); err != nil {
		t.Fatal(err)
	}
	c, err = restart()
	if err != nil {
		t.Fatal(err)
	}
	checkImageDownload(c)
	if posts.Load() != 2 {
		t.Fatalf("unexpected replay after restart: posts=%d", posts.Load())
	}
}

func TestGoDesktopNativeSwarmBoard(t *testing.T) {
	t.Setenv("PATH", "")
	t.Setenv("AGENTFUSION_NODE", "not-available")
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()

	var posts atomic.Int32
	var sawPrematureReject, sawNoWriteToolOffered atomic.Bool
	gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/v1/models" {
			io.WriteString(w, `{"data":[{"id":"swarm-model"}]}`)
			return
		}
		body, _ := io.ReadAll(r.Body)
		posts.Add(1)
		var q struct {
			Tools []struct {
				Function struct{ Name string }
			}
			Messages []struct {
				Role    string
				Content json.RawMessage
			}
		}
		if err := json.Unmarshal(body, &q); err != nil {
			t.Error(err)
			return
		}
		isCoordinator := false
		hasWriteTool := false
		for _, tl := range q.Tools {
			if tl.Function.Name == "swarm_add_worker" {
				isCoordinator = true
			}
			if tl.Function.Name == "task_file_save" || tl.Function.Name == "write" || tl.Function.Name == "edit" {
				hasWriteTool = true
			}
		}
		if isCoordinator && !hasWriteTool {
			sawNoWriteToolOffered.Store(true)
		}
		// Child subagent (worker or verifier).
		if !isCoordinator {
			text := string(body)
			reply := "已完成只读核查，确认关键证据一致。"
			if strings.Contains(text, "verdict") {
				reply = `{"verdict":"pass","reason":"已独立核对只读证据，符合要求"}`
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":    "child-resp",
				"model": "swarm-model",
				"choices": []any{map[string]any{
					"index":         0,
					"message":       map[string]any{"role": "assistant", "content": reply},
					"finish_reason": "stop",
				}},
			})
			return
		}
		var results []string
		for _, m := range q.Messages {
			if m.Role == "tool" {
				var s string
				if json.Unmarshal(m.Content, &s) != nil {
					s = string(m.Content)
				}
				results = append(results, s)
			}
		}
		msg := map[string]any{"role": "assistant", "content": "协作已完成"}
		finish := "stop"
		callTool := func(id, name string, args map[string]any) {
			raw, _ := json.Marshal(args)
			msg = map[string]any{
				"role": "assistant",
				"tool_calls": []any{map[string]any{
					"id":   id,
					"type": "function",
					"function": map[string]any{
						"name":      name,
						"arguments": string(raw),
					},
				}},
			}
			finish = "tool_calls"
		}
		if strings.Contains(string(body), "越权写入测试") {
			callTool("sw-bad", "task_file_save", map[string]any{"name": "bad.txt", "content": "nope", "deliver": false})
		} else {
			switch len(results) {
			case 0:
				callTool("sw-1", "swarm_add_worker", map[string]any{"name": "reader1", "role": "worker", "brief": "只读检查项目说明"})
			case 1:
				// Premature finish before independent verifier pass must be rejected.
				callTool("sw-2", "swarm_finish", map[string]any{"summary": "过早收尾"})
			case 2:
				if strings.Contains(results[1], "未验证最新成员结果") {
					sawPrematureReject.Store(true)
				}
				callTool("sw-3", "swarm_add_worker", map[string]any{"name": "checker1", "role": "verifier", "brief": "独立核对 reader1 结论"})
			case 3:
				callTool("sw-4", "swarm_finish", map[string]any{"summary": "已通过独立验证并完成只读协作"})
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":    "coord-resp",
			"model": "swarm-model",
			"choices": []any{map[string]any{
				"index":         0,
				"message":       msg,
				"finish_reason": finish,
			}},
		})
	}))
	defer gw.Close()

	root := filepath.Join(t.TempDir(), "swarm-desktop")
	c, shutdown, restart := startStandaloneForFeatureTest(t, ctx, root)

	prov, base, key := "custom", gw.URL+"/v1", "synthetic-swarm-key"
	if _, err := c.UpdateSettings(ctx, client.UpdateSettingsRequest{Provider: &prov, GatewayURL: &base, APIKey: &key}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.SetApprovalMode(ctx, "ask"); err != nil {
		t.Fatal(err)
	}
	created, err := c.CreateSession(ctx, client.CreateSessionRequest{Prompt: "/swarm 核对项目文档", Preset: "collaborate"})
	if err != nil {
		t.Fatal(err)
	}

	// Approve the 3 legitimate board actions: worker, verifier, finish.
	approved := 0
	for ctx.Err() == nil {
		list, err := c.Approvals(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, a := range list.Approvals {
			if a.SessionID == created.ID && a.Status == "pending" {
				if _, err := c.DecideApproval(ctx, a.ID, "allow", "once", "user"); err != nil {
					t.Fatal(err)
				}
				approved++
			}
		}
		s, err := c.Session(ctx, created.ID)
		if err != nil {
			t.Fatal(err)
		}
		if !s.Busy {
			if s.Error != nil {
				rawSnap, _ := c.Do(ctx, http.MethodGet, "/api/sessions/"+created.ID, nil)
				t.Fatalf("swarm session failed: %s (approved=%d, snap=%s)", *s.Error, approved, rawSnap)
			}
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if approved != 3 || !sawPrematureReject.Load() || !sawNoWriteToolOffered.Load() {
		t.Fatalf("unexpected swarm checks: approved=%d prematureReject=%v noWriteOffered=%v", approved, sawPrematureReject.Load(), sawNoWriteToolOffered.Load())
	}

	// Verify attempting an unlisted write tool during /swarm is blocked by the frozen allowlist.
	denied, err := c.CreateSession(ctx, client.CreateSessionRequest{Prompt: "/swarm 越权写入测试", Preset: "collaborate"})
	if err != nil {
		t.Fatal(err)
	}
	ds := waitSessionIdle(t, ctx, c, denied.ID)
	if ds.Error == nil {
		t.Fatal("expected unlisted write tool during swarm to fail turn")
	}

	verifyBoard := func(cl *client.Client) {
		t.Helper()
		rawSnap, err := cl.Do(ctx, http.MethodGet, "/api/sessions/"+created.ID, nil)
		if err != nil {
			t.Fatal(err)
		}
		var snap struct {
			Swarm *struct {
				Status    string `json:"status"`
				Isolation string `json:"isolation"`
				Summary   string `json:"summary"`
				Members   []struct {
					Name  string `json:"name"`
					Role  string `json:"role"`
					State string `json:"state"`
				} `json:"members"`
			} `json:"swarm"`
		}
		if err := json.Unmarshal(rawSnap, &snap); err != nil {
			t.Fatal(err)
		}
		if snap.Swarm == nil || snap.Swarm.Status != "done" || snap.Swarm.Isolation != "drafts" || len(snap.Swarm.Members) != 3 {
			t.Fatalf("unexpected board state: %+v", snap.Swarm)
		}
	}
	verifyBoard(c)
	postCount := posts.Load()

	// Restart preserves finalized board with zero replay.
	if err := shutdown(); err != nil {
		t.Fatal(err)
	}
	c, err = restart()
	if err != nil {
		t.Fatal(err)
	}
	verifyBoard(c)
	if posts.Load() != postCount {
		t.Fatalf("unexpected replay after restart: before=%d after=%d", postCount, posts.Load())
	}
}
