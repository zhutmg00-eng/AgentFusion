package client

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestSettingsModelsApprovalUpdatePresetsAndSessionMutations(t *testing.T) {
	const token = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	const secret = "sk-never-leak-998877"

	var lastMethod, lastPath, lastBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+token {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":"unauthorized"}`))
			return
		}
		raw, _ := io.ReadAll(r.Body)
		lastMethod, lastPath, lastBody = r.Method, r.URL.RequestURI(), string(raw)
		w.Header().Set("Content-Type", "application/json")

		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/settings":
			_, _ = w.Write([]byte(`{"model":"gpt-x","provider":"openai","gateway_url":"https://api.openai.com/v1","api_key_configured":true,"credential_persistence":"os","version":"0.4.0","kernel":"AgentFusion"}`))
		case r.Method == http.MethodPut && r.URL.Path == "/api/settings":
			if strings.Contains(string(raw), "bad-echo") {
				w.WriteHeader(http.StatusBadRequest)
				// Simulate a misbehaving error that echoes the secret.
				_, _ = w.Write([]byte(`{"error":"rejected ` + secret + `"}`))
				return
			}
			_, _ = w.Write([]byte(`{"model":"gpt-y","provider":"deepseek","gateway_url":"https://api.deepseek.com/v1","api_key_configured":true,"credential_persistence":"os"}`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/models":
			_, _ = w.Write([]byte(`{"object":"list","data":[{"id":"gpt-x","name":"GPT X","source":"catalog"}],"current_model":"gpt-x","provider":"openai","gateway_url":"https://api.openai.com/v1","gateway_ok":true}`))
		case r.Method == http.MethodPost && r.URL.Path == "/api/models/refresh":
			_, _ = w.Write([]byte(`{"object":"list","data":[{"id":"gpt-x"},{"id":"gpt-y"}],"current_model":"gpt-x","gateway_ok":true}`))
		case r.Method == http.MethodPost && r.URL.Path == "/api/models/verify":
			_, _ = w.Write([]byte(`{"ok":true,"model":"custom-m1","message":"该模型已通过一次实际对话请求。"}`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/approval/mode":
			_, _ = w.Write([]byte(`{"mode":"smart"}`))
		case r.Method == http.MethodPut && r.URL.Path == "/api/approval/mode":
			_, _ = w.Write([]byte(`{"ok":true,"mode":"ask"}`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/approvals/audit":
			_, _ = w.Write([]byte(`{"audit":[{"id":"ap-1","tool":"write_file","decision":"allow","scope":"once","by":"user"}]}`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/update/status":
			_, _ = w.Write([]byte(`{"status":"current","current_version":"0.4.0","latest_version":"0.4.0","release_url":"https://github.com/zhutmg00-eng/AgentFusion/releases","stale":false}`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/presets":
			_, _ = w.Write([]byte(`{"presets":[{"key":"collaborate","label":"协作执行","tagline":"通用任务","description":"通用执行"}],"default_preset":"collaborate"}`))
		case r.Method == http.MethodDelete && r.URL.Path == "/api/sessions/s1":
			_, _ = w.Write([]byte(`{"ok":true,"session_id":"s1"}`))
		case r.Method == http.MethodPatch && r.URL.Path == "/api/sessions/s1":
			_, _ = w.Write([]byte(`{"session_id":"s1","id":"s1","title":"改名后","state":"ready"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	c, err := New(srv.URL, token)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	// Settings GET
	st, err := c.Settings(ctx)
	if err != nil {
		t.Fatalf("Settings: %v", err)
	}
	if !st.APIKeyConfigured || st.CredentialPersistence != "os" || st.Provider != "openai" {
		t.Fatalf("unexpected settings: %+v", st)
	}

	// Settings PUT (omitted api_key vs empty api_key vs non-empty api_key)
	prov := "deepseek"
	req := UpdateSettingsRequest{Provider: &prov}
	if strings.Contains(fmt.Sprintf("%+v", req), secret) {
		t.Fatal("format leaked")
	}
	got, err := c.UpdateSettings(ctx, req)
	if err != nil {
		t.Fatalf("UpdateSettings: %v", err)
	}
	if strings.Contains(lastBody, "api_key") {
		t.Fatalf("nil APIKey should be omitted, got body: %s", lastBody)
	}
	if got.Provider != "deepseek" || got.Model != "gpt-y" {
		t.Fatalf("updated settings: %+v", got)
	}

	// Clear APIKey sends explicit empty string
	empty := ""
	_, err = c.UpdateSettings(ctx, UpdateSettingsRequest{APIKey: &empty})
	if err != nil {
		t.Fatalf("clear key: %v", err)
	}
	var clearPayload map[string]any
	if err := json.Unmarshal([]byte(lastBody), &clearPayload); err != nil {
		t.Fatal(err)
	}
	if v, ok := clearPayload["api_key"]; !ok || v != "" {
		t.Fatalf("clear key payload = %s", lastBody)
	}

	// Redaction: secret never leaks into String(), GoString() or Error()
	sec := secret
	bad := "bad-echo"
	secretReq := UpdateSettingsRequest{Provider: &bad, APIKey: &sec}
	if strings.Contains(fmt.Sprintf("%v %#v", secretReq, secretReq), secret) {
		t.Fatal("UpdateSettingsRequest String/GoString leaked APIKey")
	}
	_, err = c.UpdateSettings(ctx, secretReq)
	if err == nil {
		t.Fatal("expected 400 error")
	}
	if strings.Contains(err.Error(), secret) {
		t.Fatalf("error leaked APIKey: %v", err)
	}

	// Models GET / POST refresh / POST verify
	mods, err := c.Models(ctx)
	if err != nil || len(mods.Data) != 1 || !mods.GatewayOK {
		t.Fatalf("Models: %+v, %v", mods, err)
	}
	refreshed, err := c.RefreshModels(ctx)
	if err != nil || len(refreshed.Data) != 2 || lastMethod != http.MethodPost {
		t.Fatalf("RefreshModels: %+v, %v", refreshed, err)
	}
	ver, err := c.VerifyModel(ctx, "custom-m1")
	if err != nil || !ver.OK || ver.Model != "custom-m1" {
		t.Fatalf("VerifyModel: %+v, %v", ver, err)
	}

	// Approval mode GET/PUT & audit
	am, err := c.ApprovalMode(ctx)
	if err != nil || am.Mode != "smart" {
		t.Fatalf("ApprovalMode: %+v, %v", am, err)
	}
	am2, err := c.SetApprovalMode(ctx, "ask")
	if err != nil || !am2.OK || am2.Mode != "ask" {
		t.Fatalf("SetApprovalMode: %+v, %v", am2, err)
	}
	audit, err := c.ApprovalsAudit(ctx)
	if err != nil || len(audit) != 1 || audit[0].ID != "ap-1" {
		t.Fatalf("ApprovalsAudit: %+v, %v", audit, err)
	}

	// Update status
	upd, err := c.UpdateStatus(ctx, true)
	if err != nil || upd.Status != "current" || lastPath != "/api/update/status?refresh=1" {
		t.Fatalf("UpdateStatus: %+v, path=%s, %v", upd, lastPath, err)
	}

	// Presets
	pr, err := c.Presets(ctx)
	if err != nil || len(pr.Presets) != 1 || pr.DefaultPreset != "collaborate" {
		t.Fatalf("Presets: %+v, %v", pr, err)
	}

	// Delete & Rename session
	if err := c.DeleteSession(ctx, "s1"); err != nil {
		t.Fatalf("DeleteSession: %v", err)
	}
	if lastMethod != http.MethodDelete || lastPath != "/api/sessions/s1" {
		t.Fatalf("DeleteSession sent %s %s", lastMethod, lastPath)
	}
	renamed, err := c.RenameSession(ctx, "s1", "改名后")
	if err != nil || renamed.Title != "改名后" {
		t.Fatalf("RenameSession: %+v, %v", renamed, err)
	}
	if lastMethod != http.MethodPatch || !strings.Contains(lastBody, `"title":"改名后"`) {
		t.Fatalf("RenameSession sent %s %s %s", lastMethod, lastPath, lastBody)
	}
}
