package views

import (
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"agentfusion/native/internal/components"
)

type modeCommands struct {
	plan, goal, swarm bool
	body              string
}

func (c modeCommands) hasMode() bool { return c.plan || c.goal || c.swarm }

func (c modeCommands) prefix() string {
	var prefix string
	if c.plan {
		prefix = "/plan "
	}
	if c.goal {
		prefix += "/goal "
	}
	if c.swarm {
		prefix += "/swarm "
	}
	return prefix
}

// Keep paths and embedded commands literal. The server uses the same token
// boundaries for follow-ups and for clients that submit the raw prefix.
func parseCommands(raw string) modeCommands {
	c := modeCommands{body: strings.TrimSpace(raw)}
	for strings.HasPrefix(c.body, "/") {
		i := strings.IndexFunc(c.body, unicode.IsSpace)
		if i < 0 {
			i = len(c.body)
		}
		switch strings.ToLower(c.body[:i]) {
		case "/plan":
			c.plan = true
		case "/goal":
			c.goal = true
		case "/swarm":
			c.swarm = true
		default:
			return c
		}
		c.body = strings.TrimLeftFunc(c.body[i:], unicode.IsSpace)
	}
	return c
}

type commandChoice struct {
	name, hint string
	icon       components.IconName
}

func commandChoices(raw string) []commandChoice {
	start := strings.LastIndexByte(raw, '/')
	if start < 0 {
		return nil
	}
	before, partial := raw[:start], strings.ToLower(raw[start:])
	if start > 0 {
		last, _ := utf8.DecodeLastRuneInString(before)
		if !unicode.IsSpace(last) {
			return nil
		}
	}
	done := parseCommands(before)
	if done.body != "" {
		return nil
	}
	var choices []commandChoice
	if !done.plan && strings.HasPrefix("/plan", partial) {
		choices = append(choices, commandChoice{"/plan", "先制定计划，批准后再执行", components.IconReview})
	}
	if !done.goal && strings.HasPrefix("/goal", partial) {
		choices = append(choices, commandChoice{"/goal", "按目标推进，逐项验证结果", components.IconCheckC})
	}
	if !done.swarm && !done.plan && strings.HasPrefix("/swarm", partial) {
		choices = append(choices, commandChoice{"/swarm", "多名代理分工协作，看板上实时可见", components.IconPeople})
	}
	return choices
}

// Completion edits the draft, so removing a prefix also removes its effect.
// Do not switch modes through a steering message during an active turn.
func commandMenu(m *Model, ta *ui.TextAreaElement, submit func(), running func() bool) {
	index := ui.NewSignal(0)
	dismissed := ui.NewSignal(false)
	ui.Watch(func() string { return m.Draft.Get() }, func(_, _ string) { index.Set(0); dismissed.Set(false) })
	choices := ui.NewMemoFunc(func() []commandChoice {
		if dismissed.Get() || (running != nil && running()) {
			return nil
		}
		return commandChoices(m.Draft.Get())
	}, slices.Equal[[]commandChoice])
	choose := func(option commandChoice) {
		if ta.Composing() || !slices.Contains(choices.Peek(), option) {
			return
		}
		raw := m.Draft.Peek()
		start := strings.LastIndexByte(raw, '/')
		if start < 0 {
			return
		}
		ta.ReplaceText(utf8.RuneCountInString(raw[:start]), utf8.RuneCountInString(raw), option.name+" ")
		ta.Focus()
	}
	ta.OnTextKey(func(k ui.TextKey) bool {
		if ta.Composing() {
			return false
		}
		if list := choices.Peek(); len(list) > 0 && k.Mods == 0 {
			i := index.Peek() % len(list)
			switch k.Key {
			case ui.KeyEscape:
				dismissed.Set(true)
			case ui.KeyDown:
				index.Set((i + 1) % len(list))
			case ui.KeyUp:
				index.Set((i + len(list) - 1) % len(list))
			case ui.KeyEnter, ui.KeyTab:
				choose(list[i])
			default:
				return false
			}
			return true
		}
		if k.Key != ui.KeyEnter || k.Mods&(ui.Shift|ui.Ctrl) != 0 {
			return false
		}
		submit()
		return true
	})
	ui.Show(func() bool { return len(choices.Get()) > 0 }, func() {
		ui.Column().Label("斜杠命令").Style(s.PaddingX(components.SpaceM), s.Gap(components.SpaceXS)).Children(func() {
			ui.For(choices, func(o commandChoice) string { return o.name }, func(o commandChoice) {
				selected := func() bool { items := choices.Get(); return len(items) > 0 && items[index.Get()%len(items)] == o }
				ui.Button("").Label(o.name).Selected(selected).OnClick(func() { choose(o) }).
					Style(composerMenu, components.HRow, s.Width(s.Fill), s.When(selected, s.Background(components.SubtleColor))).Children(func() {
					components.Icon(o.icon, components.IconMd, components.Text2Color)
					ui.Text(o.name).Style(components.BodyMediumText)
					ui.Text(o.hint).Style(components.BodySecondaryText, s.SingleLine(true), s.Shrink(1), s.MinWidth(0))
					ui.Spacer()
					ui.Show(selected, func() { ui.Text("Enter").Style(components.MetaText) })
				})
			})
		})
	})
}
