package views

import "testing"

// TestShotsRestraint 出 ui-restraint 的对照截图（与改动前 tl-01 同场景）：
// 运行中会话（3 子代理 + 审批）、新任务页、审阅队列、设置 › 模型连接，明暗各一张。
// 只在设置 AF_SHOTS_DIR 时写文件，文件名 after-*.png（暗色带 -dark 后缀）。
func TestShotsRestraint(t *testing.T) {
	for _, mode := range []struct {
		suffix string
		dark   bool
	}{{"", false}, {"-dark", true}} {
		t.Run("mode"+mode.suffix, func(t *testing.T) {
			{
				tt := openShell(t, missionModel(3), mode.dark, 1320, 860)
				writeShot(t, tt, "after-session"+mode.suffix+".png")
				// 自然时间轴：审批卡仍在输入区上方；完成步骤合并成一行；不再有结论卡头。
				if !tt.HasText("需要审批 · 写入项目文件") || !tt.HasText("已执行 2 个步骤") || !tt.HasText("已执行 3 个步骤") /* ui-rich：思考单独成行「已思考 12 秒」，不计入步骤；步骤留在发生的位置，按正文分成两段（2 + 3） */ {
					t.Errorf("会话缺内容: %q", tt.Texts())
				}
				for _, want := range []string{"子代理 worker", "子代理 explore", "子代理 reviewer", "请求写入 settings.go", "已返回", "进行中", "worker 等待审批"} {
					if !tt.HasText(want) {
						t.Errorf("缺少 %s", want)
					}
				}
				if tt.HasText("主代理结论") {
					t.Errorf("自然时间轴不应有「主代理结论」卡头: %q", tt.Texts())
				}
				tt.Close()
			}
			{
				m := demoModel(StateRunning)
				m.SetSessions([]SessionSummary{
					{ID: "s1", Title: "迁移设置页到原生视图", State: StateRunning, Approvals: 1, ProjectName: "AgentFusion", Mode: "协作执行"},
					{ID: "s3", Title: "整理新版交付清单", State: StateReady, ProjectName: "AgentFusion", Mode: "文档交付", UpdatedAt: "14h"},
					{ID: "s4", Title: "复核项目目录权限", State: StateNeedsAttention, ProjectName: "AgentFusion", Mode: "协作执行"},
					{ID: "s5", Title: "调研 MyGo 列表虚拟化开销", State: StateRunning, ProjectName: "AgentFusion", Mode: "深度调研"},
					{ID: "s6", Title: "梳理快捷键冲突", State: StateAccepted, ProjectName: "AgentFusion", Mode: "协作执行", UpdatedAt: "3d"},
				})
				m.SelectSession("")
				m.SetDraft("把检查器改成可停靠的右侧抽屉，窗口窄于 1180 时自动收起。")
				_ = m.AddAttachment("MYGO_SCREENS.md", []byte("# 验收\n"))
				tt := openShell(t, m, mode.dark, 1320, 860)
				writeShot(t, tt, "after-newtask"+mode.suffix+".png")
				if !tt.HasText("等你处理") {
					t.Errorf("新任务页缺内容: %q", tt.Texts())
				}
				if err := tt.Click("等你处理"); err != nil {
					t.Fatal(err)
				}
				writeShot(t, tt, "after-inbox"+mode.suffix+".png")
				for _, item := range []string{"去审批 迁移设置页到原生视图", "复核项目目录权限", "整理新版交付清单"} {
					if !tt.HasText(item) {
						t.Errorf("缺少待办 %s", item)
					}
				}
				tt.Close()
			}
			{
				m := navShotModel()
				SetReviewPreview(m, "r1-f3", "# 发布清单\n\n| 项 | 结果 |\n| --- | --- |\n| 中文输入 | 通过 |\n| 多屏缩放 | 待复测 |\n\n- 交付物：docs/发布清单.md\n- 变更编号：**18 项**已核对")
				tt := openShell(t, m, mode.dark, 1320, 860)
				if err := tt.Click("审阅队列"); err != nil {
					t.Fatal(err)
				}
				writeShot(t, tt, "after-review"+mode.suffix+".png")
				tt.Close()
			}
			{
				m := demoModel(StateStopped)
				m.SetSettings(SettingsState{
					Provider: "openai", GatewayURL: "https://api.openai.com/v1", Model: "gpt-x",
					APIKeyConfigured: true, CredentialPersistence: "os", ApprovalMode: "smart",
					Models: []ModelOption{{ID: "gpt-x"}, {ID: "gpt-x-mini"}}, GatewayOK: true,
					ModelNotice: "已保存连接。",
				}, true)
				m.OpenSettings(SettingsModel)
				tt := openShell(t, m, mode.dark, 1320, 860)
				writeShot(t, tt, "after-settings"+mode.suffix+".png")
				if !tt.HasText("模型连接") {
					t.Errorf("设置缺内容: %q", tt.Texts())
				}
				tt.Close()
			}
		})
	}
}
