package views

import (
	"fmt"
	"slices"
	"strings"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"agentfusion/native/internal/components"
)

// SettingsSection identifies one of the 8 sections in MYGO_SCREENS.md §2.
type SettingsSection int

const (
	SettingsModel SettingsSection = iota
	SettingsApproval
	SettingsSubagents
	SettingsSkills
	SettingsMemory
	SettingsExtensions
	SettingsAutomation
	SettingsAbout
)

// SettingsSectionItem describes a left-rail navigation entry in Settings.
type SettingsSectionItem struct {
	Section SettingsSection
	Label   string
	Active  bool // implemented in v1 (Model, Approval, About)
	Summary string
}

// SettingsSections lists all 8 settings areas in the order defined by MYGO_SCREENS §2.
var SettingsSections = []SettingsSectionItem{
	{Section: SettingsModel, Label: "模型连接", Active: true, Summary: "服务商、网关地址、只写密钥与模型目录"},
	{Section: SettingsApproval, Label: "审批", Active: true, Summary: "默认审批模式（智能 / 逐项 / 自动）"},
	{Section: SettingsSubagents, Label: "子代理", Active: false, Summary: "子代理档案列表将在下一阶段接入"},
	{Section: SettingsSkills, Label: "技能", Active: false, Summary: "技能与提案策展将在下一阶段接入"},
	{Section: SettingsMemory, Label: "记忆", Active: false, Summary: "持久记忆查询与管理将在下一阶段接入"},
	{Section: SettingsExtensions, Label: "扩展", Active: false, Summary: "MCP 与插件状态将在下一阶段接入"},
	{Section: SettingsAutomation, Label: "桌面自动化", Active: false, Summary: "浏览器与桌面驱动控制将在下一阶段接入"},
	{Section: SettingsAbout, Label: "关于", Active: true, Summary: "版本、内核、目录、模块状态与更新检查"},
}

// ProviderOption is a known model provider matching src/engine/provider_config.js.
type ProviderOption struct {
	ID         string
	Label      string
	DefaultURL string
}

// KnownProviders mirrors PROVIDER_ENDPOINTS in src/engine/provider_config.js.
var KnownProviders = []ProviderOption{
	{ID: "openai", Label: "OpenAI", DefaultURL: "https://api.openai.com/v1"},
	{ID: "deepseek", Label: "DeepSeek", DefaultURL: "https://api.deepseek.com/v1"},
	{ID: "glm", Label: "智谱 GLM", DefaultURL: "https://open.bigmodel.cn/api/paas/v4"},
	{ID: "gemini", Label: "Google Gemini", DefaultURL: "https://generativelanguage.googleapis.com/v1beta/openai"},
	{ID: "opencode", Label: "OpenCode Models", DefaultURL: "https://opencode.ai/inference/openai/v1"},
	{ID: "opencode-go", Label: "OpenCode Go", DefaultURL: "https://opencode.ai/inference/go/openai/v1"},
	{ID: "openrouter", Label: "OpenRouter", DefaultURL: "https://openrouter.ai/api/v1"},
	{ID: "groq", Label: "Groq", DefaultURL: "https://api.groq.com/openai/v1"},
	{ID: "mistral", Label: "Mistral", DefaultURL: "https://api.mistral.ai/v1"},
	{ID: "kimi", Label: "月之暗面 Kimi", DefaultURL: "https://api.moonshot.cn/v1"},
	{ID: "qwen", Label: "通义千问 Qwen", DefaultURL: "https://dashscope.aliyuncs.com/compatible-mode/v1"},
	{ID: "siliconflow", Label: "硅基流动 SiliconFlow", DefaultURL: "https://api.siliconflow.cn/v1"},
	{ID: "xai", Label: "xAI", DefaultURL: "https://api.x.ai/v1"},
	{ID: "z-ai", Label: "Z.AI", DefaultURL: "https://api.z.ai/api/paas/v4"},
	{ID: "ollama", Label: "Ollama（本地）", DefaultURL: "http://127.0.0.1:11434/v1"},
	{ID: "lmstudio", Label: "LM Studio（本地）", DefaultURL: "http://127.0.0.1:1234/v1"},
	{ID: "custom", Label: "自定义兼容接口", DefaultURL: ""},
}

// providerDefaultURL returns the default gateway URL for providerID, or "".
func providerDefaultURL(providerID string) string {
	for _, p := range KnownProviders {
		if p.ID == providerID {
			return p.DefaultURL
		}
	}
	return ""
}

func isKnownDefaultURL(url string) bool {
	u := strings.TrimSpace(url)
	if u == "" {
		return true
	}
	for _, p := range KnownProviders {
		if p.DefaultURL != "" && p.DefaultURL == u {
			return true
		}
	}
	return false
}

// ModelOption is one model returned by GET /api/models or POST /api/models/refresh.
type ModelOption struct {
	ID     string
	Name   string
	Source string
}

// ModuleStatus is one entry of /api/health wiring status shown in About.
type ModuleStatus struct {
	Name   string
	OK     bool
	Detail string
}

// SettingsState is the authoritative settings view model populated strictly
// from server responses (never guessed on the frontend).
type SettingsState struct {
	// Model connection
	Provider              string
	GatewayURL            string
	Model                 string
	APIKeyConfigured      bool
	CredentialPersistence string // "os" | "session" | "none"
	Models                []ModelOption
	GatewayOK             bool
	GatewayError          string

	Loading          bool
	Saving           bool
	RefreshingModels bool
	VerifyingModel   bool
	VerifyDone       bool
	VerifyOK         bool
	VerifyModelID    string
	VerifyMessage    string
	ModelNotice      string
	ModelError       string

	// Approval
	ApprovalMode   string // "smart" | "ask" | "yolo"
	SavingApproval bool
	ApprovalNotice string
	ApprovalError  string

	// About
	Version        string
	Kernel         string
	KernelVersion  string
	DataRoot       string
	WorkspaceRoot  string
	Wiring         []ModuleStatus
	Errors         []string
	CheckingUpdate bool
	UpdateChecked  bool
	UpdateStatus   string // "current" | "available" | "unavailable" | "unsupported"
	LatestVersion  string
	ReleaseURL     string
	CheckedAt      string
	UpdateStale    bool
	UpdateError    string
}

func settingsStateEqual(a, b SettingsState) bool {
	return a.Provider == b.Provider &&
		a.GatewayURL == b.GatewayURL &&
		a.Model == b.Model &&
		a.APIKeyConfigured == b.APIKeyConfigured &&
		a.CredentialPersistence == b.CredentialPersistence &&
		slices.Equal(a.Models, b.Models) &&
		a.GatewayOK == b.GatewayOK &&
		a.GatewayError == b.GatewayError &&
		a.Loading == b.Loading &&
		a.Saving == b.Saving &&
		a.RefreshingModels == b.RefreshingModels &&
		a.VerifyingModel == b.VerifyingModel &&
		a.VerifyDone == b.VerifyDone &&
		a.VerifyOK == b.VerifyOK &&
		a.VerifyModelID == b.VerifyModelID &&
		a.VerifyMessage == b.VerifyMessage &&
		a.ModelNotice == b.ModelNotice &&
		a.ModelError == b.ModelError &&
		a.ApprovalMode == b.ApprovalMode &&
		a.SavingApproval == b.SavingApproval &&
		a.ApprovalNotice == b.ApprovalNotice &&
		a.ApprovalError == b.ApprovalError &&
		a.Version == b.Version &&
		a.Kernel == b.Kernel &&
		a.KernelVersion == b.KernelVersion &&
		a.DataRoot == b.DataRoot &&
		a.WorkspaceRoot == b.WorkspaceRoot &&
		slices.Equal(a.Wiring, b.Wiring) &&
		slices.Equal(a.Errors, b.Errors) &&
		a.CheckingUpdate == b.CheckingUpdate &&
		a.UpdateChecked == b.UpdateChecked &&
		a.UpdateStatus == b.UpdateStatus &&
		a.LatestVersion == b.LatestVersion &&
		a.ReleaseURL == b.ReleaseURL &&
		a.CheckedAt == b.CheckedAt &&
		a.UpdateStale == b.UpdateStale &&
		a.UpdateError == b.UpdateError
}

// CredentialPersistenceLabel returns the plain Chinese description of the
// server-reported credential persistence state.
func CredentialPersistenceLabel(configured bool, persistence string) string {
	if !configured || persistence == "" || persistence == "none" {
		return "未配置"
	}
	switch persistence {
	case "os":
		return "已配置 · 已用 DPAPI 安全保存"
	case "session":
		return "已配置 · 仅本次有效（未落盘）"
	default:
		return "已配置（" + persistence + "）"
	}
}

func credentialTone(configured bool, persistence string) components.Tone {
	if !configured || persistence == "" || persistence == "none" {
		return components.ToneMuted
	}
	if persistence == "os" {
		return components.ToneSuccess
	}
	return components.ToneRunning
}

// settingsDialog renders the native Settings modal (ui.Dialog handles Escape
// dismissal and restores focus to the trigger button automatically).
func settingsDialog(m *Model, a Actions) {
	ui.Dialog(m.SettingsOpen, func(panel ui.Element) {
		panel.Label("设置").Style(
			s.Width(920), s.MaxWidth(960), s.Height(640), s.MaxHeight(720),
			s.Padding(0), s.Background(components.SurfaceColor),
			s.Radius(components.RadiusLg), s.BorderWidth(1), s.BorderColor(components.LineColor),
		)

		ui.Column().Style(s.Width(s.Fill), s.Height(s.Fill), s.MinWidth(0), s.MinHeight(0)).Children(func() {
			// Header
			ui.Row().Style(components.HRow, s.Padding(14, 18), s.Shrink(0)).Children(func() {
				ui.Text("设置").Style(s.FontSize(18), s.FontWeight(s.Bold), s.TextColor(components.TextColor))
				ui.Spacer()
				components.Button("关闭", func() { m.CloseSettings() })
			})
			components.Rule()

			// Body: left rail (8 sections) + right scrollable content
			ui.Row().Style(s.Grow(1), s.MinWidth(0), s.MinHeight(0), s.Align(s.Stretch)).Children(func() {
				settingsSidebar(m)
				verticalRule()
				ui.ScrollView().Style(s.Grow(1), s.MinWidth(0), s.MinHeight(0)).Children(func() {
					ui.Column().Style(s.Padding(18, 22), s.Gap(14), s.MinWidth(0), s.Width(s.Fill)).Children(func() {
						ui.Show(func() bool { return m.SettingsSection.Get() == SettingsModel }, func() {
							settingsModelSection(m, a)
						})
						ui.Show(func() bool { return m.SettingsSection.Get() == SettingsApproval }, func() {
							settingsApprovalSection(m, a)
						})
						ui.Show(func() bool { return m.SettingsSection.Get() == SettingsAbout }, func() {
							settingsAboutSection(m, a)
						})
						for _, item := range SettingsSections {
							if item.Active {
								continue
							}
							sec := item
							ui.Show(func() bool { return m.SettingsSection.Get() == sec.Section }, func() {
								settingsNextStageSection(sec)
							})
						}
					})
				})
			})
		})
	})
}

func settingsSidebar(m *Model) {
	ui.Column().Style(
		s.Width(196), s.Shrink(0), s.Background(components.SideColor),
		s.Padding(12, 10), s.Gap(4),
	).Children(func() {
		for _, item := range SettingsSections {
			sec := item
			selected := func() bool { return m.SettingsSection.Get() == sec.Section }
			ui.Button("").Label(sec.Label).Selected(selected).OnClick(func() {
				m.SettingsSection.Set(sec.Section)
			}).Style(
				s.Direction(s.Horizontal), s.Align(s.Center), s.Justify(s.Start), s.Gap(6),
				s.Padding(8, 10), s.Radius(components.RadiusSm), s.Width(s.Fill),
				s.Background(s.Transparent), s.BorderWidth(0),
				s.Hover(s.Background(components.HoverColor)),
				s.When(selected, s.Background(components.PressedColor)),
			).Children(func() {
				ui.Text(sec.Label).Style(
					s.FontSize(13), s.FontWeight(s.Semibold),
					s.TextColor(func() s.Color {
						if !sec.Active {
							return components.Text3Color
						}
						return components.TextColor
					}),
					s.Grow(1),
				)
				if !sec.Active {
					ui.Text("下阶段").Style(s.FontSize(11), s.TextColor(components.Text3Color))
				}
			})
		}
	})
}

func settingsModelSection(m *Model, a Actions) {
	st := func() SettingsState { return m.Settings.Get() }

	ui.Text("模型连接").Style(s.FontSize(17), s.FontWeight(s.Bold), s.TextColor(components.TextColor))
	components.Muted("配置服务商、网关地址与 API Key。API Key 只写不读，不会回显或写入日志。")

	// Status summary card (reflects server-returned state)
	components.Card(func() {
		ui.Row().Style(components.HRow).Children(func() {
			ui.Text("当前默认模型：").Style(s.FontSize(13), s.TextColor(components.Text2Color))
			ui.Text(func() string {
				if cur := st().Model; cur != "" {
					return cur
				}
				return "未选择"
			}).Style(s.Font(components.FontMono), s.FontSize(13), s.FontWeight(s.Semibold), s.TextColor(components.TextColor))
		})
		ui.Row().Style(components.HRow).Children(func() {
			ui.Text("密钥状态：").Style(s.FontSize(13), s.TextColor(components.Text2Color))
			components.DynamicStatus(
				func() string {
					cur := st()
					return CredentialPersistenceLabel(cur.APIKeyConfigured, cur.CredentialPersistence)
				},
				func() components.Tone {
					cur := st()
					return credentialTone(cur.APIKeyConfigured, cur.CredentialPersistence)
				},
			)
		})
	})

	// Inline notices / errors (never clears inputs on error)
	ui.Show(func() bool { return st().ModelError != "" }, func() {
		inlineMessage(func() string { return st().ModelError }, components.ToneDanger)
	})
	ui.Show(func() bool { return st().ModelNotice != "" }, func() {
		inlineMessage(func() string { return st().ModelNotice }, components.ToneSuccess)
	})

	// Provider & Gateway URL
	components.Card(func() {
		components.SectionLabel("服务商与网关地址")
		providerIDs := make([]string, 0, len(KnownProviders))
		for _, p := range KnownProviders {
			providerIDs = append(providerIDs, p.ID)
		}
		ui.SelectNamed(m.SettingsProvider, func() []string {
			cur := m.SettingsProvider.Get()
			if cur != "" && !slices.Contains(providerIDs, cur) {
				return append(slices.Clone(providerIDs), cur)
			}
			return providerIDs
		}, func(id string) string {
			for _, p := range KnownProviders {
				if p.ID == id {
					return p.Label + " (" + p.ID + ")"
				}
			}
			return id
		}).Label("服务商").OnChange(func() {
			nextProv := m.SettingsProvider.Peek()
			if def := providerDefaultURL(nextProv); def != "" && isKnownDefaultURL(m.SettingsGatewayURL.Peek()) {
				m.SettingsGatewayURL.Set(def)
			}
		}).Style(s.Width(s.Fill))

		ui.TextInput(m.SettingsGatewayURL).
			Placeholder("https://api.openai.com/v1").
			Label("网关地址").
			Style(s.Width(s.Fill))

		ui.Row().Style(components.HRow).Children(func() {
			saveConn := components.PrimaryButton("保存连接", func() {
				if a.OnSaveConnection != nil {
					// Preserve existing key when saving provider/gateway only.
					a.OnSaveConnection(m.SettingsProvider.Peek(), strings.TrimSpace(m.SettingsGatewayURL.Peek()), nil)
				}
			})
			saveConn.Disabled(func() bool { return st().Saving })
			components.Muted("仅保存服务商与地址，保留现有密钥。")
		})
	})

	// Write-only API Key card with separated Save / Replace / Clear operations
	components.Card(func() {
		components.SectionLabel("API Key（只写不读）")
		ui.TextInput(m.SettingsAPIKey).
			Password(true).
			Placeholder("输入 API Key（提交后清空，绝不回显）").
			Label("API Key").
			Style(s.Width(s.Fill))

		ui.Row().Style(components.HRow).Children(func() {
			// Save new key (when not configured) or Replace key (when already configured)
			ui.Show(func() bool { return !st().APIKeyConfigured }, func() {
				btn := components.PrimaryButton("保存密钥", func() {
					key := strings.TrimSpace(m.SettingsAPIKey.Peek())
					if key == "" || a.OnSaveConnection == nil {
						return
					}
					a.OnSaveConnection(m.SettingsProvider.Peek(), strings.TrimSpace(m.SettingsGatewayURL.Peek()), &key)
				})
				btn.Disabled(func() bool { return st().Saving || strings.TrimSpace(m.SettingsAPIKey.Get()) == "" })
			}, func() {
				btn := components.PrimaryButton("替换密钥", func() {
					key := strings.TrimSpace(m.SettingsAPIKey.Peek())
					if key == "" || a.OnSaveConnection == nil {
						return
					}
					a.OnSaveConnection(m.SettingsProvider.Peek(), strings.TrimSpace(m.SettingsGatewayURL.Peek()), &key)
				})
				btn.Disabled(func() bool { return st().Saving || strings.TrimSpace(m.SettingsAPIKey.Get()) == "" })
			})

			clearBtn := components.Button("清除密钥", func() {
				if a.OnSaveConnection != nil {
					empty := ""
					a.OnSaveConnection(m.SettingsProvider.Peek(), strings.TrimSpace(m.SettingsGatewayURL.Peek()), &empty)
				}
			})
			clearBtn.Disabled(func() bool { return st().Saving || !st().APIKeyConfigured })
		})
	})

	// Model catalog & manual verification
	components.Card(func() {
		ui.Row().Style(components.HRow).Children(func() {
			components.SectionLabel("可用模型目录")
			ui.Spacer()
			refreshBtn := components.Button("刷新模型", func() {
				if a.OnRefreshModels != nil {
					a.OnRefreshModels()
				}
			})
			refreshBtn.Disabled(func() bool { return st().RefreshingModels || st().Saving })
		})

		ui.Show(func() bool { return st().GatewayError != "" }, func() {
			inlineMessage(func() string { return "网关提示：" + st().GatewayError }, components.ToneRunning)
		})

		modelsMemo := ui.NewMemoFunc(func() []ModelOption { return m.Settings.Get().Models }, slices.Equal[[]ModelOption])
		ui.Show(func() bool { return len(modelsMemo.Get()) == 0 }, func() {
			components.Muted("暂无目录模型；请先保存连接并点击「刷新模型」，或在下方输入手动模型 ID 并验证。")
		}, func() {
			ui.Column().Style(s.Gap(4), s.MinWidth(0)).Children(func() {
				ui.For(modelsMemo, func(item ModelOption) string { return item.ID }, func(item ModelOption) {
					modelID := item.ID
					isCurrent := func() bool { return m.Settings.Get().Model == modelID }
					ui.Row().Style(components.HRow, s.Padding(4, 6), s.Radius(components.RadiusSm),
						s.When(isCurrent, s.Background(components.PressedColor))).Children(func() {
						ui.Text(modelID).Style(s.Font(components.FontMono), s.FontSize(13), s.TextColor(components.TextColor), s.Grow(1), s.SingleLine(true))
						ui.Show(isCurrent, func() {
							components.Badge("当前默认", components.ToneSuccess)
						}, func() {
							btn := components.Button("设为默认", func() {
								if a.OnSelectModel != nil {
									a.OnSelectModel(modelID)
								}
							})
							btn.Label("设为默认 " + modelID)
							btn.Disabled(func() bool { return st().Saving })
						})
					})
				})
			})
		})

		components.Rule()
		components.SectionLabel("手动模型 ID 与显式验证")
		components.Muted("如果目标模型不在目录里，请先验证再设为默认。注意：验证会发起一次简短推理请求，可能消耗账号额度。")
		ui.Row().Style(components.HRow).Children(func() {
			ui.TextInput(m.SettingsManualModel).
				Placeholder("例如：gpt-4.1-mini 或 deepseek-chat").
				Label("手动模型 ID").
				Style(s.Grow(1), s.MinWidth(0))
			verifyBtn := components.Button("验证模型", func() {
				id := strings.TrimSpace(m.SettingsManualModel.Peek())
				if id != "" && a.OnVerifyModel != nil {
					a.OnVerifyModel(id)
				}
			})
			verifyBtn.Disabled(func() bool { return st().VerifyingModel || strings.TrimSpace(m.SettingsManualModel.Get()) == "" })

			useBtn := components.PrimaryButton("使用手动模型", func() {
				id := strings.TrimSpace(m.SettingsManualModel.Peek())
				if id != "" && a.OnSelectModel != nil {
					a.OnSelectModel(id)
				}
			})
			useBtn.Disabled(func() bool { return st().Saving || strings.TrimSpace(m.SettingsManualModel.Get()) == "" })
		})

		ui.Show(func() bool { return st().VerifyDone }, func() {
			ui.Row().Style(components.HRow).Children(func() {
				components.DynamicStatus(
					func() string {
						cur := st()
						if cur.VerifyOK {
							return "验证通过（" + cur.VerifyModelID + "）：" + cur.VerifyMessage
						}
						return "验证未通过（" + cur.VerifyModelID + "）：" + cur.VerifyMessage
					},
					func() components.Tone {
						if st().VerifyOK {
							return components.ToneSuccess
						}
						return components.ToneDanger
					},
				)
			})
		})
	})
}

type approvalModeOption struct {
	Key   string
	Title string
	Desc  string
}

var approvalModeOptions = []approvalModeOption{
	{Key: "smart", Title: "智能审批（smart）", Desc: "只读检索与低风险操作自动放行，文件修改、命令执行和外部动作需要确认。"},
	{Key: "ask", Title: "逐项确认（ask）", Desc: "所有工具调用在执行前都弹出审批，适合高敏项目与严格审计。"},
	{Key: "yolo", Title: "自动放行（yolo）", Desc: "常规工具自动放行以减少打断；硬阻断规则与前台桌面接管仍受服务端保护。"},
}

func settingsApprovalSection(m *Model, a Actions) {
	st := func() SettingsState { return m.Settings.Get() }

	ui.Text("审批模式").Style(s.FontSize(17), s.FontWeight(s.Bold), s.TextColor(components.TextColor))
	components.Muted("设置工具执行的默认审批档位。所有修改均以服务端返回为准，硬阻断与前台接管策略由服务端强制执行。")

	ui.Show(func() bool { return st().ApprovalError != "" }, func() {
		inlineMessage(func() string { return st().ApprovalError }, components.ToneDanger)
	})
	ui.Show(func() bool { return st().ApprovalNotice != "" }, func() {
		inlineMessage(func() string { return st().ApprovalNotice }, components.ToneSuccess)
	})

	components.Card(func() {
		ui.Row().Style(components.HRow).Children(func() {
			ui.Text("当前生效模式：").Style(s.FontSize(13), s.TextColor(components.Text2Color))
			ui.Text(func() string { return approvalModeLabel(st().ApprovalMode) }).
				Style(s.FontSize(13), s.FontWeight(s.Semibold), s.TextColor(components.TextColor))
		})
	})

	ui.Column().Style(s.Gap(8), s.MinWidth(0)).Children(func() {
		for _, opt := range approvalModeOptions {
			mode := opt
			selected := func() bool { return st().ApprovalMode == mode.Key }
			btn := ui.Button("").Label(mode.Title).Selected(selected).OnClick(func() {
				if a.OnSetApprovalMode != nil {
					a.OnSetApprovalMode(mode.Key)
				}
			}).Disabled(func() bool { return st().SavingApproval }).Style(
				s.Direction(s.Vertical), s.Align(s.Start), s.Justify(s.Start), s.Gap(4),
				s.Padding(12, 14), s.Radius(components.RadiusMd), s.Width(s.Fill),
				s.Background(components.SurfaceColor), s.BorderWidth(1), s.BorderColor(components.LineColor),
				s.Hover(s.Background(components.Surface2Color)),
				s.When(selected, s.BorderColor(components.AccentColor), s.Background(components.AccentSoftColor)),
			).Children(func() {
				ui.Row().Style(components.HRow).Children(func() {
					ui.Text(mode.Title).Style(s.FontSize(14), s.FontWeight(s.Semibold), s.TextColor(components.TextColor))
					ui.Show(selected, func() {
						components.Badge("已生效", components.ToneSuccess)
					})
				})
				ui.Text(mode.Desc).Style(s.FontSize(12), s.TextColor(components.Text2Color))
			})
			_ = btn
		}
	})
}

func approvalModeLabel(mode string) string {
	switch mode {
	case "ask":
		return "逐项确认（ask）"
	case "yolo":
		return "自动放行（yolo）"
	case "smart":
		return "智能审批（smart）"
	default:
		if mode == "" {
			return "未加载"
		}
		return mode
	}
}

func settingsAboutSection(m *Model, a Actions) {
	st := func() SettingsState { return m.Settings.Get() }

	ui.Text("关于 AgentFusion").Style(s.FontSize(17), s.FontWeight(s.Bold), s.TextColor(components.TextColor))

	components.Card(func() {
		aboutRow("应用版本", func() string { return nonEmptyOrDash(st().Version) })
		aboutRow("内核", func() string {
			cur := st()
			if cur.Kernel == "" {
				return "—"
			}
			// Avoid duplicate version numbers if kernel already carries the version string.
			if cur.KernelVersion != "" && !strings.Contains(cur.Kernel, cur.KernelVersion) && cur.KernelVersion != cur.Version {
				return cur.Kernel + " (" + cur.KernelVersion + ")"
			}
			return cur.Kernel
		})
		aboutRow("数据根目录", func() string { return nonEmptyOrDash(st().DataRoot) })
		aboutRow("默认工作区", func() string { return nonEmptyOrDash(st().WorkspaceRoot) })
	})

	components.Card(func() {
		components.SectionLabel("模块就绪状态（/api/health）")
		wiringMemo := ui.NewMemoFunc(func() []ModuleStatus { return m.Settings.Get().Wiring }, slices.Equal[[]ModuleStatus])
		ui.Show(func() bool { return len(wiringMemo.Get()) == 0 }, func() {
			components.Muted("尚未加载模块状态。")
		}, func() {
			ui.Column().Style(s.Gap(4), s.MinWidth(0)).Children(func() {
				ui.For(wiringMemo, func(ms ModuleStatus) string { return ms.Name }, func(ms ModuleStatus) {
					ui.Row().Style(components.HRow).Children(func() {
						tone := components.ToneSuccess
						lbl := "就绪"
						if !ms.OK {
							tone = components.ToneDanger
							lbl = "异常"
						}
						ui.Text(ms.Name).Style(s.Font(components.FontMono), s.FontSize(12), s.TextColor(components.TextColor), s.Width(140))
						components.Status(lbl, tone)
						if ms.Detail != "" {
							ui.Text(ms.Detail).Style(s.FontSize(12), s.TextColor(components.Text2Color))
						}
					})
				})
			})
		})

		errorsMemo := ui.NewMemoFunc(func() []string { return m.Settings.Get().Errors }, slices.Equal[[]string])
		ui.Show(func() bool { return len(errorsMemo.Get()) > 0 }, func() {
			components.Rule()
			components.SectionLabel("模块错误")
			ui.Column().Style(s.Gap(4), s.MinWidth(0)).Children(func() {
				ui.For(errorsMemo, func(e string) string { return e }, func(e string) {
					ui.Text(e).Selectable().Style(s.FontSize(12), s.TextColor(components.RedColor))
				})
			})
		})
	})

	// Explicit update check only (never auto-pops)
	components.Card(func() {
		ui.Row().Style(components.HRow).Children(func() {
			components.SectionLabel("版本更新")
			ui.Spacer()
			btn := components.Button("检查更新", func() {
				if a.OnCheckUpdate != nil {
					a.OnCheckUpdate()
				}
			})
			btn.Disabled(func() bool { return st().CheckingUpdate })
		})
		ui.Text(func() string {
			cur := st()
			if cur.CheckingUpdate {
				return "正在检查公开发布版本…"
			}
			if cur.UpdateError != "" {
				return "检查失败：" + cur.UpdateError
			}
			if !cur.UpdateChecked {
				return "仅在手动点击「检查更新」时查询官方发布页，不会自动弹窗或后台下载。"
			}
			switch cur.UpdateStatus {
			case "current":
				return "当前已是最新版本。"
			case "available":
				return fmt.Sprintf("发现新版本 %s，可前往官方发布页下载。", cur.LatestVersion)
			case "unsupported":
				return "当前构建版本不支持自动比对更新。"
			default:
				return "暂时无法获取发布版本信息。"
			}
		}).Style(s.FontSize(13), s.TextColor(components.Text2Color))
		ui.Show(func() bool { return st().UpdateChecked && st().ReleaseURL != "" }, func() {
			ui.Dynamic(func() {
				if u := st().ReleaseURL; u != "" {
					ui.Link("打开发布页", u).Style(s.FontSize(13))
				}
			})
		})
	})
}

func settingsNextStageSection(sec SettingsSectionItem) {
	ui.Text(sec.Label).Style(s.FontSize(17), s.FontWeight(s.Bold), s.TextColor(components.TextColor))
	components.Card(func() {
		components.Status("下一阶段", components.ToneMuted)
		ui.Text(sec.Summary).Style(s.FontSize(14), s.TextColor(components.Text2Color))
		components.Muted("本阶段只交付真实接通后端的设置项（模型连接、审批、关于），不放置假开关。")
	})
}

func aboutRow(label string, value func() string) {
	ui.Row().Style(components.HRow).Children(func() {
		ui.Text(label).Style(s.FontSize(13), s.TextColor(components.Text3Color), s.Width(110), s.Shrink(0))
		ui.Text(value).Selectable().Style(s.Font(components.FontMono), s.FontSize(13), s.TextColor(components.TextColor), s.Grow(1))
	})
}

func nonEmptyOrDash(v string) string {
	if strings.TrimSpace(v) == "" {
		return "—"
	}
	return v
}

func inlineMessage(text func() string, tone components.Tone) {
	ui.Row().Style(
		s.Direction(s.Horizontal), s.Align(s.Center), s.Gap(8),
		s.Background(components.ToneSoft(tone)), s.Padding(8, 10),
		s.Radius(components.RadiusSm), s.Shrink(0),
	).Children(func() {
		components.Dot(tone)
		ui.Text(text).Selectable().Style(s.FontSize(13), s.TextColor(components.ToneColor(tone)), s.Grow(1), s.MinWidth(0))
	})
}
