package views

import (
	"strings"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"agentfusion/native/internal/components"
)

// ---------- 会话输入区 ----------

// sessionComposer 是会话底部的输入卡（MYGO_SCREENS §1）：
//
//   - 圆润卡片（RadiusOverlay），聚焦时描边换成强调色并外扩一圈柔和光环（components.TrFocusHalo，180 ms）；
//   - Enter 发送、Shift+Enter 换行、Ctrl+Enter 也发送；输入法组合期间 Enter 不发送（ta.Composing）；
//   - 运行中「发送」原位交叉淡化为「停止本轮」：发送按钮仍在树里（禁用、读屏可读到不可用），
//     停止按钮叠在同一位置淡入；运行结束反向淡化。减少动效时只剩淡入淡出（MyGo 自动处理）；
//   - 本轮思考强度用分段控件（选中底块滑动），悬停给出档位说明；
//   - 视图不自己清空草稿：提交只上抛，等服务端受理后由调用方 ClearDraft。
func sessionComposer(m *Model, a Actions) {
	running := ui.NewMemo(func() bool { return m.Detail.Get().Running() })
	canSubmit := ui.NewMemo(func() bool {
		return !running.Get() && strings.TrimSpace(m.Draft.Get()) != ""
	})

	submit := func() {
		if running.Peek() {
			return
		}
		text := strings.TrimSpace(m.Draft.Peek())
		if text == "" {
			return
		}
		if a.OnSubmit != nil {
			a.OnSubmit(text)
		}
	}
	stop := func() {
		if running.Peek() && a.OnStop != nil {
			a.OnStop()
		}
	}

	ui.Column().Style(
		components.CardSurface, s.Radius(components.RadiusOverlay),
		s.Padding(components.SpaceS, components.SpaceM, components.SpaceS, components.SpaceL),
		s.Gap(components.SpaceXS), s.Shrink(0), s.MinWidth(0),
		ui.Animate(components.TrFocusHalo),
		s.FocusWithin(components.FocusHalo),
	).Children(func() {
		var ta *ui.TextAreaElement
		ta = ui.TextArea(m.Draft).Lines(1, 6).Placeholder("补充要求，Enter 发送…").OnSubmit(submit)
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
			s.MinHeight(composerInputMinHeight), s.FontSize(components.FontSizeBody), s.LineHeight(components.LineHeightBody),
			s.Padding(components.SpaceXS+components.GapTight, 0),
			s.Background(s.Transparent), s.TextColor(components.TextColor),
			s.BorderWidth(0), s.Width(s.Fill),
		)

		ui.Row().Style(components.HRow, s.MinWidth(0)).Children(func() {
			components.Icon(components.IconBrain, components.IconMd, components.Text3Color)
			effortSegmented(m, a, "本轮思考强度").Tooltip(func() string { return m.Effort.Get().Hint() })
			ui.Spacer()

			// 右侧提示：随运行状态交叉淡化（同一位置，靠右对齐）。
			ui.ZStack().Style(s.Align(s.End), s.Justify(s.Center), s.MinWidth(0)).Children(func() {
				ui.Show(running, func() {
					ui.Row().Style(components.HRow, s.Gap(components.SpaceXS), motionCrossFade).Children(func() {
						components.Glyph(components.ToneRunning, components.GlyphSm)
						ui.Text("运行中，可先写下一条").Style(s.FontSize(components.FontSizeCaption), s.TextColor(components.AccentTextColor), s.NoWrap(true))
					})
				}, func() {
					ui.Text("Enter 发送 · Shift+Enter 换行").Style(s.FontSize(components.FontSizeCaption), s.TextColor(components.Text3Color), s.NoWrap(true), motionCrossFade)
				})
			})

			// 发送 / 停止本轮：同位交叉淡化。
			ui.ZStack().Style(s.Align(s.End), s.Justify(s.Center), s.Shrink(0)).Children(func() {
				ui.Box().Style(
					ui.Animate(trCrossFade),
					s.Opacity(func() float32 {
						if running.Get() {
							return 0
						}
						return 1
					}),
				).IgnoreInput(running).Children(func() {
					send := components.ButtonOf(components.ButtonAccent, "发送", components.IconSend, submit)
					send.Disabled(func() bool { return !canSubmit.Get() })
				})
				ui.Show(running, func() {
					ui.Box().Style(motionCrossFade).Children(func() {
						components.ButtonOf(components.ButtonStandard, "停止本轮", components.IconStop, stop)
					})
				})
			})
		})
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

// effortSegmented 是思考强度分段控件（默认 / 低 / 中 / 高），会话输入区与新任务页共用。
//
// components.Segmented 以下标信号为选中值，这里用两条 Watch 把它与 m.Effort 双向同步：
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
	return components.Segmented(idx, label, names...)
}
