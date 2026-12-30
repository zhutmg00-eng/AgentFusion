package views

import (
	"testing"
	"time"
)

func TestSettingsAutomationSection(t *testing.T) {
	var (
		killed    int
		refreshed int
	)
	m := demoModel(StateReady)
	m.SetSettings(SettingsState{
		Automation: &AutomationStatus{
			BrowserAvailable: true, BrowserDriver: "playwright-cli", BrowserSessions: 2,
			ComputerAvailable: false, ComputerReason: "驱动未安装",
			EmergencyStopped: false,
		},
	}, false)

	act := Actions{
		OnOpenSettingsSection: func(sec SettingsSection) { m.OpenSettings(sec) },
		OnRefreshAutomation:   func() { refreshed++ },
		OnAutomationKill:      func() { killed++ },
	}

	tt := openTester(t, m, act, 1320, 860)
	defer tt.Close()

	if err := tt.Click("设置"); err != nil {
		t.Fatalf("点击设置: %v", err)
	}
	tt.Advance(50 * time.Millisecond)
	if err := tt.Click("桌面自动化"); err != nil {
		t.Fatalf("切换到桌面自动化区: %v", err)
	}
	tt.Advance(50 * time.Millisecond)

	for _, want := range []string{"浏览器驱动", "桌面驱动", "可用", "playwright-cli", "2 个活动会话", "不可用", "驱动未安装"} {
		if !tt.HasText(want) {
			t.Errorf("自动化区缺少文案 %q: %q", want, tt.Texts())
		}
	}
	if tt.HasText("下一阶段") {
		t.Fatalf("自动化区已接通后端，不应再显示下一阶段: %q", tt.Texts())
	}

	if err := tt.Click("刷新"); err != nil {
		t.Fatalf("点击刷新: %v", err)
	}
	tt.Advance(50 * time.Millisecond)
	if refreshed != 1 {
		t.Fatalf("刷新自动化应回调一次，得到 %d", refreshed)
	}

	// 紧急停止需要两步确认；取消不触发请求。
	if err := tt.Click("紧急停止全部自动化"); err != nil {
		t.Fatalf("点击紧急停止: %v", err)
	}
	tt.Advance(50 * time.Millisecond)
	if !tt.HasText("确认要停止全部自动化会话吗？") {
		t.Fatalf("点击紧急停止后应出现确认行: %q", tt.Texts())
	}
	if err := tt.Click("取消"); err != nil {
		t.Fatalf("点击取消: %v", err)
	}
	tt.Advance(50 * time.Millisecond)
	if tt.HasText("确认要停止全部自动化会话吗？") || killed != 0 {
		t.Fatalf("取消后确认行应消失且不发请求: killed=%d texts=%q", killed, tt.Texts())
	}

	if err := tt.Click("紧急停止全部自动化"); err != nil {
		t.Fatalf("再次点击紧急停止: %v", err)
	}
	tt.Advance(50 * time.Millisecond)
	if err := tt.Click("确认停止"); err != nil {
		t.Fatalf("点击确认停止: %v", err)
	}
	tt.Advance(50 * time.Millisecond)
	if killed != 1 {
		t.Fatalf("确认停止应回调一次 OnAutomationKill，得到 %d", killed)
	}
	if m.SettingsAutomationConfirm.Peek() {
		t.Fatal("确认停止后确认标记应复位")
	}
	if u := tt.Untracked(); len(u) > 0 {
		t.Fatalf("自动化区存在未跟踪读取: %v", u)
	}
}

func TestSettingsAutomationSectionEmergencyStopped(t *testing.T) {
	var killed, resumed int
	m := demoModel(StateReady)
	m.SetSettings(SettingsState{
		Automation: &AutomationStatus{EmergencyStopped: true},
	}, false)
	tt := openTester(t, m, Actions{
		OnOpenSettingsSection: func(sec SettingsSection) { m.OpenSettings(sec) },
		OnAutomationKill:      func() { killed++ },
		OnAutomationResume:    func() { resumed++ },
	}, 1320, 860)
	defer tt.Close()

	if err := tt.Click("设置"); err != nil {
		t.Fatalf("点击设置: %v", err)
	}
	tt.Advance(50 * time.Millisecond)
	if err := tt.Click("桌面自动化"); err != nil {
		t.Fatalf("切换到桌面自动化区: %v", err)
	}
	tt.Advance(50 * time.Millisecond)

	if !tt.HasText("已紧急停止") {
		t.Fatalf("紧急停止状态应显示徽标: %q", tt.Texts())
	}
	if tt.HasText("紧急停止全部自动化") {
		t.Fatalf("已停止时不应再显示停止按钮: %q", tt.Texts())
	}
	if !tt.HasText("恢复自动化") {
		t.Fatalf("已停止时应提供恢复按钮: %q", tt.Texts())
	}
	if err := tt.Click("恢复自动化"); err != nil {
		t.Fatalf("点击恢复自动化: %v", err)
	}
	if killed != 0 || resumed != 1 {
		t.Fatalf("恢复应只触发 resume 回调: killed=%d resumed=%d", killed, resumed)
	}
}

func TestSettingsAutomationSectionNotLoaded(t *testing.T) {
	m := demoModel(StateReady)
	tt := openTester(t, m, Actions{OnOpenSettingsSection: func(sec SettingsSection) { m.OpenSettings(sec) }}, 1320, 860)
	defer tt.Close()

	if err := tt.Click("设置"); err != nil {
		t.Fatalf("点击设置: %v", err)
	}
	tt.Advance(50 * time.Millisecond)
	if err := tt.Click("桌面自动化"); err != nil {
		t.Fatalf("切换到桌面自动化区: %v", err)
	}
	tt.Advance(50 * time.Millisecond)
	if !tt.HasText("尚未加载驱动状态。") || tt.HasText("浏览器驱动") {
		t.Fatalf("状态未加载时只显示一行说明，不渲染驱动卡: %q", tt.Texts())
	}
}
