package sessionflow

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// The desktop agent sees read_skill with the four office guides and gets the
// guide (with its absolute script directory) back when it calls it.
func TestDesktopReadSkill(t *testing.T) {
	var step atomic.Int32
	var toolSpec, toolResultText atomic.Value
	gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/v1/models" {
			_, _ = io.WriteString(w, `{"data":[{"id":"deepseek-v4.1-flash"}]}`)
			return
		}
		var q M
		_ = json.NewDecoder(r.Body).Decode(&q)
		raw, _ := json.Marshal(q["tools"])
		if strings.Contains(string(raw), "read_skill") {
			toolSpec.Store(string(raw))
		}
		if step.Add(1) == 1 {
			args, _ := json.Marshal(M{"name": "pdf"})
			_ = json.NewEncoder(w).Encode(M{"id": "r1", "model": "deepseek-v4.1-flash", "choices": []any{M{"index": 0, "message": M{"role": "assistant", "content": nil, "tool_calls": []any{
				M{"id": "tc-1", "type": "function", "function": M{"name": "read_skill", "arguments": string(args)}},
			}}, "finish_reason": "tool_calls"}}})
			return
		}
		msgs, _ := json.Marshal(q["messages"])
		toolResultText.Store(string(msgs))
		_ = json.NewEncoder(w).Encode(M{"id": "r2", "model": "deepseek-v4.1-flash", "choices": []any{M{"index": 0, "message": M{"role": "assistant", "content": "好了"}, "finish_reason": "stop"}}})
	}))
	defer gw.Close()
	root, work := t.TempDir(), t.TempDir()
	srv, err := OpenDesktop(context.Background(), root, fakeVault{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	wire(t, srv, "PUT", "/api/settings", M{"provider": "custom", "gateway_url": gw.URL + "/v1", "api_key": "synthetic-test-key"}, 200)
	wire(t, srv, "POST", "/api/projects", M{"root_path": work}, 201)
	created := wire(t, srv, "POST", "/api/sessions", M{"prompt": "把这几个 PDF 合并"}, 201)
	sid := s(created["id"])
	for deadline := time.Now().Add(15 * time.Second); time.Now().Before(deadline); time.Sleep(15 * time.Millisecond) {
		snap := wire(t, srv, "GET", "/api/sessions/"+sid, nil, 200)
		if snap["busy"] != true {
			if snap["error"] != nil {
				t.Fatalf("turn failed: %v", snap["error"])
			}
			break
		}
	}
	spec, _ := toolSpec.Load().(string)
	for _, n := range []string{"docx", "pdf", "pptx", "xlsx"} {
		if !strings.Contains(spec, n) {
			t.Fatalf("read_skill spec lacks %s: %s", n, spec)
		}
	}
	got, _ := toolResultText.Load().(string)
	if !strings.Contains(got, "pypdf") || !strings.Contains(got, strings.ReplaceAll(filepath.Join(root, "builtin-skills"), `\`, `\\`)) {
		t.Fatalf("guide not returned to the model: %.600s", got)
	}
}
