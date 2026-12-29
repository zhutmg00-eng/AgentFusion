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
				markdown.Stream(body, done, &streamOptions)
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
	for _, width := range []int{1040, 1160, 1320} {
		d := newDemo()
		tt := ui.NewTester(d.view, float32(width), 700)
		func() {
			defer tt.Close()
			click := func(name string) {
				t.Helper()
				if err := tt.Click(name); err != nil {
					t.Fatalf("width %d: %v, %q", width, err, tt.Texts())
				}
			}
			click("运行 python check_release.py")
			if !tt.HasText("检查完成，输出 release.json。没有遗漏的变更编号。") {
				t.Fatal("missing tool details")
			}
			click("运行 python check_release.py")
			click("收起")
			click("展开")
			click("上下文与用量")
			click("任务文件")
			click("查看改动")
			if _, found := tt.Find("待审批的文件改动"); !found {
				t.Fatal("missing diff")
			}
			click("拒绝")
			if _, found := tt.Find("待审批的文件改动"); found {
				t.Fatal("diff still open after rejection")
			}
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

func TestReplay(t *testing.T) {
	d := newDemo()
	d.auto = true
	tt := ui.NewTester(d.view, 1040, 700)
	defer tt.Close()
	tt.Advance(2 * time.Second)
	if d.state.Peek() != running || d.body.Peek() == "" || d.body.Peek() == reply {
		t.Fatal("missing incremental reply")
	}
	d.draft.Set("保留草稿")
	if err := tt.Click("停止"); err != nil {
		t.Fatal(err)
	}
	partial := d.body.Peek()
	tt.Advance(8 * time.Second)
	if d.state.Peek() != stopped || partial != d.body.Peek() || d.draft.Peek() != "保留草稿" {
		t.Fatal("cancelled replay is still active")
	}
	if err := tt.Click("重播执行"); err != nil {
		t.Fatal(err)
	}
	tt.Advance(8 * time.Second)
	if d.state.Peek() != waiting || d.body.Peek() != reply || d.draft.Peek() != "保留草稿" {
		t.Fatal("replay did not settle")
	}
	if err := tt.Click("切换主题"); err != nil {
		t.Fatal(err)
	}
	if !d.ctx.Theme().Dark {
		t.Fatal("missing dark theme")
	}
}

func TestRimWork(t *testing.T) {
	d := newDemo()
	d.state.Set(running)
	tt := ui.NewTester(func() { d.ctx = ui.Current(); d.composer() }, 640, 120)
	defer tt.Close()
	tt.Advance(time.Second)
	start := tt.Stats()
	tt.Advance(time.Second)
	end := tt.Stats()
	t.Logf("rim over one second: %d frames, %d new nodes, %d arrangements", end.Frames-start.Frames, end.Made-start.Made, end.Arranged-start.Arranged)
	if end.Frames == start.Frames || end.Made != start.Made || end.Arranged != start.Arranged {
		t.Fatal("rim must repaint without rebuilding or layout")
	}
	idle := func(reason string) {
		t.Helper()
		tt.Advance(time.Second)
		before := tt.Stats()
		tt.Advance(5 * time.Second)
		if n := tt.Stats().Frames - before.Frames; n != 0 {
			t.Errorf("%s: %d unexpected frames", reason, n)
		}
	}
	tt.SetWindowHidden(true)
	idle("hidden")
	tt.SetWindowHidden(false)
	tt.SetReduceMotion(true)
	idle("reduced motion")
	tt.SetReduceMotion(false)
	d.state.Set(waiting)
	idle("waiting")
}

func TestDesignAssets(t *testing.T) {
	for family, icons := range map[string]map[string]string{"file": paperAssets.Files, "solid": paperAssets.Solid, "ui": paperAssets.Icons} {
		for key := range icons {
			glyph(family + "/" + key)
		}
	}
	for ext, pair := range paperAssets.Kinds {
		key, tint := fileKind("a." + ext)
		if key != pair[0] || tint != pair[1] || paperAssets.Files[key] == "" {
			t.Errorf("unsupported %s", ext)
		}
		color(paperAssets.Tint[tint])
	}
	for name, want := range map[string]string{"readme.md": "readme", "D:\\样本\\DEMO.PY": "python", "Dockerfile.dev": "docker", "spec/OpenAPI.yml": "openapi", ".hidden": "file", "x.md": "markdown", "x.zzz": "file"} {
		if got, _ := fileKind(name); got != want {
			t.Errorf("%s got %s", name, got)
		}
	}
}

// Regenerate the design document's illustrations only on explicit request.
func TestRender(t *testing.T) {
	if os.Getenv("RENDER_DESIGN") != "1" {
		t.Skip("set RENDER_DESIGN=1 to export")
	}
	d := newDemo()
	tt := ui.NewTesterWith(d.view, 1320, 794, ui.TesterOptions{Now: time.Unix(0, 0)})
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
	tt.Resize(1320, 920)
	if err := tt.Click("查看改动"); err != nil {
		t.Fatal(err)
	}
	save("changes.png")
	tt.Resize(1320, 794)
	for _, name := range []string{"允许一次", "切换预览"} {
		if err := tt.Click(name); err != nil {
			t.Fatal(err)
		}
	}
	save("review.png")
	if err := tt.Click("切换主题"); err != nil {
		t.Fatal(err)
	}
	if err := tt.Click("重播执行"); err != nil {
		t.Fatal(err)
	}
	tt.Advance(5130 * time.Millisecond)
	save("stream-dark.png")
}
