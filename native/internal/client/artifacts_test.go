package client

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestArtifactsEndpoints：产物端点的路径、鉴权、查询串与解码
// （首页 / 项目分页 / 版本 / 预览 / raw / 移除 / 归入），以及 recap 与复盘决定。
func TestArtifactsEndpoints(t *testing.T) {
	var paths []string
	raw := []byte{0x89, 'P', 'N', 'G', 1, 2, 3}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test-token-0123456789" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		paths = append(paths, r.Method+" "+r.URL.RequestURI())
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == "GET" && r.URL.Path == "/api/artifacts":
			_, _ = w.Write([]byte(`{"groups":[{"project_id":"p1","project_name":"产品研发","total":5,"latest":[` +
				`{"artifact_id":"a1","project_id":"p1","title":"通知设计说明.md","type":"text","session_id":"s1","session_title":"整理通知",` +
				`"current_version":3,"available_version":3,"available":true,"fallback":false,"last_delivered_at":"2026-12-29T10:00:00.000Z"}]}],"unassigned_count":1,"unassigned_available":1}`))
		case r.Method == "GET" && r.URL.Path == "/api/artifacts/project/p1":
			if r.URL.Query().Get("offset") != "0" || r.URL.Query().Get("limit") != "50" || r.URL.Query().Get("q") != "报告" {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			_, _ = w.Write([]byte(`{"project":{"id":"p1","name":"产品研发"},"total":2,"offset":0,"limit":50,"has_more":false,` +
				`"artifacts":[{"artifact_id":"a2","title":"报告.md","type":"text","available":true,"available_version":2,"fallback":true}]}`))
		case r.Method == "GET" && r.URL.Path == "/api/artifacts/a1/versions":
			_, _ = w.Write([]byte(`{"artifact":{"artifact_id":"a1"},"versions":[{"artifact_id":"a1","version":2,"size":10}]}`))
		case r.Method == "GET" && r.URL.Path == "/api/artifacts/a1/preview":
			if r.URL.Query().Get("version") != "2" {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			_, _ = w.Write([]byte(`{"artifact_id":"a1","title":"通知设计说明.md","type":"text","session_id":"s1","session_title":"整理通知",` +
				`"version":{"version":2,"size":12},"available_version":2,"fallback":true,"notice":"当前版文件丢失，显示上一版","binary":false,"content":"# 说明"}`))
		case r.Method == "GET" && r.URL.Path == "/api/artifacts/a1/raw":
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(raw)
		case r.Method == "DELETE" && r.URL.Path == "/api/artifacts/a1":
			_, _ = w.Write([]byte(`{"ok":true}`))
		case r.Method == "POST" && r.URL.Path == "/api/artifacts/a1/claim":
			if !strings.Contains(r.URL.Path, "claim") {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			_, _ = w.Write([]byte(`{"ok":true,"artifact":{"artifact_id":"a1","project_id":"p2","available":true,"available_version":3}}`))
		case r.Method == "GET" && r.URL.Path == "/api/sessions/s1/recap":
			_, _ = w.Write([]byte(`{"show":true,"reason":"ok","recap":{"id":"r1","sections":{"done":[{"text":"完成清单","ref":3,"artifact":{"id":"a1","name":"说明.md","version":2}}],"pending":[],"next":[{"text":"补重连场景","source":"user"}]},` +
				`"generatedAt":1798452000000,"coveredSeq":4},"stale":true,"nextStepDraft":"补重连场景"}`))
		case r.Method == "POST" && r.URL.Path == "/api/sessions/s1/recap/ack":
			_, _ = w.Write([]byte(`{"ok":true,"sessionId":"s1","lastAutoShownRecapId":"r1"}`))
		case r.Method == "POST" && r.URL.Path == "/api/reflection/rc1/confirm":
			_, _ = w.Write([]byte(`{"id":"rc1","status":"confirmed"}`))
		case r.Method == "POST" && r.URL.Path == "/api/reflection/rc1/dismiss":
			_, _ = w.Write([]byte(`{"id":"rc1","status":"dismissed"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"not found"}`))
		}
	}))
	t.Cleanup(srv.Close)
	c, err := New(srv.URL, "test-token-0123456789")
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	home, err := c.Artifacts(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(home.Groups) != 1 || home.Groups[0].ProjectName != "产品研发" || home.Groups[0].Total != 5 {
		t.Fatalf("首页分组 = %+v", home)
	}
	latest := home.Groups[0].Latest[0]
	if latest.ArtifactID != "a1" || latest.AvailableVersion != 3 || latest.Fallback || latest.SessionTitle != "整理通知" {
		t.Fatalf("最近一份 = %+v", latest)
	}
	if home.UnassignedCount != 1 {
		t.Fatalf("未归属计数 = %d", home.UnassignedCount)
	}

	page, err := c.ProjectArtifacts(ctx, "p1", 0, 50, "报告")
	if err != nil {
		t.Fatal(err)
	}
	if page.ProjectName() != "产品研发" || page.Total != 2 || !page.Artifacts[0].Fallback {
		t.Fatalf("项目分页 = %+v", page)
	}

	vers, err := c.ArtifactVersions(ctx, "a1")
	if err != nil {
		t.Fatal(err)
	}
	if len(vers.Versions) != 1 || vers.Versions[0].Version != 2 {
		t.Fatalf("版本列表 = %+v", vers)
	}

	pv, err := c.ArtifactPreview(ctx, "a1", 2)
	if err != nil {
		t.Fatal(err)
	}
	if pv.Version.Version != 2 || !pv.Fallback || pv.Notice == "" || pv.Content != "# 说明" || pv.Binary {
		t.Fatalf("预览 = %+v", pv)
	}

	data, err := c.ArtifactRaw(ctx, "a1", 0)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != string(raw) {
		t.Fatalf("raw 字节不一致：%v", data)
	}

	if err := c.ArtifactRemove(ctx, "a1"); err != nil {
		t.Fatal(err)
	}
	claimed, err := c.ArtifactClaim(ctx, "a1", ArtifactClaimBody{ProjectID: strPtr("p2")})
	if err != nil {
		t.Fatal(err)
	}
	if claimed.ArtifactID != "a1" || claimed.ProjectID == nil || *claimed.ProjectID != "p2" {
		t.Fatalf("归入结果 = %+v", claimed)
	}

	recap, err := c.SessionRecap(ctx, "s1")
	if err != nil {
		t.Fatal(err)
	}
	if !recap.Show || !recap.Stale || recap.NextStep() != "补重连场景" || recap.Recap == nil || recap.Recap.Covered() != 4 {
		t.Fatalf("recap = %+v", recap)
	}
	done := recap.Recap.Sections.Done[0]
	if ref := done.ArtifactOf(); ref == nil || ref.ID != "a1" || ref.Version != 2 {
		t.Fatalf("已完成条目的产物引用 = %+v", done.ArtifactOf())
	}
	if recap.Recap.Generated() == "" {
		t.Fatal("回顾应带生成时间")
	}
	if next := recap.Recap.Sections.Next; len(next) != 1 || next[0].Source != "user" {
		t.Fatalf("下一步 = %+v", next)
	}

	if err := c.AckRecapShown(ctx, "s1", "r1", true); err != nil {
		t.Fatal(err)
	}

	if _, err := c.ReflectionConfirm(ctx, "rc1"); err != nil {
		t.Fatal(err)
	}
	if _, err := c.ReflectionDismiss(ctx, "rc1"); err != nil {
		t.Fatal(err)
	}

	// 空 ID 与路径穿越在客户端就被拒绝，不发请求。
	for _, bad := range []string{"", "..", "a/b"} {
		if _, err := c.ArtifactPreview(ctx, bad, 0); err == nil {
			t.Fatalf("成果 ID %q 应被拒绝", bad)
		}
	}
	if _, err := c.SessionRecap(ctx, ""); err == nil {
		t.Fatal("空会话 ID 应被拒绝")
	}

	want := []string{
		"GET /api/artifacts",
		"GET /api/artifacts/project/p1?offset=0&limit=50&q=%E6%8A%A5%E5%91%8A",
		"GET /api/artifacts/a1/versions",
		"GET /api/artifacts/a1/preview?version=2",
		"GET /api/artifacts/a1/raw",
		"DELETE /api/artifacts/a1",
		"POST /api/artifacts/a1/claim",
		"GET /api/sessions/s1/recap?defer_ack=1",
		"POST /api/sessions/s1/recap/ack",
		"POST /api/reflection/rc1/confirm",
		"POST /api/reflection/rc1/dismiss",
	}
	if strings.Join(paths, "\n") != strings.Join(want, "\n") {
		t.Fatalf("请求序列 =\n%v\n期望 =\n%v", paths, want)
	}
}

func strPtr(s string) *string { return &s }

// TestAuxSettingsRoundTrip：aux.* 键随现有 settings 通道同步（与 Node 真实 camelCase 契约对齐，
// 同时兼容旧 snake_case 解码；保存 aux 不携带 api_key）。
func TestAuxSettingsRoundTrip(t *testing.T) {
	var putBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "PUT" {
			buf := make([]byte, 4096)
			n, _ := r.Body.Read(buf)
			putBody = string(buf[:n])
			_, _ = w.Write([]byte(`{"model":"gpt-x","provider":"openai","aux":{"modelId":"gpt-x-mini","recapEnabled":true,` +
				`"reflectionEnabled":false,"recap":{"idleDelayMs":600000,"displayIntervalHours":72},"dailyCounts":{"title":50,"session_summary":10,"reflection":2},"moneyLimit":2.5}}`))
			return
		}
		// GET 同时验证旧 snake_case 兼容解码。
		_, _ = w.Write([]byte(`{"model":"gpt-x","provider":"openai","aux":{"model":"gpt-x-mini","recap_enabled":true,` +
			`"reflection_enabled":false,"idle_delay_minutes":10,"display_interval_hours":72,"daily_titles":50,"daily_summaries":10,"daily_reflections":2}}`))
	}))
	t.Cleanup(srv.Close)
	c, err := New(srv.URL, "test-token-0123456789")
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	got, err := c.Settings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if got.Aux == nil || got.Aux.ModelID != "gpt-x-mini" || !got.Aux.RecapEnabled || got.Aux.ReflectionEnabled || got.Aux.Recap == nil || got.Aux.Recap.DisplayIntervalHours != 72 || got.Aux.Recap.IdleDelayMs != 600000 {
		t.Fatalf("aux = %+v", got.Aux)
	}
	limit := 2.5
	updated, err := c.UpdateSettings(ctx, UpdateSettingsRequest{Aux: &AuxSettings{
		ModelID:           "gpt-x-mini",
		RecapEnabled:      true,
		ReflectionEnabled: false,
		Recap:             &AuxRecapConfig{IdleDelayMs: 600000, DisplayIntervalHours: 72},
		DailyCounts:       map[string]int{"title": 50, "session_summary": 10, "reflection": 2},
		MoneyLimit:        &limit,
	}})
	if err != nil {
		t.Fatal(err)
	}
	if updated.Aux == nil || updated.Aux.ModelID != "gpt-x-mini" || updated.Aux.MoneyLimit == nil || *updated.Aux.MoneyLimit != 2.5 {
		t.Fatalf("updated aux = %+v", updated.Aux)
	}
	if !strings.Contains(putBody, `"modelId":"gpt-x-mini"`) || !strings.Contains(putBody, `"recapEnabled":true`) || !strings.Contains(putBody, `"displayIntervalHours":72`) {
		t.Fatalf("PUT 请求体 = %s", putBody)
	}
	if strings.Contains(putBody, "api_key") {
		t.Fatalf("aux 保存不应携带 api_key：%s", putBody)
	}
}
