package views

import (
	"testing"
	"time"
)

// 设置 · 审批：默认自动审批（独立审批模型），截图供评审。
func TestApprovalAutoSettingsShot(t *testing.T) {
	for _, dark := range []bool{false, true} {
		m := demoModel(StateReady)
		m.SetSettings(SettingsState{
			Provider: "openai", GatewayURL: "https://api.openai.com/v1", Model: "gpt-x", APIKeyConfigured: true,
			Models: []ModelOption{{ID: "gpt-x"}, {ID: "gpt-mini"}}, GatewayOK: true,
			ApprovalMode: "assist", ApprovalReviewer: "gpt-mini",
		}, true)
		m.OpenSettings(SettingsApproval)
		tt := openShellActions(t, m, dark, 1320, 860, Actions{OnSetApprovalMode: func(string) {}})
		tt.Advance(500 * time.Millisecond)
		if !tt.HasText("自动审批（推荐）") || !tt.HasText("当前由 gpt-mini 审批。它只收到操作摘要，不含对话内容，按模型用量计费。") {
			t.Fatalf("auto approval settings missing: %q", tt.Texts())
		}
		name := "approval-auto-light.png"
		if dark {
			name = "approval-auto-dark.png"
		}
		writeShot(t, tt, name)
		tt.Close()
	}
}
