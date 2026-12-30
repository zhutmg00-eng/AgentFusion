package views

import "slices"

// Settings section view types. These mirror the Node backend responses that
// native/internal/client decodes; the controller converts client types into
// these plain views types (subagentProfilesOf, skillInfosOf, ...) so the views
// package never imports the client package (dependency direction: views →
// 用例与状态 → 协议类型).

// SubagentProfile mirrors GET /api/agents → agents[] (src/harness/agents.js agentSummary).
type SubagentProfile struct {
	Name          string
	Description   string
	Tools         []string // "all" is represented as ToolsAll constant
	ReadOnly      bool
	Model         string // "" if null
	ThinkingLevel string // "" if null
	Source        string // "builtin" | "user" | "project"
}

// ToolsAll is the sentinel in SubagentProfile.Tools meaning "inherit every
// main-agent tool" (the server sends the literal string "all").
const ToolsAll = "all"

// subagentProfileEqual compares two profiles field by field; the slices are
// compared with slices.Equal so nil and empty compare equal.
func subagentProfileEqual(a, b SubagentProfile) bool {
	return a.Name == b.Name && a.Description == b.Description &&
		slices.Equal(a.Tools, b.Tools) && a.ReadOnly == b.ReadOnly &&
		a.Model == b.Model && a.ThinkingLevel == b.ThinkingLevel && a.Source == b.Source
}

// SkillInfo mirrors GET /api/skills → skills[].
type SkillInfo struct {
	Name        string
	Description string
	WhenToUse   string
	Source      string // "builtin" | "workspace"
	SourcePath  string // "" if null
}

// SkillProposal mirrors GET /api/skills/proposals → proposals[] (src/skills/curator.js toProposal).
type SkillProposal struct {
	ID           string
	Title        string
	Body         string
	Tags         []string
	Status       string // proposed | approved | adopted | rejected | deferred
	Reason       string
	GuardVerdict string
	CreatedAt    string
}

// skillProposalEqual compares two proposals field by field (Tags via slices.Equal).
func skillProposalEqual(a, b SkillProposal) bool {
	return a.ID == b.ID && a.Title == b.Title && a.Body == b.Body &&
		slices.Equal(a.Tags, b.Tags) && a.Status == b.Status && a.Reason == b.Reason &&
		a.GuardVerdict == b.GuardVerdict && a.CreatedAt == b.CreatedAt
}

// SkillReport mirrors the report{} part of GET /api/skills/proposals.
type SkillReport struct {
	Proposed, Approved, Adopted, Rejected, Deferred int
}

// MemoryEntry mirrors /api/memory entries[] (src/memory.js entryOf).
type MemoryEntry struct {
	ID      string // 16 位十六进制字符串，原样回传给 PUT/DELETE
	Scope   string // global | room | bot
	Content string
	Tags    []string
	Pinned  bool
	Target  string
}

// memoryEntryEqual compares two entries field by field (Tags via slices.Equal).
func memoryEntryEqual(a, b MemoryEntry) bool {
	return a.ID == b.ID && a.Scope == b.Scope && a.Content == b.Content &&
		slices.Equal(a.Tags, b.Tags) && a.Pinned == b.Pinned && a.Target == b.Target
}

// MemoryStats mirrors GET /api/memory → stats.
type MemoryStats struct {
	Total   int
	Pinned  int
	ByScope map[string]int
}

// MCPServer mirrors /api/mcp servers[] (src/mcp/manager.js getServerSnapshot).
type MCPServer struct {
	Name      string
	State     string // connected | disconnected | connecting | error
	Source    string
	Enabled   bool
	Transport string
	ToolCount int
	LastError string
}

// MCPSnapshot mirrors GET /api/mcp (getStatusSnapshot).
type MCPSnapshot struct {
	TotalServers     int
	ConnectedServers int
	TotalTools       int
	Servers          []MCPServer
}

// PluginInfo mirrors /api/plugins plugins[] (getPluginSnapshot).
type PluginInfo struct {
	ID          string
	Name        string
	Version     string
	Description string
	State       string // active | inactive | error
	Enabled     bool
	ToolCount   int
	HookCount   int
}

// PluginSnapshot mirrors GET /api/plugins (getStatusSnapshot).
type PluginSnapshot struct {
	TotalPlugins  int
	ActivePlugins int
	TotalTools    int
	TotalHooks    int
	Plugins       []PluginInfo
}

// AutomationStatus mirrors GET /api/automation/status.
type AutomationStatus struct {
	BrowserAvailable  bool
	BrowserDriver     string
	BrowserReason     string
	BrowserSessions   int
	ComputerAvailable bool
	ComputerDriver    string
	ComputerReason    string
	EmergencyStopped  bool
}

// AutomationDriverStatus is one driver's status row in the Automation section.
type AutomationDriverStatus struct {
	Title     string // "浏览器驱动" / "桌面驱动"
	Available bool
	Driver    string
	Reason    string
	Sessions  int
}
