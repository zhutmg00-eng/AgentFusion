package views

import (
	"slices"
	"strings"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"agentfusion/native/internal/components"
)

// ---------- 会话输入区 ----------

// ReadOnlyScope 是输入盒菜单提供的只读范围（01-natural-dialog.md §02「用户对权限有最终控制」）。
type ReadOnlyScope int

const (
	// ReadOnlyOff 可写（默认）。
	ReadOnlyOff ReadOnlyScope = iota
	// ReadOnlyTurn 本轮只读：随下一条消息生效，回合结束自动恢复。
	ReadOnlyTurn
	// ReadOnlySession 会话只读：本会话内持续，直到用户关闭。
	ReadOnlySession
)

// String 是范围的 wire 值（"" / "turn" / "session"），与服务端契约一致。
func (r ReadOnlyScope) String() string {
	switch r {
	case ReadOnlyTurn:
		return "turn"
	case ReadOnlySession:
		return "session"
	default:
		return ""
	}
}

// Label 是给用户看的文字。
func (r ReadOnlyScope) Label() string {
	switch r {
	case ReadOnlyTurn:
		return "本轮只读"
	case ReadOnlySession:
		return "会话只读"
	default:
		return "可写"
	}
}

// ReadOnlyScopeOf 把 wire 值还原成范围（未知值按可写处理）。
func ReadOnlyScopeOf(wire string) ReadOnlyScope {
	switch strings.TrimSpace(wire) {
	case "turn":
		return ReadOnlyTurn
	case "session":
		return ReadOnlySession
	default:
		return ReadOnlyOff
	}
}

// AllReadOnlyScopes 是下拉的取值顺序。
var AllReadOnlyScopes = []ReadOnlyScope{ReadOnlyOff, ReadOnlyTurn, ReadOnlySession}

// composerState 是输入区的界面状态（按 Model 隔离，工作台销毁时清理）：
// 仅保留新对话项目的「一次性沿用」标记；只读范围已移入 Model（按会话 ID 隔离，
// 避免 A 会话的选择泄漏到 B，且失败重试不丢选择）。
type composerState struct {
}

var composerStates = map[*Model]*composerState{}

func composerFor(m *Model) *composerState {
	if cs, ok := composerStates[m]; ok {
		return cs
	}
	cs := &composerState{}
	composerStates[m] = cs
	ui.OnCleanup(func() { forgetComposer(m, cs) })
	return cs
}

func forgetComposer(m *Model, cs *composerState) {
	if composerStates[m] == cs {
		delete(composerStates, m)
	}
}

// serverReadOnlyLabel 把服务端生效的 read_only wire 值映射成顶部状态文案。
func serverReadOnlyLabel(wire string) string {
	switch strings.TrimSpace(wire) {
	case "preset":
		return "预设只读"
	case "session":
		return "会话只读"
	case "turn":
		return "本轮只读"
	default:
		return ""
	}
}

// chatEnterToSubmit 给多行输入框装上与会话输入区同一套 Enter 语义：
// Enter 发送、Shift+Enter / Ctrl+Enter 交给默认行为（换行 / 提交），
// 输入法组合期间 Enter 不发送（MYGO_SCREENS §1；新对话页与会话页共用）。
func chatEnterToSubmit(ta *ui.TextAreaElement, submit func()) {
	ta.OnTextKey(func(k ui.TextKey) bool {
		if k.Key != ui.KeyEnter || k.Mods&ui.Shift != 0 || k.Mods&ui.Ctrl != 0 {
			return false
		}
		if ta != nil && ta.Composing() {
			return false
		}
		submit()
		return true
	})
}

// readOnlySelect 是输入盒菜单里的只读范围选择（文字下拉，无新配色）。
// 选项绑定到按会话隔离的 m.ReadOnly；既有会话切到「会话只读」或关闭「会话只读」时
// 立即通过 OnSetReadOnly 同步到服务端，顶部状态始终以服务端生效策略为准。
func readOnlySelect(m *Model, a Actions) ui.Element {
	sel := ui.NewSignal(m.ReadOnly.Peek())
	ui.Watch(func() string { return m.ReadOnly.Get() }, func(v, _ string) {
		if sel.Peek() != v {
			sel.Set(v)
		}
	})
	ui.Watch(func() string { return sel.Get() }, func(v, prev string) {
		if m.ReadOnly.Peek() == v {
			return
		}
		m.SetReadOnlyScope(v)
		if m.Selected.Peek() == "" || a.OnSetReadOnly == nil {
			return
		}
		curServer := strings.TrimSpace(field(m.Detail.Peek(), func(d *SessionDetail) string { return d.ReadOnly }))
		if v == ReadOnlySession.String() && curServer != "session" && curServer != "preset" {
			a.OnSetReadOnly(ReadOnlySession)
		} else if v == ReadOnlyOff.String() && (curServer == "session" || prev == ReadOnlySession.String()) {
			a.OnSetReadOnly(ReadOnlyOff)
		}
	})
	el := ui.SelectNamed(sel, func() []string {
		out := make([]string, 0, len(AllReadOnlyScopes))
		for _, r := range AllReadOnlyScopes {
			out = append(out, r.String())
		}
		return out
	}, func(wire string) string {
		if m.Selected.Get() != "" && field(m.Detail.Get(), func(d *SessionDetail) string { return d.ReadOnly }) == "preset" {
			return "预设只读"
		}
		return ReadOnlyScopeOf(wire).Label()
	}).Label("只读范围").Style(composerMenu, s.Shrink(0)).Tooltip("选择本轮或会话的读写权限")
	el.Disabled(func() bool {
		if m.Selected.Get() == "" {
			return false
		}
		d := m.Detail.Get()
		return d != nil && (d.Running() || strings.TrimSpace(d.ReadOnly) == "preset")
	})
	return el
}

// 权限、项目与紧凑强度共用原生 Select 的键盘操作和焦点行为。
var composerMenu = s.Of(s.MinWidth(0), s.Height(components.ControlHeight), s.PaddingX(components.SpaceS), s.Gap(components.SpaceS), s.Radius(components.RadiusControl), s.BorderWidth(0), s.Background(s.Transparent), s.TextColor(components.Text2Color), s.FontSize(components.FontSizeBody), s.Hover(s.Background(components.SubtleColor)))

func composerSurface(input **ui.TextAreaElement, content func()) {
	wrap := ui.Column().Style(components.RingSurface, s.MinWidth(0), s.Shrink(0)).Children(func() {
		ui.Column().Style(components.InputSurface, s.MinWidth(0), s.Shrink(0)).Children(content)
	})
	wrap.Style(components.InputFocusRing(*input))
}

func composerToolbar(m *Model, a Actions, first bool, enabled *ui.Memo[bool], submit, stop func()) {
	row := ui.Row().Style(components.HRow, s.MinWidth(0), s.Gap(components.SpaceXS), s.Padding(components.SpaceS, components.SpaceL, components.SpaceM, components.SpaceM), s.Shrink(0))
	size := row.Size()
	compact := ui.NewMemo(func() bool { w := size.Get().Width; return w > 0 && w < composerCompactWidth })
	running := ui.NewMemo(func() bool { return !first && m.Detail.Get().Running() })
	row.Children(func() {
		if first {
			components.IconButton("添加资料", components.IconAdd, func() {
				if a.OnPickAttachments != nil {
					a.OnPickAttachments()
				}
			}).Tooltip("添加参考资料（最多 3 份）").Disabled(func() bool { return len(m.NewTaskInputs.Get()) >= MaxAttachments || m.NewTaskSubmitting.Get() })
			newTaskProjectSelect(m)
		} else {
			name := func() string {
				if d := m.Detail.Get(); d != nil && d.ProjectName != "" {
					return d.ProjectName
				}
				return "未绑定项目"
			}
			ui.Text(name).Tooltip(name).Style(s.FontSize(components.FontSizeBody), s.TextColor(components.Text2Color), s.MarginLeft(components.SpaceS), s.SingleLine(true), s.MaxWidth(projectNameWidth), s.MinWidth(0), s.Shrink(1))
		}
		readOnlySelect(m, a)
		ui.Spacer()
		if !first {
			model := func() string { return field(m.Detail.Get(), func(d *SessionDetail) string { return d.Model }) }
			ui.Text(model).Tooltip(model).Style(components.MetaText, s.SingleLine(true), s.MinWidth(0), s.MaxWidth(projectNameWidth), s.MarginRight(components.SpaceS))
		}
		label := "本轮思考强度"
		if first {
			label = "思考强度"
		}
		ui.Show(compact, func() {
			val := ui.NewSignal(m.Effort.Peek().String())
			var opts []string
			for _, lv := range EffortLevels {
				opts = append(opts, lv.String())
			}
			ui.Watch(func() Effort { return m.Effort.Get() }, func(v, _ Effort) { val.Set(v.String()) })
			ui.Watch(func() string { return val.Get() }, func(v, _ string) {
				for _, lv := range EffortLevels {
					if lv.String() == v && lv != m.Effort.Peek() {
						m.Effort.Set(lv)
						if a.OnChangeEffort != nil {
							a.OnChangeEffort(lv)
						}
						break
					}
				}
			})
			ui.SelectNamed(val, opts, func(v string) string { return "强度 · " + v }).Label(label).Style(composerMenu, s.Shrink(0)).Tooltip(func() string { return m.Effort.Get().Hint() })
		}, func() {
			ui.Text("强度").Style(components.MetaText, s.NoWrap(true), s.Shrink(0))
			effortSegmented(m, a, label).Tooltip(func() string { return m.Effort.Get().Hint() })
		})
		if first {
			ui.Show(m.NewTaskSubmitting, func() { components.QuietStatus("正在发送…", components.ToneRunning) })
		}
		ui.ZStack().Style(s.Shrink(0), s.Width(components.SendButtonSize), s.Height(components.SendButtonSize), s.MarginLeft(components.SpaceS)).Children(func() {
			ui.Box().Style(ui.Animate(trCrossFade), s.Opacity(func() float32 {
				if running.Get() {
					return 0
				}
				return 1
			})).IgnoreInput(running).Children(func() {
				components.RoundButton("发送", components.IconArrowUp, true, submit).Tooltip("Enter 发送 · Shift+Enter 换行").Disabled(func() bool { return !enabled.Get() })
			})
			ui.Show(running, func() {
				components.RoundButton("停止本轮", components.IconStop, false, stop).Style(s.Background(components.WashColor), motionCrossFade)
			})
		})
	})
}

// sessionComposer 只上抛草稿，受理后由入口清空。
func sessionComposer(m *Model, a Actions) {
	running := ui.NewMemo(func() bool { return m.Detail.Get().Running() })
	draft := m.messageDraft()
	canSubmit := ui.NewMemo(func() bool {
		return !running.Get() && draft.Get().valid()
	})

	var ta *ui.TextAreaElement
	submit := func() {
		if !canSubmit.Peek() || (ta != nil && ta.Composing()) {
			return
		}
		d := draft.Peek()
		// 携带按会话隔离的只读范围上抛；不在此处清掉「本轮只读」，只有服务端
		// 真正受理成功后才由入口 ClearTurnReadOnly，避免失败重试丢掉只读选择。
		if a.OnSubmitScoped != nil {
			a.OnSubmitScoped(d.text, d.markdown, ReadOnlyScopeOf(m.ReadOnly.Peek()))
		} else if a.OnSubmit != nil {
			a.OnSubmit(d.text, d.markdown)
		}
	}
	stop := func() {
		if running.Peek() && a.OnStop != nil {
			a.OnStop()
		}
	}

	ui.Column().Style(s.Gap(components.SpaceXS+2), s.Shrink(0), s.MinWidth(0)).Children(func() {
		composerSurface(&ta, func() {
			ta = ui.TextArea(m.Draft).Lines(1, 6).Placeholder("继续这个话题…").OnPaste(m.pasteMarkdown).OnSubmit(submit)
			ta.Label("补充要求")
			chatEnterToSubmit(ta, submit)
			ta.Style(s.MinHeight(composerInputMinHeight), s.FontSize(components.FontSizeReading), s.LineHeight(components.LineHeightBody), s.MarginTop(components.SpaceM), s.MarginBottom(components.SpaceXS), s.Padding(0, components.SpaceXL), s.Background(s.Transparent), s.TextColor(components.TextColor), s.BorderWidth(0), s.Width(s.Fill))
			ui.Show(func() bool { return draft.Get().markdown != "" }, func() { ui.Column().Style(s.PaddingX(components.SpaceL)).Children(func() { markdownChip(m, draft) }) })
			composerToolbar(m, a, false, canSubmit, submit, stop)
		})
		composerStatusBar(m)
	})
}

// composerStatusBar 是输入盒下的灰色状态栏：运行提示和上下文占用。
// 每一段只在快照里有值时出现（上下文没有数据时不显示 0）。
func composerStatusBar(m *Model) {
	parts := ui.NewMemoFunc(func() []string {
		d := m.Detail.Get()
		if d == nil {
			return nil
		}
		var out []string
		if d.Running() {
			out = append(out, "运行中，可先写下一条")
		}
		if p := d.Usage.Percent(); p >= 0 {
			out = append(out, "上下文 "+itoa(p)+"%")
		}
		return out
	}, slices.Equal[[]string])
	ui.Show(func() bool { return len(parts.Get()) > 0 }, func() {
		ui.Text(func() string { return strings.Join(parts.Get(), " · ") }).
			Label("任务状态栏").Style(components.MetaText, s.SingleLine(true), s.MinWidth(0), s.PaddingX(components.SpaceL))
	})
}

// effortIndex 把档位换成 EffortLevels 里的下标（分段控件用下标作选中值）。
func effortIndex(e Effort) int {
	for i, lv := range EffortLevels {
		if lv == e {
			return i
		}
	}
	return 0
}

// effortSegmented 是思考强度文字分段（默认 / 低 / 中 / 高，无底色），会话输入区与新任务页共用。
//
// components.TextSegmented 以下标信号为选中值，这里用两条 Watch 把它与 m.Effort 双向同步：
// 用户点选才上抛 OnChangeEffort；模型侧换值（切换会话、入口回写）只同步下标，不重复上抛。
func effortSegmented(m *Model, a Actions, label string) ui.Element {
	idx := ui.NewSignal(effortIndex(m.Effort.Peek()))
	ui.Watch(func() Effort { return m.Effort.Get() }, func(v, _ Effort) {
		if i := effortIndex(v); idx.Peek() != i {
			idx.Set(i)
		}
	})
	ui.Watch(func() int { return idx.Get() }, func(i, _ int) {
		if i < 0 || i >= len(EffortLevels) {
			return
		}
		lv := EffortLevels[i]
		if m.Effort.Peek() == lv {
			return
		}
		m.Effort.Set(lv)
		if a.OnChangeEffort != nil {
			a.OnChangeEffort(lv)
		}
	})
	names := make([]string, len(EffortLevels))
	for i, lv := range EffortLevels {
		names[i] = lv.String()
	}
	return components.TextSegmented(idx, label, names...)
}

// sessionReadOnlyMarker 是顶部唯一权威的只读状态回显：完全反映服务端已生效策略
// （"preset" → 预设只读，"session" → 会话只读，"turn" → 本轮只读），不与未提交的本地草稿混淆。
func sessionReadOnlyMarker(m *Model) {
	ui.Show(func() bool {
		d := m.Detail.Get()
		return d != nil && serverReadOnlyLabel(d.ReadOnly) != ""
	}, func() {
		ui.Row().Style(components.HRow, s.Gap(components.QuietGap), components.MotionAppear).Children(func() {
			components.DynamicQuietStatus(
				func() string {
					return serverReadOnlyLabel(field(m.Detail.Get(), func(d *SessionDetail) string { return d.ReadOnly }))
				},
				func() components.Tone { return components.TonePending },
			)
		})
	})
}

// projectUnavailableBanner 是「项目目录不可用」的中性提示横幅（非阻塞）：告知路径，
// 不悄悄换目录；用户可以继续阅读与输入（服务端自行拒绝写入）。
func projectUnavailableBanner(m *Model) {
	unavailable := ui.NewMemo(func() string {
		d := m.Detail.Get()
		if d == nil {
			return ""
		}
		p := strings.TrimSpace(d.ProjectUnavailable)
		if p == "" || p == m.projectUnavailableDismissed.Get() {
			return ""
		}
		return p
	})
	ui.Dynamic(func() {
		p := unavailable.Get()
		if p == "" {
			return
		}
		banner("项目目录不可用："+p+"，请在设置里重新选择目录。",
			components.TonePending, "知道了", func() { m.DismissProjectUnavailable() })
	})
}
