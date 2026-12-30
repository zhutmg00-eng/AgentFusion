package views

import (
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
)

func conversationSample(recap bool) *Model {
	m := demoModel(StateIdle)
	const title = "通知策略设计"
	m.SetSessions([]SessionSummary{{ID: "s1", Title: title, State: StateIdle, ProjectID: "p1", ProjectName: "AgentFusion", UpdatedAt: "7 天前"}})
	answer := "我把通知分成了三类。当前会话直接显示进度，其他会话保留未读标记，只有需要你决定的事项才发桌面提醒。"
	if !recap {
		answer += "\n\n## 断线后如何避免重复通知\n\n重连时先读取本地最后确认的事件序号，再请求缺失的事件。收到同一条事件时，只刷新原来的通知。\n\n- 按会话保存已确认的序号，避免其他窗口的消息被跳过。\n- 用 **会话 ID 和事件序号** 标识一条通知。\n- 用户已经处理的审批不再弹出。\n\n| 场景 | 重连后 | 桌面提醒 |\n| --- | --- | --- |\n| 当前会话 | 更新正文 | 无 |\n| 其他会话 | 标为未读 | 无 |\n| 待审批 | 恢复审批卡 | 一次 |\n\n## 验证方法\n\n先断开连接，连续写入两条消息。恢复后重复发送最后一条，检查消费端的记录。\n\n~~~go\nif event.Seq <= lastSeen[event.SessionID] {\n    return nil\n}\n~~~\n\n如果系统通知被关闭，审批仍然会保留在会话里。"
	}
	m.SetDetail(&SessionDetail{ID: "s1", Title: title, State: StateIdle, ProjectName: "AgentFusion", Model: "gpt-x", Blocks: []Block{
		{ID: "q", Kind: KindText, User: true, Status: StatusDone, Body: "帮我看看通知逻辑，先别改文件。"},
		{ID: "m2:body", Kind: KindText, Status: StatusDone, Body: answer},
	}})
	if recap {
		const next = "用断线重连场景验证通知去重。"
		m.SetRecap(&Recap{ID: "r", GeneratedAt: "7 天前", NextStepDraft: next, Sections: [3][]RecapItem{
			{{Text: "区分了当前会话、其他会话和后台的提醒方式。", Ref: 2}},
			{{Text: "断线恢复后，是否需要补发桌面通知？", Ref: 2}},
			{{Text: next, User: true}},
		}})
	}
	return m
}

func emptySample() *Model {
	m := demoModel(StateIdle)
	m.SelectSession("")
	m.SetSessions(nil)
	m.SetProjects([]Project{{ID: "p1", Name: "AgentFusion"}})
	m.NewTaskProjectID.Set("p1")
	return m
}

func TestShotsConversation(t *testing.T) {
	for _, dark := range []bool{false, true} {
		suffix := "-light.png"
		if dark {
			suffix = "-dark.png"
		}
		m := emptySample()
		tt := openShell(t, m, dark, 1320, 860)
		writeShot(t, tt, "empty"+suffix)
		if !tt.Focused("新对话输入") || tt.HasText("等你处理") {
			t.Fatal("空白对话未聚焦或有待办占位")
		}
		m.SetDraft("帮我看看通知逻辑，先别改文件。")
		writeShot(t, tt, "focused"+suffix)
		if err := tt.Focus("设置"); err != nil {
			t.Fatal(err)
		}
		writeShot(t, tt, "unfocused"+suffix)
		if err := tt.Focus("新对话输入"); err != nil {
			t.Fatal(err)
		}
		writeShot(t, tt, "keyboard"+suffix)
		dialog := ui.NewBitmap(tt.Image())
		tt.Close()
		tt = openShell(t, conversationSample(false), dark, 1320, 860)
		writeShot(t, tt, "reading"+suffix)
		reading := ui.NewBitmap(tt.Image())
		tt.Close()
		m = conversationSample(true)
		tt = openShellActions(t, m, dark, 1320, 860, Actions{OnRecapJump: func(seq int) { m.JumpToMessage(seq) }})
		writeShot(t, tt, "recap"+suffix)
		tt.Close()
		m = emptySample()
		m.Artifacts.SetGroups([]ArtifactGroup{
			{ProjectID: "p1", ProjectName: "AgentFusion", Total: 2, Latest: []ArtifactItem{
				{ID: "dialog", Title: "新对话.png", Version: 2, Type: "image", DeliveredAt: "今天 14:20", Thumb: dialog},
				{ID: "reading", Title: "通知策略验证.png", Version: 1, Type: "image", DeliveredAt: "昨天 17:05", Thumb: reading},
			}},
			{ProjectID: "p2", ProjectName: "用户研究", Total: 1, Latest: []ArtifactItem{{ID: "report", Title: "访谈结论.pdf", Version: 1, Type: "document", DeliveredAt: "12 月 24 日"}}},
		})
		m.OpenArtifacts()
		tt = openShellActions(t, m, dark, 1320, 860, Actions{OnOpenArtifact: func(id string) {
			m.OpenArtifactPreview(&ArtifactPreviewState{ArtifactID: id, Title: "访谈结论.pdf", SessionID: "s1", SelectedVersion: 1, Notice: "此格式仅显示文件信息。"})
		}, OnSelectSession: func(string) {}})
		writeShot(t, tt, "artifacts"+suffix)
		if err := tt.Focus("访谈结论.pdf"); err != nil {
			t.Fatal(err)
		}
		prior, _ := tt.Find("访谈结论.pdf")
		tt.Key(0, ui.KeyEnter)
		writeShot(t, tt, "artifact-preview"+suffix)
		if !tt.HasText("来源会话") || !tt.HasText("版本 v1") {
			t.Fatal("缺预览来源或版本")
		}
		tt.Key(0, ui.KeyEscape)
		tt.Advance(time.Second)
		after, _ := tt.Find("访谈结论.pdf")
		if !tt.Focused("访谈结论.pdf") || after != prior || m.ArtifactPreviewOpen.Peek() {
			t.Errorf("返回焦点/位置异常 %v %v", prior, after)
		}
		groups := cloneGroups(m.Artifacts.Groups.Peek())
		for i := range groups[0].Latest {
			groups[0].Latest[i].Thumb = nil
		}
		m.Artifacts.SetGroups(groups)
		writeShot(t, tt, "artifact-rows"+suffix)
		// ui-polish-2：缺图时卡片照样排在同一行网格里（预览区回退为文件类型图标），
		// 不再退化成纵向紧凑行。
		first, ok := tt.Find("新对话.png")
		second, ok2 := tt.Find("通知策略验证.png")
		if !ok || !ok2 || second.Y != first.Y || second.X <= first.X+first.W-1 {
			t.Errorf("缺图时应仍是同排网格卡片 %v %v", first, second)
		}
		tt.Close()
		tt = openShell(t, missionModel(3), dark, 1040, 700)
		writeShot(t, tt, "narrow"+suffix)
		if err := tt.Focus("更多会话操作"); err != nil {
			t.Fatal(err)
		}
		tt.Key(0, ui.KeyEnter)
		writeShot(t, tt, "more"+suffix)
		if !tt.HasText("删除") || !tt.HasText("重命名") {
			t.Error("键盘未展开更多操作")
		}
		tt.Key(0, ui.KeyEscape)
		tt.Close()
	}
}

func stressSample(t *testing.T) *Model {
	m := emptySample()
	m.SetProjects([]Project{{ID: "p1", Name: strings.Repeat("跨平台桌面应用交付与质量保障", 5)}})
	m.SetDraft(strings.Repeat("请核对断线重连后的审批和消息状态。\n", 12))
	for _, ext := range []string{".md", ".txt", ".csv"} {
		if err := m.AddAttachment(strings.Repeat("用户研究与通知策略", 8)+ext, []byte("验收数据")); err != nil {
			t.Fatal(err)
		}
	}
	m.SetReadOnlyScope("session")
	return m
}

func TestShotsScale(t *testing.T) {
	for i, w := range []float32{1040, 1179, 1180, 1320, 1600} {
		for j, scale := range []float32{1, 1.25, 1.5, 2} {
			dark := (i+j)%2 == 1
			name := itoa(int(w)) + "-" + itoa(int(scale*100))
			tt := openShell(t, stressSample(t), dark, w, 700)
			tt.SetScale(scale)
			tt.Advance(time.Second)
			checkComposerBounds(t, tt, w, "发送", "新对话项目", "添加资料", "只读范围", "思考强度")
			if w == 1600 && j == 0 {
				writeShot(t, tt, "wide-newtask.png")
			}
			if i == j || w == 1320 {
				writeShot(t, tt, "stress-"+name+".png")
			}
			if err := tt.Click("新对话项目"); err != nil {
				t.Fatal(err)
			}
			tt.Advance(time.Second)
			if !tt.HasText("不绑定项目") {
				t.Error("项目菜单未展开")
			}
			if i == j {
				writeShot(t, tt, "projects-"+name+".png")
			}
			tt.Key(0, ui.KeyEscape)
			tt.Close()

			m := missionModel(3)
			d := *m.Current()
			d.ProjectName = strings.Repeat("桌面通知策略", 10)
			d.Model = strings.Repeat("very-long-model-name-", 5)
			d.ReadOnly = "session"
			m.SetDetail(&d)
			tt = openShell(t, m, dark, w, 700)
			tt.SetScale(scale)
			tt.Advance(time.Second)
			checkComposerBounds(t, tt, w, "停止本轮", "只读范围", "本轮思考强度")
			if !tt.HasText("会话只读") || !tt.HasText("允许一次") {
				t.Fatalf("缺权限/审批 w=%v scale=%v", w, scale)
			}
			if w == 1180 {
				var x, y float32
				for _, role := range []string{"worker", "explore", "reviewer"} {
					card, ok := tt.Find("子代理 " + role)
					if !ok || card.X <= x || y > 0 && card.Y != y || card.Y < 100 || card.Y+card.H > 420 {
						t.Errorf("三张卡应在审批区上方同排可见 %s=%v", role, card)
					}
					x, y = card.X, card.Y
				}
			}
			if w == 1600 && j == 0 {
				writeShot(t, tt, "wide-session.png")
			}
			if i == j || w == 1180 {
				writeShot(t, tt, "session-"+name+".png")
			}
			if err := tt.Click("检查器"); err != nil {
				t.Fatal(err)
			}
			tt.Advance(time.Second)
			if w == 1040 && !tt.HasText("关闭检查器") {
				t.Error("抽屉未打开")
			}
			if w == 1180 && tt.HasText("交付物") {
				t.Error("检查器未收起")
			}
			if err := tt.Click("检查器"); err != nil {
				t.Fatal(err)
			}
			tt.Advance(time.Second)
			if w == 1180 {
				if err := tt.Click("本轮思考强度"); err != nil {
					t.Fatal(err)
				}
				if j == 1 {
					writeShot(t, tt, "effort-menu.png")
				}
				if err := tt.Click("强度 · 高"); err != nil {
					t.Fatal(err)
				}
				tt.Advance(time.Second)
				if m.Effort.Peek() != EffortHigh {
					t.Error("紧凑菜单选择没有生效")
				}
			}
			tt.Close()
		}
	}
}

func checkComposerBounds(t *testing.T, tt *ui.Tester, w float32, action string, labels ...string) {
	t.Helper()
	r, ok := tt.Find(action)
	if !ok || r.W != 32 || r.H != 32 || r.X+r.W > w || r.Y+r.H > 700 {
		t.Fatalf("%v %s=%v", w, action, r)
	}
	for _, label := range labels {
		b, ok := tt.Find(label)
		if !ok || b.X+b.W > r.X || b.X < 0 || b.Center().Y-r.Center().Y > 2 || r.Center().Y-b.Center().Y > 2 {
			t.Errorf("%v %s=%v %s=%v", w, label, b, action, r)
		}
	}
}

func TestRecapSourceAndComposerKeyboard(t *testing.T) {
	m := conversationSample(true)
	d := *m.Current()
	for i := 3; i < 50; i++ {
		d.Blocks = append(d.Blocks, Block{ID: "m" + itoa(i) + ":body", Kind: KindText, Status: StatusDone, Body: "第 " + itoa(i) + " 条后续记录"})
	}
	m.SetDetail(&d)
	tt := openTester(t, m, Actions{OnRecapJump: func(seq int) {
		if !m.JumpToMessage(seq) {
			t.Error("未找到依据")
		}
	}}, 1320, 860)
	defer tt.Close()
	tt.Advance(time.Second)
	if err := tt.Click("区分了当前会话、其他会话和后台的提醒方式。"); err != nil {
		t.Fatal(err)
	}
	tt.Advance(time.Second)
	row, ok := tt.Find(d.Blocks[1].Body)
	viewport, _ := tt.Find("消息时间线")
	if !ok || row.Y < viewport.Y-1 || row.Y >= viewport.Y+viewport.H {
		t.Fatalf("未定位 %v %v", row, viewport)
	}
	if err := tt.Focus("补充要求"); err != nil {
		t.Fatal(err)
	}
	tt.Type("前文")
	tt.Key(ui.Shift, ui.KeyEnter)
	tt.Type("后文")
	if m.Draft.Peek() != "前文\n后文" {
		t.Fatalf("换行草稿 %q", m.Draft.Peek())
	}
	tt.Key(0, ui.KeyTab)
	if !tt.Focused("只读范围") {
		t.Fatal("Tab 应到达权限菜单")
	}
	tt.Key(0, ui.KeyEnter)
	if !tt.HasText("本轮只读") || !tt.HasText("会话只读") {
		t.Error("权限菜单缺选项")
	}
	tt.Key(0, ui.KeyEscape)
	if !tt.Focused("只读范围") {
		t.Error("Esc 应回到菜单触发点")
	}
}

func TestParallelIdentity(t *testing.T) {
	d := missionDetail(3)
	for i := range d.Blocks {
		d.Blocks[i].ParallelID = ""
	}
	for _, row := range BuildChatRows(d, "", nil) {
		if row.Kind == chatParallel {
			t.Fatal("不能按相邻关系分组")
		}
	}
	d = missionDetail(3)
	d.Blocks = append(d.Blocks, Block{ID: "more-1", Kind: KindTool, Status: StatusDone}, Block{ID: "more-2", Kind: KindTool, Status: StatusDone})
	keys := map[string]bool{}
	lanes := 0
	for _, row := range BuildChatRows(d, "", func(string) bool { return true }) {
		if keys[row.Key] || row.Kind == chatStep && row.Block.Kind == KindSubagent {
			t.Fatalf("重复行 %s", row.Key)
		}
		keys[row.Key] = true
		if row.Kind == chatParallel {
			lanes++
		}
	}
	if lanes != 1 {
		t.Errorf("并行组数 %d", lanes)
	}
}

func TestCompletedParallelGroupCanReopen(t *testing.T) {
	m := missionModel(3)
	d := missionDetail(3)
	d.State, d.Approvals = StateIdle, nil
	for i := range d.Blocks {
		if d.Blocks[i].Kind == KindSubagent {
			d.Blocks[i].Status = StatusDone
		}
	}
	m.SetDetail(d)
	tt := openTester(t, m, Actions{}, 1320, 860)
	defer tt.Close()
	tt.Advance(time.Second)
	if tt.HasText("子代理 worker") || !tt.HasText("3 个子代理已全部返回") {
		t.Fatal("应合并已完成分组")
	}
	if err := tt.Click("并行执行详情"); err != nil {
		t.Fatal(err)
	}
	tt.Advance(time.Second)
	if err := tt.Click("子代理 worker"); err != nil {
		t.Fatal(err)
	}
	tt.Advance(time.Second)
	if !tt.HasText("生成 connectionSection()") {
		t.Error("缺少展开后的原始结果")
	}
}

func TestApprovalRunIdentity(t *testing.T) {
	m := missionModel(3)
	d := missionDetail(3)
	for i := range d.Blocks {
		if d.Blocks[i].RunID == "sa3" {
			d.Blocks[i].Title = "worker"
		}
	}
	if group := parallelGroups(d)["mission/settings"]; group[0].Status == "等待审批" || group[2].Status == "等待审批" {
		t.Fatal("不能靠重复的名字指定审批对象")
	}
	d.Approvals[0].Source = "子代理 sa3"
	m.SetDetail(d)
	group := parallelGroups(d)["mission/settings"]
	if group[0].Status == "等待审批" || group[2].Status != "等待审批" {
		t.Fatal("应按运行 ID 匹配")
	}
	tt := openTester(t, m, Actions{}, 1320, 860)
	defer tt.Close()
	tt.Advance(time.Second)
	if !tt.HasText("来源 子代理 worker") {
		t.Error("审批来源缺名称")
	}
}

func TestAuxControlSubmission(t *testing.T) {
	m := demoModel(StateIdle)
	m.SetSettings(SettingsState{Models: []ModelOption{{ID: "primary"}, {ID: "small"}}}, true)
	m.OpenSettings(SettingsModel)
	var got AuxSettingsSubmit
	tt := openTester(t, m, Actions{OnSaveAuxSettings: func(req AuxSettingsSubmit) { got = req }}, 1040, 700)
	defer tt.Close()
	tt.Advance(time.Second)
	tt.Scroll(ui.Point{X: 650, Y: 350}, 0, 3000)
	tt.Advance(time.Second)
	for _, label := range []string{"辅助模型目录", "small", "会话回顾开关", "任务复盘开关", "保存辅助设置"} {
		if err := tt.Click(label); err != nil {
			t.Fatal(err)
		}
		tt.Advance(time.Second)
	}
	if got.ModelID != "small" || !got.RecapEnabled || !got.ReflectionEnabled || got.IdleDelayMinutes != 10 || got.DisplayIntervalHours != 72 {
		t.Errorf("辅助设置提交 %+v", got)
	}
}

func TestReadingHistoryDuringStream(t *testing.T) {
	m := demoModel(StateRunning)
	d := &SessionDetail{ID: "s1", Title: "通知策略", State: StateRunning}
	for i := 1; i <= 65; i++ {
		d.Blocks = append(d.Blocks, Block{ID: "m" + itoa(i) + ":body", Kind: KindText, Status: StatusDone, Body: "历史消息 " + itoa(i)})
	}
	d.Blocks = append(d.Blocks, Block{ID: "live", Kind: KindText, Status: StatusStreaming})
	m.SetDetail(d)
	tt := openTester(t, m, Actions{}, 1320, 860)
	defer tt.Close()
	tt.Advance(time.Second)
	if !m.AppendChunk("live", "正在检查") {
		t.Fatal("没有接受流式消息")
	}
	tt.Advance(time.Second)
	scrollTimelineTop(tt)
	tt.Advance(time.Second)
	prior, ok := tt.Find("历史消息 2")
	if !ok || !tt.HasText("回到最新") {
		t.Fatalf("未进入历史位置 %v", prior)
	}
	if !m.AppendChunk("live", strings.Repeat("新增正文。", 240)) {
		t.Fatal("增量被拒绝")
	}
	tt.Advance(time.Second)
	after, ok := tt.Find("历史消息 2")
	if !ok || prior.Y != after.Y {
		t.Fatalf("历史位置改变 %v -> %v", prior, after)
	}
	if err := tt.Click("回到最新"); err != nil {
		t.Fatal(err)
	}
	tt.Advance(time.Second)
	if tt.HasText("回到最新") || !tt.HasText("新增正文") {
		t.Error("未回到最新流式回复")
	}
}
