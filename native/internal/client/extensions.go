package client

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"strings"
)

// Mirror types for the Settings sections Subagents / Skills / Memory /
// Extensions / Automation. Every struct is the decoded shape of one backend
// endpoint (src/api/server.js); the controller converts them into the plain
// views types (native/internal/app/settings_sections.go).

// ---------- Subagents ----------

// SubagentProfile mirrors one entry of GET /api/agents → agents[]
// (src/harness/agents.js agentSummary). The server sends tools either as the
// literal string "all" or as a list; Agents() normalizes it to []string{"all"}.
type SubagentProfile struct {
	Name          string   `json:"name"`
	Description   string   `json:"description"`
	Tools         []string `json:"-"`
	ReadOnly      bool     `json:"read_only"`
	Model         *string  `json:"model"`
	ThinkingLevel *string  `json:"thinking_level"`
	Source        string   `json:"source"`
}

// Agents performs GET /api/agents.
func (c *Client) Agents(ctx context.Context) ([]SubagentProfile, error) {
	const op = "GET /api/agents"
	body, err := c.Do(ctx, "GET", "/api/agents", nil)
	if err != nil {
		return nil, err
	}
	var out struct {
		Agents []struct {
			Name          string          `json:"name"`
			Description   string          `json:"description"`
			Tools         json.RawMessage `json:"tools"`
			ReadOnly      bool            `json:"read_only"`
			Model         *string         `json:"model"`
			ThinkingLevel *string         `json:"thinking_level"`
			Source        string          `json:"source"`
		} `json:"agents"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, &Error{Kind: KindDecode, Op: op, Err: err}
	}
	profiles := make([]SubagentProfile, 0, len(out.Agents))
	for _, a := range out.Agents {
		profiles = append(profiles, SubagentProfile{
			Name:          a.Name,
			Description:   a.Description,
			Tools:         decodeAgentTools(a.Tools),
			ReadOnly:      a.ReadOnly,
			Model:         a.Model,
			ThinkingLevel: a.ThinkingLevel,
			Source:        a.Source,
		})
	}
	return profiles, nil
}

// decodeAgentTools turns the raw tools value into a []string: "all" / "*" →
// []string{"all"}, a JSON array → its strings, anything else → nil.
func decodeAgentTools(raw json.RawMessage) []string {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	var list []string
	if err := json.Unmarshal(raw, &list); err == nil {
		return list
	}
	var single string
	if err := json.Unmarshal(raw, &single); err == nil && single != "" {
		if single == "all" || single == "*" {
			return []string{"all"}
		}
		return []string{single}
	}
	return nil
}

// ---------- Skills ----------

// SkillInfo mirrors one entry of GET /api/skills → skills[]
// (src/api/server.js normalizeSkill; source_path may be null).
type SkillInfo struct {
	Name        string  `json:"name"`
	Description string  `json:"description"`
	WhenToUse   string  `json:"when_to_use"`
	Source      string  `json:"source"`
	SourcePath  *string `json:"source_path"`
}

// Skills performs GET /api/skills.
func (c *Client) Skills(ctx context.Context) ([]SkillInfo, error) {
	const op = "GET /api/skills"
	body, err := c.Do(ctx, "GET", "/api/skills", nil)
	if err != nil {
		return nil, err
	}
	var out struct {
		Skills []SkillInfo `json:"skills"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, &Error{Kind: KindDecode, Op: op, Err: err}
	}
	return out.Skills, nil
}

// SkillProposal mirrors one entry of GET /api/skills/proposals → proposals[]
// (src/skills/curator.js toProposal). toProposal emits camelCase keys
// (guardVerdict, createdAt); UnmarshalJSON also accepts the snake_case
// spellings so a server-side rename cannot blank the UI.
type SkillProposal struct {
	ID           string
	Title        string
	Body         string
	Tags         []string
	Status       string // proposed | approved | adopted | rejected | deferred
	Reason       string // "" if null
	GuardVerdict string
	CreatedAt    string
}

// UnmarshalJSON decodes both camelCase and snake_case key spellings.
func (p *SkillProposal) UnmarshalJSON(data []byte) error {
	var raw struct {
		ID                string   `json:"id"`
		Title             string   `json:"title"`
		Body              string   `json:"body"`
		Tags              []string `json:"tags"`
		Status            string   `json:"status"`
		Reason            *string  `json:"reason"`
		GuardVerdict      string   `json:"guardVerdict"`
		GuardVerdictSnake string   `json:"guard_verdict"`
		CreatedAt         string   `json:"createdAt"`
		CreatedAtSnake    string   `json:"created_at"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	p.ID, p.Title, p.Body, p.Tags = raw.ID, raw.Title, raw.Body, raw.Tags
	p.Status = raw.Status
	if raw.Reason != nil {
		p.Reason = *raw.Reason
	}
	p.GuardVerdict = firstNonEmpty(raw.GuardVerdict, raw.GuardVerdictSnake)
	p.CreatedAt = firstNonEmpty(raw.CreatedAt, raw.CreatedAtSnake)
	return nil
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

// SkillReport mirrors the report{} block of GET /api/skills/proposals
// (src/skills/curator.js report()).
type SkillReport struct {
	Proposed int `json:"proposed"`
	Approved int `json:"approved"`
	Adopted  int `json:"adopted"`
	Rejected int `json:"rejected"`
	Deferred int `json:"deferred"`
}

// SkillProposalsResponse is the GET /api/skills/proposals envelope.
type SkillProposalsResponse struct {
	Proposals []SkillProposal `json:"proposals"`
	Report    SkillReport     `json:"report"`
}

// SkillProposals performs GET /api/skills/proposals.
func (c *Client) SkillProposals(ctx context.Context) (*SkillProposalsResponse, error) {
	const op = "GET /api/skills/proposals"
	body, err := c.Do(ctx, "GET", "/api/skills/proposals", nil)
	if err != nil {
		return nil, err
	}
	var out SkillProposalsResponse
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, &Error{Kind: KindDecode, Op: op, Err: err}
	}
	return &out, nil
}

// okEnvelope is the {ok, error} shape the curator writes back.
type okEnvelope struct {
	OK    *bool  `json:"ok"`
	Error string `json:"error"`
}

// ReviewSkillProposal performs POST /api/skills/proposals/:id/review
// {decision, by:"user"}. The server answers 409 when the proposal cannot be
// reviewed (already adopted); Do surfaces that as *Error{Kind: KindConflict}.
func (c *Client) ReviewSkillProposal(ctx context.Context, id, decision string) error {
	const op = "POST /api/skills/proposals/:id/review"
	id, decision = strings.TrimSpace(id), strings.TrimSpace(decision)
	if id == "" || decision == "" {
		return &Error{Kind: KindInvalidRequest, Op: op, Err: errors.New("提案 id 与决定不能为空")}
	}
	body, err := c.Do(ctx, "POST", "/api/skills/proposals/"+url.PathEscape(id)+"/review", map[string]any{
		"decision": decision,
		"by":       "user",
	})
	if err != nil {
		return err
	}
	var out okEnvelope
	if err := json.Unmarshal(body, &out); err != nil {
		return &Error{Kind: KindDecode, Op: op, Err: err}
	}
	if out.OK != nil && !*out.OK {
		return &Error{Kind: KindConflict, Op: op, Status: 409, Body: refusedMessage(out.Error, "提案裁决未生效。")}
	}
	return nil
}

// AdoptSkillProposal performs POST /api/skills/proposals/:id/adopt {by:"user"}.
func (c *Client) AdoptSkillProposal(ctx context.Context, id string) error {
	const op = "POST /api/skills/proposals/:id/adopt"
	id = strings.TrimSpace(id)
	if id == "" {
		return &Error{Kind: KindInvalidRequest, Op: op, Err: errors.New("提案 id 不能为空")}
	}
	body, err := c.Do(ctx, "POST", "/api/skills/proposals/"+url.PathEscape(id)+"/adopt", map[string]any{"by": "user"})
	if err != nil {
		return err
	}
	var out okEnvelope
	if err := json.Unmarshal(body, &out); err != nil {
		return &Error{Kind: KindDecode, Op: op, Err: err}
	}
	if out.OK != nil && !*out.OK {
		return &Error{Kind: KindConflict, Op: op, Status: 409, Body: refusedMessage(out.Error, "提案采纳未生效。")}
	}
	return nil
}

func refusedMessage(msg, fallback string) string {
	if strings.TrimSpace(msg) != "" {
		return strings.TrimSpace(msg)
	}
	return fallback
}

// ---------- Memory ----------

// MemoryEntry mirrors one entry of GET /api/memory → entries[]
// (src/memory.js entryOf).
type MemoryEntry struct {
	ID      string   `json:"id"`    // 16 位十六进制字符串（memory.js makeId(8)）
	Scope   string   `json:"scope"` // global | room | bot
	Content string   `json:"content"`
	Tags    []string `json:"tags"`
	Pinned  bool     `json:"pinned"`
	Target  string   `json:"target"`
}

// MemoryStats mirrors GET /api/memory → stats (src/memory.js stats()). The
// server returns {total, pinned, byScope: {room, bot, global}}; ByScope keeps
// every numeric key of the nested map and also tolerates a flat
// ({global: 1, room: 2}) or snake_case (by_scope) shape.
type MemoryStats struct {
	Total   int
	Pinned  int
	ByScope map[string]int
}

// MemoryResponse is the GET /api/memory envelope.
type MemoryResponse struct {
	Entries []MemoryEntry
	Stats   MemoryStats
}

// Memory performs GET /api/memory.
func (c *Client) Memory(ctx context.Context) (*MemoryResponse, error) {
	const op = "GET /api/memory"
	body, err := c.Do(ctx, "GET", "/api/memory", nil)
	if err != nil {
		return nil, err
	}
	var out struct {
		Entries []MemoryEntry  `json:"entries"`
		Stats   map[string]any `json:"stats"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, &Error{Kind: KindDecode, Op: op, Err: err}
	}
	return &MemoryResponse{Entries: out.Entries, Stats: parseMemoryStats(out.Stats)}, nil
}

// parseMemoryStats extracts total / pinned plus every numeric key into
// ByScope, recursing one level into byScope / by_scope objects.
func parseMemoryStats(raw map[string]any) MemoryStats {
	st := MemoryStats{ByScope: map[string]int{}}
	for k, v := range raw {
		switch k {
		case "total":
			if n, ok := jsonInt(v); ok {
				st.Total = n
			}
		case "pinned":
			if n, ok := jsonInt(v); ok {
				st.Pinned = n
			}
		case "byScope", "by_scope":
			if nested, ok := v.(map[string]any); ok {
				for nk, nv := range nested {
					if n, ok := jsonInt(nv); ok {
						st.ByScope[nk] = n
					}
				}
			}
		default:
			if n, ok := jsonInt(v); ok {
				st.ByScope[k] = n
			}
		}
	}
	return st
}

// jsonInt converts a decoded JSON number (float64) to int.
func jsonInt(v any) (int, bool) {
	if f, ok := v.(float64); ok {
		return int(f), true
	}
	return 0, false
}

// SearchMemory performs GET /api/memory/search?q=<query> and returns the hits.
func (c *Client) SearchMemory(ctx context.Context, query string) ([]MemoryEntry, error) {
	path := "/api/memory/search?q=" + url.QueryEscape(strings.TrimSpace(query))
	body, err := c.Do(ctx, "GET", path, nil)
	if err != nil {
		return nil, err
	}
	// 每个命中是 {entry, score}（memory.js search → hits），不是裸条目。
	var out struct {
		Results []struct {
			Entry MemoryEntry `json:"entry"`
			Score float64     `json:"score"`
		} `json:"results"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, &Error{Kind: KindDecode, Op: "GET " + path, Err: err}
	}
	entries := make([]MemoryEntry, 0, len(out.Results))
	for _, hit := range out.Results {
		if hit.Entry.ID != "" {
			entries = append(entries, hit.Entry)
		}
	}
	return entries, nil
}

// memoryWriteRequest is the body of POST /api/memory and PUT /api/memory/:id.
// Writes from the Settings dialog are always global / user-sourced.
type memoryWriteRequest struct {
	Content string   `json:"content"`
	Pinned  bool     `json:"pinned"`
	Tags    []string `json:"tags,omitempty"`
	Scope   string   `json:"scope,omitempty"`
	Source  string   `json:"source,omitempty"`
}

// AddMemory performs POST /api/memory {content, pinned, scope:"global",
// source:"user"} and returns the created entry (201 {entry}).
func (c *Client) AddMemory(ctx context.Context, content string, pinned bool) (*MemoryEntry, error) {
	const op = "POST /api/memory"
	content = strings.TrimSpace(content)
	if content == "" {
		return nil, &Error{Kind: KindInvalidRequest, Op: op, Err: errors.New("记忆内容不能为空")}
	}
	body, err := c.Do(ctx, "POST", "/api/memory", memoryWriteRequest{
		Content: content, Pinned: pinned, Scope: "global", Source: "user",
	})
	if err != nil {
		return nil, err
	}
	var out struct {
		Entry MemoryEntry `json:"entry"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, &Error{Kind: KindDecode, Op: op, Err: err}
	}
	return &out.Entry, nil
}

// UpdateMemory performs PUT /api/memory/:id {content, pinned} and returns the
// replaced entry.
func (c *Client) UpdateMemory(ctx context.Context, id string, content string, pinned bool) (*MemoryEntry, error) {
	if strings.TrimSpace(id) == "" {
		return nil, &Error{Kind: KindInvalidRequest, Op: "PUT /api/memory/:id", Err: errors.New("记忆 id 无效")}
	}
	op := "PUT /api/memory/" + id
	content = strings.TrimSpace(content)
	if content == "" {
		return nil, &Error{Kind: KindInvalidRequest, Op: op, Err: errors.New("记忆内容不能为空")}
	}
	body, err := c.Do(ctx, "PUT", "/api/memory/"+url.PathEscape(id), memoryWriteRequest{
		Content: content, Pinned: pinned, Source: "user",
	})
	if err != nil {
		return nil, err
	}
	var out struct {
		Entry MemoryEntry `json:"entry"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, &Error{Kind: KindDecode, Op: op, Err: err}
	}
	return &out.Entry, nil
}

// DeleteMemory performs DELETE /api/memory/:id ({ok, removed}).
func (c *Client) DeleteMemory(ctx context.Context, id string) error {
	if strings.TrimSpace(id) == "" {
		return &Error{Kind: KindInvalidRequest, Op: "DELETE /api/memory/:id", Err: errors.New("记忆 id 无效")}
	}
	const op = "DELETE /api/memory/:id"
	body, err := c.Do(ctx, "DELETE", "/api/memory/"+url.PathEscape(id), nil)
	if err != nil {
		return err
	}
	var out okEnvelope
	if err := json.Unmarshal(body, &out); err != nil {
		return &Error{Kind: KindDecode, Op: op, Err: err}
	}
	if out.OK != nil && !*out.OK {
		return &Error{Kind: KindStatus, Op: op, Status: 200, Body: refusedMessage(out.Error, "记忆删除未生效。")}
	}
	return nil
}

// ---------- Extensions: MCP ----------

// MCPServer mirrors one entry of GET /api/mcp → servers[]
// (src/mcp/manager.js getServerSnapshot).
type MCPServer struct {
	Name      string `json:"name"`
	Source    string `json:"source"`
	Enabled   bool   `json:"enabled"`
	State     string `json:"state"` // connected | disconnected | connecting | error
	Transport string `json:"transport"`
	ToolCount int    `json:"toolCount"`
	LastError string `json:"lastError"`
}

// MCPSnapshot mirrors GET /api/mcp (McpManager.getStatusSnapshot) and the
// snapshot returned by POST /api/mcp/reload ({ok:true, ...snapshot}).
type MCPSnapshot struct {
	TotalServers     int         `json:"totalServers"`
	ConnectedServers int         `json:"connectedServers"`
	TotalTools       int         `json:"totalTools"`
	Servers          []MCPServer `json:"servers"`
}

// MCPStatus performs GET /api/mcp.
func (c *Client) MCPStatus(ctx context.Context) (*MCPSnapshot, error) {
	const op = "GET /api/mcp"
	body, err := c.Do(ctx, "GET", "/api/mcp", nil)
	if err != nil {
		return nil, err
	}
	var out MCPSnapshot
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, &Error{Kind: KindDecode, Op: op, Err: err}
	}
	return &out, nil
}

// ReloadMCP performs POST /api/mcp/reload and returns the refreshed snapshot.
func (c *Client) ReloadMCP(ctx context.Context) (*MCPSnapshot, error) {
	const op = "POST /api/mcp/reload"
	body, err := c.Do(ctx, "POST", "/api/mcp/reload", map[string]any{})
	if err != nil {
		return nil, err
	}
	var out MCPSnapshot
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, &Error{Kind: KindDecode, Op: op, Err: err}
	}
	return &out, nil
}

// AddMCPServer performs POST /api/mcp/servers {name, config:{command, args},
// source:"global"}. args is space-separated and split on the client side.
func (c *Client) AddMCPServer(ctx context.Context, name, command, args string) error {
	const op = "POST /api/mcp/servers"
	name, command = strings.TrimSpace(name), strings.TrimSpace(command)
	if name == "" || command == "" {
		return &Error{Kind: KindInvalidRequest, Op: op, Err: errors.New("MCP 服务器名称与命令不能为空")}
	}
	body, err := c.Do(ctx, "POST", "/api/mcp/servers", map[string]any{
		"name":   name,
		"config": map[string]any{"command": command, "args": strings.Fields(args)},
		"source": "global",
	})
	if err != nil {
		return err
	}
	var out okEnvelope
	if err := json.Unmarshal(body, &out); err != nil {
		return &Error{Kind: KindDecode, Op: op, Err: err}
	}
	if out.OK != nil && !*out.OK {
		return &Error{Kind: KindStatus, Op: op, Status: 200, Body: refusedMessage(out.Error, "MCP 服务器添加未生效。")}
	}
	return nil
}

// RemoveMCPServer performs DELETE /api/mcp/servers/:name ({ok, removed}).
func (c *Client) RemoveMCPServer(ctx context.Context, name string) error {
	name = strings.TrimSpace(name)
	if name == "" {
		return &Error{Kind: KindInvalidRequest, Op: "DELETE /api/mcp/servers/:name", Err: errors.New("MCP 服务器名称不能为空")}
	}
	op := "DELETE /api/mcp/servers/" + url.PathEscape(name)
	body, err := c.Do(ctx, "DELETE", "/api/mcp/servers/"+url.PathEscape(name), nil)
	if err != nil {
		return err
	}
	var out okEnvelope
	if err := json.Unmarshal(body, &out); err != nil {
		return &Error{Kind: KindDecode, Op: op, Err: err}
	}
	if out.OK != nil && !*out.OK {
		return &Error{Kind: KindStatus, Op: op, Status: 200, Body: refusedMessage(out.Error, "MCP 服务器移除未生效。")}
	}
	return nil
}

// SetMCPServerEnabled performs POST /api/mcp/servers/:name/toggle {enabled}
// (src/mcp/index.js: the "toggle" / "enabled" action persists the flag and
// connects/disconnects accordingly). An unknown server yields 404 via Do.
func (c *Client) SetMCPServerEnabled(ctx context.Context, name string, enable bool) error {
	name = strings.TrimSpace(name)
	if name == "" {
		return &Error{Kind: KindInvalidRequest, Op: "POST /api/mcp/servers/:name/toggle", Err: errors.New("MCP 服务器名称不能为空")}
	}
	op := "POST /api/mcp/servers/" + url.PathEscape(name) + "/toggle"
	body, err := c.Do(ctx, "POST", "/api/mcp/servers/"+url.PathEscape(name)+"/toggle", map[string]any{"enabled": enable})
	if err != nil {
		return err
	}
	var out okEnvelope
	if err := json.Unmarshal(body, &out); err != nil {
		return &Error{Kind: KindDecode, Op: op, Err: err}
	}
	if out.OK != nil && !*out.OK {
		return &Error{Kind: KindStatus, Op: op, Status: 200, Body: refusedMessage(out.Error, "MCP 服务器启停未生效。")}
	}
	return nil
}

// ---------- Extensions: Plugins ----------

// PluginInfo mirrors one entry of GET /api/plugins → plugins[]
// (src/plugins/registry.js getPluginSnapshot: toolCount / hookCount).
type PluginInfo struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Version     string `json:"version"`
	Description string `json:"description"`
	Source      string `json:"source"`
	Enabled     bool   `json:"enabled"`
	State       string `json:"state"` // active | inactive | error
	ToolCount   int    `json:"toolCount"`
	HookCount   int    `json:"hookCount"`
}

// PluginSnapshot mirrors GET /api/plugins (PluginRegistry.getStatusSnapshot,
// which includes the full plugins[] array next to the counts — verified in
// src/plugins/registry.js, so one request suffices) and the snapshot returned
// by POST /api/plugins/reload.
type PluginSnapshot struct {
	TotalPlugins  int          `json:"totalPlugins"`
	ActivePlugins int          `json:"activePlugins"`
	TotalTools    int          `json:"totalTools"`
	TotalHooks    int          `json:"totalHooks"`
	Plugins       []PluginInfo `json:"plugins"`
}

// PluginStatus performs GET /api/plugins.
func (c *Client) PluginStatus(ctx context.Context) (*PluginSnapshot, error) {
	const op = "GET /api/plugins"
	body, err := c.Do(ctx, "GET", "/api/plugins", nil)
	if err != nil {
		return nil, err
	}
	var out PluginSnapshot
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, &Error{Kind: KindDecode, Op: op, Err: err}
	}
	return &out, nil
}

// ReloadPlugins performs POST /api/plugins/reload and returns the refreshed
// snapshot.
func (c *Client) ReloadPlugins(ctx context.Context) (*PluginSnapshot, error) {
	const op = "POST /api/plugins/reload"
	body, err := c.Do(ctx, "POST", "/api/plugins/reload", map[string]any{})
	if err != nil {
		return nil, err
	}
	var out PluginSnapshot
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, &Error{Kind: KindDecode, Op: op, Err: err}
	}
	return &out, nil
}

// InstallPlugin performs POST /api/plugins/install {sourceDir} ({ok, plugin}).
func (c *Client) InstallPlugin(ctx context.Context, sourceDir string) error {
	const op = "POST /api/plugins/install"
	sourceDir = strings.TrimSpace(sourceDir)
	if sourceDir == "" {
		return &Error{Kind: KindInvalidRequest, Op: op, Err: errors.New("插件目录不能为空")}
	}
	body, err := c.Do(ctx, "POST", "/api/plugins/install", map[string]any{"sourceDir": sourceDir})
	if err != nil {
		return err
	}
	var out okEnvelope
	if err := json.Unmarshal(body, &out); err != nil {
		return &Error{Kind: KindDecode, Op: op, Err: err}
	}
	if out.OK != nil && !*out.OK {
		return &Error{Kind: KindStatus, Op: op, Status: 200, Body: refusedMessage(out.Error, "插件安装未生效。")}
	}
	return nil
}

// RemovePlugin performs DELETE /api/plugins/:id ({ok, removed}).
func (c *Client) RemovePlugin(ctx context.Context, id string) error {
	id = strings.TrimSpace(id)
	if id == "" {
		return &Error{Kind: KindInvalidRequest, Op: "DELETE /api/plugins/:id", Err: errors.New("插件 id 不能为空")}
	}
	op := "DELETE /api/plugins/" + url.PathEscape(id)
	body, err := c.Do(ctx, "DELETE", "/api/plugins/"+url.PathEscape(id), nil)
	if err != nil {
		return err
	}
	var out okEnvelope
	if err := json.Unmarshal(body, &out); err != nil {
		return &Error{Kind: KindDecode, Op: op, Err: err}
	}
	if out.OK != nil && !*out.OK {
		return &Error{Kind: KindStatus, Op: op, Status: 200, Body: refusedMessage(out.Error, "插件卸载未生效。")}
	}
	return nil
}

// ---------- Automation ----------

// AutomationDriver is one driver block of /api/automation/status (browser or
// computer). browser carries activeSessions; computer carries platform.
type AutomationDriver struct {
	Available        bool   `json:"available"`
	Driver           string `json:"driver"`
	Reason           string `json:"reason"`
	ActiveSessions   int    `json:"activeSessions"`
	Platform         string `json:"platform"`
	EmergencyStopped bool   `json:"emergencyStopped"`
}

// AutomationStatus mirrors GET /api/automation/status and the payload of
// POST /api/automation/kill (src/api/server.js: browser / computer blocks plus
// the top-level emergency_stopped flag).
type AutomationStatus struct {
	Browser          AutomationDriver `json:"browser"`
	Computer         AutomationDriver `json:"computer"`
	EmergencyStopped bool             `json:"emergency_stopped"`
}

// AutomationStatus performs GET /api/automation/status?refresh=1 (refresh
// forces a fresh driver detection instead of the cached result).
func (c *Client) AutomationStatus(ctx context.Context) (*AutomationStatus, error) {
	const path = "/api/automation/status?refresh=1"
	body, err := c.Do(ctx, "GET", path, nil)
	if err != nil {
		return nil, err
	}
	var out AutomationStatus
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, &Error{Kind: KindDecode, Op: "GET " + path, Err: err}
	}
	return &out, nil
}

// AutomationKill performs POST /api/automation/kill {stopped:true} and returns
// the post-kill status payload (same shape as the status endpoint).
func (c *Client) AutomationKill(ctx context.Context) (*AutomationStatus, error) {
	return c.automationSetStopped(ctx, true)
}

// AutomationResume clears the emergency-stop flag via POST /api/automation/kill
// {stopped:false} and returns the resulting status.
func (c *Client) AutomationResume(ctx context.Context) (*AutomationStatus, error) {
	return c.automationSetStopped(ctx, false)
}

func (c *Client) automationSetStopped(ctx context.Context, stopped bool) (*AutomationStatus, error) {
	const op = "POST /api/automation/kill"
	body, err := c.Do(ctx, "POST", "/api/automation/kill", map[string]any{"stopped": stopped})
	if err != nil {
		return nil, err
	}
	var out AutomationStatus
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, &Error{Kind: KindDecode, Op: op, Err: err}
	}
	return &out, nil
}
