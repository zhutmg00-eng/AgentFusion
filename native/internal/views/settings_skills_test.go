package views

import (
	"testing"
	"time"
)

func TestSettingsSkillsSection(t *testing.T) {
	var (
		reviews  [][2]string // (id, decision)
		adopts   []string
		refreshs int
	)

	m := demoModel(StateReady)
	m.SetSettings(SettingsState{
		Skills: []SkillInfo{
			{Name: "pdf-extract", Description: "提取 PDF 文本与表格", WhenToUse: "处理 PDF 附件时", Source: "builtin"},
			{Name: "release-notes", Description: "根据提交记录生成发布说明", Source: "workspace", SourcePath: "skills/release-notes"},
		},
		SkillReport: &SkillReport{Proposed: 1, Adopted: 1},
		SkillProposals: []SkillProposal{
			{ID: "p1", Title: "代码走读助手", Body: "按变更范围逐文件审读并给出风险清单。", Tags: []string{"review", "go"}, Status: "proposed"},
			{ID: "p2", Title: "日志诊断", Body: "按错误码聚合日志并定位根因。", Tags: []string{"logs"}, Status: "approved"},
		},
	}, true)

	act := Actions{
		OnOpenSettingsSection: func(sec SettingsSection) { m.OpenSettings(sec) },
		OnRefreshSkills:       func() { refreshs++ },
		OnReviewSkillProposal: func(id, decision string) {
			reviews = append(reviews, [2]string{id, decision})
		},
		OnAdoptSkillProposal: func(id string) { adopts = append(adopts, id) },
	}

	tt := openTester(t, m, act, 1320, 860)
	defer tt.Close()

	if err := tt.Click("设置"); err != nil {
		t.Fatalf("点击设置: %v", err)
	}
	tt.Advance(50 * time.Millisecond)

	if err := tt.Click("技能"); err != nil {
		t.Fatalf("切换到技能区: %v", err)
	}
	tt.Advance(50 * time.Millisecond)

	// 已加载技能：名称、来源标签、适用说明。
	for _, want := range []string{"pdf-extract", "release-notes", "内置", "工作区", "适用：处理 PDF 附件时", "共 2 个"} {
		if !tt.HasText(want) {
			t.Errorf("技能区缺少 %q: %q", want, tt.Texts())
		}
	}
	// 提案状态与汇总。
	for _, want := range []string{"代码走读助手", "日志诊断", "待审核", "已通过", "待审 1", "已采纳 1", "共 2 条"} {
		if !tt.HasText(want) {
			t.Errorf("提案区缺少 %q: %q", want, tt.Texts())
		}
	}
	if tt.HasText("下一阶段") {
		t.Fatalf("技能区已是真实分区，不应再显示「下一阶段」: %q", tt.Texts())
	}

	// 通过 proposed 提案 → review(id, "adopt")；拒绝 → review(id, "reject")。
	if err := tt.Click("通过 代码走读助手"); err != nil {
		t.Fatalf("点击通过: %v", err)
	}
	if len(reviews) != 1 || reviews[0] != [2]string{"p1", "adopt"} {
		t.Fatalf("通过回调不对: %v", reviews)
	}
	if err := tt.Click("拒绝 代码走读助手"); err != nil {
		t.Fatalf("点击拒绝: %v", err)
	}
	if len(reviews) != 2 || reviews[1] != [2]string{"p1", "reject"} {
		t.Fatalf("拒绝回调不对: %v", reviews)
	}

	// 采纳 approved 提案。
	if err := tt.Click("采纳"); err != nil {
		t.Fatalf("点击采纳: %v", err)
	}
	if len(adopts) != 1 || adopts[0] != "p2" {
		t.Fatalf("采纳回调不对: %v", adopts)
	}

	// 重新扫描。
	if err := tt.Click("重新扫描"); err != nil {
		t.Fatalf("点击重新扫描: %v", err)
	}
	if refreshs != 1 {
		t.Fatalf("重新扫描未回调: %d", refreshs)
	}

	if u := tt.Untracked(); len(u) > 0 {
		t.Fatalf("技能区存在未跟踪读取: %v", u)
	}
}

func TestSettingsSkillsSectionEmptyAndBusy(t *testing.T) {
	m := demoModel(StateReady)
	m.SetSettings(SettingsState{SkillsBusy: true}, true)

	tt := openTester(t, m, Actions{OnOpenSettingsSection: func(sec SettingsSection) { m.OpenSettings(sec) }}, 1320, 860)
	defer tt.Close()

	if err := tt.Click("设置"); err != nil {
		t.Fatalf("点击设置: %v", err)
	}
	tt.Advance(50 * time.Millisecond)
	if err := tt.Click("技能"); err != nil {
		t.Fatalf("切换到技能区: %v", err)
	}
	tt.Advance(50 * time.Millisecond)

	// 断言去掉句号：空状态改为 EmptyStateCompact，标题按 UI_RESTRAINT §7.6 不带句号，文案本身不变。
	for _, want := range []string{"暂无已加载技能", "暂无技能提案", "正在加载…", "共 0 个"} {
		if !tt.HasText(want) {
			t.Errorf("空态缺少 %q: %q", want, tt.Texts())
		}
	}
}
