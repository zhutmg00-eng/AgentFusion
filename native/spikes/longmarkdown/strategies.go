package longmarkdown

import (
	"slices"
	"strings"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"
)

// Strategy 是参与比较的三种摆放方式。
type Strategy int

const (
	// ScrollWhole 是普通 ScrollView 加一个 markdown.View：整篇内容不虚拟化。
	ScrollWhole Strategy = iota
	// ListWholeRow 是 ui.List 的一行 = 整篇 markdown.View，也就是当前设计
	// （MYGO_SCREENS §3 / workbench.go 的 timeline）写的「一行一条消息」。
	ListWholeRow
	// ListChunkRows 是 ui.List 的多行 = 按顶层块切开的 chunk，每行一块
	// markdown.View；切点只在顶层块边界上，每块不超过 chunkBytes。
	ListChunkRows
)

// String 返回策略的名字，用于表格。
func (st Strategy) String() string {
	switch st {
	case ScrollWhole:
		return "a ScrollView+整篇View"
	case ListWholeRow:
		return "b List一行=整篇"
	default:
		return "c List多行=分块"
	}
}

// Strategies 返回三种策略，顺序固定。
func Strategies() []Strategy {
	return []Strategy{ScrollWhole, ListWholeRow, ListChunkRows}
}

// 测量的窗口：800×900 与 issue #1471 的数字取同一尺寸，便于对照。
const (
	WinW = 800
	WinH = 900
	// ChunkBytes 是策略 c 的目标块大小（约 4 KB，落在要求的 3–5 KB 里）。
	ChunkBytes = 4 * 1024
)

// windowStyle 让三种策略的窗口尺寸一致，只有摆放方式不同。
func windowStyle() s.Attr { return s.Of(s.Width(WinW), s.Height(WinH)) }

// options 是一份新的 markdown 选项。每次测量用新的选项对象，避免上一轮留下
// 的图片缓存等状态混进下一轮。
func options() *markdown.Options { return &markdown.Options{} }

// row 是列表的一行：一条完整消息（策略 b）或一块正文（策略 c）。
// Live/Done 非 nil 时这一行是仍在写入的正文，用 markdown.Stream 跟着它们。
type row struct {
	ID   int
	Text string
	Live *ui.Signal[string]
	Done *ui.Signal[bool]
}

// rowKey 是列表的键。
func rowKey(r row) int { return r.ID }

// rowView 按一行画出内容：完成态用 markdown.View，流式用 markdown.Stream。
func rowView(r row, md *markdown.Options) {
	if r.Live != nil {
		markdown.Stream(r.Live, r.Done, md)
		return
	}
	markdown.View(r.Text, md)
}

// wholeView 返回静态摆放的视图：整篇正文已经到齐。
func wholeView(sample Sample, st Strategy, chunks []string, md *markdown.Options) func() {
	switch st {
	case ScrollWhole:
		return func() {
			ui.ScrollView().Style(windowStyle()).Children(func() {
				markdown.View(sample.Text, md)
			})
		}
	case ListWholeRow:
		rows := []row{{ID: 0, Text: sample.Text}}
		return func() {
			ui.List(rows, rowKey, func(r row, _ ui.ListRow) {
				rowView(r, md)
			}).Style(windowStyle())
		}
	default:
		rows := make([]row, len(chunks))
		for i, c := range chunks {
			rows[i] = row{ID: i, Text: c}
		}
		return func() {
			ui.List(rows, rowKey, func(r row, _ ui.ListRow) {
				rowView(r, md)
			}).Style(windowStyle())
		}
	}
}

// streamer 是一份正在写入的正文在一种策略下的摆放。
//
// 策略 a/b 直接把整篇交给 markdown.Stream；策略 c 用「已闭合的行 + 末尾仍在写
// 的一块」：末尾那块长到 limit 字节时，在最后一个空行处把它闭合的部分冻结成
// 独立的一行（done 置真），再把尾巴交给新的流式行。这样视口外的块才是真的
// 不建，而末尾的增量仍然只解析未闭合的最外层块。
type streamer struct {
	st    Strategy
	md    *markdown.Options
	text  *ui.Signal[string] // 策略 a/b：整篇正文；策略 c：末尾仍在写的那一块
	done  *ui.Signal[bool]
	rows  *ui.Signal[[]row] // 仅策略 c
	ids   int
	limit int
}

// newStream 建一份流式正文。
func newStream(st Strategy, md *markdown.Options, limit int) *streamer {
	x := &streamer{st: st, md: md, text: ui.NewSignal(""), done: ui.NewSignal(false), limit: limit}
	if st == ListChunkRows {
		x.rows = ui.NewSignalFunc([]row{x.liveRow()}, slices.Equal[[]row])
	}
	return x
}

// liveRow 造一行跟着当前流式信号的行走。
func (x *streamer) liveRow() row {
	x.ids++
	return row{ID: x.ids, Live: x.text, Done: x.done}
}

// Append 追加一段正文。
func (x *streamer) Append(piece string) {
	x.text.Update(func(v string) string { return v + piece })
	if x.st != ListChunkRows {
		return
	}
	cur := x.text.Peek()
	if len(cur) < x.limit {
		return
	}
	cut := lastBlankLine(cur, x.limit)
	if cut <= 0 {
		return
	}
	head, tail := cur[:cut], cur[cut:]
	x.text.Set(head)
	x.done.Set(true)
	// 冻结：这一行以后不再变；尾巴换到新的信号上。
	x.text = ui.NewSignal(tail)
	x.done = ui.NewSignal(false)
	x.rows.Update(func(rows []row) []row { return append(rows, x.liveRow()) })
}

// Finish 把正在写的正文收尾（流结束）。
func (x *streamer) Finish() { x.done.Set(true) }

// view 返回流式摆放的视图。
func (x *streamer) view() func() {
	switch x.st {
	case ScrollWhole:
		return func() {
			ui.ScrollView().Style(windowStyle()).Children(func() {
				markdown.Stream(x.text, x.done, x.md)
			})
		}
	case ListWholeRow:
		return func() {
			rows := []row{{ID: 1, Live: x.text, Done: x.done}}
			ui.List(rows, rowKey, func(r row, _ ui.ListRow) {
				rowView(r, x.md)
			}).FollowEnd().Style(windowStyle())
		}
	default:
		return func() {
			ui.List(x.rows, rowKey, func(r row, _ ui.ListRow) {
				rowView(r, x.md)
			}).FollowEnd().Style(windowStyle())
		}
	}
}

// lastBlankLine 返回 s 的 [:limit] 里最后一个空行之后的位置，没有则返回 0。
// 空行（"\n\n"）是顶层块之间最便宜的边界：扫一遍字符串就够，不用重新解析。
func lastBlankLine(s string, limit int) int {
	if limit > len(s) {
		limit = len(s)
	}
	if i := strings.LastIndex(s[:limit], "\n\n"); i >= 0 {
		return i + 2
	}
	return 0
}

// streamPieces 把 src 切成 n 段，按 rune 边界切，模拟流式到达的增量。
func streamPieces(src string, n int) []string {
	if n <= 0 {
		return nil
	}
	size := (len(src) + n - 1) / n
	if size < 1 {
		size = 1
	}
	var pieces []string
	for i := 0; i < len(src); {
		j := min(i+size, len(src))
		for j < len(src) && j > i && !startOfRune(src[j]) {
			j++
		}
		pieces = append(pieces, src[i:j])
		i = j
	}
	return pieces
}

// startOfRune 报告 b 是不是一个 UTF-8 字符的首字节。
func startOfRune(b byte) bool { return b&0xC0 != 0x80 }
