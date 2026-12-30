package views

import (
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"agentfusion/native/internal/components"
)

func openPlainShell(t *testing.T, toolbar func(), w, h float32) *ui.Tester {
	t.Helper()
	return ui.NewTester(func() {
		components.ApplyFluent(ui.Current(), false)
		Shell(toolbar, func() { components.BodyText("内容区") })
	}, w, h)
}

// TestShellTitleBar：自绘工具栏可拖动窗口（双击最大化由 DragWindow 提供），
// 右侧让出系统标题按钮的位置，内容区从标题栏下方开始。
func TestShellTitleBar(t *testing.T) {
	tt := openPlainShell(t, func() {
		ui.Spacer()
		components.SubtleButton("同步状态", func() {})
	}, 1000, 600)
	defer tt.Close()
	tt.SetTitleBar(ui.TitleBar{Height: 32, Right: components.CaptionButtonsWidth})
	tt.Advance(50 * time.Millisecond)

	if tt.HasText("AgentFusion") || !tt.HasText("内容区") {
		t.Fatalf("外壳缺内容: %q", tt.Texts())
	}
	if !tt.DragRegionAt(ui.Point{X: 400, Y: components.TitleBarHeight / 2}) {
		t.Error("标题栏空白处应能拖动窗口")
	}
	if tt.DragRegionAt(ui.Point{X: 400, Y: components.TitleBarHeight + 40}) {
		t.Error("内容区不应拖动窗口")
	}
	r, ok := tt.Find("同步状态")
	if !ok {
		t.Fatal("找不到标题栏右侧小件")
	}
	if r.X+r.W > 1000-components.CaptionButtonsWidth {
		t.Errorf("标题栏小件压到了系统标题按钮区: %+v", r)
	}
	if r.Y > components.TitleBarHeight {
		t.Errorf("小件不在标题栏里: %+v", r)
	}
	c, ok := tt.Find("内容区")
	if !ok || c.Y < components.TitleBarHeight {
		t.Errorf("内容区应在标题栏下方: %+v", c)
	}
	if u := tt.Untracked(); len(u) > 0 {
		t.Errorf("未跟踪的读取: %v", u)
	}
}

func TestTaskToolbarPanels(t *testing.T) {
	m := demoModel(StateReady)
	d := demoDetail("s1", strings.Repeat("长标题", 26), StateReady)
	m.SetDetail(d)
	m.SetDraft("保留草稿")
	tt := openTester(t, m, Actions{}, 1320, 860)
	defer tt.Close()
	tt.SetTitleBar(ui.TitleBar{Right: components.CaptionButtonsWidth, Height: components.TitleBarHeight})
	tt.Advance(time.Second)

	click := func(label string) {
		t.Helper()
		r, ok := tt.Find(label)
		if !ok || r.Y >= components.TitleBarHeight || r.X+r.W > 1320-components.CaptionButtonsWidth {
			t.Fatalf("工具栏按钮 %s 位置异常: %+v", label, r)
		}
		if tt.DragRegionAt(ui.Point{X: r.X + r.W/2, Y: r.Y + r.H/2}) {
			t.Fatalf("点击 %s 不应拖动窗口", label)
		}
		if err := tt.Click(label); err != nil {
			t.Fatal(err)
		}
		tt.Advance(400 * time.Millisecond)
	}
	click("切换侧栏")
	if tt.HasText("Ctrl+N") || !tt.HasText(d.Title) {
		t.Fatal("收起侧栏后工具栏仍应显示当前任务")
	}
	click("检查器")
	if tt.HasText("验收记录.md") {
		t.Fatal("宽屏检查器未收起")
	}
	click("切换侧栏")
	click("检查器")
	if !tt.HasText("Ctrl+N") || !tt.HasText("验收记录.md") {
		t.Fatal("两侧面板未恢复")
	}
	tt.Resize(1040, 700)
	tt.Advance(400 * time.Millisecond)
	if tt.HasText("Ctrl+N") || tt.HasText("验收记录.md") {
		t.Fatal("窄窗应切换为紧凑侧栏和抽屉")
	}
	click("切换侧栏")
	if !tt.HasText("Ctrl+N") || m.Draft.Peek() != "保留草稿" || m.Selected.Peek() != "s1" {
		t.Fatal("面板切换不应丢失任务或草稿")
	}
	if u := tt.Untracked(); len(u) > 0 {
		t.Fatalf("未跟踪读取: %v", u)
	}
}

// TestShellVibrancyFallback：系统材质生效时根透明（露出 Mica），否则画不透明回退色。
func TestShellVibrancyFallback(t *testing.T) {
	tt := openPlainShell(t, nil, 400, 200)
	defer tt.Close()
	tt.Advance(50 * time.Millisecond)
	if a := tt.Image().RGBAAt(200, 150).A; a != 255 {
		t.Errorf("无材质时应画不透明回退色，alpha=%d", a)
	}
	tt.SetVibrancy(true)
	tt.Advance(50 * time.Millisecond)
	if a := tt.Image().RGBAAt(200, 150).A; a == 255 {
		t.Errorf("材质生效时根应透明，alpha=%d", a)
	}
}
