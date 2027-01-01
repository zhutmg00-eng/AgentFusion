package views

import (
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
)

// ui-rich（2027-01）新增的截图场景：由 TestShotsPolish 明暗各调一次，文件名接着 pNN 往下编。
//
//	p29-chat-rich          思考行、合并步骤、耗时分隔线、行内代码、回复末尾耗时、右侧用户气泡
//	p30-chat-ask           提问卡：编号选项、页码、分页点、下一题
//	p31-sidebar-projects   左栏按项目分组、项目行折叠、「显示全部 · 还有 N 条」、底部状态栏
//	p32-sidebar-search     左栏搜索
//	p33-newtask-logo       新对话首屏：标志 + 一句标题 + 输入盒（无副标题）
func richShots(t *testing.T, dark bool, sfx string) {
	t.Helper()
	shot := func(tt *ui.Tester, name string, want ...string) {
		t.Helper()
		writeShot(t, tt, name+sfx)
		for _, w := range want {
			if !tt.HasText(w) {
				t.Errorf("%s 缺少 %q: %q", name, w, tt.Texts())
			}
		}
	}
	{
		tt := openShell(t, richChatSample(), dark, 1320, 860)
		shot(tt, "p29-chat-rich", "已思考 3 秒", "耗时 5 分 49 秒", "8 秒", "已执行 3 个步骤")
		if tt.HasText("我的要求") {
			t.Error("用户消息不应再有「我的要求」小标题")
		}
		tt.Close()
	}
	{
		m := richChatSample()
		d := *m.Current()
		d.State = StateRunning
		d.Asks = []Ask{
			{ID: "q1", Question: "主工作区还有一批没提交的基座改动，只提交候选增量的话 main 编译不过。要怎么处理？", Options: []string{"一起提交", "只提交候选增量", "只本地提交，不 push"}},
			{ID: "q2", Question: "docs 目录要一起推吗？", Options: []string{"一起推", "留在本地"}},
		}
		m.SetDetail(&d)
		tt := openShell(t, m, dark, 1320, 860)
		shot(tt, "p30-chat-ask", "1/2", "下一题", "一起提交")
		tt.Close()
	}
	{
		m := richSidebarSample()
		tt := openShell(t, m, dark, 1320, 860)
		if err := tt.Click("项目"); err != nil {
			t.Fatal(err)
		}
		tt.Advance(time.Second)
		shot(tt, "p31-sidebar-projects", "显示全部 · 还有 2 条", "论文评价", "未绑定项目")
		if err := tt.Click("显示全部 · 还有 2 条"); err != nil {
			t.Fatal(err)
		}
		tt.Advance(time.Second)
		if !tt.HasText("检查发布脚本") || !tt.HasText("收起") {
			t.Errorf("显示全部后应有第 6、7 条与「收起」: %q", tt.Texts())
		}
		tt.Close()
	}
	{
		m := richSidebarSample()
		tt := openShell(t, m, dark, 1320, 860)
		if err := tt.Click("搜索会话"); err != nil {
			t.Fatal(err)
		}
		tt.Advance(500 * time.Millisecond)
		if err := tt.Focus("会话搜索"); err == nil {
			tt.Type("harness")
		}
		tt.Advance(time.Second)
		shot(tt, "p32-sidebar-search", "Alma 作为 harness 的优势与实现")
		if tt.HasText("实现下阶段功能并统一界面风格") {
			t.Error("搜索没有过滤掉不匹配的会话")
		}
		tt.Close()
	}
	{
		tt := openShell(t, emptySample(), dark, 1320, 860)
		shot(tt, "p33-newtask-logo", "今天想做点什么？")
		tt.Close()
	}
}

// richChatSample 是一段与 Alma 参考图同结构的对话：第 1 回合有思考、三个步骤、过程中的一句话
// 和收尾正文（含行内代码），整回合 5 分 49 秒；第 2 回合是 8 秒的普通问答。
func richChatSample() *Model {
	ms := func(v int) time.Duration { return time.Duration(v) * time.Millisecond }
	m := demoModel(StateIdle)
	const title = "合并改动到 main 并仅上传代码"
	m.SetSessions([]SessionSummary{
		{ID: "s1", Title: title, State: StateIdle, ProjectID: "p1", ProjectName: "AgentFusion", UpdatedAt: "34m"},
		{ID: "s2", Title: "编排子代理并行更新 AgentFusion", State: StateIdle, ProjectID: "p1", ProjectName: "AgentFusion", UpdatedAt: "2d"},
	})
	m.SetDetail(&SessionDetail{ID: "s1", Title: title, State: StateIdle, ProjectName: "AgentFusion", Model: "deepseek-v4.1-flash",
		Usage: ContextUsage{HasData: true, Used: 84000, Limit: 100000},
		Blocks: []Block{
			{ID: "m1:user", Kind: KindText, User: true, Status: StatusDone, Body: "一起提交，但只本地提交，不 push。"},
			{ID: "m2:th", Kind: KindThinking, Status: StatusDone, Elapsed: ms(3200), Body: "先把候选的代码部分拷进主工作区，docs 和 AGENTS.md 一律不碰。"},
			{ID: "m2:text0", Kind: KindText, Status: StatusDone, Body: "收到。我开始合并：先把候选的代码部分拷进主工作区，docs 和 AGENTS.md 一律不碰。"},
			{ID: "m2:t1", Kind: KindTool, Status: StatusDone, Title: "运行 git status --short", Elapsed: ms(320)},
			{ID: "m2:t2", Kind: KindTool, Status: StatusDone, Title: "运行 go build ./...", Elapsed: ms(41200)},
			{ID: "m2:t3", Kind: KindTool, Status: StatusDone, Title: "运行 git commit", Elapsed: ms(900)},
			{ID: "m2:text1", Kind: KindText, Status: StatusDone, TurnMeta: TurnMeta{Elapsed: 5*time.Minute + 49*time.Second},
				Body: "提交好了：`836aaf3..8c3c480` → `main`，只在本地。\n\n- 候选方案的实质性改动：`native/internal/kernel`、`migrationhost` 和 `native/cmd/agentfusion` 下的后端入口。\n- 没有提交：整个 `docs/` 与根目录的 `AGENTS.md`，仍以未提交状态留在工作区。\n\n验证：`go build ./...` 通过。"},
			{ID: "m3:user", Kind: KindText, User: true, Status: StatusDone, Body: "现在 main 比远端领先几个提交？"},
			{ID: "m4:body", Kind: KindText, Status: StatusDone, TurnMeta: TurnMeta{Elapsed: 8 * time.Second},
				Body: "领先 1 个：`8c3c480`。远端还停在 `836aaf3`。"},
		}})
	return m
}

// richSidebarSample 是左栏「按项目」的样本：AgentFusion 7 条（超过 5 条，出现「显示全部」）、
// 论文评价 1 条、1 条未绑定项目。
func richSidebarSample() *Model {
	m := demoModel(StateIdle)
	m.SetProjects([]Project{{ID: "p1", Name: "AgentFusion"}, {ID: "p2", Name: "论文评价"}, {ID: "p3", Name: "AF-Bench-Alma"}})
	af := func(id, title, at string, st TaskState) SessionSummary {
		return SessionSummary{ID: id, Title: title, State: st, ProjectID: "p1", ProjectName: "AgentFusion", UpdatedAt: at}
	}
	m.SetSessions([]SessionSummary{
		af("a1", "合并改动到 main 并仅上传代码", "34m", StateIdle),
		af("a2", "编排子代理并行更新 AgentFusion", "2d", StateIdle),
		af("a3", "实现下阶段功能并统一界面风格", "2d", StateIdle),
		af("a4", "多子 agent 并发执行 UPGRADE 清单", "2d", StateIdle),
		af("a5", "Alma 作为 harness 的优势与实现", "2d", StateIdle),
		af("a6", "检查发布脚本", "5d", StateIdle),
		af("a7", "整理 0.4.1 更新说明", "6d", StateIdle),
		{ID: "b1", Title: "论文评价 squad：严查该论文的实验设计", State: StateIdle, ProjectID: "p2", ProjectName: "论文评价", UpdatedAt: "5d"},
		{ID: "c1", Title: "请完整阅读当前项目根目录中的说明", State: StateIdle, UpdatedAt: "6d"},
	})
	m.SelectSession("a1")
	m.SetDetail(&SessionDetail{ID: "a1", Title: "合并改动到 main 并仅上传代码", State: StateIdle, ProjectName: "AgentFusion", Model: "gpt-x",
		Blocks: []Block{{ID: "u", Kind: KindText, User: true, Status: StatusDone, Body: "合并改动到 main。"}}})
	return m
}
