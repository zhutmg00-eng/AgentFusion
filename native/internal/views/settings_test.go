package views

import (
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
)

func TestSettingsDialogWriteOnlyKeyApprovalAboutAndEscFocus(t *testing.T) {
	var (
		savedProvider, savedURL string
		savedKeyMode            string // "nil" | "empty" | "value"
		savedKeyVal             string
		refreshedModels         int
		verifiedModel           string
		selectedModel           string
		approvalModes           []string
		checkedUpdates          int
	)

	m := demoModel(StateReady)
	m.SetSettings(SettingsState{
		Provider:              "openai",
		GatewayURL:            "https://api.openai.com/v1",
		Model:                 "gpt-x",
		APIKeyConfigured:      true,
		CredentialPersistence: "os",
		Models:                []ModelOption{{ID: "gpt-x"}, {ID: "gpt-y"}},
		GatewayOK:             true,
		ApprovalMode:          "smart",
		Version:               "0.4.0",
		Kernel:                "AgentFusion",
		KernelVersion:         "0.4.0",
		DataRoot:              `D:\AgentFusion`,
		WorkspaceRoot:         `D:\AgentFusion\workspace`,
		Wiring:                []ModuleStatus{{Name: "harness", OK: true}, {Name: "approval", OK: true}},
	}, true)

	act := Actions{
		OnOpenSettingsSection: func(sec SettingsSection) { m.OpenSettings(sec) },
		OnSaveConnection: func(provider, gatewayURL string, apiKey *string) {
			savedProvider, savedURL = provider, gatewayURL
			switch {
			case apiKey == nil:
				savedKeyMode = "nil"
				savedKeyVal = ""
			case *apiKey == "":
				savedKeyMode = "empty"
				savedKeyVal = ""
			default:
				savedKeyMode = "value"
				savedKeyVal = *apiKey
			}
		},
		OnRefreshModels:   func() { refreshedModels++ },
		OnVerifyModel:     func(id string) { verifiedModel = id },
		OnSelectModel:     func(id string) { selectedModel = id },
		OnSetApprovalMode: func(mode string) { approvalModes = append(approvalModes, mode) },
		OnCheckUpdate:     func() { checkedUpdates++ },
	}

	tt := openTester(t, m, act, 1320, 860)
	defer tt.Close()

	// Click "设置" from sidebar to open Settings dialog.
	if err := tt.Click("设置"); err != nil {
		t.Fatalf("点击设置: %v", err)
	}
	tt.Advance(50 * time.Millisecond)

	if !m.SettingsOpen.Peek() {
		t.Fatal("点击设置后设置弹窗应打开")
	}
	// Write-only API Key input must be empty even when configured on server.
	if m.SettingsAPIKey.Peek() != "" {
		t.Fatalf("只写 API Key 输入框必须为空，得到 %q", m.SettingsAPIKey.Peek())
	}
	if !tt.HasText("已配置 · 已用 DPAPI 安全保存") {
		t.Fatalf("缺少 DPAPI 持久化状态文案: %q", tt.Texts())
	}
	for _, name := range []string{"模型连接", "审批", "关于", "子代理", "技能", "记忆", "扩展", "桌面自动化", "API Key", "保存连接", "刷新模型", "手动模型 ID", "验证模型"} {
		if _, ok := tt.AccessNamed(name); !ok {
			t.Errorf("设置页缺少可访问名称 %q", name)
		}
	}

	// Verify quota warning before manual verification is displayed.
	if !tt.HasText("可能消耗账号额度") {
		t.Fatalf("缺少验证可能消耗额度的提示: %q", tt.Texts())
	}

	// Save connection without key -> apiKey == nil (preserve stored key).
	if err := tt.Click("保存连接"); err != nil {
		t.Fatalf("点击保存连接: %v", err)
	}
	if savedKeyMode != "nil" || savedProvider != "openai" {
		t.Fatalf("保存连接应省略 api_key: mode=%s prov=%s url=%s", savedKeyMode, savedProvider, savedURL)
	}

	// Replace key -> sends non-empty api_key.
	if err := tt.Focus("API Key"); err != nil {
		t.Fatalf("聚焦 API Key: %v", err)
	}
	tt.Type("sk-new-secret-key")
	tt.Advance(50 * time.Millisecond)
	if err := tt.Click("替换密钥"); err != nil {
		t.Fatalf("点击替换密钥: %v", err)
	}
	if savedKeyMode != "value" || savedKeyVal != "sk-new-secret-key" {
		t.Fatalf("替换密钥回调不对: mode=%s val=%q", savedKeyMode, savedKeyVal)
	}

	// Clear key -> sends explicit empty api_key.
	if err := tt.Click("清除密钥"); err != nil {
		t.Fatalf("点击清除密钥: %v", err)
	}
	if savedKeyMode != "empty" {
		t.Fatalf("清除密钥应发送空字符串 api_key: mode=%s", savedKeyMode)
	}

	// Scroll down in the Model Connection settings pane to interact with the
	// model catalog and manual verification section.
	tt.Scroll(ui.Point{X: 760, Y: 430}, 0, 360)
	tt.Advance(50 * time.Millisecond)

	// Refresh models & select model & verify manual model.
	if err := tt.Click("刷新模型"); err != nil {
		t.Fatalf("点击刷新模型: %v", err)
	}
	if refreshedModels != 1 {
		t.Fatalf("刷新模型未回调: %d", refreshedModels)
	}
	if err := tt.Click("设为默认 gpt-y"); err != nil {
		t.Fatalf("点击设为默认: %v", err)
	}
	if selectedModel != "gpt-y" {
		t.Fatalf("选择模型回调不对: %q", selectedModel)
	}
	tt.Scroll(ui.Point{X: 760, Y: 430}, 0, 260)
	tt.Advance(50 * time.Millisecond)
	if err := tt.Focus("手动模型 ID"); err != nil {
		t.Fatalf("聚焦手动模型 ID: %v", err)
	}
	tt.Type("custom-model-9")
	tt.Advance(50 * time.Millisecond)
	if err := tt.Click("验证模型"); err != nil {
		t.Fatalf("点击验证模型: %v", err)
	}
	if verifiedModel != "custom-model-9" {
		t.Fatalf("验证模型回调不对: %q", verifiedModel)
	}

	// Switch to Approval section and click ask / yolo.
	if err := tt.Click("审批"); err != nil {
		t.Fatalf("切换到审批区: %v", err)
	}
	tt.Advance(50 * time.Millisecond)
	if !tt.HasText("帮我批准") {
		t.Fatalf("缺少独立审批模型入口")
	}
	m.SettingsReviewer.Set("gpt-y")
	tt.Advance(50 * time.Millisecond)
	if err := tt.Click("启用帮我批准"); err != nil || len(approvalModes) != 1 || approvalModes[0] != "assist" {
		t.Fatalf("启用代审: %v %v", err, approvalModes)
	}
	approvalModes = nil
	if !tt.HasText("智能审批（smart）") || !tt.HasText("逐项确认（ask）") || !tt.HasText("自动放行（yolo）") {
		t.Fatalf("审批三档文案不完整: %q", tt.Texts())
	}
	if err := tt.Click("逐项确认（ask）"); err != nil {
		t.Fatalf("切换 ask 模式: %v", err)
	}
	if err := tt.Click("自动放行（yolo）"); err != nil {
		t.Fatalf("切换 yolo 模式: %v", err)
	}
	if len(approvalModes) != 2 || approvalModes[0] != "ask" || approvalModes[1] != "yolo" {
		t.Fatalf("审批模式回调 = %v", approvalModes)
	}

	// Switch to About section: no duplicate version, update check only on explicit click.
	if err := tt.Click("关于"); err != nil {
		t.Fatalf("切换到关于区: %v", err)
	}
	tt.Advance(50 * time.Millisecond)
	if checkedUpdates != 0 {
		t.Fatalf("打开关于页不应自动检查更新: %d", checkedUpdates)
	}
	if !tt.HasText("0.4.0") || !tt.HasText(`D:\AgentFusion`) {
		t.Fatalf("关于页缺少版本或数据根: %q", tt.Texts())
	}
	if tt.HasText("AgentFusion (0.4.0)") {
		t.Fatalf("关于页不应重复拼接相同版本号: %q", tt.Texts())
	}
	if err := tt.Click("检查更新"); err != nil {
		t.Fatalf("点击检查更新: %v", err)
	}
	if checkedUpdates != 1 {
		t.Fatalf("点击检查更新后应触发一次检查: %d", checkedUpdates)
	}

	// Skills / Memory are real sections now: they show their empty states, not "下一阶段".
	if err := tt.Click("技能"); err != nil {
		t.Fatalf("切换到技能区: %v", err)
	}
	tt.Advance(50 * time.Millisecond)
	if tt.HasText("下一阶段") {
		t.Fatalf("技能区已是真实分区，不应显示「下一阶段」: %q", tt.Texts())
	}
	// 断言去掉句号：空状态改为 EmptyStateCompact，标题按 UI_RESTRAINT §7.6 不带句号，文案本身不变。
	if !tt.HasText("暂无已加载技能") {
		t.Fatalf("技能区应显示空态: %q", tt.Texts())
	}
	if err := tt.Click("记忆"); err != nil {
		t.Fatalf("切换到记忆区: %v", err)
	}
	tt.Advance(50 * time.Millisecond)
	if tt.HasText("下一阶段") {
		t.Fatalf("记忆区已是真实分区，不应显示「下一阶段」: %q", tt.Texts())
	}
	// 断言去掉句号：空状态改为 EmptyStateCompact，标题按 UI_RESTRAINT §7.6 不带句号，文案本身不变。
	if !tt.HasText("暂无记忆条目") {
		t.Fatalf("记忆区应显示空态: %q", tt.Texts())
	}

	// Press Escape: closes Settings dialog and restores focus to the opener button.
	tt.Key(0, ui.KeyEscape)
	tt.Advance(50 * time.Millisecond)
	if m.SettingsOpen.Peek() {
		t.Fatal("按 Esc 应关闭设置弹窗")
	}
	if !tt.Focused("设置") {
		t.Fatal("关闭设置后焦点应回到「设置」按钮")
	}
	if u := tt.Untracked(); len(u) > 0 {
		t.Fatalf("设置页存在未跟踪读取: %v", u)
	}
}

func TestSettingsModelNotReadyBannerOpensModelSection(t *testing.T) {
	m := NewModel()
	m.SetConn(ConnOnline)
	m.SetModelReady(false)
	m.SettingsSection.Set(SettingsAbout)

	openedSec := SettingsAbout
	tt := openTester(t, m, Actions{
		OnOpenSettingsSection: func(sec SettingsSection) {
			openedSec = sec
			m.OpenSettings(sec)
		},
	}, 1320, 860)
	defer tt.Close()

	if err := tt.Click("打开设置"); err != nil {
		t.Fatalf("点击模型未就绪横幅的打开设置: %v", err)
	}
	tt.Advance(50 * time.Millisecond)
	if !m.SettingsOpen.Peek() || openedSec != SettingsModel {
		t.Fatalf("横幅应直接打开模型连接区: open=%v sec=%v", m.SettingsOpen.Peek(), openedSec)
	}
}
