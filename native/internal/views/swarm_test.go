package views

import (
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
)

// swarmSample 是一次进行中的 swarm：协调者 + 三名执行者 + 一名验证者，十几条消息，
// 覆盖分派、进展、提问/答复、结果、验证未通过与返工、系统提示。
func swarmSample() *SwarmView {
	post := func(seq int, from, kind, body string, to ...string) SwarmPost {
		return SwarmPost{Seq: seq, From: from, Kind: kind, Body: body, Mentions: to, Time: "14:" + pad2(seq+2)}
	}
	posts := []SwarmPost{
		post(1, "coordinator", "task", "为 src/utils 下的日期与货币工具补齐单元测试，并让 npm test 通过。"),
		post(2, "coordinator", "task", "@date 为 src/utils/date.ts 补测试\n负责范围：src/utils/date.ts、tests/date.test.ts\n完成标准：覆盖跨时区与闰年", "date"),
		post(3, "coordinator", "task", "@currency 为 src/utils/currency.ts 补测试\n负责范围：src/utils/currency.ts", "currency"),
		post(4, "coordinator", "task", "@docs 更新 README 的测试说明，不改源代码", "docs"),
		post(5, "coordinator", "task", "@verifier 复核三名成员的结果：跑 npm test，检查没有删除断言", "verifier"),
		post(6, "date", "update", "已读完 date.ts：parseISO、addDays、formatRelative 三个导出，先写跨时区用例。"),
		post(7, "currency", "question", "@date 你的测试里有没有固定时区的工具函数？我这边格式化也依赖 Intl。", "date"),
		post(8, "date", "answer", "@currency 有，tests/helpers/tz.ts 里的 withTZ(\"Asia/Shanghai\", fn)，直接引用即可。", "currency"),
		post(9, "date", "result", "tests/date.test.ts 新增 14 个用例（跨时区 5、闰年 3、相对时间 6），npm test -- date 全部通过。"),
		post(10, "verifier", "verdict", "date 通过：14 个用例全部跑过，没有删除原有断言。", "coordinator"),
		post(11, "currency", "result", "tests/currency.test.ts 新增 9 个用例；formatCNY 对负数的千分位修了一处边界。"),
		post(12, "verifier", "verdict", "currency 未通过：formatCNY(-0.5) 期望 -¥0.50，实际 ¥-0.50。复现：npm test -- currency -t negative。", "currency"),
		post(13, "system", "system", "@currency 本轮出错后已自动重试"),
		post(14, "currency", "update", "收到，正在修负号位置，顺带补一个 -0 的用例。", "verifier"),
	}
	for i := range posts {
		if posts[i].Kind == "verdict" {
			if i == 9 {
				posts[i].Verdict = "pass"
			} else {
				posts[i].Verdict = "fail"
			}
		}
	}
	return &SwarmView{
		ID: "swarm_1", Title: "补齐工具函数单元测试", Objective: "为 src/utils 下的日期与货币工具补齐单元测试，并让 npm test 通过。",
		Status: SwarmRunning, PostCount: len(posts), Posts: posts, Isolated: true,
		Members: []SwarmMember{
			{Name: "coordinator", Role: "coordinator", State: "waiting", Brief: "拆分任务、分派、裁决并向用户汇报"},
			{Name: "date", Role: "worker", State: "waiting", Brief: "为 src/utils/date.ts 补测试", Owns: []string{"src/utils/date.ts", "tests/date.test.ts"}, Turns: 2, Workdir: "/wt/date", Merges: 1},
			{Name: "currency", Role: "worker", State: "active", Brief: "为 src/utils/currency.ts 补测试", Owns: []string{"src/utils/currency.ts"}, Activity: "edit · src/utils/currency.ts", Turns: 3, Workdir: "/wt/currency", Merges: 1},
			{Name: "docs", Role: "worker", State: "done", Brief: "更新 README 的测试说明，不改源代码", Turns: 1, Workdir: "/wt/docs", Merges: 1},
			{Name: "verifier", Role: "verifier", State: "waiting", Brief: "复核三名成员的结果：跑 npm test，检查没有删除断言", Turns: 3, Workdir: "/wt/_integration"},
		},
	}
}

func pad2(n int) string {
	if n < 10 {
		return "0" + string(rune('0'+n))
	}
	return string(rune('0'+n/10)) + string(rune('0'+n%10))
}

func swarmModel() *Model {
	m := missionModel(0)
	d := missionDetail(0)
	d.State, d.Approvals = StateRunning, nil
	d.Title = "补齐工具函数单元测试"
	d.Blocks = append(d.Blocks[:1:1], Block{ID: "c9", Kind: KindText, Status: StatusDone,
		Body: "我把任务拆成三块交给 @date、@currency、@docs，并请 @verifier 复核，进展都在看板上。"})
	d.Blocks[0].Body = "/swarm 为 src/utils 下的日期与货币工具补齐单元测试，并让 npm test 通过。"
	d.Swarm = swarmSample()
	m.SetDetail(d)
	return m
}

func TestSwarmEdgesAndReplay(t *testing.T) {
	v := swarmSample()
	edges := v.Edges(0)
	count := map[[2]string]int{}
	latest := 0
	for _, e := range edges {
		count[[2]string{e.From, e.To}] = e.Count
		if e.Latest {
			latest++
			if e.From != "currency" || e.To != "verifier" {
				t.Fatalf("latest edge = %+v", e)
			}
		}
	}
	if latest != 1 || count[[2]string{"verifier", "coordinator"}] != 1 || count[[2]string{"coordinator", "date"}] != 1 {
		t.Fatalf("edges = %+v", edges)
	}
	// 回放到 #8：只统计前 8 条，最新边是 date → currency。
	for _, e := range v.Edges(8) {
		if e.From == "verifier" {
			t.Fatalf("edge after replay point: %+v", e)
		}
		if e.Latest && (e.From != "date" || e.To != "currency") {
			t.Fatalf("latest at #8 = %+v", e)
		}
	}
	if p, ok := v.PostAt(8); !ok || p.Seq != 8 {
		t.Fatalf("PostAt(8) = %+v", p)
	}
	if v.Working() != 1 || v.Workers() != 4 {
		t.Fatalf("working=%d workers=%d", v.Working(), v.Workers())
	}
	if !v.Posts[6].Concerns("date") || v.Posts[5].Concerns("currency") {
		t.Fatal("Concerns")
	}
}

func TestSwarmLandingLabel(t *testing.T) {
	cases := map[string]*SwarmLanding{
		"已应用到项目 · 3 个文件 +40 −2":              {OK: true, Files: 3, Added: 40, Removed: 2},
		"没有改动，项目保持不变":                        {OK: true},
		"未能自动应用到项目 · 1 个文件 +1 −0 保存为补丁":      {Files: 1, Added: 1},
		"已停止，项目未改动 · 已合入的 2 个文件 +5 −1 保存为补丁": {Stopped: true, Files: 2, Added: 5, Removed: 1},
	}
	for want, l := range cases {
		if got := l.Label(); got != want {
			t.Errorf("Label() = %q, want %q", got, want)
		}
	}
	if got := memberPlace(SwarmMember{Role: "worker", Workdir: "/x", Merges: 2}); got != "独立工作副本 · 已合入 2 次" {
		t.Errorf("memberPlace = %q", got)
	}
	if memberPlace(SwarmMember{Role: "worker"}) != "" || memberPlace(SwarmMember{Role: "verifier", Workdir: "/i"}) != "在集成副本上复核" {
		t.Error("memberPlace roles")
	}
}

func TestSwarmCommand(t *testing.T) {
	c := parseCommands("/goal /swarm 修复 bug")
	if !c.goal || !c.swarm || c.body != "修复 bug" || c.prefix() != "/goal /swarm " {
		t.Fatalf("%+v", c)
	}
	if got := commandChoices("/sw"); len(got) != 1 || got[0].name != "/swarm" {
		t.Fatalf("choices = %+v", got)
	}
	if got := commandChoices("/plan /sw"); len(got) != 0 {
		t.Fatalf("/swarm must not pair with /plan: %+v", got)
	}
}

func TestNewTaskPreservesSwarmMode(t *testing.T) {
	var created []NewTaskSubmit
	m := NewModel()
	m.SetConn(ConnOnline)
	m.SetModelReady(true)
	tt := openTester(t, m, Actions{
		OnCreateTask: func(req NewTaskSubmit) { created = append(created, req) },
	}, 1320, 860)
	defer tt.Close()

	m.SetDraft("/swarm 根据讲义整理复习资料")
	tt.Advance(50 * time.Millisecond)
	if err := tt.Click("发送"); err != nil {
		t.Fatalf("click send: %v", err)
	}
	if len(created) != 1 || !created[0].SwarmMode || created[0].Prompt != "根据讲义整理复习资料" {
		t.Fatalf("new task lost SwarmMode: %+v", created)
	}

	// Long pasted prompt prefixed with /swarm keeps SwarmMode + Markdown.
	created = nil
	long := "/swarm " + strings.Repeat("统", 4100)
	m.SetDraft(long)
	tt.Advance(50 * time.Millisecond)
	if err := tt.Click("发送"); err != nil {
		t.Fatalf("click send long swarm: %v", err)
	}
	if len(created) != 1 || !created[0].SwarmMode || created[0].Markdown == "" {
		t.Fatalf("long /swarm lost SwarmMode or Markdown: %+v", created)
	}
}

// TestSwarmViews 渲染概览与看板三页；设置 AF_SHOTS_DIR 时写截图：
//
//	AF_SHOTS_DIR=/path go test -count=1 -run TestSwarmViews ./internal/views/
func TestSwarmViews(t *testing.T) {
	for _, mode := range []struct {
		suffix string
		dark   bool
	}{{"light", false}, {"dark", true}} {
		t.Run(mode.suffix, func(t *testing.T) {
			sfx := "-" + mode.suffix + ".png"
			m := swarmModel()
			tt := openShell(t, m, mode.dark, 1440, 900)
			defer tt.Close()
			for _, want := range []string{"Swarm · 补齐工具函数单元测试", "打开看板"} {
				if !tt.HasText(want) {
					t.Fatalf("strip missing %q", want)
				}
			}
			writeShot(t, tt, "sw01-strip"+sfx)
			if err := tt.Click("打开看板"); err != nil {
				t.Fatal(err)
			}
			tt.Advance(time.Second)
			for _, want := range []string{"收起看板", "@verifier", "未通过", "看板", "成员", "关系图"} {
				if !tt.HasText(want) {
					t.Errorf("board missing %q", want)
				}
			}
			writeShot(t, tt, "sw02-board"+sfx)
			if err := tt.Click("@currency"); err == nil {
				tt.Advance(time.Second)
				writeShot(t, tt, "sw03-board-filter"+sfx)
			}
			if err := tt.Click("成员"); err != nil {
				t.Fatal(err)
			}
			tt.Advance(time.Second)
			for _, want := range []string{"工作中", "待命", "已完成", "edit · src/utils/currency.ts", "独立工作副本 · 已合入 1 次", "在集成副本上复核"} {
				if !tt.HasText(want) {
					t.Errorf("members missing %q", want)
				}
			}
			writeShot(t, tt, "sw04-members"+sfx)
			if err := tt.Click("关系图"); err != nil {
				t.Fatal(err)
			}
			tt.Advance(time.Second)
			if !tt.HasText("实时 · 共 14 条") {
				t.Errorf("graph missing live counter")
			}
			writeShot(t, tt, "sw05-graph"+sfx)
			if err := tt.Click("从头回放"); err != nil {
				t.Fatal(err)
			}
			for i := 0; i < 7; i++ {
				_ = tt.Click("下一条")
			}
			tt.Advance(time.Second)
			if !tt.HasText("第 8 / 14 条") {
				t.Errorf("replay did not step to #8")
			}
			writeShot(t, tt, "sw06-graph-replay"+sfx)
			// 窄窗：看板以抽屉出现。
			tt.Resize(1000, 800)
			tt.Advance(time.Second)
			writeShot(t, tt, "sw07-drawer"+sfx)
			// 收尾：集成结果已应用到项目。
			tt.Resize(1440, 900)
			d := m.Detail.Peek()
			done := *d
			sw := *d.Swarm
			sw.Status = SwarmDone
			sw.Landing = &SwarmLanding{OK: true, Files: 5, Added: 212, Removed: 9}
			sw.Members = append([]SwarmMember(nil), sw.Members...)
			for i := range sw.Members {
				sw.Members[i].State, sw.Members[i].Activity = "done", ""
			}
			sw.Posts = append(append([]SwarmPost(nil), sw.Posts...),
				SwarmPost{Seq: 15, From: "currency", Kind: "result", Body: "负号位置已修，补了 -0 用例，npm test -- currency 全部通过。", Time: "14:18"},
				SwarmPost{Seq: 16, From: "system", Kind: "system", Body: "已把 @currency 的改动合入集成副本：2 个文件 +14 −3（src/utils/currency.ts、tests/currency.test.ts）。"},
				SwarmPost{Seq: 17, From: "verifier", Kind: "verdict", Verdict: "pass", Mentions: []string{"coordinator"}, Body: "全部通过：npm test 23 个新用例全绿，没有删除原有断言。", Time: "14:20"},
				SwarmPost{Seq: 18, From: "system", Kind: "system", Body: "已把集成结果应用到项目目录：5 个文件 +212 −9。"},
				SwarmPost{Seq: 19, From: "coordinator", Kind: "done", Body: "日期与货币工具补齐 23 个单元测试，修复 formatCNY 负数格式，npm test 通过。", Time: "14:21"},
			)
			sw.PostCount = len(sw.Posts)
			done.Swarm = &sw
			done.State = StateIdle
			m.SetDetail(&done)
			_ = tt.Click("看板")
			_ = tt.Click("全部")
			tt.Advance(time.Second)
			if !tt.HasText("已应用到项目 · 5 个文件 +212 −9") {
				t.Errorf("landing line missing")
			}
			writeShot(t, tt, "sw08-landed"+sfx)
			_ = ui.Point{}
		})
	}
}

// docsSwarm 是一次在普通文件夹里（分稿模式）完成的周报 swarm。
func docsSwarm() *SwarmView {
	post := func(seq int, from, kind, body string, to ...string) SwarmPost {
		return SwarmPost{Seq: seq, From: from, Kind: kind, Body: body, Mentions: to, Time: "09:" + pad2(seq+10)}
	}
	posts := []SwarmPost{
		post(1, "coordinator", "task", "整理本周部门周报：汇总进展、风险与下周计划，输出 周报.docx。"),
		post(2, "coordinator", "task", "@progress 汇总本周进展，写成章节草稿\n负责范围：sections/进展.md", "progress"),
		post(3, "coordinator", "task", "@risks 梳理风险与待决事项\n负责范围：sections/风险.md", "risks"),
		post(4, "coordinator", "task", "@editor 等两份章节到齐后合成 周报.docx，统一语气和格式\n负责范围：周报.docx", "editor"),
		post(5, "progress", "result", "sections/进展.md 写好了：三项交付、两项延期，数据来自 进度表.xlsx。", "editor"),
		post(6, "risks", "update", "想顺手改一下 周报.docx 的标题格式。"),
		post(7, "system", "system", "@risks 写入 周报.docx 被拦下：由 @editor 负责。已提示改写到草稿区。"),
		post(8, "risks", "result", "sections/风险.md 写好了；标题格式建议放在草稿 标题建议.md，@editor 可参考。", "editor"),
		post(9, "editor", "result", "周报.docx 已合稿：进展、风险、下周计划三节，统一为正式语气。", "coordinator"),
		post(10, "system", "system", "项目里有 4 个文件被改动（sections/进展.md、sections/风险.md、周报.docx、周报.bak.docx），原文件都已备份，可以在看板上一键还原。"),
		post(11, "coordinator", "done", "周报已完成，三节内容齐全，原文件已备份。"),
	}
	return &SwarmView{
		ID: "swarm_docs", Title: "部门周报", Objective: "整理本周部门周报：汇总进展、风险与下周计划，输出 周报.docx。",
		Status: SwarmDone, PostCount: len(posts), Posts: posts, Drafts: true,
		Landing: &SwarmLanding{OK: true, Drafts: true, Files: 4, Restorable: true},
		Members: []SwarmMember{
			{Name: "coordinator", Role: "coordinator", State: "done", Brief: "拆分任务、分派、裁决并向用户汇报"},
			{Name: "progress", Role: "worker", State: "done", Brief: "汇总本周进展", Owns: []string{"sections/进展.md"}, Turns: 1, DraftsDir: "/d/progress"},
			{Name: "risks", Role: "worker", State: "done", Brief: "梳理风险与待决事项", Owns: []string{"sections/风险.md"}, Turns: 2, DraftsDir: "/d/risks"},
			{Name: "editor", Role: "worker", State: "done", Brief: "合成 周报.docx", Owns: []string{"周报.docx"}, Turns: 2, DraftsDir: "/d/editor"},
		},
	}
}

func TestSwarmDraftsMode(t *testing.T) {
	for _, mode := range []struct {
		suffix string
		dark   bool
	}{{"light", false}, {"dark", true}} {
		t.Run(mode.suffix, func(t *testing.T) {
			m := swarmModel()
			d := *m.Detail.Peek()
			d.Swarm = docsSwarm()
			d.State = StateIdle
			d.Title = "部门周报"
			d.Blocks = append([]Block(nil), d.Blocks...)
			d.Blocks[0].Body = "/swarm 整理本周部门周报，输出 周报.docx"
			d.Blocks[len(d.Blocks)-1].Body = "周报已完成：进展、风险、下周计划三节，原文件都已备份，需要的话可以在看板上一键还原。"
			m.SetDetail(&d)
			restored := 0
			tt := openShellActions(t, m, mode.dark, 1440, 900, Actions{OnRestoreSwarm: func() { restored++ }})
			defer tt.Close()
			if err := tt.Click("打开看板"); err != nil {
				t.Fatal(err)
			}
			tt.Advance(time.Second)
			if !tt.HasText("已写入项目 · 4 个文件，原文件已备份") || !tt.HasText("还原改动") {
				t.Fatal("drafts landing line or restore button missing")
			}
			writeShot(t, tt, "sw09-drafts-"+mode.suffix+".png")
			if err := tt.Click("还原改动"); err != nil {
				t.Fatal(err)
			}
			tt.Advance(time.Second)
			if !tt.HasText("把这些文件恢复到 swarm 之前？新建的文件会被删除。") {
				t.Fatal("restore confirm missing")
			}
			writeShot(t, tt, "sw10-drafts-confirm-"+mode.suffix+".png")
			if err := tt.Click("还原"); err != nil {
				t.Fatal(err)
			}
			if restored != 1 {
				t.Fatalf("restore action called %d times", restored)
			}
			_ = tt.Click("成员")
			tt.Advance(time.Second)
			if !tt.HasText("有自己的草稿区") {
				t.Error("members should show their drafts folder")
			}
		})
	}
}
