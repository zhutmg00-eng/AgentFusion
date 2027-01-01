package views

import (
	"strings"
	"unicode/utf8"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"agentfusion/native/internal/components"
)

const (
	markdownThreshold = 4000      // Unicode characters, including line breaks
	maxMarkdownBytes  = 2_000_000 // task_file_read 的分页读取上限
)

func isLongText(text string) bool {
	return len(text) > markdownThreshold && utf8.RuneCountInString(text) > markdownThreshold
}

func joinMarkdown(first, next string) string {
	if first == "" {
		return next
	}
	return first + "\n\n" + next
}

// 拦截长粘贴，保留已经写好的要求，避免把大段原文排版进文本框。
func (m *Model) pasteMarkdown(text string) bool {
	if !isLongText(text) || strings.TrimSpace(text) == "" {
		return false
	}
	if strings.TrimSpace(m.Draft.Peek()) == "" {
		if cmd := parseCommands(text); cmd.hasMode() {
			m.Draft.Set(cmd.prefix())
			text = cmd.body
		}
	}
	m.Markdown.Set(joinMarkdown(m.Markdown.Peek(), text))
	return true
}

type messageDraft struct {
	text, markdown string
}

func (d messageDraft) valid() bool {
	return (parseCommands(d.text).body != "" || d.markdown != "") && len(d.markdown) <= maxMarkdownBytes
}

// 分次输入越过阈值时保持文字可编辑，发送时与粘贴的长文一起交给服务端。
func (m *Model) messageDraft() *ui.Memo[messageDraft] {
	return ui.NewMemo(func() messageDraft {
		return prepareMessage(m.Draft.Get(), m.Markdown.Get())
	})
}

func prepareMessage(raw, md string) messageDraft {
	text := strings.TrimSpace(raw)
	if text != "" && isLongText(raw) {
		if cmd := parseCommands(raw); cmd.hasMode() {
			return messageDraft{text: strings.TrimSpace(cmd.prefix()), markdown: joinMarkdown(md, cmd.body)}
		}
		return messageDraft{markdown: joinMarkdown(md, raw)}
	}
	return messageDraft{text: text, markdown: md}
}

// ClearSentDraft 不清除等待响应时新写的文本或其他会话的草稿。
func (m *Model) ClearSentDraft(id, text, markdown string) {
	sent := messageDraft{text: text, markdown: markdown}
	if m.Selected.Peek() == id {
		if prepareMessage(m.Draft.Peek(), m.Markdown.Peek()) == sent {
			m.ClearDraft()
		}
		return
	}
	key := draftKey(id)
	if prepareMessage(m.Drafts.Get(key), m.markdownDrafts.Get(key)) == sent {
		m.Drafts.Clear(key)
		m.markdownDrafts.Clear(key)
		delete(m.draftImages, key)
		delete(m.draftRefs, key)
	}
}

func markdownChip(m *Model, draft *ui.Memo[messageDraft]) {
	ui.Show(func() bool { return draft.Get().markdown != "" }, func() {
		ui.Row().Style(components.HRow, s.Height(chipHeight), s.AlignSelf(s.Start),
			s.Padding(0, components.PadRowY, 0, components.PadRowX), s.Gap(components.SpaceS),
			s.Radius(components.RadiusControl), s.Background(components.LayerColor),
			s.BorderWidth(1), s.BorderColor(components.StrokeColor), components.MotionAppear,
		).Children(func() {
			components.Icon(components.FileIcon("长文本.md"), components.IconMd, components.Text2Color)
			components.BodyText(func() string {
				if draft.Get().markdown != m.Markdown.Get() {
					return "发送为长文本.md"
				}
				return "长文本.md"
			})
			components.Numeric(func() string { return attachmentSizeLabel(len(draft.Get().markdown)) })
			ui.Show(func() bool { return m.Markdown.Get() != "" }, func() {
				components.IconButton("移除粘贴的长文本", components.IconDismiss, func() {
					m.Markdown.Set("")
				}).Tooltip("移除粘贴的长文本").Style(s.Width(chipIconBox), s.Height(chipIconBox))
			})
		})
		ui.Show(func() bool { return len(draft.Get().markdown) > maxMarkdownBytes }, func() {
			ui.Text("长文本超过 2 MB，请分次发送。").Style(components.CaptionText, s.TextColor(components.FailedTextColor))
		})
	})
}
