package contextview

import (
	"agentfusion/native/internal/kernel/toolimages"
	"fmt"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf16"
)

var diagnostic = regexp.MustCompile("(?i)error|failed|failure|exception|exit code|assertion|artifact|spooled|失败|错误|异常|退出码|完整输出|已保存")

const previewMarker = "\n…[已省略部分输出]…\n"

func units(s string) []uint16 { return utf16.Encode([]rune(s)) }
func utf(s []uint16) string   { return string(utf16.Decode(s)) }

// PreviewEvidence is a display-only, read-only projection. Counts are UTF-16 code units.
func PreviewEvidence(text string, chars int) string {
	u := units(text)
	if len(u) <= chars {
		return text
	}
	if chars <= 0 {
		return ""
	}
	if chars <= unitsLen(previewMarker) {
		return utf(u[:chars-1]) + "…"
	}
	room := chars - unitsLen(previewMarker)
	edge := room / 3
	var ev []uint16
	for i := 0; i < len(u); {
		for i < len(u) && (u[i] == 13 || u[i] == 10) {
			i++
		}
		j := i
		for j < len(u) && u[j] != 13 && u[j] != 10 {
			j++
		}
		if i >= edge && i < len(u)-edge && diagnostic.MatchString(utf(u[i:j])) {
			ev = append(ev, u[i:i+min(j-i, edge-len(ev))]...)
			ev = append(ev, 10)
			if len(ev) >= edge {
				break
			}
		}
		i = j
	}
	head := (room - len(ev)) / 2
	return utf(u[:head]) + previewMarker + utf(ev) + utf(u[len(u)-(room-len(ev)-head):])
}
func copyObject(o Object) Object {
	c := make(Object, len(o))
	for k, v := range o {
		c[k] = v
	}
	return c
}
func limitTool(m Object, cap int) (Object, bool) {
	if v, ok := m[factsKey].(rowViews); ok {
		return applyView(m, v, cap)
	}
	content := m["content"]
	bl := array(content)
	if s, ok := content.(string); ok {
		bl = []any{Object{"type": "text", "text": s}}
	}
	if bl == nil {
		return m, false
	}
	var txt []string
	var rest []any
	for _, v := range bl {
		b := obj(v)
		if b["type"] == "text" {
			txt = append(txt, jsString(b["text"]))
		} else {
			rest = append(rest, v)
		}
	}
	s := strings.Join(txt, "\n")
	if unitsLen(s) <= cap || EstimateTokens(s) <= cap {
		return m, false
	}
	p := PreviewEvidence(s, cap*4)
	if EstimateTokens(p) > cap {
		p = PreviewEvidence(s, cap)
	}
	res := copyObject(m)
	res["content"] = append([]any{Object{"type": "text", "text": p}}, rest...)
	return res, true
}

// ProjectMessages never writes to the input slice/messages. Unchanged messages may be shared.
func ProjectMessages(msgs Messages, model Object, historyBudget int) Messages {
	view := msgs
	copied := false
	for _, m := range msgs {
		if toolimages.HasImage(m["content"]) {
			view = toolimages.InputMessages(Object{"messages": msgs}, model)
			copied = true
			break
		}
	}
	cap := max(32, historyBudget/4)
	for i, m := range view {
		if m["role"] != "tool" {
			continue
		}
		if v, ok := limitTool(m, cap); ok {
			if !copied {
				view = append(Messages(nil), view...)
				copied = true
			}
			view[i] = v
		}
	}
	return view
}
func PruneToolHistory(msgs Messages, targetSavings int, emergency bool) Messages {
	view := msgs
	copied := false
	last := -1
	for i, m := range msgs {
		if m["role"] == "assistant" {
			last = i
		}
	}
	cap := 256
	if emergency {
		cap = 64
	}
	for i, m := range msgs {
		if targetSavings <= 0 {
			break
		}
		if m["role"] != "tool" || !emergency && i > last {
			continue
		}
		v, ok := limitTool(m, cap)
		if !ok {
			continue
		}
		if !copied {
			view = append(Messages(nil), msgs...)
			copied = true
		}
		before := EstimateMessageTokens(m)
		v = foldNote(v, before)
		targetSavings -= before - EstimateMessageTokens(v)
		view[i] = v
	}
	return view
}
func jsTrim(s string) string {
	return strings.TrimFunc(s, func(r rune) bool {
		return r == '\uFEFF' || r == '\t' || r == '\v' || r == '\f' || r == '\r' || r == '\n' || r == '\u2028' || r == '\u2029' || unicode.In(r, unicode.Zs)
	})
}

type section struct{ name, text string }
type PromptBuilder struct {
	parts    []string
	sections []section
}

func NewPromptBuilder(parts []string) *PromptBuilder {
	p := &PromptBuilder{}
	p.SetParts(parts)
	return p
}
func (p *PromptBuilder) SetParts(parts []string) {
	p.parts = nil
	for _, s := range parts {
		p.Add(s)
	}
}
func (p *PromptBuilder) Add(text string) {
	if jsTrim(text) != "" {
		p.parts = append(p.parts, text)
	}
}
func (p *PromptBuilder) SetSection(name, text string) {
	if name == "" {
		return
	}
	for i, s := range p.sections {
		if s.name == name {
			if jsTrim(text) == "" {
				p.sections = append(p.sections[:i], p.sections[i+1:]...)
			} else {
				p.sections[i].text = text
			}
			return
		}
	}
	if jsTrim(text) != "" {
		p.sections = append(p.sections, section{name, text})
	}
}
func (p *PromptBuilder) Render() string {
	v := append([]string(nil), p.parts...)
	for _, s := range p.sections {
		v = append(v, s.text)
	}
	return jsTrim(strings.Join(v, "\n\n"))
}
func (p *PromptBuilder) Clone() *PromptBuilder {
	return &PromptBuilder{parts: append([]string(nil), p.parts...), sections: append([]section(nil), p.sections...)}
}

// foldNote marks a folded tool output so the model knows the full text was
// seen earlier and is not lost by accident. Without it a model that finds a
// stub where it read a whole file tends to re-read everything, which pushes
// other reads out in turn (re-read loop).
func foldNote(m Object, was int) Object {
	if _, ok := m[factsKey].(rowViews); ok {
		return m
	}
	bl := array(m["content"])
	if len(bl) == 0 || obj(bl[0])["type"] != "text" {
		return m
	}
	note := fmt.Sprintf("[较早的工具输出已折叠以节省上下文（原文约 %d tokens，你之前已完整看过）。先依据你已经写下的结论继续；确实需要核对细节时，只按 offset/limit 重读需要的小段，不要整份重读。]", was)
	first := copyObject(obj(bl[0]))
	first["text"] = note + "\n" + jsString(first["text"])
	out := copyObject(m)
	out["content"] = append([]any{first}, bl[1:]...)
	return out
}
