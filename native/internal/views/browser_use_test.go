package views

import (
	"github.com/egoist/mygo/ui"
	"strings"
	"testing"
	"time"
)

func TestSlashMenuHiddenUntilRequested(t *testing.T) {
	m := demoModel(StateIdle)
	m.SelectSession("")
	rec := &recorder{}
	tt := openTester(t, m, rec.actions(), 1040, 700)
	defer tt.Close()
	for _, label := range []string{"Plan", "Goal", "浏览器", "/plan", "/goal"} {
		if _, ok := tt.AccessByRole(ui.RoleButton, label); ok {
			t.Fatalf("不应常驻 %s", label)
		}
	}
	if err := tt.Focus("新对话输入"); err != nil {
		t.Fatal(err)
	}
	tt.Type("/")
	tt.Advance(100 * time.Millisecond)
	if !tt.HasText("/plan") || !tt.HasText("/goal") {
		t.Fatalf("缺少命令 %v", tt.Texts())
	}
	tt.Key(0, ui.KeyDown)
	tt.Key(0, ui.KeyEnter)
	if got := m.Draft.Peek(); got != "/goal " || len(rec.creates) != 0 {
		t.Fatalf("键盘补全 %q", got)
	}
	tt.Type("/p")
	tt.Advance(100 * time.Millisecond)
	if err := tt.Click("/plan"); err != nil {
		t.Fatal(err)
	}
	tt.Advance(100 * time.Millisecond)
	if got := m.Draft.Peek(); got != "/goal /plan " {
		t.Fatalf("组合补全 %q", got)
	}
	tt.Key(0, ui.KeyEnter)
	if len(rec.creates) != 0 {
		t.Fatal("空命令不能发送")
	}
	tt.Type("验证新功能")
	tt.Key(0, ui.KeyEnter)
	if len(rec.creates) != 1 || rec.creates[0].Prompt != "验证新功能" || !rec.creates[0].PlanMode || !rec.creates[0].GoalMode {
		t.Fatalf("发送失败 %+v %q", rec.creates, m.Draft.Peek())
	}
	if u := tt.Untracked(); len(u) > 0 {
		t.Fatal(u)
	}
}

func TestSlashBoundariesAndLongText(t *testing.T) {
	for _, s := range []string{"/plan/file.md", "/goalkeeper", "分析 /goal", "https://example.com/plan", "/tmp/goal"} {
		if parseCommands(s).hasMode() || len(commandChoices(s)) != 0 {
			t.Fatal(s)
		}
	}
	body := strings.Repeat("数据", 2500)
	d := prepareMessage("/plan /goal "+body, "")
	if d.text != "/plan /goal" || d.markdown != body || !d.valid() {
		t.Fatalf("长文本命令丢失 %q", d.text)
	}
	m := demoModel(StateIdle)
	m.SetDraft("/goal ")
	m.pasteMarkdown("/plan " + body)
	if m.Markdown.Peek() != "/plan "+body || m.Draft.Peek() != "/goal " {
		t.Fatal("附件内容不应被当成命令")
	}
}

func TestSlashMenuFollowup(t *testing.T) {
	m := demoModel(StateIdle)
	var text string
	a := (&recorder{}).actions()
	a.OnSubmit = func(s, md string) { text = s }
	tt := openTester(t, m, a, 1320, 860)
	defer tt.Close()
	if err := tt.Focus("补充要求"); err != nil {
		t.Fatal(err)
	}
	tt.Type("/g")
	tt.Key(0, ui.KeyEscape)
	tt.Advance(100 * time.Millisecond)
	if tt.HasText("/goal") {
		t.Fatal("Escape 应关闭菜单")
	}
	tt.Type("o")
	tt.Key(0, ui.KeyTab)
	tt.Type("检查")
	tt.Key(0, ui.KeyEnter)
	if text != "/goal 检查" {
		t.Fatalf("追问内容 %q draft=%q", text, m.Draft.Peek())
	}
}
