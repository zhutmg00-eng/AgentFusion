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
	Prompt                        string
	Markdown                      string
	Preset                        string
	ProjectID                     string // "" means explicit unbind (project_id: null)
	Title                         string
	Effort                        Effort
	PlanMode, GoalMode, SwarmMode bool
	Inputs                        []Attachment
	Images                        []DraftImage
	ImagePolicy                   string
	Model                         string
	References                    []DraftReference
	ConfirmStale                  bool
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
// 空白页不创建任何会话（提交只上抛，由入口发请求）；输入区下方可展开跨项目的「等你处理」。
// Enter 发送、Shift+Enter 换行（与会话输入区同一套快捷键）；输入法组合期间不发送。
func newTaskPanel(m *Model, a Actions) {
	draft := m.messageDraft()
	canCreate := ui.NewMemo(func() bool {
		d := draft.Get()
		hasMedia := len(m.DraftImages.Get()) > 0 || len(m.DraftRefs.Get()) > 0
		if (!d.valid() && !hasMedia && (len(m.NewTaskInputs.Get()) == 0 || d.text != "" || d.markdown != "")) || m.NewTaskSubmitting.Get() {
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
		d := draft.Peek()
		cmd := parseCommands(d.text)
		imgs := slices.Clone(m.DraftImages.Peek())
		refs := slices.Clone(m.DraftRefs.Peek())
		req := NewTaskSubmit{
			Prompt:     cmd.body,
			Markdown:   d.markdown,
			Preset:     m.NewTaskPreset.Peek(),
			ProjectID:  NewTaskProjectChoice(m),
			Effort:     m.Effort.Peek(),
			PlanMode:   cmd.plan,
			GoalMode:   cmd.goal,
			SwarmMode:  cmd.swarm,
			Inputs:     slices.Clone(m.NewTaskInputs.Peek()),
			Images:     imgs,
			References: refs,
		}
		if len(imgs) > 0 {
			targetModel := m.TargetModelID(true)
			if m.ModelKnownTextOnly(targetModel) {
				m.VisionChoice.Set(&VisionChoiceState{
					TargetModel:  targetModel,
					VisionModels: m.VisionModels(),
					HasText:      strings.TrimSpace(req.Prompt) != "" || req.Markdown != "" || len(refs) > 0,
					IsNewTask:    true,
					NewTaskReq:   req,
				})
				return
			}
		}
		if a.OnCreateTask != nil {
			a.OnCreateTask(req)
			return
		}
		if a.OnSubmit != nil {
			a.OnSubmit(d.text, d.markdown)
		}
	}

	// 两段弹性留白让整组略高于中心。附件、长草稿与展开的待办优先占用留白。
	ui.Column().Style(s.Grow(1), s.MinHeight(0), s.Width(s.Fill), s.MaxWidth(newTaskMaxWidth), s.AlignSelf(s.Center), s.MinWidth(0)).Children(func() {
		ui.Box().Style(s.Grow(39), s.Basis(0))
		ui.Column().Style(s.Position(s.Relative), s.Shrink(0), s.Gap(components.SpaceXL)).Children(func() {
			const headingHeight, ambientHeight = 40, 400
			// 环境光的中心落在输入盒顶边：标志块 + 间距 + 标题 + 间距之下。
			ui.Column().Style(s.Position(s.Absolute), s.Left(0), s.Right(0), s.Top(brandTileSize+components.SpaceM+headingHeight+components.SpaceXL-ambientHeight/2), s.Align(s.Center), components.MotionFade).IgnoreInput(true).Children(func() {
				components.AmbientLight(components.AmbientLightOptions{Width: ambientWidth, Height: ambientHeight})
			})
			// 居中的 Daydream 标志（程序图标原样，外加一圈发丝线让白底图标在白底上有边）+ 一句标题，其余留白——不放副标题与用法说明。
			ui.Column().Style(s.Gap(components.SpaceM), s.Align(s.Center), s.Shrink(0)).Children(func() {
				ui.Box().Label("AgentFusion").Style(
					s.Width(brandTileSize), s.Height(brandTileSize), s.Radius(components.RadiusCard), s.Overflow(s.Clip),
					s.BorderWidth(1), s.BorderColor(components.HairlineColor), s.Shrink(0),
				).Children(func() { components.AppMark(brandTileSize) })
				ui.Text("今天想做点什么？").Style(components.DisplayText, s.Height(headingHeight), s.AlignSelf(s.Center))
			})
			ta = newTaskInputCard(m, a, submit, draft, canCreate)
		})
		ui.Show(func() bool { return m.NewTaskError.Get() != "" }, func() { inlineMessage(func() string { return m.NewTaskError.Get() }, components.ToneFailed) })
		newTaskInbox(m, a)
		ui.Box().Style(s.Grow(61), s.Basis(0))
	})
}

// A fresh conversation follows the current project, without writing signals
// during render. An explicit empty selection is an actual unbound scope.
const inheritProject = "\x00current"

func NewTaskProjectChoice(m *Model) string {
	id := m.NewTaskProjectID.Peek()
	if id == inheritProject {
		id = m.ProjectID.Peek()
	}
	return strings.TrimSpace(id)
}

// newTaskInputCard 是新对话的大输入卡：输入框（自动聚焦）、资料胶囊、工具条
// （添加资料 / 项目 / 思考强度 / 发送）。没有可选标题：首轮标题由首条
// 有效输入异步生成，界面不引导用户先起名。返回输入框，供提交时判断输入法组合。
func newTaskInputCard(m *Model, a Actions, submit func(), draft *ui.Memo[messageDraft], canCreate *ui.Memo[bool]) *ui.TextAreaElement {
	var ta *ui.TextAreaElement
	composerDropSurface(m, a, &ta, func() {
		ta = ui.TextArea(m.Draft).
			Lines(2, 7).
			Placeholder("随便问点什么 — @ 引用文件，/ 使用命令").
			OnPaste(func(text string) bool { return handleComposerPaste(m, a, text) }).OnSubmit(submit)
		ta.Label("新对话输入")
		ta.Style(
			s.MinHeight(promptMinHeight), s.FontSize(components.FontSizeReading), s.LineHeight(components.LineHeightInput),
			s.MarginY(components.SpaceL), s.Padding(0, components.SpaceXL),
			s.Background(s.Transparent), s.TextColor(components.TextColor), s.BorderWidth(0),
			s.Width(s.Fill),
		).AutoFocus() // 光标直接落在输入框

		composerCommandAndMentionMenu(m, a, ta, true, submit, nil)
		draftMediaStrip(m, a, true)
		ui.Show(func() bool { return len(m.NewTaskInputs.Get()) > 0 || draft.Get().markdown != "" }, func() {
			ui.Row().Style(s.Direction(s.Horizontal), s.Align(s.Center), s.Gap(components.SpaceS), s.Wrap(true),
				s.Padding(0, components.SpaceL), s.MinWidth(0)).Children(func() {
				markdownChip(m, draft)
				ui.For(m.NewTaskInputs, func(att Attachment) string { return att.Name + ":" + itoa(att.Size) }, func(att Attachment) {
					attachmentChip(m, att)
				})
			})
		})

		composerToolbar(m, a, true, canCreate, submit, nil)
	})
	return ta
}

// Limit popup width while preserving distinguishing suffixes. The trigger
// tooltip always uses the full name, and selection is by project ID.
func projectMenuName(name string) string {
	r := []rune(name)
	if len(r) > 32 {
		return string(r[:21]) + "…" + string(r[len(r)-10:])
	}
	return name
}

// newTaskProjectSelect 是新对话的项目选择：选项含「不绑定项目」；显示的是
// 实际会话将绑定的项目（含「沿用当前项目」的回退），切到「不绑定」后不再回退。
func newTaskProjectSelect(m *Model) {
	name := func(id string) string {
		if id == inheritProject {
			id = m.ProjectID.Get()
		}
		if id == "" {
			return "不绑定项目"
		}
		for _, p := range m.Projects.Get() {
			if p.ID == id {
				return p.Name
			}
		}
		return id
	}
	ui.SelectNamed(m.NewTaskProjectID, func() []string {
		ps := m.Projects.Get()
		out := make([]string, 0, len(ps)+1)
		out = append(out, "")
		for _, p := range ps {
			out = append(out, p.ID)
		}
		return out
	}, func(id string) string { return projectMenuName(name(id)) }).Label("新对话项目").Tooltip(func() string { return name(m.NewTaskProjectID.Get()) }).Style(composerMenu, s.MaxWidth(projectNameWidth))
}

// newTaskModelSelect 是新对话工具条的默认模型下拉：选项来自启动时拉取的模型目录
// （reloadAll 并入 GET /api/settings + GET /api/models），选中即上抛 OnSelectModel
// （PUT /api/settings {model}），服务端确认后 Settings.Model 更新、标签随之间步回来。
// 等待确认期间本地选择先弹回真实默认——失败时下拉绝不谎报已切换。会话页不放这个
// 下拉：会话的模型在创建时锁定，改默认值动不了当前会话，放开关只会骗人。
func newTaskModelSelect(m *Model, a Actions) {
	if len(m.Settings.Peek().Models) == 0 {
		return // 模型未配置或目录为空：不加空下拉
	}
	val := ui.NewSignal(strings.TrimSpace(m.Settings.Peek().Model))
	ui.Watch(func() string { return m.Settings.Get().Model }, func(v, _ string) {
		if v != val.Peek() {
			val.Set(v)
		}
	})
	ui.Watch(func() string { return val.Get() }, func(v, _ string) {
		if v == "" || v == m.Settings.Peek().Model {
			return
		}
		if a.OnSelectModel != nil {
			a.OnSelectModel(v)
		}
		// 确认前先弹回服务端真实默认；确认到达时第一个 Watch 再落上真正的新值。
		val.Set(m.Settings.Peek().Model)
	})
	name := func(id string) string {
		for _, o := range m.Settings.Get().Models {
			if o.ID == id {
				if o.Name != "" {
					return o.Name
				}
				return o.ID
			}
		}
		return id
	}
	ui.SelectNamed(val, func() []string {
		out := make([]string, 0, len(m.Settings.Get().Models))
		for _, o := range m.Settings.Get().Models {
			out = append(out, o.ID)
		}
		return out
	}, func(id string) string { return projectMenuName(name(id)) }).
		Label("新对话模型").Tooltip(func() string { return name(m.Settings.Get().Model) }).
		Style(composerMenu, s.Width(modelMenuWidth), s.MinWidth(modelMenuWidth))
}

// attachmentChip 是一份参考资料的胶囊：出现时淡入上移，移除时原地淡出（MotionAppear）。
func attachmentChip(m *Model, att Attachment) {
	name := att.Name
	size := att.Size
	ui.Row().Style(
		components.HRow, s.Height(chipHeight), s.Padding(0, components.PadRowY, 0, components.PadRowX), s.Gap(components.SpaceS),
		s.Radius(components.RadiusControl), s.Background(components.LayerColor), s.BorderWidth(1), s.BorderColor(components.StrokeColor),
		s.MinWidth(0), s.MaxWidth(attachmentMaxWidth), components.MotionAppear,
	).Children(func() {
		components.Icon(components.FileIcon(name), components.IconMd, components.Text2Color)
		ui.Text(name).Tooltip(name).Style(components.BodyPlainText, s.SingleLine(true), s.MinWidth(0))
		components.Numeric(attachmentSizeLabel(size))
		rm := components.IconButton("移除 "+name, components.IconDismiss, func() {
			cur := m.NewTaskInputs.Peek()
			for i, item := range cur {
				if item.Name == name && item.Size == size {
					m.RemoveAttachment(i)
					break
				}
			}
		})
		rm.Tooltip("移除 "+name).Style(s.Width(components.ControlHeight-components.SpaceS), s.Height(components.ControlHeight-components.SpaceS))
	})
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
		case it.Questions > 0:
			e.Kind, e.Action = RowNote(it), "去回答"
		case it.PlanPending:
			e.Kind, e.Action = "待批准计划", "查看计划"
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

// 不占用独立侧栏。审批入口直达第一项，其余跨项目操作在原位展开。
func newTaskInbox(m *Model, a Actions) {
	entries := ui.NewMemoFunc(func() []inboxEntry { return newTaskInboxEntries(m.Sessions.Get()) }, slices.Equal[[]inboxEntry])
	open := ui.NewSignal(false)
	visit := func(id string) {
		if m.SelectSession(id) && a.OnSelectSession != nil {
			a.OnSelectSession(id)
		}
	}
	ui.Show(func() bool { return len(entries.Get()) > 0 }, func() {
		ui.Column().Style(s.PaddingTop(components.SpaceM), s.Gap(components.SpaceXS), s.MinHeight(0)).Children(func() {
			ui.Row().Style(components.HRow, s.AlignSelf(s.Center), s.Shrink(0)).Children(func() {
				ui.Button("").Label("等你处理").Tooltip("展开或收起全部项目的待办").OnClick(func() { open.Set(!open.Peek()) }).Style(components.ListRow, components.HRow, s.PaddingX(components.SpaceS), s.Height(components.ControlHeight)).Children(func() {
					ui.Text("等你处理").Style(components.BodySecondaryText)
					components.MetaCount(func() int { return len(entries.Get()) })
					ui.Show(open, func() { components.Icon(components.IconChevU, components.IconMd, components.MetaColor) }, func() { components.Icon(components.IconChevD, components.IconMd, components.MetaColor) })
				})
				ui.Show(func() bool {
					es := entries.Get()
					return !open.Get() && len(es) > 0 && es[0].Tone == components.ToneNeedsMe
				}, func() {
					ui.Dynamic(func() {
						es := entries.Get()
						if len(es) == 0 {
							return
						}
						first := es[0]
						components.ButtonOf(components.ButtonSubtle, first.Action, components.IconWarn, func() {
							visit(first.ID)
						}).Tooltip(first.Title)
					})
				})
			})
			ui.Show(open, func() {
				ui.ScrollView().Style(s.MaxHeight(inboxMaxHeight), s.MinHeight(0), s.Width(s.Fill)).Children(func() {
					ui.Column().Style(s.Padding(components.SpaceXS, components.SpaceL), s.Gap(components.SpaceXS)).Children(func() {
						ui.For(entries, func(e inboxEntry) string { return e.ID }, func(e inboxEntry) {
							ui.Row().Style(components.HRow, s.MinWidth(0)).Children(func() {
								components.QuietStatus(e.Kind, e.Tone)
								components.BodyText(e.Title).Tooltip(e.Title).Style(s.SingleLine(true), s.Grow(1), s.MinWidth(0))
								ui.Text(e.Detail).Style(components.MetaText, s.SingleLine(true), s.MaxWidth(projectNameWidth))
								components.SubtleButton(e.Action, func() { visit(e.ID) }).Label(e.Action + " " + e.Title)
							})
						})
					})
				})
			})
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
