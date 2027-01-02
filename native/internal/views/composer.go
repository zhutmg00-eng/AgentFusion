package views

import (
	"slices"
	"strings"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"agentfusion/native/internal/components"
)

// ---------- 会话输入区 ----------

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

// 项目与紧凑强度共用原生 Select 的键盘操作和焦点行为。
var composerMenu = s.Of(s.MinWidth(0), s.Height(components.ControlHeight), s.PaddingX(components.SpaceS), s.Gap(components.SpaceS), s.Radius(components.RadiusControl), s.BorderWidth(0), s.Background(s.Transparent), s.TextColor(components.Text2Color), s.FontSize(components.FontSizeBody),
	ui.Animate(components.TrInteractive), s.Hover(s.Background(components.SubtleColor)), s.Pressed(s.Background(components.SubtlePressedColor)))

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
			if a.OnPickImages != nil {
				components.IconButton("添加图片", components.IconAttach, func() {
					a.OnPickImages()
				}).Tooltip("添加 PNG/JPEG 图片（或 Ctrl+V / 拖入）").Disabled(func() bool { return len(m.DraftImages.Get()) >= MaxDraftImages || m.NewTaskSubmitting.Get() })
			}
			newTaskProjectSelect(m)
		} else {
			if a.OnPickImages != nil {
				components.IconButton("添加图片", components.IconAttach, func() {
					a.OnPickImages()
				}).Tooltip("添加 PNG/JPEG 图片（或 Ctrl+V / 拖入）").Disabled(func() bool { return running.Get() || len(m.DraftImages.Get()) >= MaxDraftImages })
			}
			// 项目名已在顶栏面包屑里，输入盒不再重复一份。
		}
		ui.Spacer()
		if !first {
			model := func() string { return field(m.Detail.Get(), func(d *SessionDetail) string { return d.Model }) }
			ui.Text(model).Tooltip(model).Style(components.MetaText, s.SingleLine(true), s.MinWidth(0), s.MaxWidth(projectNameWidth), s.MarginRight(components.SpaceS))
		}
		label := "本轮思考强度"
		if first {
			label = "思考强度"
		}
		// 新对话右侧参数组：模型（默认值，创建即生效）在强度左侧。
		if first {
			newTaskModelSelect(m, a)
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
			// 灯泡图标代替「强度」二字（提示给出档位说明）。
			components.Icon(components.IconBulb, components.IconMd, components.MetaColor)
			effortSegmented(m, a, label).Tooltip(func() string { return m.Effort.Get().Hint() })
		})
		if first {
			ui.Show(func() bool { return m.NewTaskSubmitting.Get() && m.AdmissionAttempt.Get() == "" }, func() { components.QuietStatus("正在发送…", components.ToneRunning) })
		}
		attempts := ui.NewMemoFunc(func() []string {
			id := m.AdmissionAttempt.Get()
			if id != "" && m.AdmissionTarget.Get() == m.Selected.Get() {
				return []string{id}
			}
			return nil
		}, slices.Equal[[]string])
		ui.For(attempts, func(id string) string { return id }, func(id string) {
			// Bind the button to the attempt that created it. A delayed click cannot stop a later turn.
			components.Button("取消本次提交", func() {
				if a.OnCancelAdmission != nil {
					a.OnCancelAdmission(id)
				}
			}).Tooltip("只取消本次提交，不影响其他回合")
		})
		if !first {
			ui.Show(running, func() {
				components.Button("插话", submit).Tooltip("Enter 插话 · 主代理在当前步骤结束后接收").Disabled(func() bool { return !enabled.Get() })
			})
		}
		ui.ZStack().Style(s.Shrink(0), s.Width(components.SendButtonSize), s.Height(components.SendButtonSize), s.MarginLeft(components.SpaceS)).Children(func() {
			ui.Box().Style(ui.Animate(trCrossFade), s.Opacity(func() float32 {
				if running.Get() {
					return 0
				}
				return 1
			})).IgnoreInput(running).Children(func() {
				components.RoundButton("发送", components.IconArrowUp, true, submit).Tooltip("Enter 发送 · Shift+Enter 换行").Disabled(func() bool { return running.Get() || !enabled.Get() })
			})
			ui.Show(running, func() {
				components.RoundButton("停止本轮", components.IconStop, false, stop).Disabled(func() bool { d := m.Detail.Get(); return d != nil && d.Stopping }).Style(s.Background(components.WashColor), motionCrossFade)
			})
		})
	})
}

// sessionComposer 只上抛草稿，受理后由入口清空。
func sessionComposer(m *Model, a Actions) {
	running := ui.NewMemo(func() bool { return m.Detail.Get().Running() })
	draft := m.messageDraft()
	canSubmit := ui.NewMemo(func() bool {
		d := draft.Get()
		hasMedia := !running.Get() && (len(m.DraftImages.Get()) > 0 || len(m.DraftRefs.Get()) > 0)
		return (d.valid() || hasMedia) && (!running.Get() || (!m.Detail.Get().Stopping && !parseCommands(d.text).hasMode()))
	})

	var ta *ui.TextAreaElement
	submit := func() {
		if !canSubmit.Peek() || (ta != nil && ta.Composing()) {
			return
		}
		d := draft.Peek()
		imgs := slices.Clone(m.DraftImages.Peek())
		refs := slices.Clone(m.DraftRefs.Peek())
		if !running.Peek() && len(imgs) > 0 {
			targetModel := m.TargetModelID(false)
			if m.ModelKnownTextOnly(targetModel) {
				m.VisionChoice.Set(&VisionChoiceState{
					TargetModel:  targetModel,
					VisionModels: m.VisionModels(),
					HasText:      d.valid() || len(refs) > 0,
					IsNewTask:    false,
					SubmitReq: MessageSubmit{
						Text:       d.text,
						Markdown:   d.markdown,
						Images:     imgs,
						References: refs,
					},
				})
				return
			}
		}
		if a.OnSubmitFull != nil && (len(imgs) > 0 || len(refs) > 0 || a.OnSubmit == nil) {
			a.OnSubmitFull(MessageSubmit{
				Text:       d.text,
				Markdown:   d.markdown,
				Images:     imgs,
				References: refs,
			})
			return
		}
		if a.OnSubmit != nil {
			a.OnSubmit(d.text, d.markdown)
		}
	}
	stop := func() {
		if running.Peek() && a.OnStop != nil {
			a.OnStop()
		}
	}

	ui.Column().Style(s.Gap(components.SpaceXSPlus), s.Shrink(0), s.MinWidth(0)).Children(func() {
		composerDropSurface(m, a, &ta, func() {
			ta = ui.TextArea(m.Draft).Lines(1, 6).Placeholder("继续追问 — @ 引用文件，/ 使用命令").
				OnPaste(func(text string) bool { return handleComposerPaste(m, a, text) }).OnSubmit(submit)
			ta.Label("补充要求")
			ta.Style(s.MinHeight(composerInputMinHeight), s.FontSize(components.FontSizeReading), s.LineHeight(components.LineHeightInput), s.MarginTop(components.SpaceM), s.MarginBottom(components.SpaceXS), s.Padding(0, components.SpaceXL), s.Background(s.Transparent), s.TextColor(components.TextColor), s.BorderWidth(0), s.Width(s.Fill))
			composerCommandAndMentionMenu(m, a, ta, false, submit, running.Get)
			draftMediaStrip(m, a, false)
			ui.Show(func() bool { return draft.Get().markdown != "" }, func() { ui.Column().Style(s.PaddingX(components.SpaceL)).Children(func() { markdownChip(m, draft) }) })
			composerToolbar(m, a, false, canSubmit, submit, stop)
		})
		composerStatusBar(m)
	})
}

// composerStatusBar 是输入盒下的灰色状态栏：只在停止中、或运行中输入了模式命令时出现。
func composerStatusBar(m *Model) {
	parts := ui.NewMemoFunc(func() []string {
		d := m.Detail.Get()
		if d == nil {
			return nil
		}
		var out []string
		// 只留会改变用户下一步的状态：「正在停止」与模式命令要等本轮结束。
		// 「Enter 插话」的说明在插话按钮的提示里；上下文占用移到左栏底部状态栏。
		if d.Stopping {
			out = append(out, "正在停止…")
		} else if d.Running() && parseCommands(m.Draft.Get()).hasMode() {
			out = append(out, "本轮结束后可发送模式命令")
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
// （"preset" → 预设只读，"session" → 会话只读，"turn" → 本轮只读）。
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

// composer 是底部输入区，实现见 composer.go（sessionComposer）。
func composer(m *Model, a Actions) {
	sessionComposer(m, a)
}
