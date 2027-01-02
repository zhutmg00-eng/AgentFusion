package sessionflow

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"agentfusion/native/internal/kernel/execution"
)

func tinyPNG(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 2, 2))
	img.Set(0, 0, color.RGBA{R: 0x34, G: 0x78, B: 0xb8, A: 0xff})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func tinyPDF(t *testing.T, text string) []byte {
	t.Helper()
	stream := fmt.Sprintf("BT /F1 12 Tf 72 720 Td (%s) Tj ET", text)
	var buf bytes.Buffer
	buf.WriteString("%PDF-1.4\n")
	offs := map[int]int{}
	add := func(n int, body string) {
		offs[n] = buf.Len()
		fmt.Fprintf(&buf, "%d 0 obj\n%s\nendobj\n", n, body)
	}
	add(1, "<< /Type /Catalog /Pages 2 0 R >>")
	add(2, "<< /Type /Pages /Kids [3 0 R] /Count 1 >>")
	add(3, "<< /Type /Page /Parent 2 0 R /Resources << /Font << /F1 4 0 R >> >> /Contents 5 0 R >>")
	add(4, "<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica /Encoding /WinAnsiEncoding >>")
	add(5, fmt.Sprintf("<< /Length %d >>\nstream\n%s\nendstream", len(stream), stream))
	xref := buf.Len()
	fmt.Fprintf(&buf, "xref\n0 6\n0000000000 65535 f \n")
	for i := 1; i <= 5; i++ {
		fmt.Fprintf(&buf, "%010d 00000 n \n", offs[i])
	}
	fmt.Fprintf(&buf, "trailer\n<< /Size 6 /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", xref)
	return buf.Bytes()
}

type fakeVault struct{}

func (fakeVault) Protect(b []byte) ([]byte, error)   { return append([]byte(nil), b...), nil }
func (fakeVault) Unprotect(b []byte) ([]byte, error) { return append([]byte(nil), b...), nil }

func TestForceImagesOverrideReachesGateway(t *testing.T) {
	pngBytes := tinyPNG(t)
	b64 := base64.StdEncoding.EncodeToString(pngBytes)
	var sawImage atomic.Bool
	gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/v1/models" {
			_, _ = io.WriteString(w, `{"data":[{"id":"mystery-custom-model"}]}`)
			return
		}
		body, _ := io.ReadAll(r.Body)
		if strings.Contains(string(body), "data:image/png;base64,"+b64) {
			sawImage.Store(true)
		}
		_ = json.NewEncoder(w).Encode(M{
			"id": "r1", "model": "mystery-custom-model",
			"choices": []any{M{"index": 0, "message": M{"role": "assistant", "content": "看到了图片"}, "finish_reason": "stop"}},
		})
	}))
	defer gw.Close()

	root := t.TempDir()
	srv, err := OpenDesktop(context.Background(), root, fakeVault{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()

	wire(t, srv, "PUT", "/api/settings", M{"provider": "custom", "gateway_url": gw.URL + "/v1", "api_key": "synthetic-test-key"}, 200)
	img := []any{M{"name": "shot.png", "mime_type": "image/png", "data_base64": b64}}
	// Default policy rejects unknown text-only model with 409.
	wire(t, srv, "POST", "/api/sessions", M{"prompt": "看图", "images": img}, 409)
	// Explicit force_images policy bypasses the local heuristic guard AND delivers the image to the gateway.
	res := wire(t, srv, "POST", "/api/sessions", M{"prompt": "看图", "images": img, "image_policy": "force_images"}, 201)
	sid := s(res["id"])
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		snap := wire(t, srv, "GET", "/api/sessions/"+sid, nil, 200)
		if snap["busy"] != true {
			if snap["error"] != nil {
				t.Fatalf("turn error: %v", snap["error"])
			}
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if !sawImage.Load() {
		t.Fatal("force_images did not deliver the image payload to the model gateway")
	}
}

func TestShellToolAndDocumentAndBinaryDelivery(t *testing.T) {
	work := t.TempDir()
	pdfData := tinyPDF(t, "Statistics Chapter 1")
	if err := os.WriteFile(filepath.Join(work, "ch1.pdf"), pdfData, 0o644); err != nil {
		t.Fatal(err)
	}
	var zbuf bytes.Buffer
	zw := zip.NewWriter(&zbuf)
	w, _ := zw.Create("slides/ch1.pdf")
	_, _ = w.Write(pdfData)
	_ = zw.Close()
	if err := os.WriteFile(filepath.Join(work, "pack.zip"), zbuf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}

	// 1. Direct execution test for read(PDF), read_document(ZIP entry), read_document(render), grep, find, and foreground shell tool.
	shName, shTool := shellForegroundTool(work)
	var approvedCalls []string
	ex, err := execution.New(execution.Config{
		Root:                work,
		SessionID:           "s-tools",
		Allowed:             []string{"read", "read_document", "grep", "find", "ls", shName},
		Authorize:           func(context.Context, execution.Request) bool { return true },
		RequireFileApproval: true,
		Approve: func(_ context.Context, r execution.Request) (execution.Decision, error) {
			approvedCalls = append(approvedCalls, r.Name)
			return execution.Decision{SessionID: r.SessionID, CallID: r.CallID, Nonce: r.Nonce, Allow: true}, nil
		},
		Foreground: map[string]execution.Foreground{shName: shTool},
		RenderPDF: func(_ context.Context, data []byte, startPage, endPage, width int) (int, [][]byte, error) {
			return 1, [][]byte{tinyPNG(t)}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer ex.Close()

	// read transparently reads PDF
	rPDF := ex.Execute(context.Background(), M{"id": "c1", "name": "read", "args": M{"path": "ch1.pdf"}})
	if rPDF["isError"] == true || !strings.Contains(fmt.Sprint(rPDF["content"]), "Statistics Chapter 1") {
		t.Fatalf("read PDF failed: %v", rPDF)
	}
	// read_document reads PDF inside ZIP
	rZip := ex.Execute(context.Background(), M{"id": "c2", "name": "read_document", "args": M{"path": "pack.zip", "entry": "slides/ch1.pdf"}})
	if rZip["isError"] == true || !strings.Contains(fmt.Sprint(rZip["content"]), "Statistics Chapter 1") {
		t.Fatalf("read_document ZIP PDF failed: %v", rZip)
	}
	// read_document render mode returns image block
	rRen := ex.Execute(context.Background(), M{"id": "c3", "name": "read_document", "args": M{"path": "ch1.pdf", "mode": "render", "start_page": 1, "end_page": 1}})
	if rRen["isError"] == true {
		t.Fatalf("read_document render failed: %v", rRen)
	}
	blocks, _ := rRen["content"].([]any)
	if len(blocks) != 2 || o(blocks[1])["type"] != "image" || o(blocks[1])["mimeType"] != "image/png" {
		t.Fatalf("expected text+image blocks, got %#v", rRen["content"])
	}
	// find locates ch1.pdf
	rFind := ex.Execute(context.Background(), M{"id": "c4", "name": "find", "args": M{"pattern": "*.pdf"}})
	if rFind["isError"] == true || !strings.Contains(fmt.Sprint(rFind["content"]), "ch1.pdf") {
		t.Fatalf("find failed: %v", rFind)
	}
	// shell command runs after approval and rejects cwd escaping workspace
	cmdStr := "echo hello-shell-ok"
	if runtime.GOOS == "windows" {
		cmdStr = "Write-Output 'hello-shell-ok'"
	}
	rSh := ex.Execute(context.Background(), M{"id": "c5", "name": shName, "args": M{"command": cmdStr}})
	if rSh["isError"] == true || !strings.Contains(fmt.Sprint(rSh["content"]), "hello-shell-ok") {
		t.Fatalf("shell tool failed: %v", rSh)
	}
	if len(approvedCalls) != 1 || approvedCalls[0] != shName {
		t.Fatalf("expected shell approval, got %v", approvedCalls)
	}
	rEsc := ex.Execute(context.Background(), M{"id": "c6", "name": shName, "args": M{"command": cmdStr, "cwd": ".."}})
	if rEsc["isError"] != true {
		t.Fatalf("expected escaped cwd to be refused: %v", rEsc)
	}
	// timeout_seconds arrives as a JSON number (json.Number after the
	// executor freezes arguments); it used to fail validation every time.
	for i, tv := range []any{float64(120), json.Number("90"), 45} {
		rT := ex.Execute(context.Background(), M{"id": fmt.Sprintf("c7-%d", i), "name": shName, "args": M{"command": cmdStr, "timeout_seconds": tv}})
		if rT["isError"] == true || !strings.Contains(fmt.Sprint(rT["content"]), "hello-shell-ok") {
			t.Fatalf("timeout_seconds %v refused: %v", tv, rT)
		}
	}
	// An invalid value names the field instead of a generic failure.
	rBad := ex.Execute(context.Background(), M{"id": "c8", "name": shName, "args": M{"command": cmdStr, "timeout_seconds": 0.5}})
	if rBad["isError"] != true || !strings.Contains(fmt.Sprint(rBad["content"]), "timeout_seconds") {
		t.Fatalf("invalid timeout should name the field: %v", rBad)
	}
	if runtime.GOOS != "windows" {
		rEnv := ex.Execute(context.Background(), M{"id": "c9", "name": shName, "args": M{"command": `printf '\033[32;1mgreen\033[0m '; echo "$PYTHONUTF8"`}})
		if got := fmt.Sprint(rEnv["content"]); strings.Contains(got, "\x1b") || !strings.Contains(got, "green 1") {
			t.Fatalf("shell output should be plain UTF-8 with PYTHONUTF8=1: %q", got)
		}
	}

	// 2. End-to-end desktop task_file_save binary source_path delivery (PDF) + raw download verification.
	var step atomic.Int32
	gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/v1/models" {
			_, _ = io.WriteString(w, `{"data":[{"id":"deepseek-v4.1-flash"}]}`)
			return
		}
		n := step.Add(1)
		if n == 1 {
			args, _ := json.Marshal(M{"source_path": "ch1.pdf", "name": "复习资料.pdf", "deliver": true})
			_ = json.NewEncoder(w).Encode(M{
				"id": "r1", "model": "deepseek-v4.1-flash",
				"choices": []any{M{"index": 0, "message": M{"role": "assistant", "content": nil, "tool_calls": []any{
					M{"id": "tc-1", "type": "function", "function": M{"name": "task_file_save", "arguments": string(args)}},
				}}, "finish_reason": "tool_calls"}},
			})
			return
		}
		_ = json.NewEncoder(w).Encode(M{
			"id": "r2", "model": "deepseek-v4.1-flash",
			"choices": []any{M{"index": 0, "message": M{"role": "assistant", "content": "已交付复习资料.pdf"}, "finish_reason": "stop"}},
		})
	}))
	defer gw.Close()

	root := t.TempDir()
	srv, err := OpenDesktop(context.Background(), root, fakeVault{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	wire(t, srv, "PUT", "/api/settings", M{"provider": "custom", "gateway_url": gw.URL + "/v1", "api_key": "synthetic-test-key"}, 200)
	wire(t, srv, "POST", "/api/projects", M{"root_path": work}, 201)
	created := wire(t, srv, "POST", "/api/sessions", M{"prompt": "交付 PDF"}, 201)
	sid := s(created["id"])
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		snap := wire(t, srv, "GET", "/api/sessions/"+sid, nil, 200)
		if snap["busy"] != true {
			if snap["error"] != nil {
				t.Fatalf("deliver pdf failed: %v", snap["error"])
			}
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	arts := wire(t, srv, "GET", "/api/sessions/"+sid+"/artifacts", nil, 200)
	list, _ := arts["artifacts"].([]any)
	if len(list) != 1 || o(list[0])["type"] != "document" || o(list[0])["title"] != "复习资料.pdf" {
		t.Fatalf("unexpected artifacts: %#v", arts)
	}
	aid := s(o(list[0])["artifact_id"])
	req := httptest.NewRequest("GET", "/api/artifacts/"+aid+"/raw", nil)
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != 200 || !bytes.Equal(rec.Body.Bytes(), pdfData) {
		t.Fatalf("raw PDF download mismatch: code=%d len=%d want=%d", rec.Code, rec.Body.Len(), len(pdfData))
	}
}
