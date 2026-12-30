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
// 只读范围（本轮 / 会话）与新对话项目的「一次性沿用」标记。
// 真正的权限执行在服务端（src/hooks.js 工具闸门）；这里只负责选择、显示与随消息上抛。
type composerState struct {
	// readOnly 存 wire 值（"" / "turn" / "session"），下拉直接绑定。
	readOnly *ui.Signal[string]
	// newTaskProjectSynced：新对话是否已经做过「沿用当前项目」的一次性初始化。
	newTaskProjectSynced *ui.Signal[bool]
}

var composerStates = map[*Model]*composerState{}

func composerFor(m *Model) *composerState {
	if cs, ok := composerStates[m]; ok {
		return cs
	}
	cs := &composerState{
		readOnly:             ui.NewSignal(""),
		newTaskProjectSynced: ui.NewSignal(false),
	}
	composerStates[m] = cs
	ui.OnCleanup(func() { forgetComposer(m, cs) })
	return cs
}

func forgetComposer(m *Model, cs *composerState) {
	if composerStates[m] == cs {
		delete(composerStates, m)
	}
}

// readOnlyWire 是当前只读范围的 wire 值（"" / "turn" / "session"）。
func (cs *composerState) readOnlyWire() string { return cs.readOnly.Peek() }

// readOnlyActive 报告是否启用了任一只读范围（顶部标记据此显示）。
func (cs *composerState) readOnlyActive() bool { return cs.readOnly.Peek() != "" }

// afterSubmit 在一次成功提交后收敛界面状态：「本轮只读」只活一条消息。
func (cs *composerState) afterSubmit() {
	if cs.readOnly.Peek() == ReadOnlyTurn.String() {
		cs.readOnly.Set("")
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
// 选项就是 wire 值，可访问名「只读范围」；真正的强制在服务端三处闸门。
func readOnlySelect(m *Model) ui.Element {
	cs := composerFor(m)
	return ui.SelectNamed(cs.readOnly, func() []string {
		out := make([]string, 0, len(AllReadOnlyScopes))
		for _, r := range AllReadOnlyScopes {
			out = append(out, r.String())
		}
		return out
	}, func(wire string) string {
		return ReadOnlyScopeOf(wire).Label()
	}).Label("只读范围").Style(s.Width(formFieldMinWidth))
}

// readOnlyMarker 是顶部可见的只读标记：灰点 + 文字（本轮只读 / 会话只读）。
// 没有新配色：状态点用中性灰，文字常在（01-natural-dialog.md「启用后显示可见标记」）。
func readOnlyMarker(m *Model) {
	cs := composerFor(m)
	ui.Show(func() bool { return cs.readOnlyActive() }, func() {
		ui.Row().Style(components.HRow, s.Gap(components.QuietGap), components.MotionAppear).Children(func() {
			components.DynamicQuietStatus(
				func() string { return ReadOnlyScopeOf(cs.readOnly.Get()).Label() },
				func() components.Tone { return components.TonePending },
			)
		})
	})
}

// sessionComposer 是会话底部的输入盒（MYGO_SCREENS §1；ui-restraint 克制版）：
//
//   - 一个大圆角盒（RadiusInput 16、1 DIP 控件线、无阴影），聚焦只把描边加深一档；
//   - Enter 发送、Shift+Enter 换行、Ctrl+Enter 也发送；输入法组合期间 Enter 不发送（ta.Composing）；
//   - 底行左侧「强度 默认 低 中 高」无底色文字分段，右侧灰色提示 + 32 DIP 圆形发送按钮；
//     运行中发送按钮原位交叉淡化为「停止本轮」文字按钮：发送按钮仍在树里（禁用、读屏可读到不可用）；
//   - 盒下一条灰色状态栏：项目 · 模型 · 上下文占用，只显示快照里真有的字段，不伪造；
//   - 视图不自己清空草稿：提交只上抛，等服务端受理后由调用方 ClearDraft。
func sessionComposer(m *Model, a Actions) {
	running := ui.NewMemo(func() bool { return m.Detail.Get().Running() })
	draft := m.messageDraft()
	canSubmit := ui.NewMemo(func() bool {
		return !running.Get() && draft.Get().valid()
	})
	cs := composerFor(m)

	var ta *ui.TextAreaElement
	submit := func() {
		if !canSubmit.Peek() || (ta != nil && ta.Composing()) {
			return
		}
		d := draft.Peek()
		// 携带只读范围上抛（接线方未提供 OnSubmitScoped 时退回 OnSubmit，
		// 范围信息由集成阶段接入，见 Lane C 报告的集成 TODO）。
		if a.OnSubmitScoped != nil {
			a.OnSubmitScoped(d.text, d.markdown, ReadOnlyScopeOf(cs.readOnly.Get()))
		} else if a.OnSubmit != nil {
			a.OnSubmit(d.text, d.markdown)
		}
		// 「本轮只读」只随这一条消息；「会话只读」保持到用户关闭。
		cs.afterSubmit()
	}
	stop := func() {
		if running.Peek() && a.OnStop != nil {
			a.OnStop()
		}
	}

	ui.Column().Style(s.Gap(components.SpaceXS+2), s.Shrink(0), s.MinWidth(0)).Children(func() {
		ui.Column().Style(
			components.InputSurface,
			s.Padding(components.SpaceS+2, components.SpaceS+2, components.SpaceS, components.SpaceL),
			s.Gap(components.SpaceXS), s.Shrink(0), s.MinWidth(0),
		).Children(func() {
			ta = ui.TextArea(m.Draft).Lines(1, 6).Placeholder("补充要求，Enter 发送…").OnPaste(m.pasteMarkdown).OnSubmit(submit)
			ta.Label("补充要求")
			ta.OnTextKey(func(k ui.TextKey) bool {
				// 会话里 Enter 发送、Shift+Enter 换行；组合输入期间不发送（MYGO_SCREENS §1）。
				if k.Key != ui.KeyEnter || k.Mods&ui.Shift != 0 || k.Mods&ui.Ctrl != 0 {
					return false
				}
				if ta != nil && ta.Composing() {
					return false
				}
				submit()
				return true
			})
			ta.Style(
				s.MinHeight(composerInputMinHeight), s.FontSize(components.FontSizeReading), s.LineHeight(components.LineHeightBody),
				s.Padding(components.SpaceXS+components.GapTight, components.SpaceS-2, components.SpaceXS+components.GapTight, 0),
				s.Background(s.Transparent), s.TextColor(components.TextColor),
				s.BorderWidth(0), s.Width(s.Fill),
			)

			markdownChip(m, draft)
			ui.Row().Style(components.HRow, s.Gap(components.SpaceXS), s.MinWidth(0), s.Wrap(true)).Children(func() {
				readOnlySelect(m)
				ui.Text("强度").Style(components.MetaText, s.NoWrap(true), s.MarginRight(components.SpaceXS))
				effortSegmented(m, a, "本轮思考强度").Tooltip(func() string { return m.Effort.Get().Hint() })
				ui.Spacer()

				// 右侧提示：随运行状态交叉淡化（同一位置，靠右对齐）。
				ui.ZStack().Style(s.Align(s.End), s.Justify(s.Center), s.MinWidth(0)).Children(func() {
					ui.Show(running, func() {
						ui.Row().Style(components.HRow, s.Gap(components.QuietGap), motionCrossFade).Children(func() {
							components.StatusDot(components.ToneRunning, components.DotSize)
							ui.Text("运行中，可先写下一条").Style(components.MetaText, s.NoWrap(true))
						})
					}, func() {
						ui.Text("Enter 发送 · Shift+Enter 换行").Style(components.MetaText, s.NoWrap(true), motionCrossFade)
					})
				})

				// 发送 / 停止本轮：同位交叉淡化。
				ui.ZStack().Style(s.Align(s.End), s.Justify(s.Center), s.Shrink(0), s.MarginLeft(components.SpaceXS)).Children(func() {
					ui.Box().Style(
						ui.Animate(trCrossFade),
						s.Opacity(func() float32 {
							if running.Get() {
								return 0
							}
							return 1
						}),
					).IgnoreInput(running).Children(func() {
						send := components.RoundButton("发送", components.IconSend, true, submit)
						send.Disabled(func() bool { return !canSubmit.Get() })
					})
					ui.Show(running, func() {
						ui.Box().Style(motionCrossFade).Children(func() {
							components.ButtonOf(components.ButtonSubtle, "停止本轮", components.IconStop, stop)
						})
					})
				})
			})
		})
		composerStatusBar(m)
	})
}

// composerStatusBar 是输入盒下的灰色状态栏：项目 · 模型 · 上下文占用。
// 每一段只在快照里有值时出现（上下文没有数据时不显示 0）。
func composerStatusBar(m *Model) {
	parts := ui.NewMemoFunc(func() []string {
		d := m.Detail.Get()
		if d == nil {
			return nil
		}
		var out []string
		if d.ProjectName != "" {
			out = append(out, d.ProjectName)
		}
		if d.Model != "" {
			out = append(out, d.Model)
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

// sessionReadOnlyMarker 是服务端只读范围的回显（01-natural-dialog.md §02「项目范围始终看得见」）：
// 打开既有只读会话时，顶部沿用 composer 的 readOnlyMarker 样式显示「会话只读 / 本轮只读」；
// ReadOnly 为空或 "false" 时不显示。与用户在输入盒选的范围互不覆盖。
func sessionReadOnlyMarker(m *Model) {
	ui.Show(func() bool {
		d := m.Detail.Get()
		return d != nil && ReadOnlyScopeOf(d.ReadOnly) != ReadOnlyOff
	}, func() {
		ui.Row().Style(components.HRow, s.Gap(components.QuietGap), components.MotionAppear).Children(func() {
			components.DynamicQuietStatus(
				func() string { return ReadOnlyScopeOf(field(m.Detail.Get(), func(d *SessionDetail) string { return d.ReadOnly })).Label() },
				func() components.Tone { return components.TonePending },
			)
		})
	})
}

// projectUnavailableBanner 是「项目目录不可用」的中性提示横幅（非阻塞）：告知路径，
// 不悄悄换目录；用户可以继续阅读与输入（服务端自行拒绝写入）。
func projectUnavailableBanner(m *Model) {
	ui.Show(func() bool {
		d := m.Detail.Get()
		return d != nil && strings.TrimSpace(d.ProjectUnavailable) != "" && strings.TrimSpace(d.ProjectUnavailable) != m.projectUnavailableDismissed.Get()
	}, func() {
		banner("项目目录不可用："+strings.TrimSpace(field(m.Detail.Get(), func(d *SessionDetail) string { return d.ProjectUnavailable }))+"，请在设置里重新选择目录。",
			components.TonePending, "知道了", func() { m.DismissProjectUnavailable() })
	})
}
