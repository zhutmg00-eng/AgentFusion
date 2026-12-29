package longmarkdown

import (
	"runtime"
	"slices"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"
)

// Result 是（一份样本 × 一种策略）在一次构建里的测量结果。多轮取中位数时，
// 时间与分配量填中位数，节点计数填最后一轮的数（它们是确定的，同一输入每轮相同）。
type Result struct {
	Sample   string
	Strategy string
	Bytes    int
	Chunks   int

	// Cold 是进程里第一次构建这份样本的墙钟（文字系统还是冷的），供参考。
	Cold time.Duration
	// FirstFrame 是 NewTester（挂载 + 首帧）的墙钟中位数。
	FirstFrame time.Duration
	// Steady 是第二帧的墙钟中位数。
	Steady time.Duration

	// 首帧（挂载 + 首帧）累计的计数。
	Frames   int
	Made     int
	Measured int
	Arranged int
	Shaped   int
	Painted  int
	Reused   int
	Moved    int
	Bindings int
	// 稳态一帧（第二帧）新增的计数。
	SteadyMade, SteadyArranged, SteadyShaped, SteadyPainted, SteadyReused int

	// Retained 是两次 GC 之后 HeapAlloc 的增量：构建完成后仍然留在堆上的东西。
	Retained int64
	// TotalAlloc 是首帧期间进程一共申请了多少字节（含随后就被回收的垃圾）。
	TotalAlloc int64

	// 首帧构建时的行数（策略 c 的块数、策略 b 的 1 行）。
	Rows int
}

// runStatic 做一次静态摆放的测量：构建、读首帧、再跑一帧看稳态、量常驻堆。
func runStatic(sample Sample, st Strategy, chunks []string) Result {
	md := options()
	view := wholeView(sample, st, chunks, md)

	runtime.GC()
	runtime.GC()
	var before runtime.MemStats
	runtime.ReadMemStats(&before)

	start := time.Now()
	tt := ui.NewTester(view, WinW, WinH)
	first := time.Since(start)

	var mid runtime.MemStats
	runtime.ReadMemStats(&mid)
	s1 := tt.Stats()

	t2 := time.Now()
	tt.Frame()
	steady := time.Since(t2)
	s2 := tt.Stats()

	runtime.GC()
	runtime.GC()
	var after runtime.MemStats
	runtime.ReadMemStats(&after)

	r := Result{
		Sample: sample.Name, Strategy: st.String(), Bytes: sample.Bytes, Chunks: len(chunks),
		FirstFrame: first, Steady: steady,
		Frames: s1.Frames, Made: s1.Made, Measured: s1.Measured, Arranged: s1.Arranged,
		Shaped: s1.Shaped, Painted: s1.Painted, Reused: s1.Reused, Moved: s1.Moved, Bindings: s1.Bindings,
		SteadyMade: s2.Made - s1.Made, SteadyArranged: s2.Arranged - s1.Arranged,
		SteadyShaped: s2.Shaped - s1.Shaped, SteadyPainted: s2.Painted - s1.Painted,
		SteadyReused: s2.Reused - s1.Reused,
		Retained:     int64(after.HeapAlloc) - int64(before.HeapAlloc),
		TotalAlloc:   int64(mid.TotalAlloc) - int64(before.TotalAlloc),
	}
	switch st {
	case ListWholeRow:
		r.Rows = 1
	case ListChunkRows:
		r.Rows = len(chunks)
	}
	tt.Close()
	return r
}

// measureStatic 跑 runs 轮（另加一轮丢弃的预热，让文字系统与排版缓存热起来），
// 返回中位数结果。
func measureStatic(sample Sample, st Strategy, chunks []string, runs int) Result {
	// 预热：第一次构建会新建文字系统、加载字体，数字明显大于后面的轮次，
	// 单独记在 Cold 里，不混进中位数。
	cold := runStatic(sample, st, chunks)

	var (
		firsts, steadies []time.Duration
		rets, totals     []int64
		last             Result
	)
	for i := 0; i < runs; i++ {
		r := runStatic(sample, st, chunks)
		firsts = append(firsts, r.FirstFrame)
		steadies = append(steadies, r.Steady)
		rets = append(rets, r.Retained)
		totals = append(totals, r.TotalAlloc)
		last = r
	}
	last.Cold = cold.FirstFrame
	last.FirstFrame = medianDuration(firsts)
	last.Steady = medianDuration(steadies)
	last.Retained = medianInt64(rets)
	last.TotalAlloc = medianInt64(totals)
	return last
}

// StreamResult 是一份样本的流式追加测量。
type StreamResult struct {
	Sample   string
	Strategy string
	// Pieces 是追加次数，PieceBytes 是每次追加的字节数（最后一片除外）。
	Pieces, PieceBytes int
	// Total 是全部追加（每次追加之后跑一帧，再加收尾一帧）的墙钟中位数。
	Total time.Duration
	// PerPiece 是平均每次追加 + 一帧的墙钟。
	PerPiece time.Duration
	// FirstHalf、SecondHalf 是前一半与后一半追加各自的墙钟：正文越长，
	// 「在末尾追加」是不是越贵，看这两个数的比。
	FirstHalf, SecondHalf time.Duration
	// TotalAlloc 是整段流式期间进程申请的字节数中位数。
	TotalAlloc int64
	// Retained 是流结束时两次 GC 之后 HeapAlloc 的增量。
	Retained int64
	// Rows 是流结束时列表的行数（策略 c 冻结出来的块数 + 末尾那块）。
	Rows int
	// Made 是整段流式期间新建的节点数，Shaped 是塑形次数。
	Made, Shaped, Arranged, Painted int
}

// runStream 做一次流式测量：把 pieces 依次追加进正文，每次追加后跑一帧。
func runStream(sample Sample, st Strategy, pieces []string, reveal *markdown.Reveal) StreamResult {
	md := options()
	md.Reveal = reveal
	x := newStream(st, md, ChunkBytes)
	view := x.view()

	runtime.GC()
	runtime.GC()
	var before runtime.MemStats
	runtime.ReadMemStats(&before)

	start := time.Now()
	tt := ui.NewTester(view, WinW, WinH)
	s0 := tt.Stats()
	half := len(pieces) / 2
	var halfMark time.Time
	for i, p := range pieces {
		if i == half {
			halfMark = time.Now()
		}
		x.Append(p)
		tt.Frame()
	}
	firstHalf := halfMark.Sub(start)
	secondHalf := time.Since(halfMark)
	x.Finish()
	tt.Frame()
	total := time.Since(start)
	s1 := tt.Stats()

	var mid runtime.MemStats
	runtime.ReadMemStats(&mid)
	runtime.GC()
	runtime.GC()
	var after runtime.MemStats
	runtime.ReadMemStats(&after)

	r := StreamResult{
		Sample: sample.Name, Strategy: st.String(), Pieces: len(pieces),
		PieceBytes: len(pieces[0]), Total: total,
		FirstHalf: firstHalf, SecondHalf: secondHalf,
		TotalAlloc: int64(mid.TotalAlloc) - int64(before.TotalAlloc),
		Retained:   int64(after.HeapAlloc) - int64(before.HeapAlloc),
		Made:       s1.Made - s0.Made, Shaped: s1.Shaped - s0.Shaped,
		Arranged: s1.Arranged - s0.Arranged, Painted: s1.Painted - s0.Painted,
	}
	if r.Pieces > 0 {
		r.PerPiece = total / time.Duration(r.Pieces)
	}
	switch st {
	case ListWholeRow:
		r.Rows = 1
	case ListChunkRows:
		r.Rows = len(x.rows.Peek())
	}
	tt.Close()
	return r
}

// measureStream 跑 runs 轮流式测量（另加一轮丢弃的预热），返回中位数。
func measureStream(sample Sample, st Strategy, pieces []string, reveal *markdown.Reveal, runs int) StreamResult {
	runStream(sample, st, pieces, reveal)

	var (
		totals, firsts, seconds []time.Duration
		allocs, rets            []int64
		last                    StreamResult
	)
	for i := 0; i < runs; i++ {
		r := runStream(sample, st, pieces, reveal)
		totals = append(totals, r.Total)
		firsts = append(firsts, r.FirstHalf)
		seconds = append(seconds, r.SecondHalf)
		allocs = append(allocs, r.TotalAlloc)
		rets = append(rets, r.Retained)
		last = r
	}
	last.Total = medianDuration(totals)
	last.FirstHalf = medianDuration(firsts)
	last.SecondHalf = medianDuration(seconds)
	last.PerPiece = last.Total / time.Duration(max(last.Pieces, 1))
	last.TotalAlloc = medianInt64(allocs)
	last.Retained = medianInt64(rets)
	return last
}

func medianDuration(v []time.Duration) time.Duration {
	if len(v) == 0 {
		return 0
	}
	c := slices.Clone(v)
	slices.Sort(c)
	return c[len(c)/2]
}

func medianInt64(v []int64) int64 {
	if len(v) == 0 {
		return 0
	}
	c := slices.Clone(v)
	slices.Sort(c)
	return c[len(c)/2]
}

// mb 把字节数写成 MB（两位小数），用于表格。
func mb(n int64) float64 { return float64(n) / (1 << 20) }

// kb 把字节数写成 KB（一位小数）。
func kb(n int64) float64 { return float64(n) / 1024 }

// ms 把时长写成毫秒（一位小数）。
func ms(d time.Duration) float64 { return float64(d) / float64(time.Millisecond) }

// mustNoUntracked 检查视图没有在绑定之外读信号（DEV_CONVENTIONS §2.3）。
func mustNoUntracked(t *testing.T, label string, tt *ui.Tester) {
	t.Helper()
	if u := tt.Untracked(); len(u) > 0 {
		t.Errorf("%s: 视图在绑定之外读了信号：%v", label, u)
	}
}
