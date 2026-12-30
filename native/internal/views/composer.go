package views

import (
	"slices"
	"strings"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"agentfusion/native/internal/components"
)

// ---------- 会话输入区 ----------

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

	var ta *ui.TextAreaElement
	submit := func() {
		if !canSubmit.Peek() || (ta != nil && ta.Composing()) {
			return
		}
		if a.OnSubmit != nil {
			d := draft.Peek()
			a.OnSubmit(d.text, d.markdown)
		}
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
			ui.Row().Style(components.HRow, s.Gap(components.SpaceXS), s.MinWidth(0)).Children(func() {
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
