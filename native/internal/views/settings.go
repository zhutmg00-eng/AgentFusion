package views

import (
	"fmt"
	"reflect"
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
	{Section: SettingsSubagents, Label: "子代理", Active: true, Summary: "内置与自定义子代理档案：工具范围、只读标记、模型与思考强度"},
	{Section: SettingsSkills, Label: "技能", Active: true, Summary: "已加载技能、来源路径与技能提案的审核采纳"},
	{Section: SettingsMemory, Label: "记忆", Active: true, Summary: "持久记忆条目的检索、新增、置顶与删除"},
	{Section: SettingsExtensions, Label: "扩展", Active: true, Summary: "MCP 服务器与插件的连接状态、工具数量和重载"},
	{Section: SettingsAutomation, Label: "桌面自动化", Active: true, Summary: "浏览器与桌面驱动的可用状态、紧急停止与恢复"},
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

// AuxSettingsSubmit 是设置在保存辅助模型表单时传给 Controller 的纯数据载荷（BUG-05）。
type AuxSettingsSubmit struct {
	ModelID                 string
	RecapEnabled            bool
	ReflectionEnabled       bool
	IdleDelayMinutes        int
	DisplayIntervalHours    int
	PriceInput, PriceOutput string
	MoneyLimitText          string // 空串表示不限制金额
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

	// Aux model settings (03-aux-model / BUG-05)
	AuxModel                      string
	AuxRecapEnabled               bool
	AuxReflectionEnabled          bool
	AuxIdleMinutes                int
	AuxDisplayHours               int
	AuxMoneyLimit                 string
	AuxPriceInput, AuxPriceOutput string
	AuxSpentInput                 int
	AuxSpentOutput                int
	AuxSpentCalls                 int
	AuxSpentCost                  float64
	AuxCostKnown                  bool
	SavingAux                     bool
	AuxNotice                     string
	AuxError                      string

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

	// Subagents / Skills / Memory / Extensions / Automation (wired sections)
	Subagents        []SubagentProfile
	SubagentsError   string
	Skills           []SkillInfo
	SkillsError      string
	SkillProposals   []SkillProposal
	SkillReport      *SkillReport
	SkillsBusy       bool // any skills write in flight (review/adopt/scan)
	SkillsNotice     string
	MemoryEntries    []MemoryEntry
	MemoryStats      *MemoryStats
	MemoryError      string
	MemoryBusy       bool // memory write in flight (add/edit/pin/delete)
	MemoryNotice     string
	MCP              *MCPSnapshot
	Plugins          *PluginSnapshot
	ExtensionsError  string
	ExtensionsBusy   bool // mcp/plugin reload in flight
	ExtensionsNotice string
	Automation       *AutomationStatus
	AutomationError  string
	AutomationBusy   bool
	AutomationNotice string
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
		a.AuxModel == b.AuxModel &&
		a.AuxRecapEnabled == b.AuxRecapEnabled &&
		a.AuxReflectionEnabled == b.AuxReflectionEnabled &&
		a.AuxIdleMinutes == b.AuxIdleMinutes &&
		a.AuxDisplayHours == b.AuxDisplayHours &&
		a.AuxMoneyLimit == b.AuxMoneyLimit && a.AuxPriceInput == b.AuxPriceInput && a.AuxPriceOutput == b.AuxPriceOutput &&
		a.AuxSpentInput == b.AuxSpentInput &&
		a.AuxSpentOutput == b.AuxSpentOutput &&
		a.AuxSpentCalls == b.AuxSpentCalls &&
		a.AuxSpentCost == b.AuxSpentCost &&
		a.AuxCostKnown == b.AuxCostKnown &&
		a.SavingAux == b.SavingAux &&
		a.AuxNotice == b.AuxNotice &&
		a.AuxError == b.AuxError &&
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
		a.UpdateError == b.UpdateError &&
		// Wired sections
		slices.EqualFunc(a.Subagents, b.Subagents, subagentProfileEqual) &&
		a.SubagentsError == b.SubagentsError &&
		slices.Equal(a.Skills, b.Skills) &&
		a.SkillsError == b.SkillsError &&
		slices.EqualFunc(a.SkillProposals, b.SkillProposals, skillProposalEqual) &&
		reflect.DeepEqual(a.SkillReport, b.SkillReport) &&
		a.SkillsBusy == b.SkillsBusy &&
		a.SkillsNotice == b.SkillsNotice &&
		slices.EqualFunc(a.MemoryEntries, b.MemoryEntries, memoryEntryEqual) &&
		reflect.DeepEqual(a.MemoryStats, b.MemoryStats) &&
		a.MemoryError == b.MemoryError &&
		a.MemoryBusy == b.MemoryBusy &&
		a.MemoryNotice == b.MemoryNotice &&
		reflect.DeepEqual(a.MCP, b.MCP) &&
		reflect.DeepEqual(a.Plugins, b.Plugins) &&
		a.ExtensionsError == b.ExtensionsError &&
		a.ExtensionsBusy == b.ExtensionsBusy &&
		a.ExtensionsNotice == b.ExtensionsNotice &&
		reflect.DeepEqual(a.Automation, b.Automation) &&
		a.AutomationError == b.AutomationError &&
		a.AutomationBusy == b.AutomationBusy &&
		a.AutomationNotice == b.AutomationNotice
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
		return components.TonePending
	}
	if persistence == "os" {
		return components.ToneDone
	}
	return components.ToneRunning
}

// settingsDialog renders the native Settings modal (ui.Dialog handles Escape
// dismissal and restores focus to the trigger button automatically).
//
// 版式对照 mission-fluent 04-settings / 04b-settings-approval（Windows 设置应用）：
// 左侧分区导航（8 区，选中竖条滑动），右侧分区标题 + 分组小标题 + SettingsCard 行。
// 弹窗出现时从 0.96 缩放并淡入（motionDialog）；切换分区时内容原地淡入上移、旧区淡出。
func settingsDialog(m *Model, a Actions) {
	ui.Dialog(m.SettingsOpen, func(panel ui.Element) {
		panel.Label("设置").Style(
			s.Width(settingsDialogWidth), s.MaxWidth(settingsDialogMaxWidth), s.Height(settingsDialogHeight), s.MaxHeight(settingsDialogMaxHeight),
			s.Padding(0), s.Background(components.LayerColor),
			s.Radius(components.RadiusOverlay), s.BorderWidth(1), s.BorderColor(components.CardStrokeColor),
			components.ShadowDialog, s.Overflow(s.Clip),
			motionDialog,
		)

		ui.Row().Style(s.Width(s.Fill), s.Height(s.Fill), s.MinWidth(0), s.MinHeight(0), s.Align(s.Stretch)).Children(func() {
			// 左：标题 + 分区导航，画在 Mica 色上（与主窗口左栏同层级）。
			ui.Column().Style(
				s.Width(settingsNavWidth), s.Shrink(0), s.Background(components.MicaColor),
				s.Padding(components.SpaceXL, components.PadRowX, components.SpaceM, components.PadRowX), s.Gap(components.SpaceM),
			).Children(func() {
				ui.Row().Style(components.HRow, s.PaddingLeft(components.PadOptionX-components.PadRowX+components.SpaceXS)).Children(func() {
					components.Icon(components.IconSettings, components.IconLg, components.TextColor)
					components.Subtitle("设置")
				})
				settingsSidebar(m, a)
			})

			// 右：分区内容（可滚动），右上角关闭。
			ui.Column().Style(s.Grow(1), s.MinWidth(0), s.MinHeight(0)).Children(func() {
				ui.Row().Style(components.HRow, s.Shrink(0), s.Padding(components.SpaceM, components.SpaceM, 0, components.PadPageX)).Children(func() {
					ui.Spacer()
					components.IconButton("关闭", components.IconDismiss, func() { m.CloseSettings() })
				})
				ui.ScrollView().Style(s.Grow(1), s.MinWidth(0), s.MinHeight(0)).Children(func() {
					ui.ZStack().Style(s.Width(s.Fill), s.MinWidth(0), s.Align(s.Stretch), s.Justify(s.Start)).Children(func() {
						for _, item := range SettingsSections {
							sec := item
							ui.Show(func() bool { return m.SettingsSection.Get() == sec.Section }, func() {
								ui.Column().Style(
									s.Padding(0, components.PadPageX, components.Space3XL, components.PadPageX),
									s.Gap(components.SpaceS), s.MinWidth(0), s.Width(s.Fill),
									components.MotionAppear,
								).Children(func() {
									switch sec.Section {
									case SettingsModel:
										settingsModelSection(m, a)
									case SettingsApproval:
										settingsApprovalSection(m, a)
									case SettingsSubagents:
										settingsSubagentsSection(m, a)
									case SettingsSkills:
										settingsSkillsSection(m, a)
									case SettingsMemory:
										settingsMemorySection(m, a)
									case SettingsExtensions:
										settingsExtensionsSection(m, a)
									case SettingsAutomation:
										settingsAutomationSection(m, a)
									case SettingsAbout:
										settingsAboutSection(m, a)
									default:
										settingsNextStageSection(sec)
									}
								})
							})
						}
					})
				})
			})
		})
	})
}

// settingsSectionIcon 是分区导航与占位卡片的图标（装饰；可访问名是分区名）。
func settingsSectionIcon(sec SettingsSection) components.IconName {
	switch sec {
	case SettingsModel:
		return components.IconCloud
	case SettingsApproval:
		return components.IconShield
	case SettingsSubagents:
		return components.IconBranch
	case SettingsSkills:
		return components.IconSkill
	case SettingsMemory:
		return components.IconMemory
	case SettingsExtensions:
		return components.IconExtension
	case SettingsAutomation:
		return components.IconAutomation
	case SettingsAbout:
		return components.IconInfo
	default:
		return components.IconSettings
	}
}

// settingsSidebar 是左侧分区导航。点击分区只切换选中项并通知入口
// （OnSelectSettingsSection，由入口按需预取该区数据）；导航本身不发请求。
func settingsSidebar(m *Model, a Actions) {
	ui.Column().Style(s.Gap(components.GapTight), s.MinWidth(0)).Children(func() {
		for _, item := range SettingsSections {
			sec := item
			selected := func() bool { return m.SettingsSection.Get() == sec.Section }
			ui.Button("").Label(sec.Label).Selected(selected).OnClick(func() {
				m.SettingsSection.Set(sec.Section)
				if a.OnSelectSettingsSection != nil {
					a.OnSelectSettingsSection(sec.Section)
				}
			}).Style(
				components.ListRow,
				s.Position(s.Relative), s.Direction(s.Horizontal), s.Align(s.Center), s.Justify(s.Start), s.Gap(components.SpaceM),
				s.MinHeight(components.NavItemHeight), s.Padding(0, components.PadRowX, 0, components.PadOptionX), s.Width(s.Fill),
				s.When(selected, components.ListRowSelected),
			).Children(func() {
				tint := components.TextColor
				if !sec.Active {
					tint = components.Text3Color
				}
				components.NavigationIcon(settingsSectionIcon(sec.Section), selected, tint)
				ui.Text(sec.Label).Style(
					s.FontSize(components.FontSizeBody), s.TextColor(tint), s.Grow(1), s.SingleLine(true), s.MinWidth(0),
					s.When(selected, s.FontWeight(s.Semibold)),
				)
				if !sec.Active {
					components.Tag("下阶段").Style(s.FontSize(components.FontSizeMonoSmall), s.TextColor(components.Text3Color))
				}
			})
		}
	})
}

// settingsPageTitle 是分区大标题 + 一句说明。
func settingsPageTitle(title, desc string) {
	ui.Column().Style(s.Gap(components.SpaceXS), s.PaddingBottom(components.SpaceS)).Children(func() {
		components.Title(title)
		if desc != "" {
			ui.Text(desc).Style(s.FontSize(components.FontSizeBody), s.LineHeight(components.LineHeightBody), s.TextColor(components.Text2Color))
		}
	})
}

// settingsGroupHeader 是 Windows 设置的分组小标题（BodyStrong），可带右侧操作。
func settingsGroupHeader(title string, trailing func()) {
	ui.Row().Style(components.HRow, s.PaddingTop(components.SpaceL), s.PaddingBottom(components.GapTight), s.MinHeight(components.ControlHeight+components.SpaceL)).Children(func() {
		components.BodyStrong(title)
		if trailing != nil {
			ui.Spacer()
			trailing()
		}
	})
}

// settingsCardWithBody 是常开的 SettingsCard：上面是标准设置行（图标 + 标题/说明 + 右侧小件），
// 下面用分隔线隔出一块内容区（输入、列表、按钮）。与 Expander 同面同圆角，但内容常驻：
// 只写密钥和模型目录必须一眼可见，不藏在折叠里。
func settingsCardWithBody(icon components.IconName, header, desc string, trailing func(), body func()) {
	ui.Column().Style(components.CardSurface, s.Gap(0), s.MinWidth(0), s.Shrink(0), s.Overflow(s.Clip)).Children(func() {
		ui.Row().Style(components.HRow, s.Gap(components.SpaceL), s.Padding(components.SpaceM, components.PadCardX), s.MinHeight(64)).Children(func() {
			components.Icon(icon, components.IconLg, components.TextColor)
			ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(components.GapTight)).Children(func() {
				components.BodyText(header)
				if desc != "" {
					components.Caption(desc)
				}
			})
			if trailing != nil {
				ui.Row().Style(components.HRow, s.Shrink(0)).Children(trailing)
			}
		})
		ui.Column().Style(
			s.Padding(components.SpaceM, components.PadCardX, components.PadCardY, components.PadCardX+components.IconLg+components.SpaceL),
			s.Gap(components.SpaceS), s.MinWidth(0),
			s.BorderWidth(1, 0, 0, 0), s.BorderColor(components.DividerColor),
		).Children(body)
	})
}

func settingsModelSection(m *Model, a Actions) {
	st := func() SettingsState { return m.Settings.Get() }
	saveConn := func(key *string) {
		if a.OnSaveConnection != nil {
			a.OnSaveConnection(m.SettingsProvider.Peek(), strings.TrimSpace(m.SettingsGatewayURL.Peek()), key)
		}
	}

	settingsPageTitle("模型连接", "服务商、网关地址与只写密钥；新任务和子代理默认使用这里选中的模型。")

	// 就地结果 / 错误（出错不清空输入）。
	ui.Show(func() bool { return st().ModelError != "" }, func() {
		inlineMessage(func() string { return st().ModelError }, components.ToneFailed)
	})
	ui.Show(func() bool { return st().ModelNotice != "" }, func() {
		inlineMessage(func() string { return st().ModelNotice }, components.ToneDone)
	})

	// ---- 连接 ----
	settingsGroupHeader("连接", func() {
		revert := components.Button("还原", func() {
			cur := m.Settings.Peek()
			if cur.Provider != "" {
				m.SettingsProvider.Set(cur.Provider)
			}
			m.SettingsGatewayURL.Set(cur.GatewayURL)
		})
		revert.Tooltip("放弃未保存的服务商与地址修改")
		revert.Disabled(func() bool {
			cur := st()
			return cur.Saving || (m.SettingsProvider.Get() == cur.Provider && m.SettingsGatewayURL.Get() == cur.GatewayURL)
		})
		save := components.ButtonOf(components.ButtonAccent, "保存连接", components.IconSave, func() {
			// 只保存服务商与地址，保留现有密钥（api_key 省略）。
			saveConn(nil)
		})
		save.Disabled(func() bool { return st().Saving })
	})

	providerIDs := make([]string, 0, len(KnownProviders))
	for _, p := range KnownProviders {
		providerIDs = append(providerIDs, p.ID)
	}
	components.SettingsCard(components.IconCloud, "模型服务商", "选中的服务商决定默认网关地址；保存连接只改服务商与地址，保留现有密钥。", func() {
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
		}).Style(s.Width(settingsControlWidth))
	})
	components.SettingsCard(components.IconGlobe, "网关地址", "OpenAI 兼容 /v1 接口；留空或换服务商时使用其官方地址。", func() {
		ui.TextInput(m.SettingsGatewayURL).
			Placeholder("https://api.openai.com/v1").
			Label("网关地址").
			Style(s.Width(settingsControlWidth), s.Font(components.FontMono), s.FontSize(components.FontSizeCaption))
	})

	// 只写密钥：保持（不填，保存连接即保留）/ 替换（填入后替换）/ 清除。
	settingsCardWithBody(components.IconKey, "API 密钥", "只写不读：保存后不会回显、不写日志；Windows 下用 DPAPI 加密保存。", func() {
		components.DynamicStatusBadge(
			func() string {
				cur := st()
				return CredentialPersistenceLabel(cur.APIKeyConfigured, cur.CredentialPersistence)
			},
			func() components.Tone {
				cur := st()
				return credentialTone(cur.APIKeyConfigured, cur.CredentialPersistence)
			},
		)
	}, func() {
		ui.Row().Style(components.HRow, s.MinWidth(0)).Children(func() {
			ui.TextInput(m.SettingsAPIKey).
				Password(true).
				Placeholder("输入新的 API Key（提交后清空，绝不回显）").
				Label("API Key").
				Style(s.Grow(1), s.MinWidth(0))
			// 未配置：保存密钥；已配置：替换密钥。两者都只在输入非空时可点。
			ui.Show(func() bool { return !st().APIKeyConfigured }, func() {
				btn := components.ButtonOf(components.ButtonAccent, "保存密钥", components.IconKey, func() {
					key := strings.TrimSpace(m.SettingsAPIKey.Peek())
					if key != "" {
						saveConn(&key)
					}
				})
				btn.Disabled(func() bool { return st().Saving || strings.TrimSpace(m.SettingsAPIKey.Get()) == "" })
			}, func() {
				btn := components.ButtonOf(components.ButtonAccent, "替换密钥", components.IconKey, func() {
					key := strings.TrimSpace(m.SettingsAPIKey.Peek())
					if key != "" {
						saveConn(&key)
					}
				})
				btn.Disabled(func() bool { return st().Saving || strings.TrimSpace(m.SettingsAPIKey.Get()) == "" })
			})
			clearBtn := components.DangerButton("清除密钥", func() {
				empty := ""
				saveConn(&empty)
			})
			clearBtn.Disabled(func() bool { return st().Saving || !st().APIKeyConfigured })
		})
		ui.Text(func() string {
			if st().APIKeyConfigured {
				return "保持：留空并点「保存连接」即保留现有密钥；替换：填入新密钥后点「替换密钥」；清除：删除已保存的密钥。"
			}
			return "填入密钥后点「保存密钥」；也可以先保存服务商与地址，稍后再填。"
		}).Style(s.FontSize(components.FontSizeCaption), s.LineHeight(components.LineHeightCaption), s.TextColor(components.Text3Color))
	})

	// ---- 模型 ----
	settingsGroupHeader("模型", nil)

	settingsCardWithBody(components.IconSparkle, "默认模型", "来自服务端模型目录；目录里没有时可手动填写并验证。", func() {
		ui.Text(func() string {
			if cur := st().Model; cur != "" {
				return cur
			}
			return "未选择"
		}).Style(s.Font(components.FontMono), s.FontSize(components.FontSizeCaption), s.TextColor(components.Text2Color), s.SingleLine(true))
		refreshBtn := components.ButtonOf(components.ButtonStandard, "刷新模型", components.IconRefresh, func() {
			if a.OnRefreshModels != nil {
				a.OnRefreshModels()
			}
		})
		refreshBtn.Disabled(func() bool { return st().RefreshingModels || st().Saving })
	}, func() {
		ui.Show(func() bool { return st().GatewayError != "" }, func() {
			inlineMessage(func() string { return "网关提示：" + st().GatewayError }, components.ToneRunning)
		})
		ui.Show(func() bool { return st().RefreshingModels }, func() {
			components.Status("正在刷新模型目录…", components.ToneRunning).Style(components.MotionAppear)
		})

		modelsMemo := ui.NewMemoFunc(func() []ModelOption { return m.Settings.Get().Models }, slices.Equal[[]ModelOption])
		ui.Show(func() bool { return len(modelsMemo.Get()) == 0 }, func() {
			components.Muted("暂无目录模型；请先保存连接并点击「刷新模型」，或在下方输入手动模型 ID 并验证。")
		}, func() {
			ui.Column().Style(s.Gap(components.GapTight), s.MinWidth(0)).Children(func() {
				ui.For(modelsMemo, func(item ModelOption) string { return item.ID }, func(item ModelOption) {
					modelID := item.ID
					isCurrent := func() bool { return m.Settings.Get().Model == modelID }
					ui.Row().Style(components.HRow, s.Padding(components.PadRowY, components.PadRowX), s.Radius(components.RadiusSm), s.MinHeight(components.ControlHeight+components.PadRowY),
						components.MotionStatus, s.Background(s.Transparent), s.When(isCurrent, s.Background(components.SubtleColor))).Children(func() {
						components.DynamicGlyph(func() components.Tone {
							if isCurrent() {
								return components.ToneDone
							}
							return components.TonePending
						}, components.GlyphSm)
						ui.Text(modelID).Style(s.Font(components.FontMono), s.FontSize(components.FontSizeBody), s.TextColor(components.TextColor), s.Grow(1), s.SingleLine(true), s.MinWidth(0))
						ui.Show(isCurrent, func() {
							components.Badge("当前默认", components.ToneDone).Style(components.MotionAppear)
						}, func() {
							btn := components.SubtleButton("设为默认", func() {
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
	})

	settingsCardWithBody(components.IconCheck, "手动模型 ID 与显式验证", "目标模型不在目录里时，先验证再设为默认。", nil, func() {
		ui.Row().Style(components.HRow, s.MinWidth(0)).Children(func() {
			ui.TextInput(m.SettingsManualModel).
				Placeholder("例如：gpt-4.1-mini 或 deepseek-chat").
				Label("手动模型 ID").
				Style(s.Grow(1), s.MinWidth(0), s.Font(components.FontMono))
			verifyBtn := components.ButtonOf(components.ButtonStandard, "验证模型", components.IconCheck, func() {
				id := strings.TrimSpace(m.SettingsManualModel.Peek())
				if id != "" && a.OnVerifyModel != nil {
					a.OnVerifyModel(id)
				}
			})
			verifyBtn.Disabled(func() bool { return st().VerifyingModel || strings.TrimSpace(m.SettingsManualModel.Get()) == "" })
			useBtn := components.AccentButton("使用手动模型", func() {
				id := strings.TrimSpace(m.SettingsManualModel.Peek())
				if id != "" && a.OnSelectModel != nil {
					a.OnSelectModel(id)
				}
			})
			useBtn.Disabled(func() bool { return st().Saving || strings.TrimSpace(m.SettingsManualModel.Get()) == "" })
		})
		// 额度提示：验证前就说清楚，不是失败后才说。
		ui.Row().Style(components.HRow, s.Gap(components.SpaceXS), s.Align(s.Start)).Children(func() {
			components.Icon(components.IconInfo, components.IconSm, components.Text3Color).Style(s.MarginTop(2))
			ui.Text("验证会发起一次简短推理请求，可能消耗账号额度。").Style(s.FontSize(components.FontSizeCaption), s.LineHeight(components.LineHeightCaption), s.TextColor(components.Text3Color))
		})
		ui.Show(func() bool { return st().VerifyingModel }, func() {
			components.Status("正在验证…", components.ToneRunning).Style(components.MotionAppear)
		})
	})

	ui.Show(func() bool { return st().VerifyDone && !st().VerifyingModel }, func() {
		components.DynamicInfoBar(
			func() components.Tone {
				if st().VerifyOK {
					return components.ToneDone
				}
				return components.ToneFailed
			},
			func() string {
				cur := st()
				if cur.VerifyOK {
					return "验证通过（" + cur.VerifyModelID + "）"
				}
				return "验证未通过（" + cur.VerifyModelID + "）"
			},
			components.InfoBarParts{Message: func() {
				components.InfoMessage(func() string {
					return st().VerifyMessage + " · 验证会发起一次简短推理请求，可能消耗账号额度。"
				})
			}},
		)
	})

	// ---- 辅助模型（03-aux-model / BUG-05 最小可用配置表单，复用既有设置卡片组件） ----
	settingsGroupHeader("辅助模型（标题 / 回顾 / 复盘）", nil)
	ui.Show(func() bool { return st().AuxError != "" }, func() {
		inlineMessage(func() string { return st().AuxError }, components.ToneFailed)
	})
	ui.Show(func() bool { return st().AuxNotice != "" }, func() {
		inlineMessage(func() string { return st().AuxNotice }, components.ToneDone)
	})
	settingsCardWithBody(components.IconSparkle, "后台辅助模型与预算", "留空则不调用辅助模型，标题走本地回退；复盘默认关闭。", func() {
		current := func() string {
			if cur := st().AuxModel; cur != "" {
				return cur
			}
			return "未配置（本地回退）"
		}
		ui.Text(current).Tooltip(current).Style(s.MaxWidth(settingsNavWidth), s.Font(components.FontMono), s.FontSize(components.FontSizeCaption), s.TextColor(components.Text2Color), s.SingleLine(true))
	}, func() {
		ui.Row().Style(components.HRow, s.Gap(components.SpaceS), s.MinWidth(0)).Children(func() {
			ui.TextInput(m.SettingsAuxModel).
				Placeholder("已验证辅助模型 ID（留空 = 关闭）").
				Label("辅助模型 ID").
				Style(s.Grow(1), s.MinWidth(0), s.Font(components.FontMono))
			clearAux := components.SubtleButton("清空", func() { m.SettingsAuxModel.Set("") })
			clearAux.Label("清空辅助模型")
		})
		// 目录很长时也用一个可键盘浏览的菜单，保留手动录入和清空。
		ui.Show(func() bool { return len(st().Models) > 0 }, func() {
			ui.Row().Style(components.HRow, s.Gap(components.SpaceS), s.MinWidth(0)).Children(func() {
				components.Caption("从目录选择")
				ui.SelectNamed(m.SettingsAuxModel, func() []string {
					models := st().Models
					ids := make([]string, 0, len(models))
					for _, model := range models {
						ids = append(ids, model.ID)
					}
					return ids
				}, func(id string) string {
					if id == "" {
						return "选择辅助模型"
					}
					return id
				}).Label("辅助模型目录").Style(s.MaxWidth(settingsControlWidth))
			})
		})
		ui.Row().Style(components.HRow, s.Gap(components.Space2XL), s.MinWidth(0)).Children(func() {
			ui.Switch(m.SettingsAuxRecap, "会话回顾").Label("会话回顾开关")
			ui.Switch(m.SettingsAuxReflection, "任务复盘").Label("任务复盘开关")
		})
		ui.Row().Style(s.Align(s.End), s.Gap(components.SpaceS), s.MinWidth(0)).Children(func() {
			field := func(value *ui.Signal[string], name, placeholder string) {
				ui.Column().Style(s.Gap(components.SpaceXS), s.Width(132)).Children(func() {
					components.Caption(name)
					ui.TextInput(value).Placeholder(placeholder).Label(name).Style(s.Width(s.Fill))
				})
			}
			field(m.SettingsAuxDisplayHours, "回顾展示间隔（小时）", "72")
			field(m.SettingsAuxIdleMinutes, "回顾空闲准备（分钟）", "10")
			field(m.SettingsAuxMoneyLimit, "日金额上限", "不限")
			ui.Spacer()
			saveAux := components.AccentButton("保存辅助设置", func() {
				if a.OnSaveAuxSettings == nil {
					return
				}
				a.OnSaveAuxSettings(AuxSettingsSubmit{
					ModelID:              strings.TrimSpace(m.SettingsAuxModel.Peek()),
					RecapEnabled:         m.SettingsAuxRecap.Peek(),
					ReflectionEnabled:    m.SettingsAuxReflection.Peek(),
					IdleDelayMinutes:     parsePosInt(m.SettingsAuxIdleMinutes.Peek(), 10),
					DisplayIntervalHours: parsePosInt(m.SettingsAuxDisplayHours.Peek(), 72),
					MoneyLimitText:       strings.TrimSpace(m.SettingsAuxMoneyLimit.Peek()),
					PriceInput:           strings.TrimSpace(m.SettingsAuxPriceInput.Peek()), PriceOutput: strings.TrimSpace(m.SettingsAuxPriceOutput.Peek()),
				})
			})
			saveAux.Disabled(func() bool { return st().SavingAux || st().Saving })
		})
		ui.Watch(func() string { return m.SettingsAuxModel.Get() }, func(now, was string) {
			if now != was && now != st().AuxModel {
				m.SettingsAuxPriceInput.Set("")
				m.SettingsAuxPriceOutput.Set("")
			}
		})
		ui.Show(func() bool { return strings.TrimSpace(m.SettingsAuxMoneyLimit.Get()) != "" }, func() {
			ui.Row().Style(components.HRow, s.Gap(components.SpaceM), s.Wrap(true)).Children(func() {
				for _, pair := range []struct {
					label string
					sig   *ui.Signal[string]
				}{{"输入单价", m.SettingsAuxPriceInput}, {"输出单价", m.SettingsAuxPriceOutput}} {
					ui.Column().Style(s.Width(190), s.Gap(components.SpaceXS)).Children(func() {
						components.Caption(pair.label + "（美元/百万 tokens）")
						ui.TextInput(pair.sig).Label(pair.label).Placeholder("免费请填 0").Style(s.Width(s.Fill))
					})
				}
			})
		})
		ui.Text(func() string {
			cur := st()
			costStr := "费用未知"
			if cur.AuxCostKnown {
				costStr = fmt.Sprintf("$%.4f", cur.AuxSpentCost)
			}
			return fmt.Sprintf("今日辅助用量：%d 次调用 · 输入 %d / 输出 %d tokens · %s",
				cur.AuxSpentCalls, cur.AuxSpentInput, cur.AuxSpentOutput, costStr)
		}).Style(components.MetaText)
	})
}

func parsePosInt(raw string, fallback int) int {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return fallback
	}
	n := 0
	for _, r := range raw {
		if r < '0' || r > '9' {
			return fallback
		}
		n = n*10 + int(r-'0')
	}
	if n <= 0 {
		return fallback
	}
	return n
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

// radioMark 是可选卡片左侧的单选圆：选中时强调色实心 + 白点（缩放出现），未选中是描边空心圆。
// 形状本身区分选中与否，不只靠颜色。
func radioMark(selected func() bool) {
	ui.Box().Style(
		s.Width(components.IconLg), s.Height(components.IconLg), s.Radius(components.RadiusPill), s.Shrink(0),
		s.Align(s.Center), s.Justify(s.Center), s.BorderWidth(1),
		components.MotionStatus,
		s.Background(func() s.Color {
			if selected() {
				return components.AccentColor
			}
			return components.ControlFillColor
		}),
		s.BorderColor(func() s.Color {
			if selected() {
				return components.AccentColor
			}
			return components.StrokeStrongColor
		}),
	).Children(func() {
		ui.Show(selected, func() {
			ui.Box().Style(s.Width(components.SpaceS), s.Height(components.SpaceS), s.Radius(components.RadiusPill), s.Background(components.OnAccentColor),
				ui.Animate(components.TrOption), s.Enter(s.Scale(0.2), s.Opacity(0)), s.Exit(s.Scale(0.2), s.Opacity(0)))
		})
	})
}

func settingsApprovalSection(m *Model, a Actions) {
	st := func() SettingsState { return m.Settings.Get() }

	settingsPageTitle("审批", "决定工具调用何时停下来等你确认。以服务端返回为准，硬阻断与前台接管由服务端强制执行。")

	ui.Show(func() bool { return st().ApprovalError != "" }, func() {
		inlineMessage(func() string { return st().ApprovalError }, components.ToneFailed)
	})
	ui.Show(func() bool { return st().ApprovalNotice != "" }, func() {
		inlineMessage(func() string { return st().ApprovalNotice }, components.ToneDone)
	})

	settingsGroupHeader("审批模式", func() {
		ui.Show(func() bool { return st().SavingApproval }, func() {
			components.Status("正在保存…", components.ToneRunning).Style(components.MotionAppear)
		})
		ui.Text(func() string { return "当前：" + approvalModeLabel(st().ApprovalMode) }).
			Style(s.FontSize(components.FontSizeCaption), s.TextColor(components.Text2Color))
	})

	ui.Column().Style(s.Gap(components.SpaceS), s.MinWidth(0)).Children(func() {
		for _, opt := range approvalModeOptions {
			mode := opt
			selected := func() bool { return st().ApprovalMode == mode.Key }
			ui.Button("").Label(mode.Title).Selected(selected).OnClick(func() {
				if a.OnSetApprovalMode != nil && m.Settings.Peek().ApprovalMode != mode.Key {
					a.OnSetApprovalMode(mode.Key)
				}
			}).Disabled(func() bool { return st().SavingApproval }).Style(
				components.CardInteractive, ui.Animate(components.TrOption),
				s.Direction(s.Horizontal), s.Align(s.Center), s.Justify(s.Start), s.Gap(components.SpaceL),
				s.Padding(components.PadOptionY, components.PadCardX), s.Width(s.Fill), s.MinHeight(64),
				s.When(selected, components.SelectedAccent),
			).Children(func() {
				radioMark(selected)
				ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(components.GapTight), s.Align(s.Start)).Children(func() {
					ui.Row().Style(components.HRow).Children(func() {
						components.BodyStrong(mode.Title)
						ui.Show(selected, func() {
							components.Badge("已生效", components.ToneDone).Style(components.MotionAppear)
						})
					})
					components.Caption(mode.Desc)
				})
			})
		}
	})

	settingsGroupHeader("说明", nil)
	components.SettingsCard(components.IconBranch, "子代理审批", "子代理的写入、运行请求以「来源 子代理」出现在同一审批条，沿用这里的模式。", nil)
	components.SettingsCard(components.IconLock, "永久授权与审计记录", "按项目撤销永久授权、查看审计记录将在下一阶段接入，本页不放假开关。", func() {
		components.Status("下一阶段", components.TonePending)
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

	ui.Row().Style(components.HRow, s.Gap(components.SpaceM)).Children(func() {
		components.AppMark(components.Space4XL)
		settingsPageTitle("关于 AgentFusion", "版本、内核、目录与模块就绪状态。更新只在你点「检查更新」时查询。")
	})

	settingsGroupHeader("版本与目录", nil)
	ui.Column().Style(components.CardSurface, s.Padding(components.PadCardY, components.PadCardX), s.Gap(components.SpaceS), s.MinWidth(0)).Children(func() {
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

	// 显式检查更新（从不自动弹出）。
	settingsCardWithBody(components.IconRefresh, "版本更新", "仅在手动点击时查询官方发布页，不会自动弹窗或后台下载。", func() {
		btn := components.Button("检查更新", func() {
			if a.OnCheckUpdate != nil {
				a.OnCheckUpdate()
			}
		})
		btn.Disabled(func() bool { return st().CheckingUpdate })
	}, func() {
		ui.Text(func() string {
			cur := st()
			if cur.CheckingUpdate {
				return "正在检查公开发布版本…"
			}
			if cur.UpdateError != "" {
				return "检查失败：" + cur.UpdateError
			}
			if !cur.UpdateChecked {
				return "尚未检查。"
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
		}).Style(s.FontSize(components.FontSizeBody), s.TextColor(components.Text2Color), components.MotionStatus)
		ui.Show(func() bool { return st().UpdateChecked && st().ReleaseURL != "" }, func() {
			ui.Dynamic(func() {
				if u := st().ReleaseURL; u != "" {
					ui.Link("打开发布页", u).Style(s.FontSize(components.FontSizeBody))
				}
			})
		})
	})

	settingsGroupHeader("模块就绪状态", nil)
	ui.Column().Style(components.CardSurface, s.Padding(components.PadCardY, components.PadCardX), s.Gap(components.SpaceS), s.MinWidth(0)).Children(func() {
		wiringMemo := ui.NewMemoFunc(func() []ModuleStatus { return m.Settings.Get().Wiring }, slices.Equal[[]ModuleStatus])
		ui.Show(func() bool { return len(wiringMemo.Get()) == 0 }, func() {
			components.Muted("尚未加载模块状态（/api/health）。")
		}, func() {
			ui.Column().Style(s.Gap(components.SpaceXS), s.MinWidth(0)).Children(func() {
				ui.For(wiringMemo, func(ms ModuleStatus) string { return ms.Name }, func(ms ModuleStatus) {
					ui.Row().Style(components.HRow).Children(func() {
						tone := components.ToneDone
						lbl := "就绪"
						if !ms.OK {
							tone = components.ToneFailed
							lbl = "异常"
						}
						ui.Text(ms.Name).Style(s.Font(components.FontMono), s.FontSize(components.FontSizeCaption), s.TextColor(components.TextColor), s.Width(settingsModuleNameWidth))
						components.Status(lbl, tone)
						if ms.Detail != "" {
							ui.Text(ms.Detail).Style(s.FontSize(components.FontSizeCaption), s.TextColor(components.Text2Color))
						}
					})
				})
			})
		})

		errorsMemo := ui.NewMemoFunc(func() []string { return m.Settings.Get().Errors }, slices.Equal[[]string])
		ui.Show(func() bool { return len(errorsMemo.Get()) > 0 }, func() {
			components.Rule()
			components.SectionLabel("模块错误")
			ui.Column().Style(s.Gap(components.SpaceXS), s.MinWidth(0)).Children(func() {
				ui.For(errorsMemo, func(e string) string { return e }, func(e string) {
					ui.Text(e).Selectable().Style(s.FontSize(components.FontSizeCaption), s.TextColor(components.RedColor))
				})
			})
		})
	})
}

// settingsSectionItem returns the navigation entry for sec (used by section
// renderers to reuse the label/summary of their section).
func settingsSectionItem(sec SettingsSection) SettingsSectionItem {
	for _, item := range SettingsSections {
		if item.Section == sec {
			return item
		}
	}
	return SettingsSectionItem{Section: sec, Label: "设置", Summary: ""}
}

// settingsNextStageSection 是尚未接通后端的分区：只说明状态与计划，不放任何假开关。
// 五个已接通后端的分区各自有 settingsXSection 渲染器；在它们的真实界面落地之前，
// 这些渲染器暂时回落到这里，因此界面上不会出现任何假数据或假开关。
func settingsNextStageSection(sec SettingsSectionItem) {
	settingsPageTitle(sec.Label, "")
	components.SettingsCard(settingsSectionIcon(sec.Section), sec.Label, sec.Summary, func() {
		components.Status("下一阶段", components.TonePending)
	})
	components.Muted("本阶段只交付真实接通后端的设置项（模型连接、审批、关于），不放置假开关。")
}

func aboutRow(label string, value func() string) {
	ui.Row().Style(components.HRow, s.Align(s.Start)).Children(func() {
		ui.Text(label).Style(s.FontSize(components.FontSizeBody), s.TextColor(components.Text3Color), s.Width(settingsLabelWidth), s.Shrink(0))
		ui.Text(value).Selectable().Style(s.Font(components.FontMono), s.FontSize(components.FontSizeBody), s.TextColor(components.TextColor), s.Grow(1), s.MinWidth(0))
	})
}

func nonEmptyOrDash(v string) string {
	if strings.TrimSpace(v) == "" {
		return "—"
	}
	return v
}

// inlineMessage 是就地呈现的结果/错误：紧凑 InfoBar（状态浅底 + 形状 + 文字），出现时淡入上移。
func inlineMessage(text func() string, tone components.Tone) {
	ui.Row().Style(
		s.Direction(s.Horizontal), s.Align(s.Start), s.Gap(components.PadRowX),
		s.Background(components.ToneSoft(tone)), s.BorderWidth(1), s.BorderColor(components.ToneStroke(tone)),
		s.Padding(components.PadRowX, components.PadOptionX),
		s.Radius(components.RadiusControl), s.Shrink(0), components.MotionAppear,
	).Children(func() {
		components.Glyph(tone, components.GlyphMd).Style(s.MarginTop(3))
		ui.Text(text).Selectable().Style(s.FontSize(components.FontSizeBody), s.LineHeight(components.LineHeightBody),
			s.TextColor(components.TextColor), s.Grow(1), s.MinWidth(0))
	})
}
