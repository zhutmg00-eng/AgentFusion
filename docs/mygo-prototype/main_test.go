package main

import (
	"image/png"
	"os"
	"testing"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"
)

// Verify incremental Chinese text and virtual rows with the pinned toolkit.
func TestStreamInList(t *testing.T) {
	rows := make([]int, 1000)
	for i := range rows {
		rows[i] = i
	}
	built := 0
	body, done := ui.NewSignal("正在"), ui.NewSignal(false)
	tt := ui.NewTester(func() {
		ui.List(rows, func(id int) int { return id }, func(id int, _ ui.ListRow) {
			built++
			if id == 0 {
				markdown.Stream(body, done, nil)
			} else {
				ui.Textf("历史消息 %d", id)
			}
		}).Style(s.Height(420), s.Width(640))
	}, 640, 420)
	defer tt.Close()
	body.Set("正在核对")
	tt.Advance(time.Second)
	if !tt.HasText("正在核对") {
		t.Fatalf("partial text missing: %q", tt.Texts())
	}
	body.Set("正在核对中文输入法。")
	done.Set(true)
	tt.Advance(time.Second)
	if !tt.HasText("正在核对中文输入法。") || built >= len(rows) {
		t.Fatalf("built %d rows, got %q", built, tt.Texts())
	}
	t.Logf("row builds across test: %d for %d entries", built, len(rows))
}

func TestReview(t *testing.T) {
	for _, width := range []int{1160, 1320} {
		d := newDemo()
		tt := ui.NewTester(d.view, float32(width), 740)
		func() {
			defer tt.Close()
			click := func(name string) {
				t.Helper()
				if err := tt.Click(name); err != nil {
					t.Fatalf("width %d: %v, %q", width, err, tt.Texts())
				}
			}
			click("收起")
			click("展开")
			click("上下文与用量")
			click("任务文件")
			click("拒绝")
			if d.state.Peek() != declined || tt.HasText("标记已验收") {
				t.Fatal("declined task accepted")
			}
			click("重新演示审批")
			click("允许一次")
			click("切换预览")
			if !d.preview.Peek() || !tt.HasText("发布清单.md") {
				t.Fatal("missing deliverable")
			}
			click("标记已验收")
			if d.state.Peek() != accepted || tt.HasText("允许一次") {
				t.Fatal("approval remains after acceptance")
			}
			click("重置演示")
			if d.state.Peek() != waiting || d.preview.Peek() {
				t.Fatal("reset failed")
			}
		}()
	}
}

// Regenerate the design document's illustrations only on explicit request.
func TestRender(t *testing.T) {
	if os.Getenv("RENDER_DESIGN") != "1" {
		t.Skip("set RENDER_DESIGN=1 to export")
	}
	d := newDemo()
	tt := ui.NewTester(d.view, 1320, 794)
	defer tt.Close()
	save := func(name string) {
		t.Helper()
		f, err := os.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		if err := png.Encode(f, tt.Image()); err != nil {
			t.Fatal(err)
		}
	}
	save("approval.png")
	for _, name := range []string{"允许一次", "切换预览"} {
		if err := tt.Click(name); err != nil {
			t.Fatal(err)
		}
	}
	save("review.png")
}
