package app

import (
	"fmt"
	"strings"
	"testing"

	"agentfusion/native/internal/client"
	"agentfusion/native/internal/state"
	"agentfusion/native/internal/views"
)

func mustBlocks(t *testing.T, blocks []views.Block, _ string) []views.Block {
	t.Helper()
	return blocks
}

func thinkEvent(delta string) client.Event {
	return client.Event{Data: fmt.Sprintf(
		`{"topic":"session.s1.turn_event","payload":{"type":"stream","kind":"thinking","turn_id":"t1","delta":%q}}`, delta)}
}

var textDeltaEvent = client.Event{Data: `{"topic":"session.s1.turn_event","payload":{"type":"stream","kind":"text","turn_id":"t1","delta":"答"}}`}

// 连续 thinking 增量帧（无结构事件）：不触发全量投影，只挂一个合并回调；
// 最终思考文本完整、有序、不丢不重。
func TestThinkingStreamSkipsFullProjection(t *testing.T) {
	c := streamController()
	var queue []func()
	c.SetPost(func(fn func()) { queue = append(queue, fn) })
	drain := func() {
		for _, f := range queue {
			f()
		}
		queue = nil
	}

	// 首帧是结构变化（登记 thinking 块）：一次全量投影。
	c.handleEvent(thinkEvent("思"))
	if len(queue) != 1 {
		t.Fatalf("首帧应产生 1 个主线程任务，实际 %d", len(queue))
	}
	drain()
	if len(c.pending) != 0 {
		t.Fatalf("发布后挂起槽未清空: %v", c.pending)
	}

	// 50 个纯增量帧：只更新挂起回调，不再全量投影（publish 每次都会追加
	// 一个 applyView 任务，所以队列长度就是发布次数的代理指标）。
	for range 50 {
		c.handleEvent(thinkEvent("考"))
	}
	if len(queue) != 1 {
		t.Fatalf("50 个增量帧产生 %d 个主线程任务，应为 1 个合并回调", len(queue))
	}
	drain()

	var body string
	for _, b := range c.model.Current().Blocks {
		if b.Kind == views.KindThinking {
			body = b.Body
			if b.Status != views.StatusStreaming {
				t.Fatalf("thinking 块提前封口: %+v", b)
			}
		}
	}
	if want := "思" + strings.Repeat("考", 50); body != want {
		t.Fatalf("思考正文 = %q，应为 %q（丢失或重复）", body, want)
	}

	// 再来一帧增量：仍走合并通道且不丢。
	c.handleEvent(thinkEvent("！"))
	if len(queue) != 1 {
		t.Fatalf("后续增量帧产生 %d 个任务", len(queue))
	}
	drain()
	final := "思" + strings.Repeat("考", 50) + "！"
	for _, b := range c.model.Current().Blocks {
		if b.Kind == views.KindThinking && b.Body != final {
			t.Fatalf("思考正文 = %q，应为 %q", b.Body, final)
		}
	}

	// 结构事件（text_segment 封口）清空思考缓冲：思考块消失，封口正文落位。
	c.handleEvent(client.Event{Data: `{"topic":"session.s1.turn_event","payload":{"type":"text_segment","turn_id":"t1","text":"结论"}}`})
	if len(queue) != 1 {
		t.Fatalf("结构事件未发布: %d", len(queue))
	}
	drain()
	for _, b := range c.model.Current().Blocks {
		if b.Kind == views.KindThinking {
			t.Fatalf("封口后思考块仍在: %+v", b)
		}
	}
	found := false
	for _, b := range c.model.Current().Blocks {
		if b.Status == views.StatusDone && b.Body == "结论" {
			found = true
		}
	}
	if !found {
		t.Fatalf("封口正文丢失: %+v", c.model.Current().Blocks)
	}
}

// 正文与 thinking 同时流式：两个槽各自挂起一个合并回调，互不干扰
// （正文走 Live 通道，思考走块正文替换），且互不覆盖。
func TestThinkingAndTextStreamTogether(t *testing.T) {
	c := streamController()
	var queue []func()
	c.SetPost(func(fn func()) { queue = append(queue, fn) })
	drain := func() {
		for _, f := range queue {
			f()
		}
		queue = nil
	}

	// 两个结构首帧：正文登记进 Live，thinking 块登记进快照。
	c.handleEvent(textDeltaEvent)
	drain()
	if got := c.model.Live.Peek(); got.BlockID == "" || got.Text != "答" {
		t.Fatalf("首帧正文未进入 Live: %+v", got)
	}
	c.handleEvent(thinkEvent("思"))
	drain()

	// 60 个交替增量帧：不触发任何全量投影，两个槽各一个合并回调。
	for range 30 {
		c.handleEvent(textDeltaEvent)
		c.handleEvent(thinkEvent("考"))
	}
	if len(queue) != 2 {
		t.Fatalf("交替增量帧产生 %d 个主线程任务，应为 2 个合并回调", len(queue))
	}
	drain()

	if got := c.model.Live.Peek().Text; got != strings.Repeat("答", 31) {
		t.Fatalf("流式正文 = %q，应为 %q", got, strings.Repeat("答", 31))
	}
	var thinking string
	for _, b := range c.model.Current().Blocks {
		if b.Kind == views.KindThinking {
			thinking = b.Body
		}
	}
	if want := "思" + strings.Repeat("考", 30); thinking != want {
		t.Fatalf("思考正文 = %q，应为 %q", thinking, want)
	}
	// 思考替换不得劫持 Live（正文仍在 Live 通道上）。
	if c.model.Live.Peek().BlockID == "" {
		t.Fatal("思考增量劫持了 Live 通道")
	}
}

// detailSignature：正文内容不进指纹（长度才进），结构变化仍然改变签名。
func TestDetailSignatureIgnoresBodyContentOnly(t *testing.T) {
	base := &views.SessionDetail{
		ID: "s1", Title: "任务", State: views.StateRunning,
		Blocks: []views.Block{
			{ID: "m1", Kind: views.KindText, Status: views.StatusDone, Body: strings.Repeat("段", 100)},
			{ID: "live:s1:t1::thinking", Kind: views.KindThinking, Status: views.StatusStreaming, Body: "思考"},
			{ID: "live:s1:t1::open0", Kind: views.KindText, Status: views.StatusStreaming},
			{ID: "tl1", Kind: views.KindTool, Status: views.StatusStreaming, Title: "read"},
		},
	}
	sig := detailSignature(base)

	// 纯正文增长：流式正文块不携带 Body（由 pushStream/Live 通道渲染），
	// 所以纯增量帧重建出的块列表与签名完全不变——不触发整体换快照。
	turn := state.LiveTurn{Key: state.StreamKey{SessionID: "s1", TurnID: "t1"}, Text: "答"}
	b1, _ := liveBlocks(turn, true)
	d1 := &views.SessionDetail{ID: "s1", Blocks: b1}
	turn.Text += strings.Repeat("答", 100)
	b2, _ := liveBlocks(turn, true)
	d2 := &views.SessionDetail{ID: "s1", Blocks: b2}
	if detailSignature(d1) != detailSignature(d2) {
		t.Fatal("流式正文增长改变了重建签名")
	}

	// 结构变化（块增删、Kind、状态、标题、目标、裁决、耗时、正文长度）都要变。
	mutate := func(m func(*views.SessionDetail)) string {
		d := *base
		d.Blocks = append([]views.Block(nil), base.Blocks...)
		m(&d)
		return detailSignature(&d)
	}
	cases := map[string]func(*views.SessionDetail){
		"新增块":   func(d *views.SessionDetail) { d.Blocks = append(d.Blocks, views.Block{ID: "x", Kind: views.KindText}) },
		"删除块":   func(d *views.SessionDetail) { d.Blocks = d.Blocks[:3] },
		"状态":    func(d *views.SessionDetail) { d.Blocks[3].Status = views.StatusDone },
		"Kind":  func(d *views.SessionDetail) { d.Blocks[3].Kind = views.KindSubagent },
		"工具标题":  func(d *views.SessionDetail) { d.Blocks[3].Title = "grep" },
		"工具目标":  func(d *views.SessionDetail) { d.Blocks[3].Target = "b.txt" },
		"正文长度":  func(d *views.SessionDetail) { d.Blocks[0].Body += strings.Repeat("长", 50) },
		"裁决":    func(d *views.SessionDetail) { d.Blocks[3].Decision = "once" },
		"耗时":    func(d *views.SessionDetail) { d.Blocks[3].Elapsed = 120000000 },
		"会话标题":  func(d *views.SessionDetail) { d.Title = "改名" },
		"用户标记":  func(d *views.SessionDetail) { d.Blocks[3].User = true },
	}
	for name, m := range cases {
		if got := mutate(m); got == sig {
			t.Errorf("%s 变化没有改变签名", name)
		}
	}
}

// benchmarkDetailSignature 构造 500 块 × 4KB 正文的会话快照。
func benchmarkDetailSignature(b *testing.B, sig func(*views.SessionDetail) string) {
	body := strings.Repeat("a", 4096)
	blocks := make([]views.Block, 500)
	for i := range blocks {
		blocks[i] = views.Block{
			ID: fmt.Sprintf("m%d", i), Kind: views.KindText,
			Status: views.StatusDone, Body: body,
		}
	}
	d := &views.SessionDetail{ID: "s1", Blocks: blocks}
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		_ = sig(d)
	}
}

// signatureFullBody 内联复刻旧实现（全文拼进签名字符串），只用于对比。
func signatureFullBody(d *views.SessionDetail) string {
	if d == nil {
		return ""
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, "%s|%s|%s|%s|%s|%d|%s|%t|%+v|", d.ID, d.Title, d.Mode, d.ProjectName, d.Model, d.State, d.UpdatedAt, d.Truncated, d.Usage)
	for _, f := range d.Inputs {
		fmt.Fprintf(&sb, "i:%s|%s|%d|%s;", f.ID, f.Name, f.Size, f.Status.Label())
	}
	for _, f := range d.Deliverables {
		fmt.Fprintf(&sb, "d:%s|%s|%d|%s;", f.ID, f.Name, f.Size, f.Status.Label())
	}
	for _, a := range d.Approvals {
		fmt.Fprintf(&sb, "a:%s|%s|%s|%s|%s|%s|%s;", a.ID, a.Source, a.Tool, a.Reason, a.Target, a.Detail, a.Expires)
	}
	for _, b := range d.Blocks {
		fmt.Fprintf(&sb, "b:%s|%d|%d|%d|%s|%s|%s|%t|%s|%s;",
			b.ID, b.Kind, b.Status, b.Elapsed, b.Title, b.Target, b.Body, b.User, b.Model, b.Decision)
	}
	return sb.String()
}

func BenchmarkDetailSignatureFullBody(b *testing.B) { benchmarkDetailSignature(b, signatureFullBody) }

func BenchmarkDetailSignatureBodyLength(b *testing.B) { benchmarkDetailSignature(b, detailSignature) }
