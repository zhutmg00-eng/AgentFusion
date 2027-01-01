package views

import (
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
)

func TestIndependentPlanGoalCommands(t *testing.T) {
	for _, test := range []struct {
		prefix     string
		plan, goal bool
	}{
		{"", false, false}, {"/plan ", true, false}, {"/goal ", false, true},
		{"/plan /goal ", true, true}, {"/GOAL\n/plan ", true, true},
	} {
		rec := &recorder{}
		m := demoModel(StateIdle)
		m.SelectSession("")
		m.SetDraft(test.prefix + "整理青石目录")
		tt := openTester(t, m, rec.actions(), 1040, 700)
		if err := tt.Click("发送"); err != nil {
			t.Fatal(err)
		}
		tt.Advance(200 * time.Millisecond)
		if len(rec.creates) != 1 {
			t.Fatalf("未发送 %+v", test)
		}
		req := rec.creates[0]
		if req.PlanMode != test.plan || req.GoalMode != test.goal || req.Prompt != "整理青石目录" || req.Preset != "" {
			t.Fatalf("命令解析错误 %+v %+v", test, req)
		}
		if u := tt.Untracked(); len(u) > 0 {
			t.Fatal(u)
		}
		tt.Close()
	}
}

func TestAskCardsAndAnswerDrafts(t *testing.T) {
	m := approvalModel()
	d := *m.Current()
	d.Asks = []Ask{{ID: "q1", Question: "目录？"}, {ID: "q2", Question: "颜色？", Options: []string{"蓝色", "白色"}}}
	m.SetDetail(&d)
	var answers []string
	a := (&recorder{}).actions()
	a.OnAnswerAsk = func(id, answer string) { answers = append(answers, id+"="+answer) }
	tt := openTester(t, m, a, 1320, 860)
	defer tt.Close()
	click := func(label string) {
		t.Helper()
		if err := tt.Click(label); err != nil {
			t.Fatal(err)
		}
		tt.Advance(300 * time.Millisecond)
	}
	click("回答输入")
	tt.Type("青石目录")
	click("下一条提问")
	if tt.HasText("青石目录") || !tt.HasText("颜色？") {
		t.Fatalf("问题串写: %v", tt.Texts())
	}
	click("回答：蓝色")
	click("上一条提问")
	click("回答")
	if len(answers) != 2 || answers[0] != "q2=蓝色" || answers[1] != "q1=青石目录" {
		t.Fatalf("回答错误 %v", answers)
	}
	if u := tt.Untracked(); len(u) > 0 {
		t.Fatal(u)
	}
}

func TestApprovePlanAndAcceptResult(t *testing.T) {
	m := demoModel(StateReady)
	d := *m.Current()
	d.PlanMode, d.GoalMode, d.PlanPending = true, true, true
	d.PendingArtifactID, d.PendingArtifactVersion = "art_1", 2
	m.SetDetail(&d)
	rec := &recorder{}
	a := rec.actions()
	approved := false
	a.OnApprovePlan = func() { approved = true }
	tt := openTester(t, m, a, 1320, 860)
	defer tt.Close()
	if _, ok := tt.AccessByRole(ui.RoleButton, "验收"); ok {
		t.Fatal("计划不能直接验收")
	}
	if err := tt.Click("按计划执行"); err != nil {
		t.Fatal(err)
	}
	if !approved || rec.accepts != 0 {
		t.Fatal("批准动作错误")
	}
	next := d
	next.PlanPending = false
	m.SetDetail(&next)
	tt.Advance(300 * time.Millisecond)
	if _, ok := tt.AccessByRole(ui.RoleButton, "按计划执行"); ok {
		t.Fatal("执行结果不应重复批准")
	}
	if err := tt.Click("验收"); err != nil {
		t.Fatal(err)
	}
	if rec.accepts != 1 {
		t.Fatal("验收未调用")
	}
}
