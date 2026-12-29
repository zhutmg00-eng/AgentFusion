package longmarkdown

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"
)

// TestSpikeSample 检查样本本身：两档大小、块数、可复现，以及分块法的切点。
// 它不测量渲染，只保证后面测的是同一份东西。
func TestSpikeSample(t *testing.T) {
	for _, s := range Samples() {
		t.Logf("%s: %d 字节（%.1f KB），顶层块 %d（标题 %d、表格 %d、代码块 %d、列表 %d），%d 行",
			s.Name, s.Bytes, float64(s.Bytes)/1024, s.Blocks, s.Headings, s.Tables, s.CodeBlocks, s.ListItems,
			strings.Count(s.Text, "\n")+1)

		// 宽松 sanity：只要求档位对得上、块种类齐全、内容是句子。
		if s.Bytes < 20*1024 || s.Bytes > 130*1024 {
			t.Errorf("%s: 大小 %d 超出预期档位", s.Name, s.Bytes)
		}
		if s.Blocks < 40 {
			t.Errorf("%s: 顶层块只有 %d，样本太碎", s.Name, s.Blocks)
		}
		if s.Headings == 0 || s.Tables == 0 || s.CodeBlocks == 0 || s.ListItems == 0 {
			t.Errorf("%s: 块种类不全：%+v", s.Name, s)
		}
		if again := buildSample(len(s.Text)); len(again) < s.Bytes-1024 {
			t.Errorf("%s: 生成不确定，第二次只有 %d 字节", s.Name, len(again))
		}

		chunks := SplitChunks(s.Text, ChunkBytes)
		if len(chunks) < 2 {
			t.Fatalf("%s: 只切出 %d 块", s.Name, len(chunks))
		}
		var maxChunk, total int
		for _, c := range chunks {
			maxChunk = max(maxChunk, len(c))
			total += len(c)
			// 切点不能落在围栏代码块里：块内的围栏数必须成对。
			if n := strings.Count(c, "```"); n%2 != 0 {
				t.Errorf("%s: 有一块里的围栏代码块不成对（%d 个 ```）", s.Name, n)
			}
		}
		t.Logf("%s: 切成 %d 块，最大 %d 字节（目标 %d），块覆盖 %d / %d 字节",
			s.Name, len(chunks), maxChunk, ChunkBytes, total, s.Bytes)
		if maxChunk > ChunkBytes*2 {
			t.Errorf("%s: 有一块 %d 字节，远超目标 %d", s.Name, maxChunk, ChunkBytes)
		}
	}
}

// TestSpikeStatic 是对比表的第一张：整篇到齐时的构建代价。
//
// 三种策略 × 两档样本，每格跑 runs 轮取中位数（另有一轮丢弃的预热）。
func TestSpikeStatic(t *testing.T) {
	const runs = 7
	var results []Result
	for _, s := range Samples() {
		chunks := SplitChunks(s.Text, ChunkBytes)
		for _, st := range Strategies() {
			results = append(results, measureStatic(s, st, chunks, runs))
		}
	}

	t.Logf("整篇构建（窗口 %d×%d，每格中位数 %d 轮；无窗口 Tester，CPU 绘制，虚拟时钟）", WinW, WinH, runs)
	t.Logf("%s", sep(112))
	t.Logf("%-22s %-7s %5s %5s %9s %9s %10s %10s",
		"策略", "样本", "块数", "行数", "首帧ms", "冷帧ms", "常驻MB", "分配MB")
	t.Logf("%s", sep(112))
	for _, r := range results {
		t.Logf("%-22s %-7s %5d %5d %9.1f %9.1f %10.2f %10.2f",
			r.Strategy, r.Sample, r.Chunks, r.Rows, ms(r.FirstFrame), ms(r.Cold), mb(r.Retained), mb(r.TotalAlloc))
	}
	t.Logf("%s", sep(112))
	t.Logf("%-22s %-7s %7s %8s %8s %7s %8s %7s %6s %8s %6s",
		"策略", "样本", "Made", "Measured", "Arranged", "Shaped", "Painted", "Reused", "Moved", "Bindings", "Frames")
	t.Logf("%s", sep(112))
	for _, r := range results {
		t.Logf("%-22s %-7s %7d %8d %8d %7d %8d %7d %6d %8d %6d",
			r.Strategy, r.Sample, r.Made, r.Measured, r.Arranged, r.Shaped, r.Painted, r.Reused, r.Moved, r.Bindings, r.Frames)
	}
	t.Logf("%s", sep(112))
	t.Logf("稳态（第二帧，什么都不变）：")
	t.Logf("%-22s %-7s %8s %7s %8s %7s %8s %7s",
		"策略", "样本", "帧ms", "Made", "Arranged", "Shaped", "Painted", "Reused")
	for _, r := range results {
		t.Logf("%-22s %-7s %8.2f %7d %8d %7d %8d %7d",
			r.Strategy, r.Sample, ms(r.Steady), r.SteadyMade, r.SteadyArranged, r.SteadyShaped, r.SteadyPainted, r.SteadyReused)
	}
	t.Logf("%s", sep(112))

	// 宽松 sanity：三种策略都建出了东西，且分块法不会比整篇建得更多。
	for i, r := range results {
		if r.Made == 0 || r.Frames == 0 {
			t.Errorf("%s/%s: 什么也没建（Made=%d Frames=%d）", r.Strategy, r.Sample, r.Made, r.Frames)
		}
		if i%3 == 2 && r.Made > results[i-1].Made {
			t.Errorf("%s/%s: 分块建的节点（%d）比整篇一行（%d）还多",
				r.Strategy, r.Sample, r.Made, results[i-1].Made)
		}
	}
}

// TestSpikeChunkSweep 换不同的块大小看策略 c 的取舍：块越小，视口里建的越少，
// 但行数越多，滚动时的重建也越多。
func TestSpikeChunkSweep(t *testing.T) {
	const runs = 5
	sizes := []int{1024, 2048, 4096, 8192, 16384}
	s := Samples()[1]

	t.Logf("策略 c 的块大小（样本 %s，%d 字节，窗口 %d×%d，中位数 %d 轮）", s.Name, s.Bytes, WinW, WinH, runs)
	t.Logf("%s", sep(96))
	t.Logf("%-9s %6s %9s %10s %10s %8s %8s %8s",
		"块大小", "行数", "首帧ms", "常驻MB", "分配MB", "Made", "Shaped", "Arranged")
	t.Logf("%s", sep(96))
	for _, size := range sizes {
		chunks := SplitChunks(s.Text, size)
		r := measureStatic(s, ListChunkRows, chunks, runs)
		t.Logf("%-9s %6d %9.1f %10.2f %10.2f %8d %8d %8d",
			fmt.Sprintf("%d KB", size/1024), len(chunks), ms(r.FirstFrame), mb(r.Retained), mb(r.TotalAlloc),
			r.Made, r.Shaped, r.Arranged)
	}
	t.Logf("%s", sep(96))
}

// TestSpikeStream 是第二张表：同一段正文按增量到达时的累计代价。
func TestSpikeStream(t *testing.T) {
	const appends = 50
	const runs = 5
	reveal := noReveal()
	var results []StreamResult
	for _, s := range Samples() {
		pieces := streamPieces(s.Text, appends)
		for _, st := range Strategies() {
			results = append(results, measureStream(s, st, pieces, reveal, runs))
		}
	}

	t.Logf("流式增量（每次追加后跑一帧；%d 次追加；Reveal 设为立即显示并关闭淡入，"+
		"因此量的是解析、建元素、排版与绘制，不含揭示节奏与淡入；中位数 %d 轮）", appends, runs)
	t.Logf("%s", sep(120))
	t.Logf("%-22s %-7s %5s %7s %9s %9s %10s %10s %7s %9s %8s",
		"策略", "样本", "追加", "每次B", "累计ms", "每次ms", "前半ms", "后半ms", "行数", "分配MB", "常驻MB")
	t.Logf("%s", sep(120))
	for _, r := range results {
		t.Logf("%-22s %-7s %5d %7d %9.1f %9.2f %10.1f %10.1f %7d %9.2f %8.2f",
			r.Strategy, r.Sample, r.Pieces, r.PieceBytes, ms(r.Total), ms(r.PerPiece),
			ms(r.FirstHalf), ms(r.SecondHalf), r.Rows, mb(r.TotalAlloc), mb(r.Retained))
	}
	t.Logf("%s", sep(120))
	t.Logf("%-22s %-7s %9s %9s %9s %9s", "策略", "样本", "Made", "Arranged", "Shaped", "Painted")
	for _, r := range results {
		t.Logf("%-22s %-7s %9d %9d %9d %9d", r.Strategy, r.Sample, r.Made, r.Arranged, r.Shaped, r.Painted)
	}
	t.Logf("%s", sep(120))

	for _, r := range results {
		if r.Total <= 0 || r.Made == 0 {
			t.Errorf("%s/%s: 流式什么都没做", r.Strategy, r.Sample)
		}
	}
}

// noReveal 是「立即显示、不淡入」的揭示设置：把节奏与淡入从流式测量里拿掉，
// 剩下的就是解析、建元素、排版与绘制。
func noReveal() *markdown.Reveal {
	return &markdown.Reveal{Unit: markdown.AtOnce, Fade: -1}
}

func sep(n int) string {
	return strings.Repeat("-", n)
}

var _ = time.Second
var _ = ui.NewTester
