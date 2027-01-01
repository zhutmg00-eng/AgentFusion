package views

import (
	"slices"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
)

// ui-rich（2027-01）新增的纯函数与交互：回合耗时、思考行、左栏按项目 / 搜索 / 显示全部、提问卡。

func TestTurnDurationLabel(t *testing.T) {
	for _, c := range []struct {
		d    time.Duration
		want string
	}{
		{0, ""},
		{300 * time.Millisecond, "1 秒"},
		{8 * time.Second, "8 秒"},
		{5*time.Minute + 49*time.Second, "5 分 49 秒"},
		{2 * time.Minute, "2 分"},
		{time.Hour + 5*time.Minute + 10*time.Second, "1 小时 5 分"},
	} {
		if got := TurnDurationLabel(c.d); got != c.want {
			t.Errorf("TurnDurationLabel(%v) = %q, want %q", c.d, got, c.want)
		}
	}
}

func kinds(rows []chatRow) []chatRowKind {
	out := make([]chatRowKind, len(rows))
	for i, r := range rows {
		out[i] = r.Kind
	}
	return out
}

// TestChatRowsTurnMeta：有过程的回合在收尾正文前插「耗时」分隔线；纯问答只在末尾加一行；
// 没有耗时（运行中、未知）什么都不加；完成的思考单独成行、不计入合并步骤；
// 步骤合并行留在它们实际发生的位置（被正文分开时分成两段）。
func TestChatRowsTurnMeta(t *testing.T) {
	d := richChatSample().Current()
	rows := BuildChatRows(d, "", nil)
	want := []chatRowKind{chatUser, chatStep, chatText, chatFold, chatDivider, chatText, chatText, chatText, chatText, chatUser, chatText, chatMeta}
	got := kinds(rows)
	// 正文按段分块，数量随分块规则变；只比较非正文行的顺序与分隔线 / 元信息的位置关系。
	compact := func(ks []chatRowKind) []chatRowKind {
		var out []chatRowKind
		for i, k := range ks {
			if k == chatText && i > 0 && ks[i-1] == chatText {
				continue
			}
			out = append(out, k)
		}
		return out
	}
	if !slices.Equal(compact(got), compact(want)) {
		t.Fatalf("行种类 = %v\nwant ~ %v", got, want)
	}
	for _, r := range rows {
		switch r.Kind {
		case chatDivider:
			if r.Label != "耗时 5 分 49 秒" {
				t.Errorf("分隔线 = %q", r.Label)
			}
		case chatMeta:
			if r.Label != "8 秒" {
				t.Errorf("末尾元信息 = %q", r.Label)
			}
		case chatFold:
			if r.Steps != 3 {
				t.Errorf("合并步骤数 = %d（思考不应计入）", r.Steps)
			}
		case chatStep:
			if r.Block.Kind != KindThinking {
				t.Errorf("意外的步骤行 %+v", r.Block)
			}
		}
	}

	// 没有耗时：不画分隔线与元信息（不造数据）。
	plain := *d
	plain.Blocks = slices.Clone(d.Blocks)
	for i := range plain.Blocks {
		plain.Blocks[i].TurnMeta = TurnMeta{}
	}
	for _, r := range BuildChatRows(&plain, "", nil) {
		if r.Kind == chatDivider || r.Kind == chatMeta {
			t.Fatalf("没有耗时却画了 %v", r.Kind)
		}
	}
}

func TestFilterAndGroupByProject(t *testing.T) {
	m := richSidebarSample()
	ss := m.Sessions.Peek()
	if got := FilterSessions(ss, "", "  HARNESS "); len(got) != 1 || got[0].ID != "a5" {
		t.Errorf("标题搜索应不区分大小写: %v", got)
	}
	if got := FilterSessions(ss, "p2", ""); len(got) != 1 || got[0].ID != "b1" {
		t.Errorf("项目筛选: %v", got)
	}
	if got := FilterSessions(ss, "", ""); len(got) != len(ss) {
		t.Errorf("没有条件时不过滤: %d", len(got))
	}
	groups := GroupByProject(ss, m.Projects.Peek())
	var names []string
	for _, g := range groups {
		names = append(names, g.Name+":"+itoa(len(g.Sessions)))
	}
	// 项目列表顺序；没有会话的 AF-Bench-Alma 不出分组；未绑定项目在最后。
	if want := []string{"AgentFusion:7", "论文评价:1", "未绑定项目:1"}; !slices.Equal(names, want) {
		t.Errorf("分组 = %v, want %v", names, want)
	}
}

func TestProjectGroupsIgnoreHiddenFilter(t *testing.T) {
	m := richSidebarSample()
	m.SelectProject("p2")
	tt := openTester(t, m, Actions{}, 1320, 860)
	defer tt.Close()
	if err := tt.Click("项目"); err != nil {
		t.Fatal(err)
	}
	tt.Advance(time.Second)
	if !tt.HasText("未绑定项目") || !tt.HasText("请完整阅读当前项目根目录中的说明") {
		t.Fatal("项目视图仍受隐藏的项目筛选限制")
	}
	if err := tt.Click("状态"); err != nil {
		t.Fatal(err)
	}
	tt.Advance(time.Second)
	if m.ProjectID.Peek() != "p2" || tt.HasText("请完整阅读当前项目根目录中的说明") {
		t.Fatal("切回状态后应保留之前的筛选")
	}
}

// TestSidebarRichInteractions：分段切到「按项目」、显示全部、搜索，动效在 600 ms 内静止且之后零帧
// （减少动效同样），没有未跟踪读取。
func TestSidebarRichInteractions(t *testing.T) {
	for _, reduce := range []bool{false, true} {
		m := richSidebarSample()
		tt := openTester(t, m, Actions{}, 1320, 860)
		tt.SetReduceMotion(reduce)
		settle := func(what string) {
			t.Helper()
			// 指针移到内容区空白处：点过的位置在列表变长后可能落在带提示的会话行上，提示淡入会出帧。
			tt.MoveTo(ui.Point{X: 800, Y: 600})
			tt.Advance(600 * time.Millisecond)
			before := tt.Stats().Frames
			tt.Advance(time.Second)
			if got := tt.Stats().Frames - before; got > 0 {
				t.Fatalf("reduce=%v %s 后仍在出帧: %d", reduce, what, got)
			}
		}
		if tt.HasText("检查发布脚本") {
			t.Fatal("超过 5 条时第 6 条应收进「显示全部」")
		}
		if err := tt.Click("项目"); err != nil {
			t.Fatal(err)
		}
		settle("切到按项目")
		if !tt.HasText("论文评价") || !tt.HasText("未绑定项目") {
			t.Fatalf("按项目分组缺项目: %q", tt.Texts())
		}
		if err := tt.Click("显示全部 · 还有 2 条"); err != nil {
			t.Fatal(err)
		}
		settle("显示全部")
		if !tt.HasText("整理 0.4.1 更新说明") {
			t.Fatal("显示全部后缺第 7 条")
		}
		if err := tt.Click("AgentFusion"); err != nil { // 项目行折叠
			t.Fatal(err)
		}
		settle("折叠项目")
		if tt.HasText("整理 0.4.1 更新说明") {
			t.Fatal("折叠项目后组内会话仍在")
		}
		if err := tt.Click("搜索会话"); err != nil {
			t.Fatal(err)
		}
		settle("打开搜索")
		if err := tt.Focus("会话搜索"); err != nil {
			t.Fatal(err)
		}
		tt.Type("squad")
		tt.Advance(600 * time.Millisecond) // 输入框聚焦时光标闪烁会出帧，这一步不做零帧断言
		if !tt.HasText("论文评价 squad：严查该论文的实验设计") || tt.HasText("请完整阅读当前项目根目录中的说明") {
			t.Fatalf("搜索没有过滤: %q", tt.Texts())
		}
		if err := tt.Click("搜索会话"); err != nil { // 再点放大镜：收起并清空
			t.Fatal(err)
		}
		settle("收起搜索")
		if m.Sessions.Peek() == nil || !tt.HasText("请完整阅读当前项目根目录中的说明") {
			t.Fatal("收起搜索后应恢复全部会话")
		}
		if u := tt.Untracked(); len(u) > 0 {
			t.Fatalf("未跟踪读取: %v", u)
		}
		tt.Close()
	}
}

// TestAskCardOptions：编号选项是按钮（可访问名「回答：…」），点选即作答；单题没有页码与分页。
func TestAskCardOptions(t *testing.T) {
	m := richChatSample()
	d := *m.Current()
	d.State = StateRunning
	d.Asks = []Ask{{ID: "q1", Question: "要怎么处理？", Options: []string{"一起提交", "只本地提交"}}}
	m.SetDetail(&d)
	var answers []string
	a := Actions{OnAnswerAsk: func(id, ans string) { answers = append(answers, id+"="+ans) }}
	tt := openTester(t, m, a, 1320, 860)
	defer tt.Close()
	if tt.HasText("1/1") || tt.HasText("下一题") {
		t.Error("单题不应有页码与下一题")
	}
	if tt.HasText("需要你的回答") {
		t.Error("提问卡不再有「需要你的回答」标题")
	}
	if err := tt.Click("回答：只本地提交"); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(answers, []string{"q1=只本地提交"}) {
		t.Fatalf("回答 = %v", answers)
	}
}
