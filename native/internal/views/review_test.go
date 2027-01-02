package views

import (
	"context"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
)

const (
	reviewTitle1 = "发布清单交付"
	reviewTitle2 = "更新日志整理"
	reviewDoc    = "# 发布清单\n\n- 第一项 **已核对**"
)

// reviewModel 有两个待验收任务（队列 2 项）和一个运行中任务。
func reviewModel() *Model {
	m := NewModel()
	m.SetConn(ConnOnline)
	m.SetModelReady(true)
	m.SetSessions([]SessionSummary{
		{ID: "r1", Title: reviewTitle1, State: StateReady, ProjectName: "产品研发"},
		{ID: "x1", Title: "跑回归", State: StateRunning},
		{ID: "r2", Title: reviewTitle2, State: StateReady},
	})
	d1 := demoDetail("r1", reviewTitle1, StateReady)
	d2 := demoDetail("r2", reviewTitle2, StateReady)
	d2.Blocks = nil
	d2.Deliverables = nil
	m.SetDetails(d1, d2, demoDetail("x1", "跑回归", StateRunning))
	m.SelectSession("x1")
	return m
}

func TestReviewQueuePage(t *testing.T) {
	rec := &recorder{}
	m := reviewModel()
	tt := openTester(t, m, rec.actions(), 1320, 860)
	defer tt.Close()

	// 入口带计数；打开后切到队列第一项（当前任务不在队列里）。
	if _, ok := tt.AccessNamed("审阅队列"); !ok {
		t.Fatal("缺少审阅队列入口")
	}
	if err := tt.Click("审阅队列"); err != nil {
		t.Fatal(err)
	}
	tt.Advance(300 * time.Millisecond)
	if m.Selected.Peek() != "r1" || len(rec.selected) != 1 || rec.selected[0] != "r1" {
		t.Fatalf("打开队列应切到第一项并上抛: sel=%q rec=%v", m.Selected.Peek(), rec.selected)
	}
	for _, want := range []string{"第 1 / 2 项", "下一项：" + reviewTitle2, "交付结论", "18 项已通过验收", "交付物预览", "暂无预览", "执行回顾", "确认交付结果"} {
		if !tt.HasText(want) {
			t.Errorf("审阅页缺 %q: %q", want, tt.Texts())
		}
	}
	// 没有验收标准数据：不画假勾选。
	if tt.HasText("验收标准核对") {
		t.Error("不该出现伪造的验收标准核对")
	}
	if prev, ok := tt.AccessByRole(ui.RoleButton, "上一项"); !ok || !prev.Disabled {
		t.Error("第一项时上一项应禁用")
	}

	// 预览是可选数据入口：提供后可在渲染/源文间切换。
	SetReviewPreview(m, "r1-f3", reviewDoc)
	tt.Advance(300 * time.Millisecond)
	if tt.HasText("暂无预览") || !tt.HasText("已核对") {
		t.Errorf("提供预览后应渲染 Markdown: %q", tt.Texts())
	}
	if err := tt.Click("源文"); err != nil {
		t.Fatal(err)
	}
	tt.Advance(300 * time.Millisecond)
	if !tt.HasText("**已核对**") {
		t.Errorf("源文模式应显示原始 Markdown: %q", tt.Texts())
	}

	// 标记已验收只上抛，不自己改状态。
	if err := tt.Click("标记已验收"); err != nil {
		t.Fatal(err)
	}
	if rec.accepts != 1 {
		t.Errorf("验收没有上抛: %d", rec.accepts)
	}
	if m.Current().State != StateReady {
		t.Error("视图不应自己把任务改成已验收")
	}

	// 下一项：切到第二项，没有结论/交付物/步骤时显示空态而不是 0。
	if err := tt.Click("下一项"); err != nil {
		t.Fatal(err)
	}
	tt.Advance(300 * time.Millisecond)
	if m.Selected.Peek() != "r2" || !tt.HasText("第 2 / 2 项") {
		t.Fatalf("下一项没有切换: sel=%q %q", m.Selected.Peek(), tt.Texts())
	}
	for _, want := range []string{"暂无结论", "暂无数据"} {
		if !tt.HasText(want) {
			t.Errorf("第二项缺空态 %q: %q", want, tt.Texts())
		}
	}
	if next, ok := tt.AccessByRole(ui.RoleButton, "下一项"); !ok || !next.Disabled {
		t.Error("最后一项时下一项应禁用")
	}
	if err := tt.Click("上一项"); err != nil {
		t.Fatal(err)
	}
	tt.Advance(300 * time.Millisecond)
	if m.Selected.Peek() != "r1" {
		t.Errorf("上一项没有切回: %q", m.Selected.Peek())
	}

	// 已验收（服务确认后）：底部换成完成提示，验收按钮消失。
	d := demoDetail("r1", reviewTitle1, StateAccepted)
	m.SetDetail(d)
	tt.Advance(300 * time.Millisecond)
	if !tt.HasText("交付物保留在项目中") {
		t.Errorf("已验收应显示完成提示: %q", tt.Texts())
	}

	// 退回修改：回到会话（输入区可见）。
	m.SetDetail(demoDetail("r1", reviewTitle1, StateReady))
	tt.Advance(300 * time.Millisecond)
	if err := tt.Click("退回修改"); err != nil {
		t.Fatal(err)
	}
	tt.Advance(300 * time.Millisecond)
	if _, ok := tt.AccessNamed("补充要求"); !ok || tt.HasText("确认交付结果") {
		t.Errorf("退回修改应回到会话: %q", tt.Texts())
	}

	if u := tt.Untracked(); len(u) > 0 {
		t.Errorf("未跟踪的读取: %v", u)
	}
}

func TestReviewQueueEmptyAndClose(t *testing.T) {
	m := demoModel(StateRunning) // 没有待验收任务
	tt := openTester(t, m, Actions{}, 1320, 860)
	defer tt.Close()
	if err := tt.Click("审阅队列"); err != nil {
		t.Fatal(err)
	}
	tt.Advance(300 * time.Millisecond)
	if !tt.HasText("队列已清空") {
		t.Errorf("空队列应说明: %q", tt.Texts())
	}
	if err := tt.Click("关闭审阅队列"); err != nil {
		t.Fatal(err)
	}
	tt.Advance(300 * time.Millisecond)
	if tt.HasText("队列已清空") {
		t.Error("关闭后仍在审阅页")
	}
}

func TestPreviewFollowsSessionAndInspector(t *testing.T) {
	m := reviewModel()
	// Both sessions have an identically named file with the same local ID.
	d := demoDetail("r2", reviewTitle2, StateReady)
	d.Deliverables[0].ID = "r1-f3"
	m.SetDetail(d)
	started := make(chan context.Context, 1)
	a := Actions{LoadPreview: func(ctx context.Context, sid, id string) Preview {
		if sid == "r1" {
			started <- ctx
			<-ctx.Done()
			return Preview{Text: "过期内容"}
		}
		return Preview{Text: "**正文** " + sid + "/" + id}
	}}
	tt := openTester(t, m, a, 1320, 860)
	defer tt.Close()
	click := func(label string) {
		t.Helper()
		if err := tt.Click(label); err != nil {
			t.Fatal(err)
		}
		tt.Advance(300 * time.Millisecond)
	}
	waitText := func(text string) {
		t.Helper()
		for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); {
			tt.Frame()
			if tt.HasText(text) && !tt.HasText("过期内容") {
				return
			}
			time.Sleep(time.Millisecond)
		}
		t.Fatalf("缺少 %q: %q", text, tt.Texts())
	}
	click("审阅队列")
	select {
	case ctx := <-started:
		click("下一项")
		if ctx.Err() == nil {
			t.Fatal("切换任务应取消旧预览")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("未请求第一项预览")
	}
	waitText("r2/r1-f3")
	click("源文")
	waitText("**正文**")
	click("关闭审阅队列")
	click("验收记录.md")
	waitText("r2/r2-f1")
	click("关闭预览")
	if tt.HasText("r2/r2-f1") {
		t.Fatal("关闭后仍显示预览")
	}
}

func TestReviewIndex(t *testing.T) {
	q := []SessionSummary{{ID: "a"}, {ID: "b"}}
	cases := []struct {
		id   string
		want int
	}{{"a", 0}, {"b", 1}, {"c", -1}, {"", -1}}
	for _, c := range cases {
		if got := reviewIndex(q, c.id); got != c.want {
			t.Errorf("reviewIndex(%q) = %d，想要 %d", c.id, got, c.want)
		}
	}
}

// 回归：进入审阅队列 → 切到产物页（或关闭、切会话）→ 再点「审阅队列」必须重新显示审阅页。
// 之前从产物页回来时 rs.open 已为真、入口也是选中态，中栏却仍停在产物页。
func TestReviewQueueReopensAfterLeaving(t *testing.T) {
	for _, exit := range []string{"关闭审阅队列", titleSecond, "产物"} {
		t.Run(exit, func(t *testing.T) {
			m := demoModel(StateReady)
			tt := openTester(t, m, Actions{}, 1320, 860)
			defer tt.Close()
			for round := 0; round < 2; round++ {
				if err := tt.Click("审阅队列"); err != nil {
					t.Fatal(err)
				}
				tt.Advance(300 * time.Millisecond)
				if !tt.HasText("关闭审阅队列") || m.ArtifactsOpen() {
					t.Fatalf("round %d: review page not shown (artifacts=%v)", round, m.ArtifactsOpen())
				}
				if err := tt.Click(exit); err != nil {
					t.Fatal(err)
				}
				tt.Advance(300 * time.Millisecond)
				if tt.HasText("关闭审阅队列") {
					t.Fatalf("round %d: still on the review page after %q", round, exit)
				}
			}
		})
	}
}
