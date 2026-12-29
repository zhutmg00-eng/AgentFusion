package views

import (
	"testing"
	"time"
)

// TestModelStreamSeal 覆盖增量拼接与封口语义（不涉及任何 I/O）。
func TestModelStreamSeal(t *testing.T) {
	m := NewModel()
	m.SetConn(ConnOnline)
	m.SetModelReady(true)
	m.SetDetails(&SessionDetail{
		ID:    "s1",
		Title: "整理新版交付清单",
		State: StateRunning,
		Blocks: []Block{
			{ID: "m1", Kind: KindText, User: true, Status: StatusDone, Body: "把验收记录整理成发布清单。"},
		},
	})
	m.SelectSession("s1")

	// 第一段增量：登记一个正文块并把文本放进 Live，块列表只多了一行。
	if !m.AppendChunk("m2", "我核对了") {
		t.Fatal("第一段增量被拒绝")
	}
	if got := m.Live.Peek(); got.BlockID != "m2" || got.Text != "我核对了" || got.Done {
		t.Fatalf("Live = %+v", got)
	}
	d := m.Current()
	if d == nil || len(d.Blocks) != 2 || d.Blocks[1].ID != "m2" || d.Blocks[1].Status != StatusStreaming {
		t.Fatalf("块登记不对: %+v", d)
	}

	// 连续增量：只追加 Live.Text，块列表与快照指针不变（行不会重建）。
	snap := m.Current()
	if !m.AppendChunk("m2", "两份资料，") || !m.AppendChunk("m2", "18 项通过。") {
		t.Fatal("连续增量被拒绝")
	}
	if got := m.Live.Peek().Text; got != "我核对了两份资料，18 项通过。" {
		t.Fatalf("拼接结果 = %q", got)
	}
	if m.Current() != snap {
		t.Error("连续增量不应换快照")
	}

	// 封口：文本写进块正文，状态变完成，Live 置 Done。
	if !m.SealChunk("m2") {
		t.Fatal("封口被拒绝")
	}
	d = m.Current()
	if d.Blocks[1].Body != "我核对了两份资料，18 项通过。" || d.Blocks[1].Status != StatusDone {
		t.Fatalf("封口后的块 = %+v", d.Blocks[1])
	}
	if !m.Live.Peek().Done {
		t.Error("封口后 Live 应为 Done")
	}

	// 已封口的块不接受迟到增量。
	if m.AppendChunk("m2", "迟到的增量") {
		t.Error("已封口的块接受了增量")
	}
	if m.Live.Peek().Text != "我核对了两份资料，18 项通过。" {
		t.Errorf("迟到增量写进了正文: %q", m.Live.Peek().Text)
	}

	// 停止：保留已到达的文本，块标成已停止，同样拒绝后续增量。
	m.AppendChunk("m3", "正在整理复测项")
	if !m.AbortChunk("m3", StatusDone) {
		t.Fatal("终止被拒绝")
	}
	if got := m.Current().Blocks[len(m.Current().Blocks)-1]; got.Status != StatusStopped || got.Body != "正在整理复测项" {
		t.Fatalf("终止后的块 = %+v", got)
	}
	if m.AppendChunk("m3", "更多") {
		t.Error("已终止的块接受了增量")
	}

	// 空 ID 与空增量不改变任何状态。
	if m.AppendChunk("", "x") || m.AppendChunk("m4", "") {
		t.Error("空 ID 或空增量应被拒绝")
	}
}

// TestModelDraftsAndSelection 覆盖草稿按会话隔离与切换语义。
func TestModelDraftsAndSelection(t *testing.T) {
	m := NewModel()
	m.SetSessions([]SessionSummary{
		{ID: "s1", Title: "一", State: StateRunning},
		{ID: "s2", Title: "二", State: StateStopped},
	})
	m.SetDetails(
		&SessionDetail{ID: "s1", Title: "一", State: StateRunning},
		&SessionDetail{ID: "s2", Title: "二", State: StateStopped},
	)

	if m.SelectSession("s1") != true {
		t.Fatal("应切换到 s1")
	}
	if m.SelectSession("s1") {
		t.Error("重复切换同一会话应返回 false")
	}
	m.SetDraft("先核对变更列表")
	if m.Current() == nil || m.Current().ID != "s1" {
		t.Fatal("切换后 Detail 应是 s1")
	}

	// 切到 s2：草稿隔离，s2 的草稿为空；再切回 s1 草稿还在。
	if !m.SelectSession("s2") {
		t.Fatal("应切换到 s2")
	}
	if m.Draft.Peek() != "" {
		t.Errorf("s2 的草稿应为空，得到 %q", m.Draft.Peek())
	}
	m.SetDraft("查一下快捷键")
	m.SelectSession("s1")
	if m.Draft.Peek() != "先核对变更列表" {
		t.Errorf("切回 s1 后草稿丢失: %q", m.Draft.Peek())
	}

	// 只有调用方显式清理才清空草稿。
	m.ClearDraft()
	if m.Draft.Peek() != "" || m.Drafts.Get("s1") != "" {
		t.Error("ClearDraft 没清干净")
	}
	m.SelectSession("s2")
	if m.Draft.Peek() != "查一下快捷键" {
		t.Errorf("s2 草稿丢失: %q", m.Draft.Peek())
	}

	// 新任务草稿用独立键。
	m.SelectSession("")
	m.SetDraft("新任务草稿")
	m.SelectSession("s1")
	m.SelectSession("")
	if m.Draft.Peek() != "新任务草稿" {
		t.Errorf("新任务草稿丢失: %q", m.Draft.Peek())
	}
}

// TestModelLabels 覆盖状态、耗时与用量的显示语义（不靠颜色、未知不显示 0）。
func TestModelLabels(t *testing.T) {
	if StateRunning.Label() == "" || StateRunning.Label() == StateStopped.Label() {
		t.Error("状态必须有可区分的文字")
	}
	d := &SessionDetail{State: StateRunning, Approvals: []Approval{{ID: "a1"}}}
	if d.StatusLabel() != "等待审批" {
		t.Errorf("运行中带审批应显示等待审批，得到 %q", d.StatusLabel())
	}
	if d.State != StateRunning {
		t.Error("等待审批不应变成新的会话状态")
	}
	d.Approvals = nil
	if d.StatusLabel() != "执行中" {
		t.Errorf("没有审批时应显示执行中，得到 %q", d.StatusLabel())
	}

	if got := (Block{Elapsed: 462 * time.Millisecond}).ElapsedLabel(); got != "462 ms" {
		t.Errorf("耗时 = %q", got)
	}
	if got := (Block{}).ElapsedLabel(); got != "" {
		t.Errorf("未知耗时不应显示数字: %q", got)
	}

	if p := (ContextUsage{}).Percent(); p != -1 {
		t.Errorf("没有用量数据时应返回 -1，得到 %d", p)
	}
	if p := (ContextUsage{HasData: true, Used: 30720, Limit: 128000}).Percent(); p != 24 {
		t.Errorf("上下文百分比 = %d", p)
	}
	if f := (FileItem{}).SizeLabel(); f != "" {
		t.Errorf("未知大小不应显示 0 B: %q", f)
	}
}
