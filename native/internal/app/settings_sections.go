package app

import (
	"context"
	"strings"
	"sync"

	"agentfusion/native/internal/client"
	"agentfusion/native/internal/views"
)

// Settings sections Subagents / Skills / Memory / Extensions / Automation.
//
// Every action follows the pattern of actionRefreshModels / actionSetApprovalMode
// in settings.go: resolve the client under c.mu, flip the section's Busy flag
// (Busy=true, Error/Notice cleared), run the request on a goroutine with
// reqCtx(), then apply the server answer into SettingsState on the main thread.
// Nothing here writes model signals off the main thread: postToMain runs the
// closure inline when no Post is installed (tests), otherwise it queues it.

// ---------- client → views converters ----------

func subagentProfilesOf(list []client.SubagentProfile) []views.SubagentProfile {
	out := make([]views.SubagentProfile, 0, len(list))
	for _, p := range list {
		model := ""
		if p.Model != nil {
			model = *p.Model
		}
		thinking := ""
		if p.ThinkingLevel != nil {
			thinking = *p.ThinkingLevel
		}
		tools := append([]string(nil), p.Tools...)
		if len(tools) == 0 {
			tools = []string{views.ToolsAll}
		}
		out = append(out, views.SubagentProfile{
			Name:          p.Name,
			Description:   p.Description,
			Tools:         tools,
			ReadOnly:      p.ReadOnly,
			Model:         model,
			ThinkingLevel: thinking,
			Source:        p.Source,
		})
	}
	return out
}

func skillInfosOf(list []client.SkillInfo) []views.SkillInfo {
	out := make([]views.SkillInfo, 0, len(list))
	for _, s := range list {
		path := ""
		if s.SourcePath != nil {
			path = *s.SourcePath
		}
		out = append(out, views.SkillInfo{
			Name:        s.Name,
			Description: s.Description,
			WhenToUse:   s.WhenToUse,
			Source:      s.Source,
			SourcePath:  path,
		})
	}
	return out
}

func skillProposalsOf(list []client.SkillProposal) []views.SkillProposal {
	out := make([]views.SkillProposal, 0, len(list))
	for _, p := range list {
		out = append(out, views.SkillProposal{
			ID:           p.ID,
			Title:        p.Title,
			Body:         p.Body,
			Tags:         append([]string(nil), p.Tags...),
			Status:       p.Status,
			Reason:       p.Reason,
			GuardVerdict: p.GuardVerdict,
			CreatedAt:    p.CreatedAt,
		})
	}
	return out
}

func skillReportOf(r client.SkillReport) *views.SkillReport {
	return &views.SkillReport{
		Proposed: r.Proposed,
		Approved: r.Approved,
		Adopted:  r.Adopted,
		Rejected: r.Rejected,
		Deferred: r.Deferred,
	}
}

func memoryEntryOf(e client.MemoryEntry) views.MemoryEntry {
	return views.MemoryEntry{
		ID:      e.ID,
		Scope:   e.Scope,
		Content: e.Content,
		Tags:    append([]string(nil), e.Tags...),
		Pinned:  e.Pinned,
		Target:  e.Target,
	}
}

func memoryEntriesOf(list []client.MemoryEntry) []views.MemoryEntry {
	out := make([]views.MemoryEntry, 0, len(list))
	for _, e := range list {
		out = append(out, memoryEntryOf(e))
	}
	return out
}

func memoryStatsOf(s client.MemoryStats) *views.MemoryStats {
	byScope := make(map[string]int, len(s.ByScope))
	for k, v := range s.ByScope {
		byScope[k] = v
	}
	return &views.MemoryStats{Total: s.Total, Pinned: s.Pinned, ByScope: byScope}
}

func mcpSnapshotOf(s *client.MCPSnapshot) *views.MCPSnapshot {
	if s == nil {
		return nil
	}
	out := &views.MCPSnapshot{
		TotalServers:     s.TotalServers,
		ConnectedServers: s.ConnectedServers,
		TotalTools:       s.TotalTools,
		Servers:          make([]views.MCPServer, 0, len(s.Servers)),
	}
	for _, srv := range s.Servers {
		out.Servers = append(out.Servers, views.MCPServer{
			Name:      srv.Name,
			State:     srv.State,
			Source:    srv.Source,
			Enabled:   srv.Enabled,
			Transport: srv.Transport,
			ToolCount: srv.ToolCount,
			LastError: srv.LastError,
		})
	}
	return out
}

func pluginSnapshotOf(s *client.PluginSnapshot) *views.PluginSnapshot {
	if s == nil {
		return nil
	}
	out := &views.PluginSnapshot{
		TotalPlugins:  s.TotalPlugins,
		ActivePlugins: s.ActivePlugins,
		TotalTools:    s.TotalTools,
		TotalHooks:    s.TotalHooks,
		Plugins:       make([]views.PluginInfo, 0, len(s.Plugins)),
	}
	for _, p := range s.Plugins {
		out.Plugins = append(out.Plugins, views.PluginInfo{
			ID:          p.ID,
			Name:        p.Name,
			Version:     p.Version,
			Description: p.Description,
			State:       p.State,
			Enabled:     p.Enabled,
			ToolCount:   p.ToolCount,
			HookCount:   p.HookCount,
		})
	}
	return out
}

func automationStatusOf(s *client.AutomationStatus) *views.AutomationStatus {
	if s == nil {
		return nil
	}
	return &views.AutomationStatus{
		BrowserAvailable:  s.Browser.Available,
		BrowserDriver:     s.Browser.Driver,
		BrowserReason:     s.Browser.Reason,
		BrowserSessions:   s.Browser.ActiveSessions,
		ComputerAvailable: s.Computer.Available,
		ComputerDriver:    s.Computer.Driver,
		ComputerReason:    s.Computer.Reason,
		EmergencyStopped:  s.EmergencyStopped,
	}
}

// ---------- section switching ----------

// actionSelectSettingsSection is invoked after the sidebar already moved the
// model to sec; it re-asserts the selection on the main thread and asks the
// controller to prefetch that section's data.
func (c *Controller) actionSelectSettingsSection(sec views.SettingsSection) {
	c.postToMain(func() { c.model.SettingsSection.Set(sec) })
	c.mu.Lock()
	api := c.api
	c.mu.Unlock()
	ctx, cancel := c.reqCtx()
	defer cancel()
	c.prefetchSettingsSection(ctx, api, sec)
}

// prefetchSettingsSection launches the refresh action matching sec. Each
// refresh action resolves the client itself and flips its own Busy/Error
// fields (including the "服务未连接" message when api is nil), so this is a
// plain dispatch; sections without a backend call are ignored. ctx and api
// are accepted for the call-site's convenience and are not used directly.
func (c *Controller) prefetchSettingsSection(ctx context.Context, api API, sec views.SettingsSection) {
	_, _ = ctx, api
	switch sec {
	case views.SettingsSubagents:
		c.actionRefreshSubagents()
	case views.SettingsSkills:
		c.actionRefreshSkills()
	case views.SettingsMemory:
		c.actionRefreshMemory()
	case views.SettingsExtensions:
		c.actionRefreshExtensions()
	case views.SettingsAutomation:
		c.actionRefreshAutomation()
	}
}

// ---------- Subagents ----------

// actionRefreshSubagents loads GET /api/agents.
func (c *Controller) actionRefreshSubagents() {
	c.mu.Lock()
	api := c.api
	c.mu.Unlock()
	if api == nil {
		c.updateSettingsState(func(st *views.SettingsState) {
			st.SubagentsError = "服务未连接，无法读取子代理档案。"
		}, false)
		return
	}
	c.updateSettingsState(func(st *views.SettingsState) {
		st.SubagentsError = ""
	}, false)

	go func() {
		ctx, cancel := c.reqCtx()
		defer cancel()
		profiles, err := api.Agents(ctx)
		if err != nil {
			c.updateSettingsState(func(st *views.SettingsState) {
				st.SubagentsError = friendlyError(err)
			}, false)
			return
		}
		c.updateSettingsState(func(st *views.SettingsState) {
			st.Subagents = subagentProfilesOf(profiles)
			st.SubagentsError = ""
		}, false)
	}()
}

// ---------- Skills ----------

// fetchSkillsAndProposals runs GET /api/skills and GET /api/skills/proposals
// in parallel (two goroutines + WaitGroup, like loadSettingsSnapshot).
func fetchSkillsAndProposals(ctx context.Context, api API) ([]client.SkillInfo, error, *client.SkillProposalsResponse, error) {
	var (
		wg        sync.WaitGroup
		skills    []client.SkillInfo
		skillsErr error
		props     *client.SkillProposalsResponse
		propsErr  error
	)
	wg.Add(2)
	go func() { defer wg.Done(); skills, skillsErr = api.Skills(ctx) }()
	go func() { defer wg.Done(); props, propsErr = api.SkillProposals(ctx) }()
	wg.Wait()
	return skills, skillsErr, props, propsErr
}

// applySkillsResult writes one fetch outcome into st; the first error wins
// SkillsError and the other list still applies when it succeeded.
func applySkillsResult(st *views.SettingsState, skills []client.SkillInfo, skillsErr error, props *client.SkillProposalsResponse, propsErr error) {
	if skillsErr != nil {
		st.SkillsError = friendlyError(skillsErr)
	} else {
		st.Skills = skillInfosOf(skills)
	}
	if propsErr != nil {
		if st.SkillsError == "" {
			st.SkillsError = friendlyError(propsErr)
		}
		return
	}
	if props != nil {
		st.SkillProposals = skillProposalsOf(props.Proposals)
		st.SkillReport = skillReportOf(props.Report)
	}
}

// actionRefreshSkills loads GET /api/skills and GET /api/skills/proposals.
func (c *Controller) actionRefreshSkills() {
	c.mu.Lock()
	api := c.api
	c.mu.Unlock()
	if api == nil {
		c.updateSettingsState(func(st *views.SettingsState) {
			st.SkillsError = "服务未连接，无法读取技能。"
		}, false)
		return
	}
	c.updateSettingsState(func(st *views.SettingsState) {
		st.SkillsError = ""
	}, false)

	go func() {
		ctx, cancel := c.reqCtx()
		defer cancel()
		skills, skillsErr, props, propsErr := fetchSkillsAndProposals(ctx, api)
		c.updateSettingsState(func(st *views.SettingsState) {
			applySkillsResult(st, skills, skillsErr, props, propsErr)
		}, false)
	}()
}

// actionReviewSkillProposal posts a review decision (adopt / reject / defer)
// and refreshes the proposals list.
func (c *Controller) actionReviewSkillProposal(id, decision string) {
	id = strings.TrimSpace(id)
	if id == "" {
		return
	}
	c.mu.Lock()
	api := c.api
	c.mu.Unlock()
	if api == nil {
		c.updateSettingsState(func(st *views.SettingsState) {
			st.SkillsError = "服务未连接，无法审核技能提案。"
		}, false)
		return
	}
	c.updateSettingsState(func(st *views.SettingsState) {
		st.SkillsBusy = true
		st.SkillsError = ""
		st.SkillsNotice = ""
	}, false)

	go func() {
		ctx, cancel := c.reqCtx()
		defer cancel()
		if err := api.ReviewSkillProposal(ctx, id, decision); err != nil {
			c.updateSettingsState(func(st *views.SettingsState) {
				st.SkillsBusy = false
				st.SkillsError = friendlyError(err)
			}, false)
			return
		}
		c.updateSettingsState(func(st *views.SettingsState) {
			st.SkillsBusy = false
			st.SkillsNotice = "技能提案已审核。"
		}, false)
		c.refreshSkills(api, ctx)
	}()
}

// actionAdoptSkillProposal posts adopt (the server reloads the skills registry
// itself on success) and refreshes both lists so the new skill shows up.
func (c *Controller) actionAdoptSkillProposal(id string) {
	id = strings.TrimSpace(id)
	if id == "" {
		return
	}
	c.mu.Lock()
	api := c.api
	c.mu.Unlock()
	if api == nil {
		c.updateSettingsState(func(st *views.SettingsState) {
			st.SkillsError = "服务未连接，无法采纳技能提案。"
		}, false)
		return
	}
	c.updateSettingsState(func(st *views.SettingsState) {
		st.SkillsBusy = true
		st.SkillsError = ""
		st.SkillsNotice = ""
	}, false)

	go func() {
		ctx, cancel := c.reqCtx()
		defer cancel()
		if err := api.AdoptSkillProposal(ctx, id); err != nil {
			c.updateSettingsState(func(st *views.SettingsState) {
				st.SkillsBusy = false
				st.SkillsError = friendlyError(err)
			}, false)
			return
		}
		c.updateSettingsState(func(st *views.SettingsState) {
			st.SkillsBusy = false
			st.SkillsNotice = "技能提案已采纳。"
		}, false)
		c.refreshSkills(api, ctx)
	}()
}

// refreshSkills re-reads skills + proposals with an existing client and
// context after a successful write; failures keep the current lists.
func (c *Controller) refreshSkills(api API, ctx context.Context) {
	skills, skillsErr, props, propsErr := fetchSkillsAndProposals(ctx, api)
	c.updateSettingsState(func(st *views.SettingsState) {
		if skillsErr == nil {
			st.Skills = skillInfosOf(skills)
		}
		if propsErr == nil && props != nil {
			st.SkillProposals = skillProposalsOf(props.Proposals)
			st.SkillReport = skillReportOf(props.Report)
		}
	}, false)
}

// ---------- Memory ----------

// applyMemoryResult writes one GET /api/memory outcome into st.
func applyMemoryResult(st *views.SettingsState, resp *client.MemoryResponse, err error) {
	if err != nil {
		st.MemoryError = friendlyError(err)
		return
	}
	st.MemoryEntries = memoryEntriesOf(resp.Entries)
	st.MemoryStats = memoryStatsOf(resp.Stats)
	st.MemoryError = ""
}

// actionRefreshMemory loads GET /api/memory (entries + stats).
func (c *Controller) actionRefreshMemory() {
	c.mu.Lock()
	api := c.api
	c.mu.Unlock()
	if api == nil {
		c.updateSettingsState(func(st *views.SettingsState) {
			st.MemoryError = "服务未连接，无法读取记忆。"
		}, false)
		return
	}
	c.updateSettingsState(func(st *views.SettingsState) {
		st.MemoryError = ""
	}, false)

	go func() {
		ctx, cancel := c.reqCtx()
		defer cancel()
		resp, err := api.Memory(ctx)
		c.updateSettingsState(func(st *views.SettingsState) {
			applyMemoryResult(st, resp, err)
		}, false)
	}()
}

// actionSearchMemory loads GET /api/memory/search?q= and replaces only the
// entry list (stats stay untouched); an empty query shows the full list.
func (c *Controller) actionSearchMemory(query string) {
	query = strings.TrimSpace(query)
	if query == "" {
		c.actionRefreshMemory()
		return
	}
	c.mu.Lock()
	api := c.api
	c.mu.Unlock()
	if api == nil {
		c.updateSettingsState(func(st *views.SettingsState) {
			st.MemoryError = "服务未连接，无法检索记忆。"
		}, false)
		return
	}
	c.updateSettingsState(func(st *views.SettingsState) {
		st.MemoryError = ""
	}, false)

	go func() {
		ctx, cancel := c.reqCtx()
		defer cancel()
		entries, err := api.SearchMemory(ctx, query)
		if err != nil {
			c.updateSettingsState(func(st *views.SettingsState) {
				st.MemoryError = friendlyError(err)
			}, false)
			return
		}
		c.updateSettingsState(func(st *views.SettingsState) {
			st.MemoryEntries = memoryEntriesOf(entries)
			st.MemoryError = ""
		}, false)
	}()
}

// actionAddMemory posts a new global entry, clears the draft + pinned toggle
// on the main thread (only after server confirmation) and reloads the list.
func (c *Controller) actionAddMemory(content string, pinned bool) {
	content = strings.TrimSpace(content)
	if content == "" {
		return
	}
	c.mu.Lock()
	api := c.api
	c.mu.Unlock()
	if api == nil {
		c.updateSettingsState(func(st *views.SettingsState) {
			st.MemoryError = "服务未连接，无法新增记忆。"
		}, false)
		return
	}
	c.updateSettingsState(func(st *views.SettingsState) {
		st.MemoryBusy = true
		st.MemoryError = ""
		st.MemoryNotice = ""
	}, false)

	go func() {
		ctx, cancel := c.reqCtx()
		defer cancel()
		if _, err := api.AddMemory(ctx, content, pinned); err != nil {
			c.updateSettingsState(func(st *views.SettingsState) {
				st.MemoryBusy = false
				st.MemoryError = friendlyError(err)
			}, false)
			return
		}
		c.postToMain(func() {
			c.model.SettingsMemoryDraft.Set("")
			c.model.SettingsMemoryPinDraft.Set(false)
		})
		c.updateSettingsState(func(st *views.SettingsState) {
			st.MemoryBusy = false
			st.MemoryNotice = "记忆已新增。"
		}, false)
		c.refreshMemory(api, ctx)
	}()
}

// actionUpdateMemory puts the edited content/pinned for the entry being
// edited, clears the edit id/body on the main thread and reloads the list.
func (c *Controller) actionUpdateMemory(id string, content string, pinned bool) {
	content = strings.TrimSpace(content)
	if strings.TrimSpace(id) == "" || content == "" {
		return
	}
	c.mu.Lock()
	api := c.api
	c.mu.Unlock()
	if api == nil {
		c.updateSettingsState(func(st *views.SettingsState) {
			st.MemoryError = "服务未连接，无法修改记忆。"
		}, false)
		return
	}
	c.updateSettingsState(func(st *views.SettingsState) {
		st.MemoryBusy = true
		st.MemoryError = ""
		st.MemoryNotice = ""
	}, false)

	go func() {
		ctx, cancel := c.reqCtx()
		defer cancel()
		if _, err := api.UpdateMemory(ctx, id, content, pinned); err != nil {
			c.updateSettingsState(func(st *views.SettingsState) {
				st.MemoryBusy = false
				st.MemoryError = friendlyError(err)
			}, false)
			return
		}
		c.postToMain(func() {
			c.model.SettingsMemoryEditID.Set("")
			c.model.SettingsMemoryEditBody.Set("")
		})
		c.updateSettingsState(func(st *views.SettingsState) {
			st.MemoryBusy = false
			st.MemoryNotice = "记忆已更新。"
		}, false)
		c.refreshMemory(api, ctx)
	}()
}

// actionDeleteMemory deletes one entry and reloads the list.
func (c *Controller) actionDeleteMemory(id string) {
	if strings.TrimSpace(id) == "" {
		return
	}
	c.mu.Lock()
	api := c.api
	c.mu.Unlock()
	if api == nil {
		c.updateSettingsState(func(st *views.SettingsState) {
			st.MemoryError = "服务未连接，无法删除记忆。"
		}, false)
		return
	}
	c.updateSettingsState(func(st *views.SettingsState) {
		st.MemoryBusy = true
		st.MemoryError = ""
		st.MemoryNotice = ""
	}, false)

	go func() {
		ctx, cancel := c.reqCtx()
		defer cancel()
		if err := api.DeleteMemory(ctx, id); err != nil {
			c.updateSettingsState(func(st *views.SettingsState) {
				st.MemoryBusy = false
				st.MemoryError = friendlyError(err)
			}, false)
			return
		}
		c.updateSettingsState(func(st *views.SettingsState) {
			st.MemoryBusy = false
			st.MemoryNotice = "记忆已删除。"
		}, false)
		c.refreshMemory(api, ctx)
	}()
}

// refreshMemory re-reads GET /api/memory after a successful write; a failure
// keeps the current list (the write itself already succeeded).
func (c *Controller) refreshMemory(api API, ctx context.Context) {
	resp, err := api.Memory(ctx)
	if err != nil {
		return
	}
	c.updateSettingsState(func(st *views.SettingsState) {
		applyMemoryResult(st, resp, nil)
	}, false)
}

// ---------- Extensions ----------

// applyExtensionsResult writes the MCP + plugin fetch outcome into st; each
// snapshot applies independently, the first error wins ExtensionsError.
func applyExtensionsResult(st *views.SettingsState, mcp *client.MCPSnapshot, mcpErr error, plugins *client.PluginSnapshot, pluginErr error) {
	if mcpErr != nil {
		st.ExtensionsError = friendlyError(mcpErr)
	} else {
		st.MCP = mcpSnapshotOf(mcp)
	}
	if pluginErr != nil {
		if st.ExtensionsError == "" {
			st.ExtensionsError = friendlyError(pluginErr)
		}
		return
	}
	st.Plugins = pluginSnapshotOf(plugins)
}

// actionRefreshExtensions loads GET /api/mcp and GET /api/plugins in parallel.
func (c *Controller) actionRefreshExtensions() {
	c.mu.Lock()
	api := c.api
	c.mu.Unlock()
	if api == nil {
		c.updateSettingsState(func(st *views.SettingsState) {
			st.ExtensionsError = "服务未连接，无法读取扩展状态。"
		}, false)
		return
	}
	c.updateSettingsState(func(st *views.SettingsState) {
		st.ExtensionsError = ""
	}, false)

	go func() {
		ctx, cancel := c.reqCtx()
		defer cancel()
		var (
			wg        sync.WaitGroup
			mcp       *client.MCPSnapshot
			mcpErr    error
			plugins   *client.PluginSnapshot
			pluginErr error
		)
		wg.Add(2)
		go func() { defer wg.Done(); mcp, mcpErr = api.MCPStatus(ctx) }()
		go func() { defer wg.Done(); plugins, pluginErr = api.PluginStatus(ctx) }()
		wg.Wait()
		c.updateSettingsState(func(st *views.SettingsState) {
			applyExtensionsResult(st, mcp, mcpErr, plugins, pluginErr)
		}, false)
	}()
}

// beginExtensionsWrite resolves the client and marks the Extensions section
// busy; it reports false (after setting the error) when there is no client.
func (c *Controller) beginExtensionsWrite(errNoService string) (API, bool) {
	c.mu.Lock()
	api := c.api
	c.mu.Unlock()
	if api == nil {
		c.updateSettingsState(func(st *views.SettingsState) {
			st.ExtensionsError = errNoService
		}, false)
		return nil, false
	}
	c.updateSettingsState(func(st *views.SettingsState) {
		st.ExtensionsBusy = true
		st.ExtensionsError = ""
		st.ExtensionsNotice = ""
	}, false)
	return api, true
}

// endExtensionsWrite clears the busy flag and stores either the error or the
// success notice.
func (c *Controller) endExtensionsWrite(err error, notice string) {
	c.updateSettingsState(func(st *views.SettingsState) {
		st.ExtensionsBusy = false
		if err != nil {
			st.ExtensionsError = friendlyError(err)
			return
		}
		st.ExtensionsNotice = notice
	}, false)
}

// refreshMCP / refreshPlugins re-read one snapshot after a successful write;
// failures keep the current snapshot.
func (c *Controller) refreshMCP(api API, ctx context.Context) {
	snap, err := api.MCPStatus(ctx)
	if err != nil {
		return
	}
	c.updateSettingsState(func(st *views.SettingsState) {
		st.MCP = mcpSnapshotOf(snap)
	}, false)
}

func (c *Controller) refreshPlugins(api API, ctx context.Context) {
	snap, err := api.PluginStatus(ctx)
	if err != nil {
		return
	}
	c.updateSettingsState(func(st *views.SettingsState) {
		st.Plugins = pluginSnapshotOf(snap)
	}, false)
}

// actionReloadMCP posts /api/mcp/reload and applies the returned snapshot.
func (c *Controller) actionReloadMCP() {
	api, ok := c.beginExtensionsWrite("服务未连接，无法重载 MCP。")
	if !ok {
		return
	}
	go func() {
		ctx, cancel := c.reqCtx()
		defer cancel()
		snap, err := api.ReloadMCP(ctx)
		if err != nil {
			c.endExtensionsWrite(err, "")
			return
		}
		c.updateSettingsState(func(st *views.SettingsState) {
			st.MCP = mcpSnapshotOf(snap)
		}, false)
		c.endExtensionsWrite(nil, "MCP 服务器已重载。")
	}()
}

// actionReloadPlugins posts /api/plugins/reload and applies the snapshot.
func (c *Controller) actionReloadPlugins() {
	api, ok := c.beginExtensionsWrite("服务未连接，无法重载插件。")
	if !ok {
		return
	}
	go func() {
		ctx, cancel := c.reqCtx()
		defer cancel()
		snap, err := api.ReloadPlugins(ctx)
		if err != nil {
			c.endExtensionsWrite(err, "")
			return
		}
		c.updateSettingsState(func(st *views.SettingsState) {
			st.Plugins = pluginSnapshotOf(snap)
		}, false)
		c.endExtensionsWrite(nil, "插件已重载。")
	}()
}

// actionAddMCPServer posts a new server config, clears the three inputs on the
// main thread and reloads the MCP list.
func (c *Controller) actionAddMCPServer(name, command, args string) {
	name, command = strings.TrimSpace(name), strings.TrimSpace(command)
	if name == "" || command == "" {
		return
	}
	api, ok := c.beginExtensionsWrite("服务未连接，无法添加 MCP 服务器。")
	if !ok {
		return
	}
	go func() {
		ctx, cancel := c.reqCtx()
		defer cancel()
		if err := api.AddMCPServer(ctx, name, command, args); err != nil {
			c.endExtensionsWrite(err, "")
			return
		}
		c.postToMain(func() {
			c.model.SettingsMCPName.Set("")
			c.model.SettingsMCPCommand.Set("")
			c.model.SettingsMCPArgs.Set("")
		})
		c.endExtensionsWrite(nil, "MCP 服务器已添加："+name+"。")
		c.refreshMCP(api, ctx)
	}()
}

// actionRemoveMCPServer deletes a server and reloads the MCP list.
func (c *Controller) actionRemoveMCPServer(name string) {
	name = strings.TrimSpace(name)
	if name == "" {
		return
	}
	api, ok := c.beginExtensionsWrite("服务未连接，无法移除 MCP 服务器。")
	if !ok {
		return
	}
	go func() {
		ctx, cancel := c.reqCtx()
		defer cancel()
		if err := api.RemoveMCPServer(ctx, name); err != nil {
			c.endExtensionsWrite(err, "")
			return
		}
		c.endExtensionsWrite(nil, "MCP 服务器已移除："+name+"。")
		c.refreshMCP(api, ctx)
	}()
}

// actionToggleMCPServer enables/disables a server and reloads the MCP list.
func (c *Controller) actionToggleMCPServer(name string, enable bool) {
	name = strings.TrimSpace(name)
	if name == "" {
		return
	}
	api, ok := c.beginExtensionsWrite("服务未连接，无法切换 MCP 服务器。")
	if !ok {
		return
	}
	go func() {
		ctx, cancel := c.reqCtx()
		defer cancel()
		if err := api.SetMCPServerEnabled(ctx, name, enable); err != nil {
			c.endExtensionsWrite(err, "")
			return
		}
		notice := "MCP 服务器已停用：" + name + "。"
		if enable {
			notice = "MCP 服务器已启用：" + name + "。"
		}
		c.endExtensionsWrite(nil, notice)
		c.refreshMCP(api, ctx)
	}()
}

// actionInstallPlugin installs from a local directory, clears the input on the
// main thread and reloads the plugin list.
func (c *Controller) actionInstallPlugin(sourceDir string) {
	sourceDir = strings.TrimSpace(sourceDir)
	if sourceDir == "" {
		return
	}
	api, ok := c.beginExtensionsWrite("服务未连接，无法安装插件。")
	if !ok {
		return
	}
	go func() {
		ctx, cancel := c.reqCtx()
		defer cancel()
		if err := api.InstallPlugin(ctx, sourceDir); err != nil {
			c.endExtensionsWrite(err, "")
			return
		}
		c.postToMain(func() {
			c.model.SettingsPluginDir.Set("")
		})
		c.endExtensionsWrite(nil, "插件已安装。")
		c.refreshPlugins(api, ctx)
	}()
}

// actionRemovePlugin uninstalls a plugin and reloads the plugin list.
func (c *Controller) actionRemovePlugin(id string) {
	id = strings.TrimSpace(id)
	if id == "" {
		return
	}
	api, ok := c.beginExtensionsWrite("服务未连接，无法卸载插件。")
	if !ok {
		return
	}
	go func() {
		ctx, cancel := c.reqCtx()
		defer cancel()
		if err := api.RemovePlugin(ctx, id); err != nil {
			c.endExtensionsWrite(err, "")
			return
		}
		c.endExtensionsWrite(nil, "插件已卸载。")
		c.refreshPlugins(api, ctx)
	}()
}

// ---------- Automation ----------

// actionRefreshAutomation loads GET /api/automation/status?refresh=1.
func (c *Controller) actionRefreshAutomation() {
	c.mu.Lock()
	api := c.api
	c.mu.Unlock()
	if api == nil {
		c.updateSettingsState(func(st *views.SettingsState) {
			st.AutomationError = "服务未连接，无法读取自动化状态。"
		}, false)
		return
	}
	c.updateSettingsState(func(st *views.SettingsState) {
		st.AutomationError = ""
	}, false)

	go func() {
		ctx, cancel := c.reqCtx()
		defer cancel()
		status, err := api.AutomationStatus(ctx)
		if err != nil {
			c.updateSettingsState(func(st *views.SettingsState) {
				st.AutomationError = friendlyError(err)
			}, false)
			return
		}
		c.updateSettingsState(func(st *views.SettingsState) {
			st.Automation = automationStatusOf(status)
			st.AutomationError = ""
		}, false)
	}()
}

// actionAutomationKill posts the emergency stop, applies the returned status
// (the kill response carries the full status payload; when it is missing the
// flag is set directly), clears the confirmation flag on the main thread and
// re-fetches the authoritative status.
func (c *Controller) actionAutomationKill()   { c.actionAutomationSetStopped(true) }
func (c *Controller) actionAutomationResume() { c.actionAutomationSetStopped(false) }

// actionAutomationSetStopped 切换紧急停止标志：stopped=true 执行紧急停止，
// stopped=false 清除标志恢复自动化。两者共用同一端点与状态载荷。
func (c *Controller) actionAutomationSetStopped(stopped bool) {
	c.mu.Lock()
	api := c.api
	c.mu.Unlock()
	if api == nil {
		c.updateSettingsState(func(st *views.SettingsState) {
			if stopped {
				st.AutomationError = "服务未连接，无法执行紧急停止。"
			} else {
				st.AutomationError = "服务未连接，无法恢复自动化。"
			}
		}, false)
		return
	}
	c.updateSettingsState(func(st *views.SettingsState) {
		st.AutomationBusy = true
		st.AutomationError = ""
		st.AutomationNotice = ""
	}, false)

	go func() {
		ctx, cancel := c.reqCtx()
		defer cancel()
		var (
			res *client.AutomationStatus
			err error
		)
		if stopped {
			res, err = api.AutomationKill(ctx)
		} else {
			res, err = api.AutomationResume(ctx)
		}
		if err != nil {
			c.updateSettingsState(func(st *views.SettingsState) {
				st.AutomationBusy = false
				st.AutomationError = friendlyError(err)
			}, false)
			return
		}
		notice := "已执行紧急停止，浏览器与桌面驱动已暂停。"
		if !stopped {
			notice = "已恢复自动化，浏览器与桌面驱动可继续使用。"
		}
		c.postToMain(func() {
			c.model.SettingsAutomationConfirm.Set(false)
		})
		c.updateSettingsState(func(st *views.SettingsState) {
			st.AutomationBusy = false
			st.AutomationNotice = notice
			if res != nil {
				st.Automation = automationStatusOf(res)
			} else if st.Automation != nil {
				st.Automation.EmergencyStopped = stopped
			} else {
				st.Automation = &views.AutomationStatus{EmergencyStopped: stopped}
			}
		}, false)
		// Authoritative refresh (kill and status share one payload shape).
		if status, err := api.AutomationStatus(ctx); err == nil {
			c.updateSettingsState(func(st *views.SettingsState) {
				st.Automation = automationStatusOf(status)
			}, false)
		}
	}()
}
