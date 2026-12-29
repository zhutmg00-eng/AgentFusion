package longmarkdown

import (
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"
)

// TestSpikeScroll 量「行回收」的代价：把列表滚到远处再滚回来，看建了多少节点、
// 用了多久。策略 c 每次有块重新进入视口就要重建它；策略 b 只有一行，滚不出
// 视口，也就没有回收。
func TestSpikeScroll(t *testing.T) {
	sample := Samples()[1]
	chunks := SplitChunks(sample.Text, ChunkBytes)

	type probe struct {
		name string
		rows []row
	}
	probes := []probe{
		{name: "c List多行=分块", rows: chunkRows(chunks)},
		{name: "b List一行=整篇", rows: []row{{ID: 0, Text: sample.Text}}},
	}

	t.Logf("滚动的代价（样本 %s，%d 字节；每步 = 一次 ScrollTo + 一帧）", sample.Name, sample.Bytes)
	t.Logf("%s", sep(104))
	t.Logf("%-22s %-22s %9s %8s %8s %8s", "策略", "步骤", "帧ms", "Made", "Arranged", "Shaped")
	t.Logf("%s", sep(104))
	for _, p := range probes {
		md := options()
		var list *ui.ListElement[row, int]
		tt := ui.NewTester(func() {
			list = ui.List(p.rows, rowKey, func(r row, _ ui.ListRow) {
				rowView(r, md)
			}).Style(windowStyle())
		}, WinW, WinH)

		last := len(p.rows) - 1
		steps := []struct {
			name  string
			to    int
			align s.Alignment
		}{
			{"滚到末尾", last, s.End},
			{"滚到后半", last * 3 / 4, s.Start},
			{"滚回顶部", 0, s.Start},
			{"再滚到末尾", last, s.End},
		}
		for _, step := range steps {
			before := tt.Stats()
			t0 := time.Now()
			list.ScrollTo(step.to, step.align)
			tt.Frame()
			d := time.Since(t0)
			after := tt.Stats()
			first, lastVisible := list.Visible()
			t.Logf("%-22s %-22s %9.1f %8d %8d %8d  （可见行 [%d,%d)）",
				p.name, step.name, ms(d), after.Made-before.Made,
				after.Arranged-before.Arranged, after.Shaped-before.Shaped, first, lastVisible)
		}
		tt.Close()
	}
	t.Logf("%s", sep(104))
}

// chunkRows 把切好的块包成列表行。
func chunkRows(chunks []string) []row {
	rows := make([]row, len(chunks))
	for i, c := range chunks {
		rows[i] = row{ID: i, Text: c}
	}
	return rows
}

// TestSpikeSelection 取证 #1471 的第二个问题：虚拟列表里的选择会不会随着
// 行被回收而丢。两个场景：
//
//  1. 一行一条短消息，外面套一个共享选区的 Selectable 容器（mygo 的聊天建议）。
//  2. 一条长消息按块切成行，块内用 markdown.View 自己的选区（本项目的写法）。
func TestSpikeSelection(t *testing.T) {
	t.Run("列表行", func(t *testing.T) { probeListSelection(t) })
	t.Run("分块正文", func(t *testing.T) { probeChunkSelection(t) })
}

// probeListSelection 在 200 行短消息的列表里拖选两行，再滚到远处与滚回来，
// 每一步都用 Ctrl+C 看剪贴板里还有没有选区。
func probeListSelection(t *testing.T) {
	rows := make([]row, 200)
	for i := range rows {
		rows[i] = row{ID: i, Text: fmt.Sprintf("消息 %03d：这是第 %d 条消息的正文，用来观察虚拟列表的行回收与选区。", i, i)}
	}
	var list *ui.ListElement[row, int]
	tt := ui.NewTester(func() {
		ui.Column().Selectable().Style(s.Width(WinW), s.Height(WinH)).Children(func() {
			list = ui.List(rows, rowKey, func(r row, _ ui.ListRow) {
				ui.Text(r.Text)
			}).Style(s.Grow(1))
		})
	}, WinW, WinH)
	defer tt.Close()

	first, _ := tt.Find(rows[1].Text)
	second, _ := tt.Find(rows[3].Text)
	tt.Drag(
		ui.Point{X: first.X + 2, Y: first.Y + first.H/2},
		ui.Point{X: second.X + second.W/2, Y: second.Y + second.H/2},
	)
	clip1 := copyNow(tt)

	before := tt.Stats()
	list.ScrollTo(len(rows)-1, s.End)
	tt.Frame()
	madeOut := tt.Stats().Made - before.Made
	clip2 := copyNow(tt)

	before = tt.Stats()
	list.ScrollTo(0, s.Start)
	tt.Frame()
	madeBack := tt.Stats().Made - before.Made
	clip3 := copyNow(tt)

	t.Logf("拖选两行后复制 %d 字节：[%s]", len(clip1), clipOf(clip1))
	t.Logf("滚到末尾（新造 %d 个节点）后复制 %d 字节，与第一次相同=%v：[%s]",
		madeOut, len(clip2), clip2 == clip1, clipOf(clip2))
	t.Logf("滚回顶部（新造 %d 个节点）后复制 %d 字节，与第一次相同=%v：[%s]",
		madeBack, len(clip3), clip3 == clip1, clipOf(clip3))
	if clip1 == "" {
		t.Logf("注意：连第一次拖选都没有复制出内容，这个场景下选区本身没建立起来")
	}

	// 再来一次：单击选中一行里的一个字，滚到看不见它，再 Shift+单击另一行。
	// 这是 issue #1471 里第二颗子弹的写法。
	list.ScrollTo(0, s.Start)
	tt.Frame()
	head, _ := tt.Find(rows[1].Text)
	tt.ClickAt(ui.Point{X: head.X + 2, Y: head.Y + head.H/2})
	tt.HoldModifiers(ui.Shift)
	list.ScrollTo(40, s.Start)
	tt.Frame()
	held, ok := tt.Find(rows[40].Text)
	if ok {
		tt.ClickAt(ui.Point{X: held.X + held.W/2, Y: held.Y + held.H/2})
	}
	tt.HoldModifiers(0)
	shifted := copyNow(tt)
	list.ScrollTo(0, s.Start)
	tt.Frame()
	back := copyNow(tt)
	t.Logf("单击后滚走再 Shift+单击另一行，复制 %d 字节：[%s]", len(shifted), clipOf(shifted))
	t.Logf("滚回原位后复制 %d 字节：[%s]", len(back), clipOf(back))
}

// probeChunkSelection 把 100 KB 正文按 4 KB 切成行，每行一个 markdown.View，
// 在视口里选一段，滚到末尾再滚回顶部，看选区还在不在。
func probeChunkSelection(t *testing.T) {
	sample := Samples()[1]
	md := options()
	var list *ui.ListElement[row, int]
	tt := ui.NewTester(func() {
		list = ui.List(chunkRows(SplitChunks(sample.Text, ChunkBytes)), rowKey, func(r row, _ ui.ListRow) {
			rowView(r, md)
		}).Style(windowStyle())
	}, WinW, WinH)
	defer tt.Close()

	target := longText(tt)
	if target == "" {
		t.Skip("视口里没有找到足够长的文本")
	}
	r, ok := tt.Find(target)
	if !ok {
		t.Skipf("找不到文本 %q", target)
	}
	// 在这段文本里从第二个字拖到第十个字，选中一小段。
	tt.Drag(
		ui.Point{X: r.X + 6, Y: r.Y + r.H/2},
		ui.Point{X: r.X + 160, Y: r.Y + r.H/2},
	)
	clip1 := copyNow(tt)

	before := tt.Stats()
	list.ScrollTo(26, s.End)
	tt.Frame()
	madeOut := tt.Stats().Made - before.Made
	clip2 := copyNow(tt)

	before = tt.Stats()
	list.ScrollTo(0, s.Start)
	tt.Frame()
	madeBack := tt.Stats().Made - before.Made
	clip3 := copyNow(tt)

	t.Logf("块内拖选后复制 %d 字节：[%s]", len(clip1), clipOf(clip1))
	t.Logf("滚到末尾（新造 %d 个节点）后复制 %d 字节，与第一次相同=%v：[%s]",
		madeOut, len(clip2), clip2 == clip1, clipOf(clip2))
	t.Logf("滚回顶部（新造 %d 个节点）后复制 %d 字节，与第一次相同=%v：[%s]",
		madeBack, len(clip3), clip3 == clip1, clipOf(clip3))
}

// copyNow 清空剪贴板、按 Ctrl+C，然后读回剪贴板里的文本。
func copyNow(tt *ui.Tester) string {
	tt.SetClipboard("")
	tt.Key(ui.Ctrl, ui.KeyC)
	tt.Frame()
	return tt.Clipboard()
}

// clipOf 把剪贴板内容压成一行，方便打表。
func clipOf(s string) string {
	s = strings.ReplaceAll(s, "\r\n", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	if len(s) > 60 {
		s = s[:60] + "…"
	}
	return s
}

// longText 找视口里第一段足够长的文本，用来拖选。
func longText(tt *ui.Tester) string {
	for _, tx := range tt.Texts() {
		if utf8.RuneCountInString(tx) > 20 && strings.ContainsAny(tx, "。，") {
			return tx
		}
	}
	return ""
}

var _ = markdown.AtOnce
