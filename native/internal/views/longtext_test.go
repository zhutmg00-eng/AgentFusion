package views

import (
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
)

func TestLongTextBoundaryAndDraftIsolation(t *testing.T) {
	short := strings.Repeat("🌙", markdownThreshold)
	long := short + "文"
	m := NewModel()
	if m.pasteMarkdown(short) || prepareMessage(short, "").text != short || prepareMessage(long, "").markdown != long {
		t.Fatal("应按 Unicode 字符数判断阈值")
	}
	m.SelectSession("a")
	m.SetDraft("解释")
	m.pasteMarkdown(long)
	m.SelectSession("b")
	if m.Markdown.Peek() != "" {
		t.Fatal("长文本不应跨会话")
	}
	m.SetDraft("另一条")
	m.ClearSentDraft("a", "解释", long)
	if m.Draft.Peek() != "另一条" {
		t.Fatal("发送成功不能清除其他会话的草稿")
	}
	m.SelectSession("a")
	if m.Draft.Peek() != "" || m.Markdown.Peek() != "" {
		t.Fatal("已发送的长文本应清空")
	}
	m.pasteMarkdown(long)
	m.pasteMarkdown(long)
	m.ClearSentDraft("a", "", long)
	if m.Markdown.Peek() != long+"\n\n"+long {
		t.Fatal("连续粘贴或等待响应时新增的原文丢失")
	}
	if prepareMessage("", strings.Repeat("x", maxMarkdownBytes+1)).valid() {
		t.Fatal("不应发送超出分页读取上限的文件")
	}
}

func TestLongPasteNewTaskAndFollowUp(t *testing.T) {
	for _, newTask := range []bool{true, false} {
		m := demoModel(StateReady)
		label, mods := "补充要求", ui.Modifiers(0)
		if newTask {
			// 新对话页（自然对话化 §01）：AutoFocus 输入、Enter 发送，没有单独的「任务描述」框。
			label, mods = "新对话输入", ui.Modifiers(0)
			m.SelectSession("")
			for _, name := range []string{"a.txt", "b.md", "c.json"} {
				if err := m.AddAttachment(name, []byte("data")); err != nil {
					t.Fatal(err)
				}
			}
		}
		var sent []messageDraft
		record := func(text, md string) { sent = append(sent, messageDraft{text, md}) }
		tt := openTester(t, m, Actions{
			OnSubmit: record,
			OnCreateTask: func(req NewTaskSubmit) {
				if len(req.Inputs) != MaxAttachments {
					t.Fatal("普通附件丢失")
				}
				record(req.Prompt, req.Markdown)
			},
		}, 1320, 860)
		defer tt.Close()
		if err := tt.Focus(label); err != nil {
			t.Fatal(err)
		}
		long := "  # 标题\r\n" + strings.Repeat("中文🌙", 12000) + "\n"
		tt.SetClipboard(long)
		tt.Key(ui.Cmd, ui.KeyV)
		tt.Advance(300 * time.Millisecond)
		if m.Draft.Peek() != "" || m.Markdown.Peek() != long || !tt.HasText("长文本.md") {
			t.Fatalf("%s 长粘贴未完整转为附件", label)
		}
		tt.Key(mods, ui.KeyEnter)
		if len(sent) != 1 || sent[0] != (messageDraft{markdown: long}) {
			t.Fatalf("%s 仅长文本应可发送", label)
		}
		tt.Type("提取要点")
		tt.Key(mods, ui.KeyEnter)
		if len(sent) != 2 || sent[1] != (messageDraft{"提取要点", long}) {
			t.Fatalf("%s 附件及补充要求应一起发送", label)
		}
		if newTask {
			writeShot(t, tt, "newtask-markdown.png")
		}
		if err := tt.Click("移除粘贴的长文本"); err != nil {
			t.Fatal(err)
		}
		if m.Markdown.Peek() != "" || m.Draft.Peek() != "提取要点" {
			t.Fatal("移除附件不应删除输入框正文")
		}
	}
}
