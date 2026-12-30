package views

import (
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"agentfusion/native/internal/components"
)

const (
	// MaxPromptChars matches POST /api/sessions validation (1–16000 characters).
	MaxPromptChars = 16000
	// MaxTitleChars matches server title truncation.
	MaxTitleChars = 80
	// MaxAttachments matches POST /api/sessions limit (at most 3 files).
	MaxAttachments = 3
	// MaxAttachmentBytes matches POST /api/sessions limit (100 KiB per file).
	MaxAttachmentBytes = 100 * 1024
	// MaxAttachmentNameChars matches server file name length check.
	MaxAttachmentNameChars = 180
)

var (
	errTooManyAttachments = errors.New("最多只能添加 3 份参考资料")
)

// AllowedAttachmentExts matches POST /api/sessions extension validation.
var AllowedAttachmentExts = []string{".txt", ".md", ".csv", ".json", ".yaml", ".yml", ".log"}

// PresetOption describes one task preset from GET /api/presets.
type PresetOption struct {
	Key            string
	Label          string
	Tagline        string
	Description    string
	ReadOnly       bool
	AllowSubagents bool
	IsDefault      bool
}

// Attachment is one validated UTF-8 text material attached to a new task.
type Attachment struct {
	Name    string
	Content string
	Size    int
}

// NewTaskSubmit is the immutable payload emitted when the user submits the
// new-task panel.
type NewTaskSubmit struct {
	Prompt    string
	Preset    string
	ProjectID string // "" means explicit unbind (project_id: null)
	Title     string
	Effort    Effort
	Inputs    []Attachment
}

func defaultPresetOptions() []PresetOption {
	return []PresetOption{
		{Key: "collaborate", Label: "协作执行", Tagline: "通用任务 · 可委派子代理", Description: "面向本地项目的通用执行：直接读代码、改文件、跑命令，按需用子代理并行推进。", AllowSubagents: true, IsDefault: true},
		{Key: "document", Label: "文档交付", Tagline: "撰写可下载的 Markdown 文档", Description: "按目标撰写文档并用任务文件保存交付物，可下载、可验收；不修改项目源码。", AllowSubagents: true},
		{Key: "review", Label: "资料审阅", Tagline: "只读审查 · 给出带证据的发现", Description: "检查指定材料或变更，保留源文件，指出具体发现与依据并交付审阅报告。", ReadOnly: true, AllowSubagents: true},
		{Key: "research", Label: "深度调研", Tagline: "多线取证 · 交叉核对 · 附来源", Description: "分线取证与核对，交付带来源、时间范围与未解决问题的调研报告。", ReadOnly: true, AllowSubagents: true},
		{Key: "operate", Label: "桌面操作", Tagline: "已授权的浏览器与桌面工具", Description: "使用已授权的浏览器与桌面操控工具完成任务，不写文件系统、不跑终端命令。"},
	}
}

// ValidateAttachment checks a candidate input file against the exact same rules
// as POST /api/sessions: UTF-8 text, <= 100 KiB, allowed extension, safe name.
func ValidateAttachment(name string, data []byte) (Attachment, error) {
	base := filepath.Base(strings.TrimSpace(name))
	if base == "" || base == "." || base == ".." {
		return Attachment{}, errors.New("资料文件名无效")
	}
	if utf8.RuneCountInString(base) > MaxAttachmentNameChars {
		return Attachment{}, fmt.Errorf("资料文件名过长（%s）：不能超过 %d 字符", base, MaxAttachmentNameChars)
	}
	for _, r := range base {
		if r == '/' || r == '\\' || r < 0x20 {
			return Attachment{}, fmt.Errorf("资料文件名包含非法字符：%s", base)
		}
	}
	ext := strings.ToLower(filepath.Ext(base))
	if !slices.Contains(AllowedAttachmentExts, ext) {
		return Attachment{}, fmt.Errorf("不支持的资料格式（%s）：仅支持 txt / md / csv / json / yaml / yml / log", base)
	}
	if len(data) > MaxAttachmentBytes {
		return Attachment{}, fmt.Errorf("资料 %s 超过 100 KB 上限（当前 %.1f KB）", base, float64(len(data))/1024.0)
	}
	if !utf8.Valid(data) {
		return Attachment{}, fmt.Errorf("资料 %s 不是有效的 UTF-8 文本", base)
	}
	return Attachment{
		Name:    base,
		Content: string(data),
		Size:    len(data),
	}, nil
}

// newTaskPanel renders the full New Task view when no session is selected
// (Selected == ""). It reuses m.Draft (isolated under NewTaskKey) and m.Effort.
//
// 版式对照 mission-fluent 01-workbench：问候标题 → 大输入卡（标题、描述、资料胶囊、
// 添加资料 / 项目 / 思考强度 / 开始任务）→ 任务方式卡片；宽窗右侧是跨项目的「等你处理」。
// Ctrl+Enter 提交；输入法组合期间不提交。
func newTaskPanel(m *Model, a Actions, compact *ui.Signal[bool]) {
	c := ui.Current()
	// 右栏「等你处理」只在中栏放得下「主列 + 右栏」时出现（新任务页不显示检查器，中栏 = 窗口 − 左栏）；
	// 更窄时收进主列底部，按卡片网格排布。
	wide := ui.NewMemo(func() bool { return inboxBeside(c.Size().Get().Width, compact.Get()) })

	promptLen := ui.NewMemo(func() int {
		return utf8.RuneCountInString(strings.TrimSpace(m.Draft.Get()))
	})
	promptTooLong := ui.NewMemo(func() bool {
		return promptLen.Get() > MaxPromptChars
	})
	canCreate := ui.NewMemo(func() bool {
		n := promptLen.Get()
		if n < 1 || n > MaxPromptChars {
			return false
		}
		if m.NewTaskSubmitting.Get() {
			return false
		}
		if m.Conn.Get().Offline() {
			return false
		}
		return true
	})

	var ta *ui.TextAreaElement
	submit := func() {
		if !canCreate.Peek() {
			return
		}
		if ta != nil && ta.Composing() {
			return
		}
		prompt := strings.TrimSpace(m.Draft.Peek())
		if utf8.RuneCountInString(prompt) < 1 || utf8.RuneCountInString(prompt) > MaxPromptChars {
			return
		}
		req := NewTaskSubmit{
			Prompt:    prompt,
			Preset:    m.NewTaskPreset.Peek(),
			ProjectID: m.NewTaskProjectID.Peek(),
			Title:     strings.TrimSpace(m.NewTaskTitle.Peek()),
			Effort:    m.Effort.Peek(),
			Inputs:    slices.Clone(m.NewTaskInputs.Peek()),
		}
		if a.OnCreateTask != nil {
			a.OnCreateTask(req)
			return
		}
		if a.OnSubmit != nil {
			a.OnSubmit(prompt)
		}
	}

	ui.Row().Style(s.Grow(1), s.MinHeight(0), s.MinWidth(0), s.Align(s.Stretch), s.Gap(components.Space2XL)).Children(func() {
		ui.ScrollView().Style(s.Grow(1), s.MinHeight(0), s.MinWidth(0)).Children(func() {
			ui.Column().Style(
				s.Gap(components.SpaceM), s.Width(s.Fill), s.MaxWidth(newTaskMaxWidth), s.AlignSelf(s.Center), s.MinWidth(0),
				s.Padding(components.SpaceXL, components.SpaceXS, components.Space3XL, components.SpaceXS),
			).Children(func() {
				// 问候
				ui.Column().Style(s.Gap(components.SpaceXS), s.PaddingBottom(components.SpaceXS)).Children(func() {
					components.Title("这次要让代理完成什么？")
					ui.Text("描述目标、约束和验收标准。主代理会拆解阶段、按需委派子代理，交付物出现在会话右侧等你验收。").
						Style(s.FontSize(components.FontSizeBody), s.LineHeight(components.LineHeightBody), s.TextColor(components.Text2Color))
				})

				ui.Show(func() bool { return m.NewTaskError.Get() != "" }, func() {
					inlineMessage(func() string { return m.NewTaskError.Get() }, components.ToneFailed)
				})

				ta = newTaskInputCard(m, a, submit, promptLen, promptTooLong, canCreate)

				// 任务方式
				ui.Row().Style(components.HRow, s.PaddingTop(components.SpaceL)).Children(func() {
					components.BodyStrong("任务方式")
					ui.Spacer()
					components.Caption("决定主代理的计划方式与交付形态")
				})
				ui.Row().Style(s.Direction(s.Horizontal), s.Gap(components.SpaceS), s.Wrap(true), s.Align(s.Stretch)).Children(func() {
					ui.For(m.Presets, func(p PresetOption) string { return p.Key }, func(p PresetOption) {
						presetCard(m, p)
					})
				})
				ui.Text(func() string {
					cur := m.NewTaskPreset.Get()
					for _, p := range m.Presets.Get() {
						if p.Key == cur {
							return p.Description
						}
					}
					return ""
				}).Style(s.FontSize(components.FontSizeCaption), s.LineHeight(components.LineHeightCaption), s.TextColor(components.Text2Color))

				ui.Show(func() bool { return !wide.Get() }, func() {
					newTaskInbox(m, a, true)
				})
			})
		})

		ui.Show(wide, func() {
			newTaskInbox(m, a, false)
		})
	})
}

// newTaskInputCard 是新任务的大输入卡：可选标题、任务描述、资料胶囊、工具条（添加资料 / 项目 /
// 思考强度 / 开始任务）。聚焦时与会话输入区同款强调光环。返回描述框，供提交时判断输入法组合。
func newTaskInputCard(m *Model, a Actions, submit func(), promptLen *ui.Memo[int], promptTooLong, canCreate *ui.Memo[bool]) *ui.TextAreaElement {
	var ta *ui.TextAreaElement
	ui.Column().Style(
		components.CardSurface, s.Radius(components.RadiusOverlay), s.Gap(0), s.MinWidth(0), s.Shrink(0),
		ui.Animate(components.TrFocusHalo), s.FocusWithin(components.FocusHalo),
	).Children(func() {
		ui.TextInput(m.NewTaskTitle).
			Placeholder("标题（可选，留空则根据首句自动生成）").
			Label("任务标题").
			Style(
				s.Width(s.Fill), s.Padding(components.PadCardY, components.PadCardX, 0, components.PadCardX),
				s.Background(s.Transparent), s.BorderWidth(0), s.FontSize(components.FontSizeBody), s.FontWeight(s.Semibold),
				s.TextColor(components.TextColor),
			)
		ta = ui.TextArea(m.Draft).
			Lines(4, 10).
			Placeholder("描述目标、约束和期望交付物…（Ctrl+Enter 开始任务）").
			OnSubmit(submit)
		ta.Label("任务描述")
		ta.Style(
			s.MinHeight(promptMinHeight), s.FontSize(components.FontSizeBody), s.LineHeight(components.LineHeightBody),
			s.Padding(components.SpaceS, components.PadCardX),
			s.Background(s.Transparent), s.TextColor(components.TextColor), s.BorderWidth(0),
			s.Width(s.Fill),
		)

		// 资料胶囊 + 计数（≤3 份，每份 ≤100 KB，txt/md/csv/json/yaml/yml/log）
		ui.Row().Style(s.Direction(s.Horizontal), s.Align(s.Center), s.Gap(components.SpaceS), s.Wrap(true),
			s.Padding(0, components.SpaceL), s.MinWidth(0)).Children(func() {
			ui.For(m.NewTaskInputs, func(att Attachment) string { return att.Name + ":" + itoa(att.Size) }, func(att Attachment) {
				attachmentChip(m, att)
			})
			ui.Textf("%d / 3 份 · 每份 ≤100 KB · TXT / MD / CSV / JSON / YAML / LOG", ui.NewMemo(func() int { return len(m.NewTaskInputs.Get()) })).
				Style(s.FontSize(components.FontSizeCaption), s.TextColor(components.Text3Color), s.MarginLeft(components.SpaceXS))
			ui.Spacer()
			ui.Text(func() string {
				return fmt.Sprintf("%d / %d", promptLen.Get(), MaxPromptChars)
			}).Style(s.Font(components.FontMono), s.FontSize(components.FontSizeMonoSmall), components.MotionStatus, s.TextColor(func() s.Color {
				if promptTooLong.Get() {
					return components.RedColor
				}
				return components.Text3Color
			}))
		})
		ui.Show(promptTooLong, func() {
			ui.Text("任务描述不能超过 16000 字符，请精简后再提交。").
				Style(s.FontSize(components.FontSizeCaption), s.TextColor(components.RedColor), s.Padding(components.SpaceXS, components.PadCardX, 0, components.PadCardX), components.MotionAppear)
		})

		// 工具条
		ui.Row().Style(components.HRow, s.Wrap(true), s.Padding(components.SpaceM), s.MinWidth(0)).Children(func() {
			addBtn := components.IconButton("添加资料", components.IconAttach, func() {
				if a.OnPickAttachments != nil {
					a.OnPickAttachments()
				}
			})
			addBtn.Tooltip("添加参考资料（最多 3 份）")
			addBtn.Disabled(func() bool {
				return len(m.NewTaskInputs.Get()) >= MaxAttachments || m.NewTaskSubmitting.Get()
			})
			components.VRule().Style(s.Height(components.IconLg))
			components.Caption("项目").Style(s.NoWrap(true), s.Shrink(0), s.MarginLeft(components.SpaceXS))
			ui.SelectNamed(m.NewTaskProjectID, func() []string {
				ps := m.Projects.Get()
				out := make([]string, 0, len(ps)+1)
				out = append(out, "")
				for _, p := range ps {
					out = append(out, p.ID)
				}
				return out
			}, func(id string) string {
				if id == "" {
					return "不绑定项目"
				}
				for _, p := range m.Projects.Peek() {
					if p.ID == id {
						return p.Name
					}
				}
				return id
			}).Label("新任务项目").Style(s.Width(formFieldMinWidth))
			components.Caption("思考强度").Style(s.NoWrap(true), s.Shrink(0), s.MarginLeft(components.SpaceXS))
			effortSegmented(m, a, "思考强度").Tooltip(func() string { return m.Effort.Get().Hint() })
			ui.Spacer()
			ui.Show(func() bool { return m.NewTaskSubmitting.Get() }, func() {
				components.Status("正在创建任务…", components.ToneRunning).Style(components.MotionAppear)
			})
			createBtn := components.ButtonOf(components.ButtonAccent, "开始任务", components.IconSend, submit)
			createBtn.Tooltip("Ctrl+Enter")
			createBtn.Disabled(func() bool { return !canCreate.Get() })
		})
	})
	return ta
}

// attachmentChip 是一份参考资料的胶囊：出现时淡入上移，移除时原地淡出（MotionAppear）。
func attachmentChip(m *Model, att Attachment) {
	name := att.Name
	size := att.Size
	ui.Row().Style(
		components.HRow, s.Height(chipHeight), s.Padding(0, components.PadRowY, 0, components.PadRowX), s.Gap(components.SpaceS),
		s.Radius(components.RadiusControl), s.Background(components.LayerColor), s.BorderWidth(1), s.BorderColor(components.StrokeColor),
		s.MinWidth(0), components.MotionAppear,
	).Children(func() {
		components.Icon(components.FileIcon(name), components.IconMd, components.Text2Color)
		ui.Text(name).Style(s.FontSize(components.FontSizeBody), s.TextColor(components.TextColor), s.SingleLine(true), s.MinWidth(0))
		components.MonoSmall(attachmentSizeLabel(size))
		rm := components.IconButton("移除 "+name, components.IconDismiss, func() {
			cur := m.NewTaskInputs.Peek()
			for i, item := range cur {
				if item.Name == name && item.Size == size {
					m.RemoveAttachment(i)
					break
				}
			}
		})
		rm.Style(s.Width(components.ControlHeight-components.SpaceS), s.Height(components.ControlHeight-components.SpaceS))
	})
}

// presetCard 是一张任务方式卡片：选中时强调色描边 + 浅底、图标转强调色、右上角出现勾，
// 并轻微放大（components.TrOption，减少动效时只换色不缩放）。
func presetCard(m *Model, p PresetOption) {
	preset := p
	selected := func() bool { return m.NewTaskPreset.Get() == preset.Key }
	ui.Button("").Label(preset.Label).Selected(selected).OnClick(func() {
		m.NewTaskPreset.Set(preset.Key)
	}).Style(
		components.CardInteractive, ui.Animate(components.TrOption),
		s.Direction(s.Vertical), s.Align(s.Start), s.Justify(s.Start), s.Gap(components.SpaceXS),
		s.Grow(1), s.Basis(0), s.MinWidth(presetCardMinWidth),
		s.Padding(components.PadOptionY, components.PadOptionY), s.Radius(components.RadiusOverlay),
		s.When(selected, components.SelectedAccent, s.Scale(optionSelectedScale)),
	).Children(func() {
		ui.Row().Style(components.HRow, s.Width(s.Fill)).Children(func() {
			components.Icon(presetIcon(preset.Key), components.IconLg, components.Text2Color).Style(
				components.MotionStatus, s.When(selected, s.TextColor(components.AccentTextColor)))
			ui.Spacer()
			ui.Show(selected, func() {
				ui.Box().Style(
					s.Width(checkMarkSize), s.Height(checkMarkSize), s.Radius(components.RadiusPill), s.Background(components.AccentColor),
					s.Align(s.Center), s.Justify(s.Center),
					ui.Animate(components.TrOption), s.Enter(s.Scale(0.4), s.Opacity(0)), s.Exit(s.Opacity(0)),
				).Children(func() {
					components.Icon(components.IconCheck, components.IconSm, components.OnAccentColor)
				})
			})
		})
		ui.Row().Style(components.HRow, s.Gap(components.SpaceXS)).Children(func() {
			components.BodyStrong(preset.Label)
			if preset.IsDefault {
				components.Tag("默认").Style(s.PaddingX(components.SpaceXS))
			}
		})
		if preset.Tagline != "" {
			components.Caption(preset.Tagline).Style(s.MaxLines(2))
		}
	})
}

// ---------- 右栏：等你处理 ----------

// inboxBeside 判断窗口宽 w 时「等你处理」能否独立成右栏：中栏（窗口减去展开左栏或图标栏）
// 扣掉两侧内边距、栏间距与右栏后，主列仍不窄于 newTaskMainMinWidth。
func inboxBeside(w float32, compact bool) bool {
	if w <= 0 {
		return false
	}
	nav := float32(components.NavPaneWidth)
	if compact {
		nav = components.NavCompactWidth
	}
	main := w - nav - components.SpaceS - 2*components.Space2XL - components.Space2XL - inboxWidth
	return main >= newTaskMainMinWidth
}

// inboxEntry 是「等你处理」的一条卡片。成员与顺序来自 groups.go 的 InboxSessions（审批 > 失败 > 待验收），
// 状态形状来自 RowTone，与左栏分组同一套规则；这里只补卡片上的文案与按钮。
type inboxEntry struct {
	ID     string
	Title  string
	Tone   components.Tone
	Kind   string
	Detail string
	Action string
}

func newTaskInboxEntries(list []SessionSummary) []inboxEntry {
	items := InboxSessions(list)
	out := make([]inboxEntry, 0, len(items))
	for _, it := range items {
		e := inboxEntry{ID: it.ID, Title: it.Title, Tone: RowTone(it)}
		detail := it.ProjectName
		if it.Mode != "" {
			if detail != "" {
				detail += " · "
			}
			detail += it.Mode
		}
		e.Detail = detail
		switch {
		case it.Approvals > 0:
			e.Kind, e.Action = fmt.Sprintf("审批 · %d 项待批", it.Approvals), "去审批"
		case it.State == StateNeedsAttention:
			e.Kind, e.Action = it.State.Label(), "查看"
		default:
			e.Kind, e.Action = it.State.Label(), "去验收"
		}
		out = append(out, e)
	}
	return out
}

// newTaskInbox 画「等你处理」：inline 为假时是右侧独立一栏（可滚动），为真时收在主列底部、卡片自动换行。
func newTaskInbox(m *Model, a Actions, inline bool) {
	entries := ui.NewMemoFunc(func() []inboxEntry { return newTaskInboxEntries(m.Sessions.Get()) }, slices.Equal[[]inboxEntry])
	header := func() {
		ui.Row().Style(components.HRow, s.PaddingBottom(components.SpaceXS)).Children(func() {
			components.Icon(components.IconInbox, components.IconLg, components.TextColor)
			components.BodyLarge("等你处理")
			components.CountBadge(func() int { return len(entries.Get()) }, components.ToneNeedsMe, true)
			ui.Spacer()
			components.Caption("跨全部项目")
		})
	}
	empty := func() {
		ui.Show(func() bool { return len(entries.Get()) == 0 }, func() {
			ui.Column().Style(components.CardSurface, s.Padding(components.PadCardY, components.PadCardX), s.Gap(components.SpaceXS), s.Grow(1), components.MotionAppear).Children(func() {
				components.Status("都处理完了", components.ToneDone)
				components.Caption("需要审批、处理失败或验收的任务会出现在这里。")
			})
		})
	}
	if inline {
		ui.Column().Style(s.Gap(components.SpaceS), s.PaddingTop(components.SpaceL), s.MinWidth(0)).Children(func() {
			header()
			ui.Row().Style(s.Direction(s.Horizontal), s.Wrap(true), s.Gap(components.SpaceS), s.Align(s.Stretch), s.MinWidth(0)).Children(func() {
				empty()
				ui.For(entries, func(e inboxEntry) string { return e.ID }, func(e inboxEntry) {
					inboxCard(m, a, e, s.Grow(1), s.Basis(0), s.MinWidth(inboxCardMinWidth))
				})
			})
		})
		return
	}
	ui.Column().Style(
		s.Width(inboxWidth), s.Shrink(0), s.MinHeight(0), s.Gap(components.SpaceS),
		s.PaddingTop(components.SpaceXL), components.MotionFade,
	).Children(func() {
		header()
		ui.ScrollView().Style(s.Grow(1), s.MinHeight(0)).Children(func() {
			ui.Column().Style(s.Gap(components.SpaceS), s.Padding(components.SpaceXS, components.SpaceXS, components.SpaceL, 0), s.MinWidth(0)).Children(func() {
				empty()
				ui.For(entries, func(e inboxEntry) string { return e.ID }, func(e inboxEntry) {
					inboxCard(m, a, e)
				})
			})
		})
	})
}

func inboxCard(m *Model, a Actions, e inboxEntry, extra ...s.Attr) {
	ui.Column().Style(
		components.CardSurface, s.Position(s.Relative), s.Overflow(s.Clip), s.MinWidth(0),
		s.Padding(components.SpaceM, components.SpaceM, components.SpaceM, components.SpaceL), s.Gap(components.SpaceXS),
		components.MotionAppear,
	).Style(extra...).Children(func() {
		ui.Box().Style(s.Position(s.Absolute), s.Left(0), s.Top(0), s.Bottom(0), s.Width(accentEdge), s.Background(components.ToneLine(e.Tone)))
		ui.Row().Style(components.HRow, s.Gap(components.SpaceXS+components.GapTight)).Children(func() {
			components.Glyph(e.Tone, components.GlyphSm)
			ui.Text(e.Kind).Style(s.FontSize(components.FontSizeCaption), s.FontWeight(s.Semibold), s.TextColor(components.ToneText(e.Tone)))
		})
		components.BodyStrong(e.Title).Style(s.MaxLines(2))
		if e.Detail != "" {
			components.Caption(e.Detail)
		}
		ui.Row().Style(components.HRow, s.PaddingTop(components.SpaceXS)).Children(func() {
			ui.Spacer()
			kind := components.ButtonStandard
			if e.Tone == components.ToneNeedsMe {
				kind = components.ButtonAccent
			}
			id := e.ID
			btn := components.ButtonOf(kind, e.Action, "", func() {
				if m.SelectSession(id) && a.OnSelectSession != nil {
					a.OnSelectSession(id)
				}
			})
			btn.Label(e.Action + " " + e.Title)
		})
	})
}

// attachmentSizeLabel 是资料胶囊上的大小：不足 1 KB 写字节数（避免显示成「0.0 KB」），否则保留一位小数。
func attachmentSizeLabel(size int) string {
	if size < 1024 {
		return fmt.Sprintf("%d B", size)
	}
	return fmt.Sprintf("%.1f KB", float64(size)/1024.0)
}

// presetIcon 是任务方式卡片的图标（装饰；可访问名仍是方式名）。
func presetIcon(key string) components.IconName {
	switch key {
	case "collaborate":
		return components.IconBranch
	case "document":
		return components.IconDoc
	case "review":
		return components.IconReview
	case "research":
		return components.IconSearch
	case "operate":
		return components.IconDesktop
	default:
		return components.IconSparkle
	}
}
