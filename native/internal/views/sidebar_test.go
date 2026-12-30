package views

import (
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
)

func TestNavPaneGroups(t *testing.T) {
	rec := &recorder{}
	m := reviewModel()
	tt := openTester(t, m, rec.actions(), 1320, 860)
	defer tt.Close()

	for _, want := range []string{"运行中", "待验收", reviewTitle1, reviewTitle2, "Ctrl+N"} {
		if !tt.HasText(want) {
			t.Errorf("左栏缺 %q: %q", want, tt.Texts())
		}
	}
	if tt.HasText("需要我处理") {
		t.Error("没有任务的分组不应显示")
	}
	// 折叠「待验收」：组内任务移除，计数仍在；再展开回来。
	if err := tt.Click("待验收"); err != nil {
		t.Fatal(err)
	}
	tt.Advance(400 * time.Millisecond)
	if tt.HasText(reviewTitle2) {
		t.Error("折叠后组内任务仍在")
	}
	if err := tt.Click("待验收"); err != nil {
		t.Fatal(err)
	}
	tt.Advance(400 * time.Millisecond)
	if !tt.HasText(reviewTitle2) {
		t.Error("展开后组内任务没回来")
	}
	// Ctrl+N 开始新任务（与按钮同一个动作）。
	tt.Key(ui.Cmd, ui.KeyN)
	if rec.newTasks != 1 {
		t.Errorf("Ctrl+N 没有上抛新任务: %d", rec.newTasks)
	}
	if err := tt.Click("新任务"); err != nil {
		t.Fatal(err)
	}
	if rec.newTasks != 2 {
		t.Errorf("新任务按钮没有上抛: %d", rec.newTasks)
	}
	if u := tt.Untracked(); len(u) > 0 {
		t.Errorf("未跟踪的读取: %v", u)
	}
}

func TestNavCompactRail(t *testing.T) {
	rec := &recorder{}
	m := reviewModel()
	tt := openTester(t, m, rec.actions(), 1100, 760)
	defer tt.Close()

	if tt.HasText(reviewTitle1) {
		t.Error("图标栏不应显示任务标题")
	}
	for _, name := range []string{"新任务", "审阅队列（2 项）", "运行中（1 项）", "待验收（2 项）", "切换主题", "设置", "已连接"} {
		if _, ok := tt.AccessNamed(name); !ok {
			t.Errorf("图标栏缺可访问名 %q", name)
		}
	}
	// 悬停给出与可访问名相同的提示。
	if err := tt.Hover("待验收（2 项）"); err != nil {
		t.Fatal(err)
	}
	tt.Advance(2 * time.Second)
	if !tt.HasText("待验收（2 项）") {
		t.Errorf("悬停没有提示: %q", tt.Texts())
	}
	// 点分组弹出该组任务，点任务切换并关闭弹出层。
	if err := tt.Click("待验收（2 项）"); err != nil {
		t.Fatal(err)
	}
	tt.Advance(100 * time.Millisecond)
	if err := tt.Click(reviewTitle2); err != nil {
		t.Fatalf("弹出层里没有任务: %v", err)
	}
	tt.Advance(300 * time.Millisecond)
	if m.Selected.Peek() != "r2" || len(rec.selected) != 1 {
		t.Errorf("没有切换: %q %v", m.Selected.Peek(), rec.selected)
	}
	if u := tt.Untracked(); len(u) > 0 {
		t.Errorf("未跟踪的读取: %v", u)
	}
}
