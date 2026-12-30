package views

import (
	"testing"
	"time"
)

func TestSettingsSubagentsSection(t *testing.T) {
	var refreshed int

	m := demoModel(StateReady)
	m.SetSettings(SettingsState{
		Subagents: []SubagentProfile{
			{Name: "worker", Description: "执行多步骤实现任务", Tools: []string{ToolsAll}, Source: "builtin"},
			{Name: "researcher", Description: "深度检索与资料核对", Tools: []string{"read", "grep"}, ReadOnly: true, Model: "gpt-x", ThinkingLevel: "high", Source: "builtin"},
		},
	}, false)

	act := Actions{
		OnOpenSettingsSection: func(sec SettingsSection) { m.OpenSettings(sec) },
		OnRefreshSubagents:    func() { refreshed++ },
	}

	tt := openTester(t, m, act, 1320, 860)
	defer tt.Close()

	if err := tt.Click("设置"); err != nil {
		t.Fatalf("点击设置: %v", err)
	}
	tt.Advance(50 * time.Millisecond)
	if err := tt.Click("子代理"); err != nil {
		t.Fatalf("切换到子代理区: %v", err)
	}
	tt.Advance(50 * time.Millisecond)

	for _, want := range []string{"worker", "researcher", "只读", "继承主代理工具", "内置", "工具 2 个：read、grep", "gpt-x · 思考 high", "跟随默认模型", "共 2 个"} {
		if !tt.HasText(want) {
			t.Errorf("子代理区缺少文案 %q: %q", want, tt.Texts())
		}
	}
	if tt.HasText("下一阶段") {
		t.Fatalf("子代理区已接通后端，不应再显示下一阶段: %q", tt.Texts())
	}

	if err := tt.Click("刷新"); err != nil {
		t.Fatalf("点击刷新: %v", err)
	}
	tt.Advance(50 * time.Millisecond)
	if refreshed != 1 {
		t.Fatalf("刷新子代理应回调一次，得到 %d", refreshed)
	}
	if u := tt.Untracked(); len(u) > 0 {
		t.Fatalf("子代理区存在未跟踪读取: %v", u)
	}
}

func TestSettingsSubagentsSectionEmpty(t *testing.T) {
	m := demoModel(StateReady)
	m.SetSettings(SettingsState{SubagentsError: "读取 /api/agents 失败"}, false)
	tt := openTester(t, m, Actions{OnOpenSettingsSection: func(sec SettingsSection) { m.OpenSettings(sec) }}, 1320, 860)
	defer tt.Close()

	if err := tt.Click("设置"); err != nil {
		t.Fatalf("点击设置: %v", err)
	}
	tt.Advance(50 * time.Millisecond)
	if err := tt.Click("子代理"); err != nil {
		t.Fatalf("切换到子代理区: %v", err)
	}
	tt.Advance(50 * time.Millisecond)

	// 断言去掉句号：空状态改为 EmptyStateCompact，标题按 UI_RESTRAINT §7.6 不带句号，文案本身不变。
	if !tt.HasText("没有可用的子代理档案") || !tt.HasText("读取 /api/agents 失败") || !tt.HasText("共 0 个") {
		t.Fatalf("空状态与错误应同时可见: %q", tt.Texts())
	}
}
