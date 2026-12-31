package views

import (
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
)

func TestNewTaskPanelPresetsAttachmentsAndDisableRules(t *testing.T) {
	var created []NewTaskSubmit
	picked := 0

	m := NewModel()
	m.SetConn(ConnOnline)
	m.SetModelReady(true)
	m.SetProjects([]Project{{ID: "p1", Name: "产品研发"}, {ID: "p2", Name: "文档站点"}})

	tt := openTester(t, m, Actions{
		OnCreateTask:      func(req NewTaskSubmit) { created = append(created, req) },
		OnPickAttachments: func() { picked++ },
	}, 1320, 860)
	defer tt.Close()

	// Empty selection enters the New Conversation panel with accessible names.
	for _, name := range []string{"新对话输入", "新对话项目", "添加资料", "发送"} {
		if _, ok := tt.AccessNamed(name); !ok {
			t.Errorf("新任务面板缺少可访问名称 %q", name)
		}
	}

	if _, ok := tt.AccessNamed("只读范围"); ok || tt.HasText("可写") {
		t.Fatal("新对话不应显示读写菜单")
	}
	// Empty prompt -> submit button disabled.
	btn, ok := tt.AccessByRole(ui.RoleButton, "发送")
	if !ok || !btn.Disabled {
		t.Fatalf("空内容时「发送」应禁用: ok=%v disabled=%v", ok, btn.Disabled)
	}

	// Validation: reject unsupported extension, > 100 KiB, and > 3 files.
	if err := m.AddAttachment("malware.exe", []byte("hi")); err == nil {
		t.Fatal("应拒绝 .exe 扩展名")
	}
	if err := m.AddAttachment("huge.txt", make([]byte, MaxAttachmentBytes+1)); err == nil {
		t.Fatal("应拒绝超过 100 KB 的资料")
	}
	if err := m.AddAttachment("bad.txt", []byte{0xff, 0xfe, 0xfd}); err == nil {
		t.Fatal("应拒绝非法 UTF-8 资料")
	}
	for _, name := range []string{"a.txt", "b.md", "c.json"} {
		if err := m.AddAttachment(name, []byte("hello")); err != nil {
			t.Fatalf("添加有效资料 %s 失败: %v", name, err)
		}
	}
	tt.Advance(50 * time.Millisecond)
	// At 3 files: 4th rejected and "添加资料" button disabled.
	if err := m.AddAttachment("d.log", []byte("fourth")); err == nil {
		t.Fatal("超过 3 份资料应报错")
	}
	addBtn, ok := tt.AccessByRole(ui.RoleButton, "添加资料")
	if !ok || !addBtn.Disabled {
		t.Fatalf("达到 3 份上限后「添加资料」应禁用: ok=%v disabled=%v", ok, addBtn.Disabled)
	}
	// Remove one file -> button re-enabled.
	if err := tt.Click("移除 b.md"); err != nil {
		t.Fatalf("移除资料: %v", err)
	}
	tt.Advance(50 * time.Millisecond)
	if len(m.NewTaskInputs.Peek()) != 2 {
		t.Fatalf("移除后应剩 2 份，实际 %d", len(m.NewTaskInputs.Peek()))
	}
	if addBtn, ok := tt.AccessByRole(ui.RoleButton, "添加资料"); !ok || addBtn.Disabled {
		t.Fatal("移除后「添加资料」应恢复可用")
	}

	if tt.HasText("每份") || tt.HasText("16000") {
		t.Fatal("输入框不应常驻附件说明或字符计数")
	}
	long := "  # 任务\r\n" + strings.Repeat("测", 16001) + "\n"
	m.SetDraft(long)
	tt.Advance(50 * time.Millisecond)
	if btn, _ := tt.AccessByRole(ui.RoleButton, "发送"); btn.Disabled || !tt.HasText("发送为长文本.md") {
		t.Fatal("长文应能作为 Markdown 提交")
	}
	if err := tt.Click("发送"); err != nil || len(created) != 1 || created[0].Prompt != "" || created[0].Markdown != long || len(created[0].Inputs) != 2 {
		t.Fatal("长文需完整保留，并与普通资料一起提交")
	}
	created = nil

	// Valid prompt + submitting state disables submit.
	m.SetDraft("撰写 W3 发布说明")
	m.NewTaskSubmitting.Set(true)
	tt.Advance(50 * time.Millisecond)
	if btn, _ := tt.AccessByRole(ui.RoleButton, "发送"); !btn.Disabled {
		t.Fatal("提交中应禁用提交按钮")
	}

	// Ready to submit -> invokes OnCreateTask with full form payload.
	m.NewTaskSubmitting.Set(false)
	tt.Advance(50 * time.Millisecond)
	if err := tt.Click("发送"); err != nil {
		t.Fatalf("点击发送: %v", err)
	}
	if len(created) != 1 {
		t.Fatalf("应触发一次创建: %d", len(created))
	}
	got := created[0]
	// BUG-12 修正后：新对话默认不隐式发送旧 preset（留空走自然对话 promptless 路径）。
	if got.Prompt != "撰写 W3 发布说明" || got.Preset != "" || got.Title != "" || len(got.Inputs) != 2 {
		t.Fatalf("提交载荷不对: %+v", got)
	}
	if u := tt.Untracked(); len(u) > 0 {
		t.Fatalf("新任务面板存在未跟踪读取: %v", u)
	}
	_ = picked
}

func TestDeleteRenameApprovalAndExitConfirmDialogs(t *testing.T) {
	var (
		deletedID    string
		renamedID    string
		renamedTitle string
		approvals    []string
		exitConfirm  int
		exitCancel   int
	)
	m := demoModel(StateRunning)
	tt := openTester(t, m, Actions{
		OnDeleteSession: func(id string) { deletedID = id },
		OnRenameSession: func(id, title string) { renamedID, renamedTitle = id, title },
		OnApproval:      func(id string, d ApprovalDecision) { approvals = append(approvals, id+":"+decisionName(d)) },
		OnConfirmExit:   func() { exitConfirm++ },
		OnCancelExit:    func() { exitCancel++ },
	}, 1320, 860)
	defer tt.Close()

	// 1) Delete confirmation dialog: shows impact, Cancel doesn't delete, Confirm deletes.
	if err := tt.Click("删除"); err != nil {
		t.Fatalf("点击删除: %v", err)
	}
	tt.Advance(50 * time.Millisecond)
	if !tt.HasText("任务文件记录") || !tt.HasText("子代理运行记录") {
		t.Fatalf("删除确认未说明影响范围: %q", tt.Texts())
	}
	if err := tt.Click("取消"); err != nil {
		t.Fatalf("取消删除: %v", err)
	}
	tt.Advance(50 * time.Millisecond)
	if deletedID != "" {
		t.Fatalf("取消后不应删除: %q", deletedID)
	}

	if err := tt.Click("删除"); err != nil {
		t.Fatalf("再次点击删除: %v", err)
	}
	tt.Advance(50 * time.Millisecond)
	if err := tt.Click("删除会话"); err != nil {
		t.Fatalf("确认删除会话: %v", err)
	}
	tt.Advance(50 * time.Millisecond)
	if deletedID != "s1" {
		t.Fatalf("确认删除未回调: %q", deletedID)
	}

	// 2) Rename dialog: Escape closes and restores focus; saving emits OnRenameSession.
	if err := tt.Click("重命名"); err != nil {
		t.Fatalf("点击重命名: %v", err)
	}
	tt.Advance(50 * time.Millisecond)
	tt.Key(0, ui.KeyEscape)
	tt.Advance(50 * time.Millisecond)
	if m.RenameDialogOpen.Peek() {
		t.Fatal("按 Esc 应关闭重命名弹窗")
	}

	if err := tt.Click("重命名"); err != nil {
		t.Fatalf("重新打开重命名: %v", err)
	}
	tt.Advance(50 * time.Millisecond)
	m.RenameDraft.Set("改名后的发布清单")
	tt.Advance(50 * time.Millisecond)
	if err := tt.Click("保存标题"); err != nil {
		t.Fatalf("点击保存标题: %v", err)
	}
	if renamedID != "s1" || renamedTitle != "改名后的发布清单" {
		t.Fatalf("重命名回调不对: id=%q title=%q", renamedID, renamedTitle)
	}

	// 3) Approval permanent allow requires secondary confirmation.
	// PR8：按钮改名「永久允许…」（tt.Click 是整串匹配，不是子串），二次确认改成行内确认卡。
	if err := tt.Click("永久允许…"); err != nil {
		t.Fatalf("点击永久: %v", err)
	}
	tt.Advance(50 * time.Millisecond)
	if len(approvals) != 0 {
		t.Fatalf("点击永久时不应立即放行，必须二次确认: %v", approvals)
	}
	if !tt.HasText("确认永久允许") {
		t.Fatalf("未弹出永久允许二次确认: %q", tt.Texts())
	}
	if err := tt.Click("确认永久允许"); err != nil {
		t.Fatalf("点击确认永久允许: %v", err)
	}
	tt.Advance(50 * time.Millisecond)
	if len(approvals) != 1 || approvals[0] != "s1-a1:always" {
		t.Fatalf("永久允许回调不对: %v", approvals)
	}

	// 4) Exit confirmation dialog.
	m.ExitConfirmOpen.Set(true)
	tt.Advance(50 * time.Millisecond)
	if !tt.HasText("还有任务在运行或等待审批") {
		t.Fatalf("退出确认文案缺失: %q", tt.Texts())
	}
	if err := tt.Click("取消"); err != nil {
		t.Fatalf("退出确认点击取消: %v", err)
	}
	if exitCancel != 1 || exitConfirm != 0 {
		t.Fatalf("退出取消计数不对: cancel=%d confirm=%d", exitCancel, exitConfirm)
	}

	m.ExitConfirmOpen.Set(true)
	tt.Advance(50 * time.Millisecond)
	if err := tt.Click("停止并退出"); err != nil {
		t.Fatalf("退出确认点击停止并退出: %v", err)
	}
	if exitConfirm != 1 {
		t.Fatalf("退出确认计数不对: %d", exitConfirm)
	}

	if u := tt.Untracked(); len(u) > 0 {
		t.Fatalf("会话弹层存在未跟踪读取: %v", u)
	}
}

func TestNewConversationProjectBindingLifecycle(t *testing.T) {
	m := NewModel()
	m.SelectProject("first")
	if NewTaskProjectChoice(m) != "first" {
		t.Fatal("fresh form did not inherit")
	}
	m.NewTaskProjectID.Set("")
	m.SelectProject("second")
	if NewTaskProjectChoice(m) != "" {
		t.Fatal("explicit unbind changed")
	}
	m.ClearNewTaskForm()
	if NewTaskProjectChoice(m) != "second" {
		t.Fatal("fresh next form did not follow selected project")
	}
	m.NewTaskProjectID.Set("chosen")
	m.SelectProject("third")
	if NewTaskProjectChoice(m) != "chosen" {
		t.Fatal("explicit project changed")
	}
}
