// 设置弹窗的数据：分区、服务商、SettingsState 快照及其比较（纯数据，无视图）。

package views

import (
	"reflect"
	"slices"
	"strings"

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
	{Section: SettingsApproval, Label: "审批", Active: true, Summary: "帮我批准、独立审批模型与默认审批模式"},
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
	Vision bool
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
	ApprovalMode     string // "smart" | "assist" | "ask" | "yolo"
	ApprovalReviewer string
	// ApprovalReviewerSetting 是用户选的审批模型；空 = 默认（辅助模型，否则当前模型）。
	ApprovalReviewerSetting string
	ReviewUnavailable       bool
	SavingApproval          bool
	ApprovalNotice          string
	ApprovalError           string

	// About
	Version          string
	Kernel           string
	KernelVersion    string
	ModelTransport   string
	CatalogTransport string
	SessionCompute   string
	DataRoot         string
	WorkspaceRoot    string
	Wiring           []ModuleStatus
	Errors           []string
	CheckingUpdate   bool
	UpdateChecked    bool
	UpdateStatus     string // "current" | "available" | "unavailable" | "unsupported"
	LatestVersion    string
	ReleaseURL       string
	CheckedAt        string
	UpdateStale      bool
	UpdateError      string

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
		a.ApprovalReviewer == b.ApprovalReviewer && a.ApprovalReviewerSetting == b.ApprovalReviewerSetting &&
		a.ReviewUnavailable == b.ReviewUnavailable &&
		a.SavingApproval == b.SavingApproval &&
		a.ApprovalNotice == b.ApprovalNotice &&
		a.ApprovalError == b.ApprovalError &&
		a.Version == b.Version &&
		a.Kernel == b.Kernel &&
		a.KernelVersion == b.KernelVersion &&
		a.ModelTransport == b.ModelTransport &&
		a.CatalogTransport == b.CatalogTransport &&
		a.SessionCompute == b.SessionCompute &&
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
