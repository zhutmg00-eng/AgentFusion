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
func newTaskPanel(m *Model, a Actions) {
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

	submit := func() {
		if !canCreate.Peek() {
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

	ui.ScrollView().Style(s.Grow(1), s.MinHeight(0), s.MinWidth(0)).Children(func() {
		ui.Column().Style(s.Gap(12), s.Padding(4, 2, 16, 2), s.MinWidth(0), s.Width(s.Fill)).Children(func() {
			ui.Column().Style(s.Gap(4)).Children(func() {
				ui.Text("新建任务").Style(s.FontSize(20), s.FontWeight(s.Bold), s.TextColor(components.TextColor))
				components.Muted("描述目标、选择任务方式与可选参考资料；Ctrl+Enter 提交。")
			})

			ui.Show(func() bool { return m.NewTaskError.Get() != "" }, func() {
				inlineMessage(func() string { return m.NewTaskError.Get() }, components.ToneDanger)
			})

			// Large prompt input (1–16000 chars, Ctrl+Enter submits)
			components.Card(func() {
				ui.Row().Style(components.HRow).Children(func() {
					components.SectionLabel("任务描述")
					ui.Spacer()
					ui.Text(func() string {
						return fmt.Sprintf("%d / %d", promptLen.Get(), MaxPromptChars)
					}).Style(s.Font(components.FontMono), s.FontSize(12), s.TextColor(func() s.Color {
						if promptTooLong.Get() {
							return components.RedColor
						}
						return components.Text3Color
					}))
				})
				ui.TextArea(m.Draft).
					Lines(4, 10).
					Placeholder("输入任务目标、约束和期望交付物…").
					OnSubmit(submit).
					Label("任务描述").
					Style(
						s.MinHeight(110), s.FontSize(14), s.Padding(6, 6),
						s.Background(components.SurfaceColor), s.TextColor(components.TextColor),
						s.BorderWidth(1), s.BorderColor(components.LineColor), s.Radius(components.RadiusSm),
						s.Width(s.Fill),
					)
				ui.Show(promptTooLong, func() {
					ui.Text("任务描述不能超过 16000 字符，请精简后再提交。").
						Style(s.FontSize(12), s.TextColor(components.RedColor))
				})
			})

			// Task mode presets
			components.Card(func() {
				components.SectionLabel("任务方式")
				ui.Row().Style(s.Direction(s.Horizontal), s.Gap(6), s.Wrap(true)).Children(func() {
					ui.For(m.Presets, func(p PresetOption) string { return p.Key }, func(p PresetOption) {
						preset := p
						selected := func() bool { return m.NewTaskPreset.Get() == preset.Key }
						label := preset.Label
						if preset.IsDefault {
							label += "（默认）"
						}
						ui.Button("").Label(preset.Label).Selected(selected).OnClick(func() {
							m.NewTaskPreset.Set(preset.Key)
						}).Style(
							s.Direction(s.Vertical), s.Align(s.Start), s.Justify(s.Start), s.Gap(2),
							s.Padding(8, 10), s.Radius(components.RadiusSm),
							s.Background(components.Surface2Color), s.BorderWidth(1), s.BorderColor(components.LineColor),
							s.Hover(s.Background(components.HoverColor)),
							s.When(selected, s.BorderColor(components.AccentColor), s.Background(components.AccentSoftColor)),
						).Children(func() {
							ui.Text(label).Style(s.FontSize(13), s.FontWeight(s.Semibold), s.TextColor(components.TextColor))
							if preset.Tagline != "" {
								ui.Text(preset.Tagline).Style(s.FontSize(11), s.TextColor(components.Text2Color))
							}
						})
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
				}).Style(s.FontSize(12), s.TextColor(components.Text2Color))
			})

			// Project, optional title, thinking effort
			components.Card(func() {
				ui.Row().Style(components.HRow, s.Gap(12), s.Wrap(true)).Children(func() {
					ui.Column().Style(s.Gap(4), s.Grow(1), s.MinWidth(180)).Children(func() {
						components.SectionLabel("项目（可选）")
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
								return "不绑定项目（默认工作区）"
							}
							for _, p := range m.Projects.Peek() {
								if p.ID == id {
									return p.Name
								}
							}
							return id
						}).Label("新任务项目").Style(s.Width(s.Fill))
					})

					ui.Column().Style(s.Gap(4), s.Grow(1), s.MinWidth(180)).Children(func() {
						components.SectionLabel("标题（可选）")
						ui.TextInput(m.NewTaskTitle).
							Placeholder("留空则根据首句自动生成").
							Label("任务标题").
							Style(s.Width(s.Fill))
					})
				})

				ui.Row().Style(components.HRow).Children(func() {
					ui.Text("思考强度").Style(s.FontSize(12), s.TextColor(components.Text3Color))
					ui.RadioGroup(func() {
						for _, e := range EffortLevels {
							level := e
							ui.Radio(m.Effort, level, level.String()).Style(s.FontSize(12)).OnChange(func() {
								if a.OnChangeEffort != nil {
									a.OnChangeEffort(level)
								}
							})
						}
					})
					ui.Spacer()
					ui.Text(func() string { return m.Effort.Get().Hint() }).
						Style(s.FontSize(12), s.TextColor(components.Text3Color))
				})
			})

			// Attachments strip (max 3, <= 100 KiB each, txt/md/csv/json/yaml/yml/log)
			components.Card(func() {
				ui.Row().Style(components.HRow).Children(func() {
					ui.Textf("参考资料（%d / 3）", ui.NewMemo(func() int { return len(m.NewTaskInputs.Get()) })).
						Style(s.FontSize(12), s.FontWeight(s.Semibold), s.TextColor(components.Text3Color))
					ui.Spacer()
					addBtn := components.Button("添加资料", func() {
						if a.OnPickAttachments != nil {
							a.OnPickAttachments()
						}
					})
					addBtn.Disabled(func() bool {
						return len(m.NewTaskInputs.Get()) >= MaxAttachments || m.NewTaskSubmitting.Get()
					})
				})
				components.Muted("支持 TXT / MD / CSV / JSON / YAML / LOG，最多 3 份，每份不超过 100 KB。")

				ui.Show(func() bool { return len(m.NewTaskInputs.Get()) > 0 }, func() {
					ui.Column().Style(s.Gap(4), s.MinWidth(0)).Children(func() {
						ui.For(m.NewTaskInputs, func(att Attachment) string { return att.Name + ":" + itoa(att.Size) }, func(att Attachment) {
							name := att.Name
							size := att.Size
							ui.Row().Style(components.HRow, s.Padding(6, 8), s.Radius(components.RadiusSm), s.Background(components.Surface2Color)).Children(func() {
								ui.Text(name).Style(s.FontSize(13), s.TextColor(components.TextColor), s.Grow(1), s.SingleLine(true))
								components.Mono(fmt.Sprintf("%.1f KB", float64(size)/1024.0))
								rm := components.FlatButton("移除", func() {
									cur := m.NewTaskInputs.Peek()
									for i, item := range cur {
										if item.Name == name && item.Size == size {
											m.RemoveAttachment(i)
											break
										}
									}
								})
								rm.Label("移除 " + name)
							})
						})
					})
				})
			})

			// Submit bar
			ui.Row().Style(components.HRow).Children(func() {
				ui.Show(func() bool { return m.NewTaskSubmitting.Get() }, func() {
					components.Status("正在创建任务…", components.ToneRunning)
				}, func() {
					components.Muted("Ctrl+Enter 提交新任务")
				})
				ui.Spacer()
				createBtn := components.PrimaryButton("开始任务", submit)
				createBtn.Disabled(func() bool { return !canCreate.Get() })
			})
		})
	})
}
