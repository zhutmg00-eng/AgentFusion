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
// new-conversation panel.
type NewTaskSubmit struct {
	Prompt    string
	Markdown  string
	Preset    string
	ProjectID string // "" means explicit unbind (project_id: null)
	Title     string
	Effort    Effort
	Inputs    []Attachment
	// ReadOnly 是用户在输入盒菜单选择的只读范围（"" / "turn" / "session"）。
	// 普通问答与执行共用这一套表单；空串沿用会话/预设既有权限。
	ReadOnly string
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

// newTaskPanel renders the New Conversation view when no session is selected
// (Selected == ""). It reuses m.Draft (isolated under NewTaskKey) and m.Effort.
//
// 自然对话化（docs/product-update/01-natural-dialog.md §01）：第一屏只留一次必要操作——
// 光标直接落在输入框，可输入、粘贴长文、添加资料；没有方式卡片、可选标题与验收标准引导。
// 空白页不创建任何会话（提交只上抛，由入口发请求）；宽窗右侧是跨项目的「等你处理」。
// Enter 发送、Shift+Enter 换行（与会话输入区同一套快捷键）；输入法组合期间不发送。
func newTaskPanel(m *Model, a Actions, compact *ui.Signal[bool]) {
	c := ui.Current()
	// 右栏「等你处理」只在中栏放得下「主列 + 右栏」时出现（新对话页不显示检查器，中栏 = 窗口 − 左栏）；
	// 更窄时收进主列底部，按卡片网格排布。
	wide := ui.NewMemo(func() bool { return inboxBeside(c.Size().Get().Width, compact.Get()) })

	draft := m.messageDraft()
	canCreate := ui.NewMemo(func() bool {
		if !draft.Get().valid() || m.NewTaskSubmitting.Get() {
			return false
		}
		if m.Conn.Get().Offline() {
			return false
		}
		return true
	})

	cs := composerFor(m)
	var ta *ui.TextAreaElement
	submit := func() {
		if !canCreate.Peek() {
			return
		}
		if ta != nil && ta.Composing() {
			return
		}
		d := draft.Peek()
		req := NewTaskSubmit{
			Prompt:    d.text,
			Markdown:  d.markdown,
			Preset:    m.NewTaskPreset.Peek(),
			ProjectID: NewTaskProjectChoice(m),
			Effort:    m.Effort.Peek(),
			Inputs:    slices.Clone(m.NewTaskInputs.Peek()),
			ReadOnly:  cs.readOnlyWire(),
		}
		if a.OnCreateTask != nil {
			a.OnCreateTask(req)
			return
		}
		if a.OnSubmit != nil {
			a.OnSubmit(d.text, d.markdown)
		}
	}

	ui.Row().Style(s.Grow(1), s.MinHeight(0), s.MinWidth(0), s.Align(s.Stretch), s.Gap(components.Space2XL)).Children(func() {
		ui.ScrollView().Style(s.Grow(1), s.MinHeight(0), s.MinWidth(0)).Children(func() {
			ui.Column().Style(
				s.Gap(components.SpaceM), s.Width(s.Fill), s.MaxWidth(newTaskMaxWidth), s.AlignSelf(s.Center), s.MinWidth(0),
				s.Padding(components.SpaceXL, components.SpaceXS, components.Space3XL, components.SpaceXS),
			).Children(func() {
				// 问候：一句话说明这是对话，不是任务表单。
				ui.Column().Style(s.Gap(components.SpaceXS), s.PaddingBottom(components.SpaceXS)).Children(func() {
					components.Title("新对话")
					ui.Text("直接说你的问题或目标。可以粘贴长文、添加资料；需要时再让代理查资料、写报告或修改项目。").
						Style(s.FontSize(components.FontSizeBody), s.LineHeight(components.LineHeightBody), s.TextColor(components.Text2Color))
				})

				ui.Show(func() bool { return m.NewTaskError.Get() != "" }, func() {
					inlineMessage(func() string { return m.NewTaskError.Get() }, components.ToneFailed)
				})

				ta = newTaskInputCard(m, a, submit, draft, canCreate)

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

// NewTaskProjectChoice 是新对话实际绑定的项目（纯函数 + 一次性沿用）：
// 显式选择（含「不绑定项目」）优先；从未选择且当前在项目范围内时，一次性沿用当前项目
// （「项目内新建对话沿用当前项目」）；都不满足即不绑定（独立会话空间）。
// 沿用只发生一次：用户切到「不绑定项目」后不再被覆盖。
func NewTaskProjectChoice(m *Model) string {
	cs := composerFor(m)
	if !cs.newTaskProjectSynced.Peek() {
		cs.newTaskProjectSynced.Set(true)
		if m.NewTaskProjectID.Peek() == "" {
			if cur := strings.TrimSpace(m.ProjectID.Peek()); cur != "" {
				m.NewTaskProjectID.Set(cur)
			}
		}
	}
	return strings.TrimSpace(m.NewTaskProjectID.Peek())
}

// newTaskInputCard 是新对话的大输入卡：输入框（自动聚焦）、资料胶囊、工具条
// （添加资料 / 项目 / 只读 / 思考强度 / 发送）。没有可选标题：首轮标题由首条
// 有效输入异步生成，界面不引导用户先起名。返回输入框，供提交时判断输入法组合。
func newTaskInputCard(m *Model, a Actions, submit func(), draft *ui.Memo[messageDraft], canCreate *ui.Memo[bool]) *ui.TextAreaElement {
	var ta *ui.TextAreaElement
	ui.Column().Style(
		components.InputSurface, s.Gap(0), s.MinWidth(0), s.Shrink(0),
	).Children(func() {
		ta = ui.TextArea(m.Draft).
			Lines(4, 10).
			Placeholder("说点什么，或描述要完成的工作…（Enter 发送，Shift+Enter 换行）").
			OnPaste(m.pasteMarkdown).OnSubmit(submit)
		ta.Label("新对话输入")
		chatEnterToSubmit(ta, submit) // Enter 发送 / Shift+Enter 换行 / 组合输入期间不发送
		ta.Style(
			s.MinHeight(promptMinHeight), s.FontSize(components.FontSizeBody), s.LineHeight(components.LineHeightBody),
			s.Padding(components.SpaceS, components.PadCardX),
			s.Background(s.Transparent), s.TextColor(components.TextColor), s.BorderWidth(0),
			s.Width(s.Fill),
		).AutoFocus() // 光标直接落在输入框

		ui.Show(func() bool { return len(m.NewTaskInputs.Get()) > 0 || draft.Get().markdown != "" }, func() {
			ui.Row().Style(s.Direction(s.Horizontal), s.Align(s.Center), s.Gap(components.SpaceS), s.Wrap(true),
				s.Padding(0, components.SpaceL), s.MinWidth(0)).Children(func() {
				markdownChip(m, draft)
				ui.For(m.NewTaskInputs, func(att Attachment) string { return att.Name + ":" + itoa(att.Size) }, func(att Attachment) {
					attachmentChip(m, att)
				})
			})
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
			newTaskProjectSelect(m)
			components.Caption("只读").Style(s.NoWrap(true), s.Shrink(0), s.MarginLeft(components.SpaceXS))
			readOnlySelect(m)
			components.Caption("思考强度").Style(s.NoWrap(true), s.Shrink(0), s.MarginLeft(components.SpaceXS))
			effortSegmented(m, a, "思考强度").Tooltip(func() string { return m.Effort.Get().Hint() })
			ui.Spacer()
			ui.Show(func() bool { return m.NewTaskSubmitting.Get() }, func() {
				components.Status("正在发送…", components.ToneRunning).Style(components.MotionAppear)
			})
			createBtn := components.ButtonOf(components.ButtonAccent, "发送", components.IconSend, submit)
			createBtn.Tooltip("Enter 发送 · Shift+Enter 换行")
			createBtn.Disabled(func() bool { return !canCreate.Get() })
		})
	})
	return ta
}

// newTaskProjectSelect 是新对话的项目选择：选项含「不绑定项目」；显示的是
// 实际会话将绑定的项目（含「沿用当前项目」的回退），切到「不绑定」后不再回退。
func newTaskProjectSelect(m *Model) {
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
	}).Label("新对话项目").Style(s.Width(formFieldMinWidth))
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
			components.BodyStrong("等你处理")
			components.MetaCount(func() int { return len(entries.Get()) })
			ui.Spacer()
			ui.Text("跨全部项目").Style(components.MetaText)
		})
	}
	empty := func() {
		ui.Show(func() bool { return len(entries.Get()) == 0 }, func() {
			ui.Column().Style(components.WashSurface, s.Padding(components.WashPadY, components.WashPadX), s.Gap(components.SpaceXS), s.Grow(1), components.MotionAppear).Children(func() {
				components.QuietStatus("都处理完了", components.ToneDone)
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
		components.WashSurface, s.Position(s.Relative), s.Overflow(s.Clip), s.MinWidth(0),
		s.Padding(components.WashPadY, components.WashPadX), s.Gap(components.SpaceXS),
		components.MotionAppear,
	).Style(extra...).Children(func() {
		components.QuietStatus(e.Kind, e.Tone)
		components.BodyStrong(e.Title).Style(s.MaxLines(2))
		if e.Detail != "" {
			ui.Text(e.Detail).Style(components.MetaText)
		}
		ui.Row().Style(components.HRow, s.PaddingTop(components.SpaceXS)).Children(func() {
			ui.Spacer()
			// ui-restraint：收件箱里不放实底按钮，页面唯一的主按钮是「开始任务」。
			kind := components.ButtonStandard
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

// newTaskAmbientTop 是环境光中心相对页面顶部的位置（DIP）：与问候 + 输入卡的上沿对齐
// （Space3XL 上内边距 + 标题两行），使光源落在输入框上沿附近。
const newTaskAmbientTop = 150
