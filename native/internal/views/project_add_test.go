package views

import (
	"testing"
	"time"
)

// 添加现有项目（W2 补齐）：左栏「最近会话」标题行的唯一入口、中栏顶部的
// 结果反馈条，以及取消/失败两条边界路径的呈现。

func TestAddProjectEntryAndFeedbackBanners(t *testing.T) {
	rec := &recorder{}
	m := demoModel(StateIdle)
	tt := openTester(t, m, rec.actions(), 1320, 860)
	defer tt.Close()

	// 入口在左栏「最近会话」标题行（与项目筛选同一行），点击只上抛、不改状态。
	if err := tt.Click("添加项目"); err != nil {
		t.Fatal(err)
	}
	if rec.addProjects != 1 {
		t.Fatalf("点击没有上抛添加项目: %d", rec.addProjects)
	}
	if m.ProjectID.Get() != "" {
		t.Errorf("入口不应自己改项目筛选: %q", m.ProjectID.Get())
	}

	// 反馈条：中性结果就地出现，「知道了」清除；两种反馈互斥。
	m.SetWorkbenchNotice("已添加项目「代码仓库」，新对话会沿用当前项目。")
	tt.Advance(50 * time.Millisecond)
	if !tt.HasText("已添加项目「代码仓库」") {
		t.Errorf("成功反馈没有显示: %q", tt.Texts())
	}
	if err := tt.Click("知道了"); err != nil {
		t.Fatal(err)
	}
	tt.Advance(50 * time.Millisecond)
	if tt.HasText("已添加项目") {
		t.Error("「知道了」没有收掉成功反馈")
	}

	// 失败反馈替换中性反馈，关闭后不再出现。
	m.SetWorkbenchError("添加项目失败：请选择磁盘上的文件夹，而不是整个磁盘。")
	tt.Advance(50 * time.Millisecond)
	if !tt.HasText("添加项目失败") || tt.HasText("已添加项目") {
		t.Errorf("失败反馈没有替换成功反馈: %q", tt.Texts())
	}
	if err := tt.Click("知道了"); err != nil {
		t.Fatal(err)
	}
	tt.Advance(50 * time.Millisecond)
	if tt.HasText("添加项目失败") {
		t.Error("「知道了」没有收掉失败反馈")
	}
	if u := tt.Untracked(); len(u) > 0 {
		t.Errorf("未跟踪的读取: %v", u)
	}
}

func TestAddProjectCompactRailHasNoEntry(t *testing.T) {
	rec := &recorder{}
	m := demoModel(StateIdle)
	tt := openTester(t, m, rec.actions(), 1100, 760)
	defer tt.Close()

	// 窄窗图标栏本来就没有项目筛选，「添加项目」也不进图标栏；宽窗可用。
	if err := tt.Click("添加项目"); err == nil {
		t.Error("紧凑图标栏不应有添加项目入口")
	}
}
