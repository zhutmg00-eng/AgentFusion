package views

import (
	"slices"
	"testing"

	"agentfusion/native/internal/components"
)

func TestGroupOf(t *testing.T) {
	cases := []struct {
		name  string
		item  SessionSummary
		group TaskGroup
		tone  components.Tone
		note  string
	}{
		{"运行中带审批", SessionSummary{State: StateRunning, Approvals: 2}, GroupNeedsMe, components.ToneNeedsMe, "等待审批 · 2 项"},
		{"失败", SessionSummary{State: StateNeedsAttention}, GroupNeedsMe, components.ToneFailed, "需要处理"},
		{"失败且有审批时审批优先", SessionSummary{State: StateNeedsAttention, Approvals: 1}, GroupNeedsMe, components.ToneNeedsMe, "等待审批 · 1 项"},
		{"运行中", SessionSummary{State: StateRunning}, GroupRunning, components.ToneRunning, "执行中"},
		{"待验收", SessionSummary{State: StateReady}, GroupReview, components.ToneReview, "待验收"},
		{"已验收", SessionSummary{State: StateAccepted}, GroupDone, components.ToneDone, "已验收"},
		{"已停止", SessionSummary{State: StateStopped}, GroupDone, components.TonePending, "已停止"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if g := GroupOf(c.item); g != c.group {
				t.Errorf("分组 = %v（%s），想要 %v（%s）", g, g.Title(), c.group, c.group.Title())
			}
			if tone := RowTone(c.item); tone != c.tone {
				t.Errorf("形状 = %v，想要 %v", tone, c.tone)
			}
			if note := RowNote(c.item); note != c.note {
				t.Errorf("说明 = %q，想要 %q", note, c.note)
			}
		})
	}
}

func TestGroupSessions(t *testing.T) {
	ss := []SessionSummary{
		{ID: "a", State: StateReady},
		{ID: "b", State: StateRunning, Approvals: 1},
		{ID: "c", State: StateRunning},
		{ID: "d", State: StateAccepted},
		{ID: "e", State: StateReady},
		{ID: "f", State: StateNeedsAttention},
		{ID: "g", State: StateStopped},
	}
	orig := slices.Clone(ss)
	got := GroupSessions(ss)
	want := [4][]string{{"b", "f"}, {"c"}, {"a", "e"}, {"d", "g"}}
	for g := range want {
		var ids []string
		for _, item := range got[g] {
			ids = append(ids, item.ID)
		}
		if !slices.Equal(ids, want[g]) {
			t.Errorf("%s = %v，想要 %v", TaskGroup(g).Title(), ids, want[g])
		}
	}
	if !slices.Equal(ss, orig) {
		t.Error("GroupSessions 改了输入")
	}
	if q := ReviewQueue(ss); len(q) != 2 || q[0].ID != "a" || q[1].ID != "e" {
		t.Errorf("审阅队列 = %+v", q)
	}
	if empty := GroupSessions(nil); len(empty[0])+len(empty[1])+len(empty[2])+len(empty[3]) != 0 {
		t.Error("空输入应得到四个空组")
	}
}

func TestTaskGroupMeta(t *testing.T) {
	cases := []struct {
		g     TaskGroup
		title string
		tone  components.Tone
	}{
		{GroupNeedsMe, "需要我处理", components.ToneNeedsMe},
		{GroupRunning, "运行中", components.ToneRunning},
		{GroupReview, "待验收", components.ToneReview},
		{GroupDone, "已完成", components.ToneDone},
	}
	if len(TaskGroups) != len(cases) {
		t.Fatalf("分组数 = %d", len(TaskGroups))
	}
	for i, c := range cases {
		if TaskGroups[i] != c.g || c.g.Title() != c.title || c.g.Tone() != c.tone {
			t.Errorf("分组 %d = %s/%v，想要 %s/%v", i, c.g.Title(), c.g.Tone(), c.title, c.tone)
		}
	}
}

// TestRowTrailingNote：会话行尾唯一优先状态，顺序 待审批 > 异常 > 运行中 > 未读 > 时间；
// 未接线未读计数时传 false，行尾回落到前几档。
func TestRowTrailingNote(t *testing.T) {
	cases := []struct {
		name   string
		item   SessionSummary
		unread bool
		want   string
	}{
		{"待审批压过时间", SessionSummary{Approvals: 2, UpdatedAt: "10:24"}, false, "待审批 2"},
		{"异常压过运行与时间", SessionSummary{State: StateNeedsAttention, UpdatedAt: "昨天"}, false, "需要处理"},
		{"运行中压过时间", SessionSummary{State: StateRunning, UpdatedAt: "10:24"}, false, "运行中"},
		{"未读压过时间", SessionSummary{State: StateIdle, UpdatedAt: "周一"}, true, "未读"},
		{"都不命中给时间", SessionSummary{State: StateIdle, UpdatedAt: "周一"}, false, "周一"},
		{"全不命中为空", SessionSummary{State: StateIdle}, false, ""},
	}
	for _, c := range cases {
		if got := RowTrailingNote(c.item, c.unread); got != c.want {
			t.Errorf("%s: RowTrailingNote = %q，想要 %q", c.name, got, c.want)
		}
	}
}

// TestInboxSessions：「等你处理」= 待审批 → 失败 → 待验收，组内保持输入顺序；运行中/已完成不进。
func TestInboxSessions(t *testing.T) {
	ss := []SessionSummary{
		{ID: "r1", State: StateReady},
		{ID: "f1", State: StateNeedsAttention},
		{ID: "x", State: StateRunning},
		{ID: "a1", State: StateRunning, Approvals: 1},
		{ID: "r2", State: StateReady},
		{ID: "a2", State: StateReady, Approvals: 3},
		{ID: "d", State: StateAccepted},
		{ID: "s", State: StateStopped},
	}
	var ids []string
	for _, it := range InboxSessions(ss) {
		ids = append(ids, it.ID)
	}
	want := []string{"a1", "a2", "f1", "r1", "r2"}
	if len(ids) != len(want) {
		t.Fatalf("InboxSessions = %v，想要 %v", ids, want)
	}
	for i := range want {
		if ids[i] != want[i] {
			t.Fatalf("InboxSessions = %v，想要 %v", ids, want)
		}
	}
	if len(InboxSessions(nil)) != 0 {
		t.Error("空输入应为空")
	}
}
