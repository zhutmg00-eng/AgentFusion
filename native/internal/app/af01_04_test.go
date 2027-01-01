package app

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"agentfusion/native/internal/client"
	"agentfusion/native/internal/views"
)

func testPNGBytes(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 16, 16))
	img.Set(8, 8, color.RGBA{0, 102, 255, 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// TestControllerAF01ToAF04RoundTrip exercises the real client + controller against
// an httptest server covering:
// - AF01: file drop image staging + 409 VISION_MODEL_REQUIRED -> VisionChoice dialog
// - AF02: reference search/resolve + 409 REFERENCE_STALE -> StaleRefChoice dialog
// - AF03: TurnChangeDiff fetch populates DiffPreview hunks
// - AF04: RevalidateGoalCriterion updates GoalChecklist and detailSignature
func TestControllerAF01ToAF04RoundTrip(t *testing.T) {
	var sawConfirmStale bool
	var sawVisionSwitch string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == "GET" && r.URL.Path == "/api/references/search":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"query": r.URL.Query().Get("q"),
				"items": []map[string]any{
					{"id": "project:a/newtask.go", "kind": "project_file", "name": "newtask.go", "dir": "a", "path": "a/newtask.go", "display_path": "a/newtask.go", "duplicate_name": true},
				},
			})
		case r.Method == "POST" && r.URL.Path == "/api/references/resolve":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"references": []map[string]any{
					{"id": "project:a/newtask.go#20-45", "kind": "project_file", "label": "a/newtask.go#20-45", "path": "a/newtask.go", "display_path": "a/newtask.go", "start_line": 20, "end_line": 45, "line_count": 26, "total_lines": 60, "content_hash": "abc123"},
				},
			})
		case r.Method == "POST" && r.URL.Path == "/api/sessions/s1/messages":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			if imgs, ok := body["images"].([]any); ok && len(imgs) > 0 && body["model"] == nil {
				w.WriteHeader(409)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"error":         "当前模型不支持图片输入",
					"code":          "VISION_MODEL_REQUIRED",
					"model":         "mock/text",
					"vision_models": []map[string]any{{"id": "mock/vision", "display_name": "Vision"}},
				})
				return
			}
			if refs, ok := body["references"].([]any); ok && len(refs) > 0 && body["confirm_stale"] != true {
				w.WriteHeader(409)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"error":            "引用的文件已发生变化",
					"code":             "REFERENCE_STALE",
					"stale_references": []map[string]any{{"path": "a/newtask.go", "reason": "modified", "message": "文件内容已变更"}},
				})
				return
			}
			if m, ok := body["model"].(string); ok {
				sawVisionSwitch = m
			}
			if body["confirm_stale"] == true {
				sawConfirmStale = true
			}
			w.WriteHeader(202)
			_ = json.NewEncoder(w).Encode(map[string]any{"status": "accepted", "session_id": "s1"})
		case r.Method == "GET" && strings.HasSuffix(r.URL.Path, "/changes/t1/diff"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"session_id":     "s1",
				"turn_id":        "t1",
				"capture_status": "complete",
				"summary_state":  "has_changes",
				"entry": map[string]any{
					"id": "chg_1", "path": "widget.go", "change_type": "modified",
					"attribution": "controlled", "attribution_label": "受控工具写入",
					"diff_status": "ok", "additions": 1, "deletions": 1,
					"hunks": []map[string]any{
						{"header": "@@ -4,1 +4,1 @@", "lines": []map[string]any{
							{"type": "del", "old_line": 4, "text": "show := true"},
							{"type": "add", "new_line": 4, "text": "show := false"},
						}},
					},
				},
			})
		case r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/goal/criteria/c1/revalidate"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"checklist": map[string]any{
					"contract_status": "agreed", "total": 3, "passed": 1, "pending": 2, "stale": 1, "label": "1/3",
					"items": []map[string]any{
						{"id": "c1", "description": "单测", "status": "pending", "stale": true, "reason": "用户标记需重新验证"},
					},
				},
			})
		default:
			w.WriteHeader(200)
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	defer srv.Close()

	api, err := client.New(srv.URL, "")
	if err != nil {
		t.Fatal(err)
	}
	c := New(Options{
		Post: func(fn func()) { fn() },
	})
	c.mu.Lock()
	c.api = api
	c.conn = views.ConnOnline
	c.selected = "s1"
	c.sessions["s1"] = fetchedSession{Title: "测试", State: "idle", GoalMode: true}
	c.mu.Unlock()
	c.model.SelectSession("s1")

	// AF01: stage dropped PNG file from disk via actionAddImageFiles
	tmpImg := filepath.Join(t.TempDir(), "shot.png")
	if err := os.WriteFile(tmpImg, testPNGBytes(t), 0644); err != nil {
		t.Fatal(err)
	}
	c.actionAddImageFiles([]string{tmpImg})
	waitFor(t, "draft image staged", func() bool { return len(c.model.DraftImages.Peek()) == 1 })

	// Submit with image to text-only server -> 409 VISION_MODEL_REQUIRED populates VisionChoice, keeps draft
	img := c.model.DraftImages.Peek()[0]
	c.actionSubmitFull(views.MessageSubmit{Text: "看图", Images: []views.DraftImage{img}})
	waitFor(t, "vision choice opened", func() bool { return c.model.VisionChoice.Peek() != nil })
	if len(c.model.DraftImages.Peek()) != 1 {
		t.Fatalf("draft image must remain after 409 vision conflict")
	}

	// Retry with switched vision model -> succeeds
	c.actionSubmitFull(views.MessageSubmit{Text: "看图", Images: []views.DraftImage{img}, Model: "mock/vision"})
	waitFor(t, "vision switch accepted", func() bool { return sawVisionSwitch == "mock/vision" })

	// AF02: search & resolve, then 409 REFERENCE_STALE -> StaleRefChoice -> confirm_stale succeeds
	cands, err := c.searchReferences(context.Background(), "p1", "s1", "newtask")
	if err != nil || len(cands) != 1 || cands[0].Dir != "a" {
		t.Fatalf("unexpected search result: %+v err=%v", cands, err)
	}
	resolved, err := c.resolveReference(context.Background(), "p1", "s1", views.DraftReference{Kind: "project_file", Path: "a/newtask.go", StartLine: 20, EndLine: 45})
	if err != nil || resolved.LineCount != 26 || resolved.ContentHash != "abc123" {
		t.Fatalf("unexpected resolve result: %+v err=%v", resolved, err)
	}
	c.actionSubmitFull(views.MessageSubmit{Text: "核对", References: []views.DraftReference{resolved}})
	waitFor(t, "stale ref dialog opened", func() bool { return c.model.StaleRefChoice.Peek() != nil })
	c.actionSubmitFull(views.MessageSubmit{Text: "核对", References: []views.DraftReference{resolved}, ConfirmStale: true})
	waitFor(t, "confirm_stale accepted", func() bool { return sawConfirmStale })

	// AF03: open diff populates DiffPreview hunks
	c.actionOpenDiff("t1", "chg_1")
	waitFor(t, "diff preview loaded", func() bool {
		dp := c.model.DiffPreview.Peek()
		return dp != nil && !dp.Loading && len(dp.Hunks) == 1 && dp.Entry.Path == "widget.go"
	})

	// AF04: revalidate goal criterion updates cached checklist
	c.actionRevalidateGoal("c1")
	waitFor(t, "goal checklist revalidated", func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		gc := c.sessions["s1"].GoalChecklist
		return gc != nil && gc.Label == "1/3" && gc.Stale == 1
	})
}
