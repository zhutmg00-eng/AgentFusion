package views

import (
	"slices"
	"strings"
	"testing"
	"time"

	"agentfusion/native/internal/components"
)

func itemKeys(its []railItem) []string {
	out := make([]string, len(its))
	for i, it := range its {
		out[i] = it.Key
	}
	return out
}

// TestBuildRailItems：已完成多步阶段折叠（折叠行在用户要求之后）、展开后插入步骤、
// 子代理归成一块车道、结论与用户要求始终可见、首末行标记。
func TestBuildRailItems(t *testing.T) {
	d := missionDetail(3)
	ph := DetailPhases(d)

	folded := BuildRailItems(d, ph, "", nil)
	want := []string{
		"phase:0", "u1", "fold:0", "c1",
		"phase:1", "fold:1", "c2",
		"phase:2", "lanes:2", "live",
	}
	if got := itemKeys(folded); !slices.Equal(got, want) {
		t.Fatalf("折叠时的行 = %v\nwant %v", got, want)
	}
	if !folded[0].Head || !folded[len(folded)-1].Tail || folded[1].Head {
		t.Error("首末行标记不对")
	}
	if f := folded[2]; f.Steps != 3 || f.Digest != "读取 2 · 思考 1" || f.FoldKey != "s1/0" {
		t.Errorf("折叠行 = %+v", f)
	}
	if c := folded[3]; c.Kind != railText || !c.First || !c.Last || c.PhaseName != "理解" {
		t.Errorf("结论卡 = %+v", c)
	}

	opened := BuildRailItems(d, ph, "", func(k string) bool { return k == "s1/0" })
	want = []string{
		"phase:0", "u1", "fold:0", "t1", "t2", "th1", "c1",
		"phase:1", "fold:1", "c2",
		"phase:2", "lanes:2", "live",
	}
	if got := itemKeys(opened); !slices.Equal(got, want) {
		t.Fatalf("展开理解阶段后的行 = %v\nwant %v", got, want)
	}
	if !opened[3].Reveal {
		t.Error("刚展开的步骤应淡入")
	}

	// 单步阶段不折叠：demoDetail 的工具行直接可见。
	dd := demoDetail("s1", titleFirst, StateRunning)
	got := itemKeys(BuildRailItems(dd, DetailPhases(dd), "", nil))
	if !slices.Contains(got, "s1-m3") || slices.ContainsFunc(got, func(k string) bool { return strings.HasPrefix(k, "fold:") }) {
		t.Errorf("单步阶段应直接显示步骤: %v", got)
	}

	// 长结论分块：各块共用阶段、首块画卡头、末块收尾。
	long := strings.Repeat("一段很长的结论文字，用来触发分块。\n\n", 400)
	dl := &SessionDetail{ID: "x", State: StateRunning, Blocks: []Block{{ID: "m", Kind: KindText, Status: StatusDone, Body: long}}}
	its := BuildRailItems(dl, DetailPhases(dl), "", nil)
	if len(its) < 3 {
		t.Fatalf("长结论应分块: %d 行", len(its))
	}
	parts := its[1:]
	if !parts[0].First || parts[0].Last || !parts[len(parts)-1].Last || parts[len(parts)-1].First {
		t.Error("分块首末标记不对")
	}
	if BuildRailItems(nil, nil, "", nil) != nil {
		t.Error("nil 快照应无行")
	}
}

func TestSplitLanesAndLaneSubs(t *testing.T) {
	d := missionDetail(5)
	subs := laneSubs(d, DetailPhases(d))[PhaseDelegate]
	if len(subs) != 5 {
		t.Fatalf("子代理数 = %d", len(subs))
	}
	if subs[0].Tone != components.ToneNeedsMe || subs[0].Status != "等待审批" {
		t.Errorf("worker 正等审批，应为需要我: %+v", subs[0])
	}
	if subs[0].Elapsed != "2:06" || subs[0].Activity != "请求写入 settings.go" {
		t.Errorf("耗时/当前动作 = %q %q", subs[0].Elapsed, subs[0].Activity)
	}
	vis, hidden := components.SplitLanes(subs)
	var order []string
	for _, x := range append(vis, hidden...) {
		order = append(order, x.Role)
	}
	// 需要我 > 失败 > 运行 > 完成（同级保持原顺序）。
	if !slices.Equal(order, []string{"worker", "worker·2", "reviewer", "explore", "researcher"}) || len(vis) != 2 {
		t.Errorf("车道排序 = %v（车道 %d 条）", order, len(vis))
	}
	v3, h3 := components.SplitLanes(subs[:3])
	if len(v3) != 3 || h3 != nil || v3[0].Role != "worker" || v3[1].Role != "explore" {
		t.Errorf("≤3 个时全部成车道且保持原顺序: %v %v", v3, h3)
	}
}

// TestTimelineView：步进条、折叠展开、+N 点击展开、状态变化不大范围重建、无未跟踪读取。
func TestTimelineView(t *testing.T) {
	rec := &recorder{}
	m := missionModel(5)
	tt := openTester(t, m, rec.actions(), 1320, 860)
	defer tt.Close()
	tt.Advance(time.Second)

	if _, ok := tt.AccessNamed("任务阶段"); ok {
		t.Fatal("不应强制展开阶段")
	}
	if err := tt.Click("任务进度"); err != nil {
		t.Fatal(err)
	}
	tt.Advance(time.Second)
	if _, ok := tt.AccessNamed("任务阶段"); !ok {
		t.Error("缺少步进条")
	}
	for _, name := range PhaseNames {
		if !tt.HasExactText(name) {
			t.Errorf("步进条缺阶段 %q", name)
		}
	}
	if !tt.HasText("等待审批") || !tt.HasText("12.4 s") {
		t.Errorf("步进条说明缺失: %q", tt.Texts())
	}
	// ui-rich：完成的思考单独一行「已思考 12 秒」，合并行只数执行过的步骤；合并行留在步骤实际发生的
	// 位置，被两段正文分开，所以原来的「已执行 6 个步骤」变成「2 个」与「3 个」两行。
	// （「已思考 12 秒」在列表顶部，注册随包字体后可能已滚出虚拟列表，由 p29 截图用例断言。）
	if !tt.HasText("已执行 2 个步骤") || !tt.HasText("已执行 3 个步骤") {
		t.Errorf("时间轴缺合并步骤行: %q", tt.Texts())
	}
	if tt.HasText("主代理结论") {
		t.Error("自然时间轴不应再有「主代理结论」卡头")
	}

	// 合并步骤行：已完成步骤默认不在树里，点开后出现、收起后消失。
	if tt.HasText("读取 native/internal/views/settings.go") {
		t.Error("已完成的步骤默认应合并折叠")
	}
	if err := clickInTimeline(tt, "本回合步骤"); err != nil {
		t.Fatalf("展开合并步骤: %v", err)
	}
	tt.Advance(400 * time.Millisecond)
	if !tt.HasText("读取 native/internal/views/settings.go") || !tt.HasText("收起") {
		t.Fatalf("展开后应出现步骤: %q", tt.Texts())
	}
	if err := clickInTimeline(tt, "本回合步骤"); err != nil {
		t.Fatalf("收起合并步骤: %v", err)
	}
	tt.Advance(400 * time.Millisecond)
	if tt.HasText("读取 native/internal/views/settings.go") {
		t.Error("收起后步骤仍在")
	}

	// 已返回的成员与同组正在执行的成员只能显示一次。
	if err := clickInTimeline(tt, "更多子代理"); err != nil {
		t.Fatal(err)
	}
	tt.Advance(time.Second)
	if !tt.HasText("researcher") || !tt.HasText("已返回") || tt.HasText("委派 researcher") {
		t.Errorf("展开后应看到并行子代理: %q", tt.Texts())
	}
	// 子代理状态变化：只重建变化的行，不大范围重建。
	n := len(tt.Remakes())
	d := *m.Current()
	d.Blocks = append([]Block(nil), d.Blocks...)
	for i := range d.Blocks {
		if d.Blocks[i].ID == "sa3" {
			d.Blocks[i].Status = StatusDone
		}
	}
	m.SetDetail(&d)
	tt.Advance(time.Second)
	for _, r := range tt.Remakes()[n:] {
		if r.Made > 32 {
			t.Errorf("状态变化重建过大: %s 造了 %d 个节点（%s）", r.At, r.Made, r.Cause)
		}
	}
	if u := tt.Untracked(); len(u) > 0 {
		t.Errorf("未跟踪的读取: %v", u)
	}
}

// TestTimelineReduceMotion：步进条、车道与审批翻页都没有循环动画，减少动效与静止时零帧。
func TestTimelineReduceMotion(t *testing.T) {
	for _, reduce := range []bool{true, false} {
		m := missionModel(5)
		d := *m.Current()
		d.Approvals = append(d.Approvals, Approval{ID: "ap2", Tool: "运行命令"})
		m.SetDetail(&d)
		tt := openTester(t, m, Actions{}, 1320, 860)
		tt.SetReduceMotion(reduce)
		tt.Advance(2 * time.Second)
		if tt.Animating() {
			t.Errorf("reduce=%v 静止后仍在动画", reduce)
		}
		before := tt.Stats()
		tt.Advance(2 * time.Second)
		if n := tt.Stats().Frames - before.Frames; n != 0 {
			t.Errorf("reduce=%v 静止时又画了 %d 帧", reduce, n)
		}
		tt.Close()
	}
}
