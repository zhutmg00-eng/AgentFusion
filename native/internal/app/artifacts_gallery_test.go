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
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// TestArtifactsGalleryBackfill 验证 ui-polish-2 产物页的三个可选回填都只用现有端点（零模型调用）：
//   - 首页分组到达后不逐项目读取；视图请求全量（切到「类型」分组或搜索，OnNeedAllArtifacts）后
//     才按项目各读一页（GET /api/artifacts/project/:id），合并成全量列表回填 Artifacts.All，
//     每份成果带项目名与可排序的交付时间（第 2 轮起改为懒加载：断言由「打开即读」改为「请求后才读」）；
//   - LoadArtifactExcerpt 读 /preview 的开头原文，二进制返回空串；
//   - LoadArtifactThumb 读 /raw 并缩放解码为位图，坏数据返回 nil。
func TestArtifactsGalleryBackfill(t *testing.T) {
	token := "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	var pngBuf bytes.Buffer
	img := image.NewRGBA(image.Rect(0, 0, 900, 600))
	img.Set(1, 1, color.RGBA{255, 0, 0, 255})
	if err := png.Encode(&pngBuf, img); err != nil {
		t.Fatal(err)
	}
	var projectReads atomic.Int32
	art := func(id, title, typ, delivered string) map[string]any {
		return map[string]any{"artifact_id": id, "project_id": "p1", "project_name": "产品研发", "title": title, "type": typ,
			"current_version": 1, "available_version": 1, "available": true, "last_delivered_at": delivered}
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+token {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		enc := json.NewEncoder(w)
		switch p := r.URL.Path; {
		case p == "/api/events":
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("id: 1\n\n"))
			flush(w)
			<-r.Context().Done()
		case p == "/api/health":
			_ = enc.Encode(map[string]any{"status": "ok", "model": "m", "gateway": map[string]any{"ok": true, "models": 1}})
		case p == "/api/presets":
			_ = enc.Encode(map[string]any{"default_preset": "collaborate", "presets": []any{}})
		case p == "/api/projects":
			_ = enc.Encode(map[string]any{"projects": []any{}})
		case p == "/api/approvals":
			_ = enc.Encode(map[string]any{"approvals": []any{}, "mode": "smart"})
		case p == "/api/sessions":
			_ = enc.Encode(map[string]any{"sessions": []any{}})
		case p == "/api/artifacts":
			_ = enc.Encode(map[string]any{"groups": []any{map[string]any{
				"project_id": "p1", "project_name": "产品研发", "total": 4,
				"latest": []any{art("d1", "说明.md", "text", "2026-12-30T10:00:00Z")},
			}}})
		case p == "/api/artifacts/project/p1":
			projectReads.Add(1)
			_ = enc.Encode(map[string]any{"project": map[string]any{"id": "p1", "name": "产品研发"}, "total": 4, "artifacts": []any{
				art("d1", "说明.md", "text", "2026-12-30T10:00:00Z"),
				art("i1", "封面.png", "image", "2026-12-29T10:00:00Z"),
				art("w1", "首页.html", "code", "2026-12-28T10:00:00Z"),
				art("z1", "包.zip", "archive", "2026-12-27T10:00:00Z"),
			}})
		case p == "/api/artifacts/d1/preview":
			_ = enc.Encode(map[string]any{"artifact_id": "d1", "content": "# 说明\n" + strings.Repeat("正文", 4000)})
		case p == "/api/artifacts/z1/preview":
			_ = enc.Encode(map[string]any{"artifact_id": "z1", "binary": true})
		case p == "/api/artifacts/i1/raw":
			if r.URL.Query().Get("version") != "1" {
				t.Error("thumbnail used wrong version")
			}
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(pngBuf.Bytes())
		case p == "/api/artifacts/bad/raw":
			_, _ = w.Write([]byte("not an image"))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	c := New(Options{
		DataRoot: makeNonCTempDir(t, "go-gallery"),
		Launch: func(ctx context.Context) (*Service, error) {
			return &Service{BaseURL: srv.URL, Token: token, Done: make(chan struct{})}, nil
		},
		Post:            (&serialPost{}).post,
		HealthInterval:  10 * time.Second,
		RefreshDebounce: 20 * time.Millisecond,
		RequestTimeout:  2 * time.Second,
	})
	defer c.Close()
	c.Start()
	waitFor(t, "进入工作台", func() bool { return c.Phase() == PhaseWorkbench })

	c.Actions().OnOpenArtifacts()
	waitFor(t, "首页分组", func() bool { return len(c.Model().Artifacts.Groups.Peek()) == 1 })
	if n := projectReads.Load(); n != 0 {
		t.Fatalf("只看「项目」分组时不应逐项目读取，读了 %d 次", n)
	}
	c.Actions().OnNeedAllArtifacts()
	c.Actions().OnNeedAllArtifacts() // 同一代次重复请求只读一次
	waitFor(t, "全量列表回填", func() bool { return len(c.Model().Artifacts.All.Peek()) == 4 })
	if n := projectReads.Load(); n != 1 {
		t.Errorf("首页应按项目各读一页，读了 %d 次", n)
	}
	for _, it := range c.Model().Artifacts.All.Peek() {
		if it.ProjectID != "p1" || it.ProjectName != "产品研发" || it.DeliveredUnix == 0 {
			t.Errorf("全量成果缺项目或交付时间: %+v", it)
		}
	}

	a := c.Actions()
	if a.LoadArtifactExcerpt == nil || a.LoadArtifactThumb == nil {
		t.Fatal("入口应接上缩略图与摘要回填")
	}
	ex := a.LoadArtifactExcerpt("d1")
	if !strings.HasPrefix(ex, "# 说明") || len(ex) > artifactExcerptMax {
		t.Errorf("摘要应是开头一段原文（≤ %d 字节），得到 %d 字节", artifactExcerptMax, len(ex))
	}
	if got := a.LoadArtifactExcerpt("z1"); got != "" {
		t.Errorf("二进制成果不应有摘要，得到 %q", got)
	}
	bmp := a.LoadArtifactThumb("i1", 1)
	if bmp == nil {
		t.Fatal("图片成果应解码出缩略图")
	}
	if w, h := bmp.Size(); w > artifactThumbMaxSide || h > artifactThumbMaxSide {
		t.Errorf("缩略图应缩到最长边 %d 以内，得到 %v×%v", artifactThumbMaxSide, w, h)
	}
	if a.LoadArtifactThumb("bad", 1) != nil {
		t.Error("坏数据不应得到缩略图")
	}
}
