package app

import (
	"agentfusion/native/internal/views"
	"encoding/json"
	"net/http"
	"testing"
)

func TestCreatePlanGoalDefersBrowserToHarness(t *testing.T) {
	f := newFake(t)
	c := newController(t, f, &fakeLauncher{})
	c.Start()
	waitFor(t, "进入工作台", func() bool { return c.Phase() == PhaseWorkbench })
	req := views.NewTaskSubmit{Prompt: "整理资料", PlanMode: true, GoalMode: true}
	c.Actions().OnCreateTask(req)
	waitFor(t, "提交任务", func() bool { return len(f.requestsWith("/api/sessions", http.MethodPost)) == 1 })
	var body struct {
		Settings map[string]bool
		ReadOnly string `json:"read_only"`
	}
	if err := json.Unmarshal([]byte(f.requestsWith("/api/sessions", http.MethodPost)[0].Body), &body); err != nil {
		t.Fatal(err)
	}
	if !body.Settings["plan_mode"] || !body.Settings["goal_mode"] || body.Settings["allow_browser"] || body.ReadOnly != "turn" {
		t.Fatalf("创建参数 %+v", body)
	}
	for _, other := range []views.NewTaskSubmit{{}, {PlanMode: true}, {GoalMode: true}} {
		other.Prompt = req.Prompt
		if newTaskFingerprint(other) == newTaskFingerprint(req) {
			t.Fatalf("重试串用设置 %+v", other)
		}
	}
}

func TestApprovePlanSendsReviewedVersion(t *testing.T) {
	f := newFake(t)
	f.set(func(f *fake) {
		f.sessionJSON = `{"session_id":"s1","id":"s1","state":"ready","plan_mode":true,"goal_mode":true,"plan_pending":true,"pending_review":{"artifact_id":"art_plan","version":2},"messages":[]}`
		f.sessionsJSON = `{"sessions":[` + f.sessionJSON + `]}`
	})
	c := newController(t, f, &fakeLauncher{})
	c.Start()
	waitFor(t, "进入工作台", func() bool { return c.Phase() == PhaseWorkbench })
	c.Model().SelectSession("s1")
	c.Actions().OnSelectSession("s1")
	waitFor(t, "计划", func() bool { d := c.Model().Current(); return d != nil && d.PlanPending && d.PlanMode && d.GoalMode })
	c.Actions().OnApprovePlan()
	waitFor(t, "批准", func() bool { return len(f.requestsWith("/messages", http.MethodPost)) == 1 })
	var sent map[string]any
	if err := json.Unmarshal([]byte(f.requestsWith("/messages", http.MethodPost)[0].Body), &sent); err != nil {
		t.Fatal(err)
	}
	binding, ok := sent["approve_plan"].(map[string]any)
	if !ok || binding["artifact_id"] != "art_plan" || binding["version"] != float64(2) || sent["read_only"] != nil {
		t.Fatalf("审批未绑定计划版本 %v", sent)
	}
}

func TestAskAnswerUsesPendingSessionAndID(t *testing.T) {
	f := newFake(t)
	f.set(func(f *fake) {
		f.sessionJSON = `{"session_id":"s1","id":"s1","state":"running","busy":true,"active":"turn-7","pending_asks":[{"id":"q123","question":"哪份资料？","options":["甲","乙"]}],"messages":[]}`
		f.sessionsJSON = `{"sessions":[` + f.sessionJSON + `]}`
		f.approvalsJSON = `{"approvals":[]}`
	})
	c := newController(t, f, &fakeLauncher{})
	c.Start()
	waitFor(t, "进入工作台", func() bool { return c.Phase() == PhaseWorkbench })
	waitFor(t, "侧栏待回答", func() bool {
		list := c.Model().Sessions.Peek()
		return len(list) == 1 && views.GroupOf(list[0]) == views.GroupNeedsMe && views.RowTrailingNote(list[0], false) == "待回答 1"
	})
	c.Model().SelectSession("s1")
	c.Actions().OnSelectSession("s1")
	waitFor(t, "待回答问题", func() bool { d := c.Model().Current(); return d != nil && len(d.Asks) == 1 })
	c.Actions().OnAnswerAsk("q123", "乙")
	const path = "/api/sessions/s1/asks/q123/answer"
	waitFor(t, "回答送达", func() bool { return len(f.requestsWith(path, http.MethodPost)) == 1 })
	var sent map[string]string
	if err := json.Unmarshal([]byte(f.requestsWith(path, http.MethodPost)[0].Body), &sent); err != nil || sent["text"] != "乙" {
		t.Fatalf("回答载荷 %v, %v", sent, err)
	}
	if len(f.requestsWith("/messages", http.MethodPost)) != 0 {
		t.Fatal("回答不能另起一个回合")
	}
}
