// Package longmarkdown 是 W2-D 的 M0 调研代码（issue #1471）：量化「一篇很长的
// Markdown 回复放进虚拟列表」在 MyGo v1.0.0-beta.18 上的真实代价。
//
// 这里只有测试、基准与样本生成，没有生产代码，也不进发布产物。结论见
// docs/research/m0-long-markdown.md。
package longmarkdown

import (
	"fmt"
	"strings"

	"github.com/egoist/mygo/ui/markdown/parser"
)

// Sample 是一份确定性生成的中文长 Markdown 文稿。
type Sample struct {
	// Name 是这一档的名字（"25KB" / "100KB"）。
	Name string
	// Text 是生成的 Markdown 源文。
	Text string
	// Bytes 是 Text 的字节数。
	Bytes int
	// Blocks 是顶层块（CommonMark blocks）的数量。
	Blocks int
	// Headings 是标题（一至六级）的数量。
	Headings int
	// Tables 是表格数量，CodeBlocks 是围栏代码块数量，ListItems 是列表项数量。
	Tables, CodeBlocks, ListItems int
}

// 样本两档的大小：M0 用它们分别代表「一篇长的回复」与「一次跑到上限的长回复」。
const (
	Size25KB  = 25 * 1024
	Size100KB = 100 * 1024
)

// zhSentences 是真实的现代汉语技术句子，用来拼段落、列表项与表格单元格。
// 用它们而不是重复字符，是为了让分词、塑形和换行的代价接近真实中文正文：
// 每句的长度与标点位置都不同，宁可多留几句也不让同一句连续出现。
var zhSentences = []string{
	"启动时先在数据根写下一份版本化偏好，下一次启动读到同一份文件就直接沿用。",
	"窗口在一帧里完成布局，只有视口里的行参与测量、塑形与绘制，滚出去的行放回池子。",
	"长回复放进虚拟列表以后，视口外的内容不再排版，但选择能不能跨过被回收的行还要实测。",
	"框架只把真正变化的那一块重新解析，因此追加一个词的开销和在开头时一样。",
	"后台协程先把上下文取好，再把更新投递回主线程，绝不在协程里读信号。",
	"审批、急停和终态优先于正文增量，队列满时先停止展示增量并标记需要刷新。",
	"中文每段都要挑字体，字体族写成泛型名称时，排版线程会为每一段重做一遍匹配。",
	"围栏代码块里的表格竖线不会被当成列分隔，行内代码里的星号也不会变粗体。",
	"表格的单元格按制表符分隔复制，段落之间空一行，列表项各占一行，粘贴回编辑器还能保持结构。",
	"如果选区的两个端点落在两行里，而其中一行刚好滚出视口，共享选区就可能被清掉。",
	"我们用一千行的列表反复滚动，观察节点数与塑形次数，确认没有随行的数量线性增长。",
	"首次打开一篇一百 KB 的文稿，解析、建元素与排版都在同一帧里发生，这一帧会明显长于后面的帧。",
	"把整篇文稿按顶层块切成若干块，每块自己解析自己排版，视口外的块就可以真的不建。",
	"切块有代价：链接引用定义、脚注编号和标题锚点是整篇文稿的属性，切开之后各自为政。",
	"增量解析依赖同一个文档对象，切块以后末尾那一块要单独走流式路径，前面闭合的块可以冻结。",
	"滚动时列表会重建进入视口的行，所以行的构建必须便宜，重建一次的成本要能算进六十分之一秒。",
	"渲染链路上有三份常驻数据：解析出来的块、建出来的元素、以及引擎保留的上一帧场景。",
	"常驻堆在垃圾回收之后仍然保留，恰好是这三份数据加上字体与排版缓存的总和。",
	"总分配量是另一回事，它记录一段时间里一共申请了多少字节，包含随后就被回收的垃圾。",
	"测试器用虚拟时钟推进，不睡眠，所有计时都在内存里完成，因此数字可以反复比对。",
	"测试器的文字系统在测试之间复用，字形图集与排版缓存会被下一份测试继承，读数字时要记住这一点。",
	"真实窗口在图形处理器上绘制，测试器在处理器上用软件光栅，两者不能直接换算帧率。",
	"如果一行就是一整条消息，那么清单里只要露出这条消息的一点，整篇文稿都会被建出来。",
	"把消息切成块以后，一个会话里同时存在的行数变多，但每一行的构建代价降到可以接受。",
	"文档阅读器按章节显示长文，是因为它只需要排版当前那一节，而不是因为它不喜欢长文。",
	"代码编辑器只排视口里的行，把选区记在模型里而不是记在元素上，这个做法已经跑了很多年。",
	"找一段文字的位置要能跨过没建出来的块，否则查找会停在视口的边缘，用户会以为文稿缺了一段。",
	"复制整篇文稿时，源文一直在内存里，因此可以绕过元素直接按源文剪出选区，代价是要自己算偏移。",
	"我们最后想要的是一张能在六十分之一秒内滚过一百 KB 正文的清单，而不是一帧很漂亮的静态图。",
	"数字受机器影响：同一份代码在不同处理器上可能差出一倍，所以这里只比相对大小，不划死线。",
}

// codeSnippets 是几段真实的代码，轮流出现在样本的围栏代码块里；注释用中文，
// 因为注释通常是中文正文里最长的那几行。
var codeSnippets = []string{`// Host 是 Node 内核的受控入口：拿到端口与令牌以后才开始读事件流。
func (h *Host) Start(ctx context.Context) (int, error) {
	if h.running {
		return 0, errors.New("宿主已经在运行")
	}
	port, err := h.launch(ctx, h.dataRoot)
	if err != nil {
		return 0, fmt.Errorf("启动内核失败：%w", err)
	}
	h.running = true
	h.port = port
	return port, nil
}`, `// 偏好文件：版本号加 JSON，写入时先写临时文件再改名，断电也不会读到半份。
type Preferences struct {
	Version int    ` + "`json:\"version\"`" + `
	Theme   string ` + "`json:\"theme\"`" + `
	LastTask string ` + "`json:\"lastTask,omitempty\"`" + `
}

// 令牌只在内存里，不落盘，也不进日志。
const tokenBytes = 32`, `# 数据根的解析顺序：环境变量、安装目录标记文件、默认路径
dataRoot:
  env: FUSION_DATA_ROOT
  marker: agentfusion-data-root.txt
  default: D:\AgentFusion
  reject:
    - 盘根
    - 互相包含的路径
    - 超过 4096 字节的标记文件`, `# 单实例：数据根排他锁加上窗口名，锁没拿到就把已有窗口拉到前台
acquire_data_root_lock() {
	# Windows 用独占打开，别的进程再打开就会失败
	exec 9>"$DATA_ROOT/.agentfusion.lock"
	flock -n 9 || pull_existing_window
}`}

// 表格用到的中文表头与短语，取自上面的句子池，保持同样的语域。
var (
	tableHeads = [][]string{
		{"阶段", "内容", "验收方式", "状态"},
		{"策略", "视口外是否构建", "选择能否跨行", "备注"},
		{"文件", "字节数", "顶层块", "围栏代码块"},
	}
	tableCells = [][]string{
		{"固定版本", "锁定 MyGo 版本与间接依赖", "反复跑同一份基准比数字", "已完成"},
		{"风险验证", "长 Markdown、长流、字体与输入法", "样本加测试器逐项取证", "进行中"},
		{"宿主接线", "起窗口并把宿主与视图接上", "端到端跑通一次真实回合", "未开始"},
		{"整篇构建", "只要露出一角就建完整篇", "视口外的行不参与排版", "代价过高"},
		{"按块切分", "每块自己解析自己排版", "末尾未闭合的块走流式", "待实测"},
		{"整行虚化", "一行就是一条消息", "行的构建代价等于整篇", "不推荐"},
	}
)

// Samples 返回两档样本，每次调用都重新生成（生成是纯函数，结果完全相同）。
// 样本在测试里每次现生成而不共享全局，是为了让分配量测量不把样本本身算进去。
func Samples() []Sample {
	return []Sample{newSample("25KB", Size25KB), newSample("100KB", Size100KB)}
}

// newSample 生成一份约 target 字节的样本，统计顶层块与各类块的数量。
func newSample(name string, target int) Sample {
	s := Sample{Name: name, Text: buildSample(target)}
	s.Bytes = len(s.Text)
	doc := parser.Parse(s.Text)
	for i := range doc.Children(0) {
		b := doc.Block(i)
		s.Blocks++
		switch b.Kind {
		case parser.Heading:
			s.Headings++
		case parser.Table:
			s.Tables++
		case parser.CodeBlock:
			s.CodeBlocks++
		case parser.List, parser.Item:
			s.ListItems++
		}
	}
	return s
}

// buildSample 按「标题、段落、列表、代码块、表格、任务列表」的顺序循环发块，
// 到 target 字节就停在两个块之间（因此结果永远是合法 Markdown，不会截断围栏）。
func buildSample(target int) string {
	var b strings.Builder
	for i := 0; b.Len() < target; i++ {
		for _, emit := range sectionBlocks(i) {
			if b.Len() >= target {
				break
			}
			emit(&b)
		}
	}
	return b.String()
}

// sectionBlocks 返回第 i 节要发的块。每节的块种类与顺序固定，因此样本可复现。
func sectionBlocks(i int) []func(*strings.Builder) {
	blocks := []func(*strings.Builder){
		func(b *strings.Builder) { heading(b, i) },
		func(b *strings.Builder) { paragraph(b, i) },
		func(b *strings.Builder) { bulletList(b, i) },
		func(b *strings.Builder) { paragraph(b, i+11) },
	}
	if i%3 == 0 {
		blocks = append(blocks, func(b *strings.Builder) { codeBlock(b, i) })
	}
	if i%4 == 1 {
		blocks = append(blocks, func(b *strings.Builder) { table(b, i) })
	}
	if i%5 == 2 {
		blocks = append(blocks, func(b *strings.Builder) { taskList(b, i) })
	}
	return blocks
}

// sentence 取池子里的一句；i 决定起点，k 决定步长，这样同一节里的句子不重复。
func sentence(i, k int) string {
	n := len(zhSentences)
	return zhSentences[((i*7+k*3)%n+n)%n]
}

// inlineCodes 是正文里夹的行内代码，故意混进句子中间：行内代码要另外排一次。
var inlineCodes = []string{
	"markdown.View", "markdown.Stream", "ui.List", "Texts()", "Stats()",
	"runtime.GC()", "parser.Document", "Options.ShareSelection", "list.Visible()", "1,730 字",
}

func heading(b *strings.Builder, i int) {
	topic := []string{"样本与目标", "渲染链路", "测量方法", "取舍", "边界与风险", "结论"}[i%6]
	fmt.Fprintf(b, "\n## 第 %d 节 · %s\n\n", i+1, topic)
	if i%2 == 0 {
		fmt.Fprintf(b, "### %d.%d 细节\n\n", i+1, i%3+1)
	}
}

func paragraph(b *strings.Builder, i int) {
	code := inlineCodes[((i*5)%len(inlineCodes)+len(inlineCodes))%len(inlineCodes)]
	fmt.Fprintf(b, "%s这里用 `%s` 观察这一步，%s\n\n", sentence(i, 0), code, sentence(i, 1))
}

func bulletList(b *strings.Builder, i int) {
	if i%2 == 0 {
		for k := 0; k < 4; k++ {
			fmt.Fprintf(b, "%d. %s\n", k+1, sentence(i+k, 2))
		}
	} else {
		for k := 0; k < 4; k++ {
			fmt.Fprintf(b, "- %s\n", sentence(i+k, 4))
		}
	}
	b.WriteString("\n")
}

func taskList(b *strings.Builder, i int) {
	for k := 0; k < 3; k++ {
		mark := " "
		if (i+k)%2 == 0 {
			mark = "x"
		}
		fmt.Fprintf(b, "- [%s] %s\n", mark, sentence(i+k, 5))
	}
	b.WriteString("\n")
}

func codeBlock(b *strings.Builder, i int) {
	langs := []string{"go", "go", "yaml", "bash"}
	lang := langs[i%len(langs)]
	src := codeSnippets[i%len(codeSnippets)]
	// 表格与围栏代码块混排时，代码块里的竖线不参与表格解析。
	fmt.Fprintf(b, "```%s\n%s\n```\n\n", lang, src)
}

func table(b *strings.Builder, i int) {
	head := tableHeads[i%len(tableHeads)]
	fmt.Fprintf(b, "| %s |\n", strings.Join(head, " | "))
	seps := make([]string, len(head))
	for k := range seps {
		seps[k] = "---"
	}
	fmt.Fprintf(b, "| %s |\n", strings.Join(seps, " | "))
	for k := 0; k < len(tableCells); k++ {
		row := tableCells[(i+k)%len(tableCells)]
		cells := make([]string, len(head))
		for c := range cells {
			cells[c] = row[(c+i)%len(row)]
		}
		fmt.Fprintf(b, "| %s |\n", strings.Join(cells, " | "))
	}
	b.WriteString("\n")
}

// SplitChunks 把 src 按顶层块切成若干块，每块不超过 maxBytes 字节（单块超长时
// 它自己一块）。切点只落在顶层块边界上，因此不会切断围栏代码块或表格。
//
// 这是策略 c 的切法。真实实现会更愿意在章节边界上切，且需要自己处理链接引用
// 定义、脚注编号与标题锚点这些整篇文稿的属性——见报告「局限」一节。
func SplitChunks(src string, maxBytes int) []string {
	doc := parser.Parse(src)
	var chunks []string
	start, end := -1, -1
	for i := range doc.Children(0) {
		b := doc.Block(i)
		if start >= 0 && b.End-start > maxBytes {
			chunks = append(chunks, src[start:end])
			start = -1
		}
		if start < 0 {
			start = b.Start
		}
		end = b.End
	}
	if start >= 0 && end > start {
		chunks = append(chunks, src[start:end])
	}
	return chunks
}
