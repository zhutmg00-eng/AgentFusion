package views

import (
	"fmt"
	"runtime"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"
)

// buildLongMarkdownSample builds a deterministic Chinese Markdown document of
// at least targetBytes containing headings, paragraphs, lists, fenced code
// blocks and GFM tables (matching m0-long-markdown.md structure).
func buildLongMarkdownSample(targetBytes int) string {
	sentences := []string{
		"消息时间线按顶层块边界切分长回复，避免虚拟列表一次性构建整篇文稿。",
		"短消息仍保持一行一条，流式中的最后一条在收尾落定后再切换为分块行。",
		"围栏代码块和表格必须保持完整，切点只能落在 CommonMark 顶层块之间。",
		"切换会话或收起检查器时直接复用按消息 ID 缓存的源文切片，减少重复解析。",
		"跨块复制按源文 rune 偏移切片，即使中间块已经被虚拟列表回收也不会丢字。",
	}
	var b strings.Builder
	for i := 0; b.Len() < targetBytes; i++ {
		fmt.Fprintf(&b, "## 第 %d 节 · 长回复分段验证\n\n", i+1)
		fmt.Fprintf(&b, "标记段-%03d：%s%s\n\n", i+1, sentences[i%len(sentences)], sentences[(i+2)%len(sentences)])
		if i%3 == 0 {
			fmt.Fprintf(&b, "```go\n// 代码块-%03d\nfunc chunk_%d(x int) int {\n\treturn x + %d\n}\n```\n\n", i+1, i+1, i+1)
		}
		if i%4 == 1 {
			fmt.Fprintf(&b, "| 编号 | 指标 | 结论 |\n| --- | --- | --- |\n| %03d | 节点数 | 视口常数级 |\n| %03d | 常驻堆 | 与总长脱钩 |\n\n", i+1, i+2)
		}
	}
	return b.String()
}

func TestSplitMarkdownChunksBoundaries(t *testing.T) {
	// Short message stays 1 row.
	short := "这是一条短回复，长度远小于 4 KB。"
	shortRows := ExpandTimelineRows([]Block{{ID: "m1", Kind: KindText, Status: StatusDone, Body: short}}, "")
	if len(shortRows) != 1 || shortRows[0].Key != "m1" {
		t.Fatalf("短消息应保持一行一条: %+v", shortRows)
	}

	// User message is never chunked even if long.
	long25 := buildLongMarkdownSample(25 * 1024)
	userRows := ExpandTimelineRows([]Block{{ID: "u1", Kind: KindText, User: true, Status: StatusDone, Body: long25}}, "")
	if len(userRows) != 1 || userRows[0].Key != "u1" {
		t.Fatalf("用户消息不应分块: %d 行", len(userRows))
	}

	// Streaming message is NOT chunked while live.
	streamRows := ExpandTimelineRows([]Block{{ID: "live1", Kind: KindText, Status: StatusStreaming, Body: long25}}, "live1")
	if len(streamRows) != 1 || streamRows[0].Key != "live1" {
		t.Fatalf("流式中的消息不应分块: %d 行", len(streamRows))
	}

	// 25 KB & 100 KB completed replies split into 2-4 KB chunks at top-level
	// block boundaries, never cutting inside fenced code blocks or tables.
	for _, tc := range []struct {
		name  string
		bytes int
	}{
		{"25KB", 25 * 1024},
		{"100KB", 100 * 1024},
	} {
		t.Run(tc.name, func(t *testing.T) {
			src := buildLongMarkdownSample(tc.bytes)
			rows := ExpandTimelineRows([]Block{{ID: "m9", Kind: KindText, Status: StatusDone, Body: src}}, "")
			if len(rows) < 5 {
				t.Fatalf("%s 应该切成多块，只得到 %d 块", tc.name, len(rows))
			}
			for i, r := range rows {
				wantKey := fmt.Sprintf("m9#c%d", i)
				if r.Key != wantKey {
					t.Fatalf("第 %d 块键 = %q, want %q", i, r.Key, wantKey)
				}
				if count := strings.Count(r.Block.Body, "```"); count%2 != 0 {
					t.Fatalf("%s 第 %d 块切断了代码围栏（``` 出现 %d 次）", tc.name, i, count)
				}
				if strings.Contains(r.Block.Body, "| --- |") && !strings.Contains(r.Block.Body, "| 编号 |") {
					t.Fatalf("%s 第 %d 块切断了表格表头", tc.name, i)
				}
				if len(r.Block.Body) > 4*1024+512 {
					t.Fatalf("%s 第 %d 块过大: %d bytes", tc.name, i, len(r.Block.Body))
				}
				if i > 0 && r.StartRune < rows[i-1].EndRune {
					t.Fatalf("块 rune 偏移未递增: prev=%d cur=%d", rows[i-1].EndRune, r.StartRune)
				}
			}
			t.Logf("%s (%d bytes) -> %d chunks", tc.name, len(src), len(rows))
		})
	}
}

func TestTimelineStreamingUnchunkedThenChunkedOnSeal(t *testing.T) {
	rec := &recorder{}
	m := demoModel(StateRunning)
	blockID := "stream-long"
	m.SetDetail(&SessionDetail{
		ID: "s1", Title: titleFirst, State: StateRunning, Model: "gpt-x",
		Blocks: []Block{{ID: blockID, Kind: KindText, Status: StatusStreaming}},
	})

	tt := openTester(t, m, rec.actions(), 1320, 860)
	defer tt.Close()

	sample := buildLongMarkdownSample(10 * 1024)
	if !m.AppendChunk(blockID, sample[:4500]) {
		t.Fatal("首段增量被拒")
	}
	tt.Advance(200 * time.Millisecond)
	if !m.AppendChunk(blockID, sample[4500:]) {
		t.Fatal("二段增量被拒")
	}
	tt.Advance(200 * time.Millisecond)

	// While live, ExpandTimelineRows keeps it as a single row.
	liveID := m.Live.Peek().BlockID
	if rows := ExpandTimelineRows(m.Current().Blocks, liveID); len(rows) != 1 {
		t.Fatalf("流式期间应为 1 行，实际 %d 行", len(rows))
	}

	// Seal: now it becomes completed and expands into multiple chunks.
	if !m.SealChunk(blockID) {
		t.Fatal("封口失败")
	}
	tt.Advance(200 * time.Millisecond)
	rows := ExpandTimelineRows(m.Current().Blocks, "")
	if len(rows) < 3 {
		t.Fatalf("封口后应切为多块，实际 %d 行", len(rows))
	}
	if u := tt.Untracked(); len(u) > 0 {
		t.Fatalf("流式转分块出现未跟踪读取: %v", u)
	}
}

func TestTimelineCrossChunkCopyRecoversRecycledChunks(t *testing.T) {
	src := buildLongMarkdownSample(32 * 1024)
	rows := ExpandTimelineRows([]Block{{ID: "long1", Kind: KindText, Status: StatusDone, Body: src}}, "")
	if len(rows) < 8 {
		t.Fatalf("期望至少 8 块，实际 %d", len(rows))
	}

	// Simulate a cross-chunk selection where only chunk 0 and chunk 6 are
	// mounted in parts (chunks 1..5 were recycled by ui.List while scrolling).
	firstLine := firstParagraphLine(rows[0].Block.Body)
	lastLine := firstParagraphLine(rows[6].Block.Body)
	if firstLine == "" || lastLine == "" {
		t.Fatalf("未能找到首尾段落: %q / %q", firstLine, lastLine)
	}
	parts := []ui.SelectedText{
		{Text: firstLine, Start: 0, End: utf8.RuneCountInString(firstLine)},
		{Text: lastLine, Start: 0, End: utf8.RuneCountInString(lastLine)},
	}
	copied, ok := recoverCrossChunkSelection(rows, parts)
	if !ok {
		t.Fatal("跨块源文恢复失败")
	}
	// Verify intermediate chunks (e.g. chunk 3) that were NOT in `parts` are
	// present verbatim in the copied output.
	midMarker := firstParagraphLine(rows[3].Block.Body)
	if !strings.Contains(copied, firstLine) || !strings.Contains(copied, midMarker) || !strings.Contains(copied, lastLine) {
		t.Fatalf("跨块复制缺失中间块内容: len=%d, hasFirst=%v, hasMid=%v, hasLast=%v",
			len(copied), strings.Contains(copied, firstLine), strings.Contains(copied, midMarker), strings.Contains(copied, lastLine))
	}

	// Direct rune extraction helper check (with multi-byte CJK runes).
	sub := ExtractSourceByRunes("你好世界Markdown分块测试", 2, 12)
	if sub != "世界Markdown" {
		t.Fatalf("ExtractSourceByRunes = %q, want %q", sub, "世界Markdown")
	}
}

func firstParagraphLine(chunk string) string {
	for _, line := range strings.Split(chunk, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "标记段-") {
			return line
		}
	}
	return ""
}

// TestTimelineChunking25KBAnd100KBMetrics records node counts and live heap
// delta for 25 KB and 100 KB samples in views.Workbench compared against an
// unchunked single markdown.View baseline (evidence for MYGO_NEXT_PROMPT §2.D).
func TestTimelineChunking25KBAnd100KBMetrics(t *testing.T) {
	measureHeap := func() uint64 {
		runtime.GC()
		runtime.GC()
		var ms runtime.MemStats
		runtime.ReadMemStats(&ms)
		return ms.HeapAlloc
	}

	// Warm up Tester text pool once before taking measurements.
	warm := ui.NewTester(func() {
		markdown.View("预热中文排版系统与字体缓存。", &mdChunkOptions)
	}, 1320, 860)
	warm.Close()

	for _, tc := range []struct {
		name  string
		bytes int
	}{
		{"25KB", 25 * 1024},
		{"100KB", 100 * 1024},
	} {
		t.Run(tc.name, func(t *testing.T) {
			src := buildLongMarkdownSample(tc.bytes)

			// 1) Unchunked baseline: single markdown.View in ScrollView.
			beforeBase := measureHeap()
			baseTT := ui.NewTester(func() {
				ui.ScrollView().Children(func() {
					markdown.View(src, &mdChunkOptions)
				})
			}, 1320, 860)
			baseStats := baseTT.Stats()
			afterBase := measureHeap()
			baseTT.Close()

			// 2) Chunked Workbench timeline.
			m := demoModel(StateReady)
			m.SetDetail(&SessionDetail{
				ID: "s1", Title: titleFirst, State: StateReady, Model: "gpt-x",
				Blocks: []Block{
					{ID: "u1", Kind: KindText, User: true, Status: StatusDone, Body: "请输出详细调研报告。"},
					{ID: "a1", Kind: KindText, Status: StatusDone, Body: src},
				},
			})
			beforeChunk := measureHeap()
			chunkTT := openTester(t, m, (&recorder{}).actions(), 1320, 860)
			chunkStats := chunkTT.Stats()
			afterChunk := measureHeap()

			if u := chunkTT.Untracked(); len(u) > 0 {
				chunkTT.Close()
				t.Fatalf("分块时间线存在未跟踪读取: %v", u)
			}
			for _, r := range chunkTT.Remakes() {
				if r.Made > 32 {
					chunkTT.Close()
					t.Fatalf("分块时间线存在异常重建: %s (%d)", r.At, r.Made)
				}
			}
			chunkTT.Close()

			var baseDeltaMB, chunkDeltaMB float64
			if afterBase > beforeBase {
				baseDeltaMB = float64(afterBase-beforeBase) / (1024 * 1024)
			}
			if afterChunk > beforeChunk {
				chunkDeltaMB = float64(afterChunk-beforeChunk) / (1024 * 1024)
			}
			rows := ExpandTimelineRows(m.Current().Blocks, "")
			t.Logf("%s: chunks=%d | unchunked Made=%d Heap=+%.2fMB | chunked(Workbench) Made=%d Heap=+%.2fMB",
				tc.name, len(rows)-1, baseStats.Made, baseDeltaMB, chunkStats.Made, chunkDeltaMB)

			// For 100 KB, chunked Workbench (including sidebar/header/inspector)
			// must still build far fewer nodes than unchunked single markdown.View.
			if tc.name == "100KB" && chunkStats.Made >= baseStats.Made/2 {
				t.Fatalf("100KB 分块后节点数未明显下降: chunked=%d, unchunked=%d", chunkStats.Made, baseStats.Made)
			}
		})
	}
}
