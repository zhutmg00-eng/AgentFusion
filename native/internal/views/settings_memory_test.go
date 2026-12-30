package views

import (
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
)

func TestSettingsMemorySection(t *testing.T) {
	var (
		adds     [][2]any // (content, pinned)
		updates  [][3]any // (id, content, pinned)
		deletes  []string
		searches []string
		refreshs int
	)

	m := demoModel(StateReady)
	m.SetSettings(SettingsState{
		MemoryEntries: []MemoryEntry{
			{ID: "a0000007", Scope: "global", Content: "用户偏好中文回复", Pinned: true},
			{ID: "b0000008", Scope: "room", Content: "项目使用 Go 1.27"},
		},
		MemoryStats: &MemoryStats{Total: 2, Pinned: 1, ByScope: map[string]int{"global": 1, "room": 1}},
	}, true)

	act := Actions{
		OnOpenSettingsSection: func(sec SettingsSection) { m.OpenSettings(sec) },
		OnRefreshMemory:       func() { refreshs++ },
		OnSearchMemory:        func(q string) { searches = append(searches, q) },
		OnAddMemory: func(content string, pinned bool) {
			adds = append(adds, [2]any{content, pinned})
		},
		OnUpdateMemory: func(id string, content string, pinned bool) {
			updates = append(updates, [3]any{id, content, pinned})
		},
		OnDeleteMemory: func(id string) { deletes = append(deletes, id) },
	}

	tt := openTester(t, m, act, 1320, 860)
	defer tt.Close()

	if err := tt.Click("设置"); err != nil {
		t.Fatalf("点击设置: %v", err)
	}
	tt.Advance(50 * time.Millisecond)

	if err := tt.Click("记忆"); err != nil {
		t.Fatalf("切换到记忆区: %v", err)
	}
	tt.Advance(50 * time.Millisecond)

	// 条目、置顶徽标、作用域标签与统计。
	for _, want := range []string{"用户偏好中文回复", "项目使用 Go 1.27", "置顶", "全局", "会话", "共 2 条 · 置顶 1 条 · 全局 1 · 会话 1", "搜索记忆", "新增记忆"} {
		if !tt.HasText(want) {
			t.Errorf("记忆区缺少 %q: %q", want, tt.Texts())
		}
	}
	if tt.HasText("下一阶段") {
		t.Fatalf("记忆区已是真实分区，不应再显示「下一阶段」: %q", tt.Texts())
	}

	// 新增记忆：输入后保存 → OnAddMemory("hello", false)。
	if err := tt.Focus("新增记忆内容"); err != nil {
		t.Fatalf("聚焦新增记忆: %v", err)
	}
	tt.Type("hello")
	tt.Advance(50 * time.Millisecond)
	if err := tt.Click("保存记忆"); err != nil {
		t.Fatalf("点击保存记忆: %v", err)
	}
	if len(adds) != 1 || adds[0][0] != "hello" || adds[0][1] != false {
		t.Fatalf("新增记忆回调不对: %v", adds)
	}

	// 清空草稿后保存按钮应不可用（不会再次回调）。
	if err := tt.Click("清空"); err != nil {
		t.Fatalf("点击清空: %v", err)
	}
	if m.SettingsMemoryDraft.Peek() != "" {
		t.Fatalf("清空后草稿应为空: %q", m.SettingsMemoryDraft.Peek())
	}

	// 编辑第一条：进入编辑态，改文本后保存 → OnUpdateMemory(7, "...", true)。
	// 条目列表在搜索/新增卡片下方：先滚到可见再点。
	tt.Scroll(ui.Point{X: 760, Y: 430}, 0, 420)
	tt.Advance(50 * time.Millisecond)
	if err := tt.Click("编辑 a0000007"); err != nil {
		t.Fatalf("点击编辑: %v", err)
	}
	tt.Advance(50 * time.Millisecond)
	if m.SettingsMemoryEditID.Peek() != "a0000007" || m.SettingsMemoryEditBody.Peek() != "用户偏好中文回复" {
		t.Fatalf("进入编辑态的信号不对: id=%q body=%q", m.SettingsMemoryEditID.Peek(), m.SettingsMemoryEditBody.Peek())
	}
	if err := tt.Focus("编辑记忆内容"); err != nil {
		t.Fatalf("聚焦编辑框: %v", err)
	}
	// 用信号整体替换文本（等价于全选后输入新内容）。
	m.SettingsMemoryEditBody.Set("用户偏好简洁中文回复")
	tt.Advance(50 * time.Millisecond)
	if err := tt.Click("保存编辑 a0000007"); err != nil {
		t.Fatalf("点击保存编辑: %v", err)
	}
	if len(updates) != 1 || updates[0][0] != "a0000007" || updates[0][1] != "用户偏好简洁中文回复" || updates[0][2] != true {
		t.Fatalf("更新记忆回调不对: %v", updates)
	}

	// 删除第二条（编辑框收起后布局回移，再滚一次确保可见）。
	tt.Scroll(ui.Point{X: 760, Y: 430}, 0, 420)
	tt.Advance(50 * time.Millisecond)
	if err := tt.Click("删除 b0000008"); err != nil {
		t.Fatalf("点击删除: %v", err)
	}
	if len(deletes) != 1 || deletes[0] != "b0000008" {
		t.Fatalf("删除记忆回调不对: %v", deletes)
	}

	// 搜索：空关键词 → 刷新；有关键词 → 搜索。
	if err := tt.Click("搜索"); err != nil {
		t.Fatalf("点击搜索（空）: %v", err)
	}
	if refreshs != 1 || len(searches) != 0 {
		t.Fatalf("空关键词应刷新而非搜索: refresh=%d searches=%v", refreshs, searches)
	}
	if err := tt.Focus("记忆关键词"); err != nil {
		t.Fatalf("聚焦搜索框: %v", err)
	}
	tt.Type("偏好")
	tt.Advance(50 * time.Millisecond)
	if err := tt.Click("搜索"); err != nil {
		t.Fatalf("点击搜索: %v", err)
	}
	if len(searches) != 1 || searches[0] != "偏好" {
		t.Fatalf("搜索回调不对: %v", searches)
	}
	// 清除按钮只在有关键词时出现；点击后回到完整列表。
	if err := tt.Click("清除"); err != nil {
		t.Fatalf("点击清除: %v", err)
	}
	if m.SettingsMemorySearch.Peek() != "" || refreshs != 2 {
		t.Fatalf("清除后应清空关键词并刷新: q=%q refresh=%d", m.SettingsMemorySearch.Peek(), refreshs)
	}

	// 刷新按钮在分区顶部；前面为点列表里的按钮滚动过，先滚回去。
	tt.Scroll(ui.Point{X: 760, Y: 430}, 0, -2000)
	tt.Advance(50 * time.Millisecond)
	if err := tt.Click("刷新"); err != nil {
		t.Fatalf("点击刷新: %v", err)
	}
	if refreshs != 3 {
		t.Fatalf("刷新按钮未回调: %d", refreshs)
	}

	if u := tt.Untracked(); len(u) > 0 {
		t.Fatalf("记忆区存在未跟踪读取: %v", u)
	}
}

func TestSettingsMemorySectionEmpty(t *testing.T) {
	m := demoModel(StateReady)
	m.SetSettings(SettingsState{}, true)

	tt := openTester(t, m, Actions{OnOpenSettingsSection: func(sec SettingsSection) { m.OpenSettings(sec) }}, 1320, 860)
	defer tt.Close()

	if err := tt.Click("设置"); err != nil {
		t.Fatalf("点击设置: %v", err)
	}
	tt.Advance(50 * time.Millisecond)
	if err := tt.Click("记忆"); err != nil {
		t.Fatalf("切换到记忆区: %v", err)
	}
	tt.Advance(50 * time.Millisecond)
	// 断言去掉句号：空状态改为 EmptyStateCompact，标题按 UI_RESTRAINT §7.6 不带句号，文案本身不变。
	if !tt.HasText("暂无记忆条目") {
		t.Fatalf("空态缺少「暂无记忆条目」: %q", tt.Texts())
	}
}
