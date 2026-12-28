/**
 * HarnessRunner — one persistent pi AgentSession for the single-harness architecture.
 *
 * A main harness is the primary agent of a session (task). A subagent child is a
 * second HarnessRunner with `role: "subagent"`, its own isolated pi session, its own
 * session file and tool allow-list, and no `subagent` tool (delegation is leaf-only).
 *
 * Reused infrastructure: model runtime, hooks + approval gate, toolsets, skills,
 * memory, cache optimizer, tool accuracy guards, output spooling, MCP/plugins,
 * browser/computer automation.
 *
 * Removed from the old BotRunner: room protocol, archetype personas, room tools,
 * multi-member turn orchestration.
 */
import fs from "node:fs";
import path from "node:path";
import { DIRS, assertNotC, ensureDirs, piProjectSettings, TOOL_OUTPUT_CLAMP } from "../config.js";
import { createLogger } from "../log.js";
import { loadPi } from "../engine/pi.js";
import { createHooksExtension } from "../hooks.js";
import { builtinResearchPrompt } from "../skills.js";
import { getMcpCustomTools } from "../mcp/index.js";
import { getPluginCustomTools, getPluginManager } from "../plugins/index.js";
import { CORE_TOOLS, MUTATING_TOOLS, filterDynamicTools, resolveToolsets } from "../toolsets.js";
import { spoolToolOutput, clampToolOutput } from "../engine/clamp.js";
import { computeTurnTelemetry } from "../engine/telemetry.js";
import { openAiUsageFromStream } from "../engine/provider_usage.js";
import {
  canonicalizeTools,
  createCacheOptimizerExtension,
  extractUsageCacheStats,
  appendDeferredReminderToPrompt,
  PrefixCacheTracker,
  PrefixReusingCompactor,
} from "../engine/cache_optimizer.js";
import { scopeTaskEffort, formatUnsupportedEffortError } from "../engine/task_effort.js";
import { supportsPromptCacheKey } from "../engine/provider_config.js";
import {
  FileReadTracker,
  ToolLoopGuard,
  createToolAccuracyExtension,
  enhanceSessionToolAccuracy,
} from "../engine/tool_accuracy.js";
import { isDesktopForegroundTool, makeForegroundGrants, withDesktopForeground } from "../automation/desktop-consent.js";
import { createBrowserTools } from "../automation/browser.js";
import { createComputerTools } from "../automation/computer.js";
import { COMMON_GUIDE, DEFAULT_PRESET_KEY, getPreset, presetPrompt } from "./presets.js";
import { agentSystemPrompt, getAgent, listAgents } from "./agents.js";
import { createSubagentTool, SUBAGENT_TOOL_NAME } from "./subagent.js";
import { memoryTools, skillTools, taskFileTools } from "./tools.js";

const log = createLogger("harness.runner");

const HARNESS_PREAMBLE = `你是 AgentFusion 的主代理（单一 harness）。
你在一个持久会话里与用户协作：直接理解目标、动手完成、如实汇报。需要并行或隔离上下文的工作通过原生子代理工具 subagent 委派，子代理的结果回到你这里统一核对与交付。
保持简洁、具体、结论先行；不要输出与任务无关的客套。`;

const SUBAGENT_PREAMBLE = `你是 AgentFusion 的子代理，在隔离的上下文窗口中运行。独立完成主代理委派的子任务，只返回与任务相关的结果与依据；你不能再委派子代理。`;

/** Extract plain text from a pi assistant message (content blocks). */
export function assistantText(message) {
  if (!message) return "";
  if (typeof message.content === "string") return message.content;
  if (Array.isArray(message.content)) {
    return message.content
      .filter((block) => block && (block.type === "text" || typeof block.text === "string"))
      .map((block) => String(block.text ?? ""))
      .join("");
  }
  return "";
}

/** Normalise raw provider or pi Usage into the flat shape the UI/store expect. */
export function normalizeUsage(usage) {
  if (!usage || typeof usage !== "object") {
    return { input: 0, output: 0, cacheRead: 0, cacheMiss: 0, cacheWrite: 0, totalPromptTokens: 0, total: 0, cost: 0, cacheHitRatePct: 0 };
  }
  const stats = extractUsageCacheStats(usage);
  const cost = typeof usage.cost === "number" ? usage.cost : Number(usage.cost?.total) || 0;
  return {
    input: stats.inputTokens,
    output: stats.outputTokens,
    cacheRead: stats.cacheHitTokens,
    cacheMiss: stats.cacheMissTokens,
    cacheWrite: stats.cacheWriteTokens,
    totalPromptTokens: stats.totalPromptTokens,
    total: stats.totalTokens,
    cost: stats.cost || cost,
    cacheHitRatePct: stats.hitRatePct,
    protocol: stats.protocol,
  };
}

function summariseArgs(args) {
  try {
    const text = JSON.stringify(args ?? {});
    return text.length > 800 ? `${text.slice(0, 800)}…` : text;
  } catch {
    return "";
  }
}

function summariseResult(result) {
  try {
    if (result === undefined || result === null) return "";
    const raw = typeof result === "string" ? result : result?.content ?? result;
    const text = typeof raw === "string" ? raw : JSON.stringify(raw);
    return String(text || "").slice(0, 240);
  } catch {
    return "";
  }
}

function toolInputOf(args) {
  return args && typeof args === "object" && !Array.isArray(args) ? args : {};
}

export class HarnessRunner {
  /**
   * @param {object} options
   */
  constructor(options = {}) {
    this.engine = options.engine || null;
    this.store = options.store || null;
    this.events = options.events || null;
    this.hooks = options.hooks ?? null;
    this.skills = options.skills || null;
    this.approval = options.approval || null;
    this.approvalTimeoutMs = Number(options.approvalTimeoutMs) || undefined;
    this.memory = options.memory || null;
    this.telemetry = options.telemetry || null;
    this.automation = options.automation || null;
    this.mcpManager = options.mcpManager || null;
    this.pluginManager = options.pluginManager || null;
    this.onApprovalRequested = typeof options.onApprovalRequested === "function" ? options.onApprovalRequested : null;
    this.onApprovalResolved = typeof options.onApprovalResolved === "function" ? options.onApprovalResolved : null;

    this.sessionId = String(options.sessionId || "session");
    this.role = options.role === "subagent" ? "subagent" : "main";
    this.agentDef = options.agentDef || null;
    this.preset = options.preset || getPreset(DEFAULT_PRESET_KEY);
    this.fileSpace = options.fileSpace || null;
    this.project = options.project || null;
    this.projectDir = options.project?.root_path ? String(options.project.root_path) : null;
    this._internalWorkspace = Boolean(options.internalWorkspace);

    this.modelId = options.model || null;
    this.thinkingLevel = options.thinkingLevel || "off";
    // Preset flags are the default surface; callers (HarnessSession / subagent spawn)
    // pass explicit overrides when settings or child isolation narrow it further.
    this.readOnly = options.readOnly === undefined ? Boolean(this.preset.readOnly) : Boolean(options.readOnly);
    this.disabledToolsets = Array.isArray(options.disabledToolsets)
      ? [...options.disabledToolsets]
      : [...(this.preset.disabledToolsets || [])];
    this.allowSubagents = this.role === "main" && (options.allowSubagents === undefined
      ? this.preset.allowSubagents !== false
      : options.allowSubagents !== false);
    this.subagentNames = Array.isArray(options.subagents)
      ? [...options.subagents]
      : (this.preset.subagents ? [...this.preset.subagents] : null);
    this.allowBrowser = options.allowBrowser === undefined ? Boolean(this.preset.allowBrowser) : Boolean(options.allowBrowser);
    this.allowComputer = options.allowComputer === undefined ? Boolean(this.preset.allowComputer) : Boolean(options.allowComputer);
    this.allowTaskFileWrite = options.allowTaskFileWrite === undefined
      ? this.preset.allowTaskFileWrite !== false
      : options.allowTaskFileWrite !== false;
    this.toolAllowlist = Array.isArray(options.toolAllowlist) ? [...options.toolAllowlist] : null;
    this.extraCustomTools = Array.isArray(options.customTools) ? [...options.customTools] : [];
    this.runnerKey = String(options.runnerKey || (this.role === "main" ? "main" : "sub"));
    this.approvalContext = options.approvalContext || { roomId: this.sessionId, botId: this.runnerKey };
    this.agents = Array.isArray(options.agents) ? options.agents : null;
    this.onSubagentLifecycle = typeof options.onSubagentLifecycle === "function" ? options.onSubagentLifecycle : null;
    this.agentDir = DIRS.sharedAgent;

    this.session = null;
    this.loader = null;
    this.sessionPath = null;
    this.turnCount = 0;
    this._creating = null;
    this._runPromise = null;
    this._disposed = false;
    this._activeEmit = null;
    this._lastFactsSig = "";
    this._pendingReminders = [];
  }

  get cwd() {
    if (this.projectDir) return assertNotC(path.resolve(this.projectDir), "project workspace");
    const base = path.join(DIRS.workspace, "harness", this.sessionId);
    return assertNotC(base, "harness workspace");
  }

  get isRunning() {
    return Boolean(this._runPromise);
  }

  get isReady() {
    return Boolean(this.session);
  }

  /* ------------------------------------------------------------- prompting */

  _runtimeBlock() {
    const preset = this.preset || getPreset(DEFAULT_PRESET_KEY);
    const lines = [
      "# 运行环境",
      `- 工作区（cwd）：${this.cwd}`,
      `- 任务类型：${preset.label}（${preset.key}）`,
      `- 平台：${process.platform}`,
    ];
    if (this.readOnly) lines.push("- 只读约束：禁止使用 write / edit / bash / powershell 等变更类工具。");
    if (this.project?.name) lines.push(`- 项目：${this.project.name}`);
    if (this.project?.git_branch) lines.push(`- Git 分支：${this.project.git_branch}`);
    return lines.join("\n");
  }

  buildSystemPrompt() {
    if (this.role === "subagent" && this.agentDef) {
      const parts = [
        SUBAGENT_PREAMBLE,
        agentSystemPrompt(this.agentDef),
        COMMON_GUIDE,
        this._runtimeBlock(),
      ];
      return parts.filter(Boolean).join("\n\n");
    }
    const preset = this.preset || getPreset(DEFAULT_PRESET_KEY);
    const parts = [
      HARNESS_PREAMBLE,
      this._runtimeBlock(),
      presetPrompt(preset),
    ];
    if (preset.appendResearchPrompt) {
      const research = builtinResearchPrompt();
      if (research) parts.push(research);
    }
    return parts.filter(Boolean).join("\n\n");
  }

  buildAppendix() {
    return [
      "# 会话约定（静态）",
      "- 这是单一 harness 会话：用户只与你对话；委派一律通过 subagent 工具，结果回到你这里统一处理。",
      "- 用户消息尾部可能附带「任务文件 / 持久记忆 / 项目」等动态上下文提醒，以最新一轮为准。",
      "- 不要输出元信息或模仿用户；真实执行并核对后再汇报，未验证的内容要明确标注。",
    ].join("\n");
  }

  _contextFacts() {
    const facts = [];
    if (this.project?.name) {
      facts.push({ kind: "项目", content: `${this.project.name}（${this.project.root_path}${this.project.git_branch ? `，分支 ${this.project.git_branch}` : ""}）` });
    }
    if (this.fileSpace) {
      try {
        const files = this.fileSpace.list();
        if (files.length) facts.push({ kind: "任务文件", content: `用 task_file_read 按 file_id 读取，task_file_save 保存交付物：\n${this.fileSpace.indexText()}` });
      } catch (err) {
        log.debug("file index failed", err?.message || err);
      }
    }
    if (this.role === "main" && this.memory) {
      const blocks = [];
      try {
        const own = this.memory.contextBlock({ scope: "room", roomId: this.sessionId, botId: this.runnerKey });
        if (own) blocks.push(own);
      } catch (err) {
        log.debug("session memory block failed", err?.message || err);
      }
      try {
        const global = this.memory.contextBlock({ scope: "global" });
        if (global) blocks.push(global);
      } catch (err) {
        log.debug("global memory block failed", err?.message || err);
      }
      if (blocks.length) facts.push({ kind: "记忆", content: blocks.join("\n\n") });
    }
    return facts;
  }

  _decoratePrompt(prompt) {
    const facts = this._contextFacts();
    const sig = JSON.stringify(facts);
    const reminders = [...this._pendingReminders.splice(0)];
    if (sig !== this._lastFactsSig) {
      this._lastFactsSig = sig;
      if (facts.length) reminders.push({ kind: "上下文", content: facts.map((f) => `[${f.kind}] ${f.content}`).join("\n") });
    }
    return appendDeferredReminderToPrompt(String(prompt ?? ""), reminders);
  }

  queueReminder(entry) {
    if (entry) this._pendingReminders.push(entry);
  }

  /* ----------------------------------------------------------------- tools */

  _agentsForSession() {
    if (this.agents) return this.agents;
    const all = listAgents({ projectDir: this.projectDir });
    this.agents = all;
    return all;
  }

  _availableSubagentAgents() {
    const all = this._agentsForSession();
    if (!this.subagentNames?.length) return all;
    const allow = new Set(this.subagentNames.map((n) => String(n).toLowerCase()));
    const filtered = all.filter((agent) => allow.has(agent.name.toLowerCase()));
    return filtered.length ? filtered : all;
  }

  resolveCustomTools() {
    const merged = [];
    const seen = new Set();
    const pushTools = (list) => {
      if (!Array.isArray(list)) return;
      for (const tool of list) {
        if (!tool || typeof tool !== "object") continue;
        const name = String(tool.name || tool.function?.name || "").trim();
        if (!name || seen.has(name)) continue;
        seen.add(name);
        merged.push(tool);
      }
    };
    pushTools(this.extraCustomTools);

    if (this.fileSpace) {
      // Task files live in the session's own file space, not the project tree: read-only
      // presets still let the main harness save its deliverable there. Children cannot.
      let workspaceRoot = null;
      try { workspaceRoot = this.cwd; } catch { /* workspace guard rejected the path */ }
      pushTools(taskFileTools({
        fileSpace: this.fileSpace,
        actor: this.runnerKey,
        allowWrite: this.allowTaskFileWrite,
        workspaceRoot,
      }));
    }
    if (this.skills) {
      pushTools(skillTools({ skills: this.skills, telemetry: this.telemetry, sessionId: this.sessionId, runnerKey: this.runnerKey }));
    }
    if (this.role === "main" && this.memory) {
      pushTools(memoryTools({ memory: this.memory, sessionId: this.sessionId, botId: this.runnerKey }));
    }
    if (this.role === "main" && this.allowSubagents) {
      pushTools([createSubagentTool({
        agents: this._availableSubagentAgents(),
        spawnChild: (job, hooks) => this._spawnChild(job, hooks),
        onLifecycle: (kind, payload) => this._handleSubagentLifecycle(kind, payload),
      })]);
    }
    if (this.role === "main" && this.allowBrowser && this.automation?.browser) {
      try {
        pushTools(createBrowserTools({
          manager: this.automation.browser,
          sessionKey: `${this.sessionId}-main`,
          botId: this.runnerKey,
          roomId: this.sessionId,
          canUse: () => Boolean(this.allowBrowser),
        }));
      } catch (err) {
        log.warn("browser tools unavailable:", err?.message || err);
      }
    }
    if (this.role === "main" && this.allowComputer && this.automation?.computer) {
      try {
        pushTools(createComputerTools({
          driver: this.automation.computer,
          botId: this.runnerKey,
          canUse: () => Boolean(this.allowComputer),
        }));
      } catch (err) {
        log.warn("computer tools unavailable:", err?.message || err);
      }
    }
    if (this.role === "main") {
      const disabled = new Set(this.disabledToolsets.map((n) => String(n).toLowerCase()));
      const disableAll = disabled.has("all") || disabled.has("*");
      if (this.mcpManager && !disableAll && !disabled.has("mcp") && !disabled.has("web")) {
        try {
          const tools = getMcpCustomTools({
            botId: this.runnerKey,
            projectDir: this.projectDir,
            readOnly: this.readOnly,
            manager: this.mcpManager,
          });
          pushTools(filterDynamicTools(tools, { disabledToolsets: this.disabledToolsets, readOnly: this.readOnly }));
        } catch (err) {
          log.warn("getMcpCustomTools failed", err?.message || err);
        }
      }
      if (!disableAll && !disabled.has("plugins")) {
        let pluginMgr = this.pluginManager;
        if (!pluginMgr) {
          try {
            pluginMgr = getPluginManager();
          } catch {
            pluginMgr = null;
          }
        }
        if (pluginMgr) {
          try {
            const tools = getPluginCustomTools({ botId: this.runnerKey, readOnly: this.readOnly, manager: pluginMgr });
            pushTools(filterDynamicTools(tools, { disabledToolsets: this.disabledToolsets, readOnly: this.readOnly }));
          } catch (err) {
            log.warn("getPluginCustomTools failed", err?.message || err);
          }
        }
      }
    }
    return canonicalizeTools(merged) || [];
  }

  /** Deterministically sorted names of the tools this runner exposes to pi. */
  activeToolNames() {
    const customNames = this.resolveCustomTools().map((tool) => String(tool?.name || "")).filter(Boolean);
    let names = resolveToolsets([], {
      disabled: this.disabledToolsets,
      extra: [...CORE_TOOLS, ...customNames],
    });
    // Custom tools whose toolset was disabled by name are already removed by resolveToolsets.
    if (this.readOnly) names = names.filter((name) => !MUTATING_TOOLS.includes(name));
    if (this.role !== "main" || !this.allowSubagents) names = names.filter((name) => name !== SUBAGENT_TOOL_NAME);
    if (this.toolAllowlist) {
      const allow = new Set(this.toolAllowlist);
      names = names.filter((name) => allow.has(name));
    }
    return [...new Set(names)].sort();
  }

  /* --------------------------------------------------------- subagent glue */

  _handleSubagentLifecycle(kind, payload) {
    try {
      this.onSubagentLifecycle?.(kind, { ...payload, session_id: this.sessionId });
    } catch (err) {
      log.warn("subagent lifecycle listener failed", err?.message || err);
    }
    const emit = this._activeEmit;
    if (!emit) return;
    if (kind === "started") {
      emit({
        type: "subagent_started",
        run_id: payload.run_id,
        tool_call_id: payload.tool_call_id,
        agent: payload.agent,
        task: payload.task,
        mode: payload.mode,
        index: payload.index,
      });
    } else if (kind === "activity") {
      emit({
        type: "subagent_activity",
        run_id: payload.run_id,
        tool_call_id: payload.tool_call_id,
        agent: payload.agent,
        event: payload.event,
      });
    } else if (kind === "finished") {
      emit({
        type: "subagent_finished",
        run_id: payload.run_id,
        tool_call_id: payload.tool_call_id,
        agent: payload.agent,
        task: payload.task,
        status: payload.status,
        result: payload.result,
        error: payload.error,
        usage: payload.usage,
        model: payload.model,
        ms: payload.ms,
        activity: payload.activity || [],
      });
    }
  }

  async _spawnChild(job, hooks = {}) {
    const agent = getAgent(job.agent, { projectDir: this.projectDir }) || this._agentsForSession()[0];
    if (!agent) throw new Error(`子代理类型不可用：${job.agent}`);
    const preset = this.preset || getPreset(DEFAULT_PRESET_KEY);
    const child = new HarnessRunner({
      engine: this.engine,
      store: this.store,
      events: this.events,
      hooks: this.hooks,
      skills: this.skills,
      approval: this.approval,
      approvalTimeoutMs: this.approvalTimeoutMs,
      telemetry: this.telemetry,
      sessionId: this.sessionId,
      role: "subagent",
      agentDef: agent,
      preset,
      fileSpace: this.fileSpace,
      project: this.project,
      internalWorkspace: this._internalWorkspace,
      model: agent.model || this.modelId,
      thinkingLevel: agent.thinkingLevel || this.thinkingLevel,
      readOnly: this.readOnly || agent.readOnly,
      disabledToolsets: this.disabledToolsets,
      allowSubagents: false,
      allowBrowser: false,
      allowComputer: false,
      allowTaskFileWrite: false,
      toolAllowlist: agent.tools === "all" ? null : agent.tools,
      customTools: [],
      runnerKey: job.runId,
      approvalContext: { roomId: this.sessionId, botId: job.runId },
    });
    try {
      const result = await child.run({
        prompt: job.task,
        signal: hooks.signal,
        onEvent: (evt) => {
          if (!evt) return;
          if (evt.type === "thinking_delta") return;
          try {
            hooks.onEvent?.(evt);
          } catch {
            /* listener errors must not break the child */
          }
        },
      });
      return {
        text: result.text || "",
        error: result.error || null,
        aborted: Boolean(result.aborted),
        usage: result.usage || null,
        usageRaw: result.usageRaw || null,
        ms: result.ms || 0,
        model: result.model || null,
      };
    } finally {
      try {
        child.dispose();
      } catch (err) {
        log.debug("child dispose failed", err?.message || err);
      }
    }
  }

  /* ------------------------------------------------------------- pi session */

  async ensureSession() {
    const wantedId = this.modelId;
    const desired = (wantedId && this.engine?.getModel?.(wantedId)) || this.engine?.defaultModel;
    if (this.session && this._sessionRuntime === this.engine?.modelRuntime && this.session.model?.id === desired?.id) return this.session;
    if (this.session) this.resetSession();
    if (this._disposed) throw new Error(`HarnessRunner(${this.runnerKey}) is disposed`);
    if (this._creating) return this._creating;
    this._creating = this._createSession();
    try {
      return await this._creating;
    } finally {
      this._creating = null;
    }
  }

  async _createSession() {
    const pi = await loadPi();
    ensureDirs();
    const cwd = this.cwd;
    fs.mkdirSync(cwd, { recursive: true });
    // Write compaction policy into the internal workspace only; never pollute a bound project repo.
    if (this._internalWorkspace) {
      try {
        const settingsDir = assertNotC(path.join(cwd, ".pi"), "harness pi settings");
        fs.mkdirSync(settingsDir, { recursive: true });
        fs.writeFileSync(path.join(settingsDir, "settings.json"), `${JSON.stringify(piProjectSettings(), null, 2)}\n`, "utf8");
      } catch (err) {
        log.warn("write project pi settings failed", err?.message || err);
      }
    }

    const model = (this.modelId && this.engine?.getModel?.(this.modelId)) || this.engine?.defaultModel;
    const runtime = this.engine?.modelRuntime;
    if (!model) throw new Error("no model available: engine has no resolvable default model");

    const settingsManager = pi.SettingsManager.create(cwd, this.agentDir);
    let pluginMgr = this.pluginManager;
    if (!pluginMgr) {
      try {
        pluginMgr = getPluginManager();
      } catch {
        pluginMgr = null;
      }
    }
    const foregroundGrants = makeForegroundGrants();
    const hooksExtension = createHooksExtension(this.hooks, {
      onForegroundApproved: foregroundGrants.grant,
      approval: this.approval,
      approvalContext: this.approvalContext,
      approvalTimeoutMs: this.approvalTimeoutMs,
      pluginManager: pluginMgr,
      onViolation: (info) => this._publish("tool_blocked", { ...info, turn: this.turnCount }),
      onApprovalRequested: (request, detail) => {
        this._publish("approval_requested", {
          id: request?.id,
          status: request?.status,
          tool: detail?.tool,
          reason: detail?.verdict?.reason || detail?.reason || null,
          session_id: this.sessionId,
          runner: this.runnerKey,
        });
        try {
          this.onApprovalRequested?.(request, detail);
        } catch {
          /* listener errors must not break the gate */
        }
      },
      onApprovalResolved: (info) => {
        this._publish("approval_resolved", { ...info, session_id: this.sessionId, runner: this.runnerKey });
        try {
          this.onApprovalResolved?.(info);
        } catch {
          /* ignore */
        }
      },
    });
    const fileTracker = new FileReadTracker();
    const loopGuard = new ToolLoopGuard();
    const sessionKey = `harness:${this.sessionId}:${this.runnerKey}`;
    const cacheTracker = new PrefixCacheTracker({ sessionKey });
    const compactor = new PrefixReusingCompactor();
    this.cacheTracker = cacheTracker;
    this.compactor = compactor;
    const reportToolAccuracy = (metric) => {
      void this._publish("tool_accuracy", { runner: this.runnerKey, session_id: this.sessionId, ...metric });
    };
    const reportCacheMetrics = (info) => {
      void this._publish("cache_checked", { runner: this.runnerKey, session_id: this.sessionId, ...info });
    };

    this._rawProviderUsage = null;
    const resolvedCustomTools = this.resolveCustomTools().map((tool) => {
      if (!isDesktopForegroundTool(tool.name) || typeof tool.execute !== "function") return tool;
      return {
        ...tool,
        execute: (id, input, signal, ...rest) => {
          if (!foregroundGrants.consume(id, tool.name, input, signal)) {
            throw new Error("本次桌面接管未获授权，或授权已过期");
          }
          return withDesktopForeground({ id, tool: tool.name, input, signal }, () => tool.execute(id, input, signal, ...rest));
        },
      };
    });

    const extensions = [
      (api) => {
        api.on("before_provider_request", () => { this._rawProviderUsage = null; });
        api.on("provider_stream_event", (event) => {
          const sample = openAiUsageFromStream(event);
          if (sample) this._rawProviderUsage = sample;
        });
      },
      hooksExtension,
      this._createGuardExtension(),
      createCacheOptimizerExtension({
        sessionKey,
        modelId: model.id,
        supportsLongTtl: Boolean(model.compat?.supportsLongCacheRetention),
        supportsPromptCacheKey: supportsPromptCacheKey(model.baseUrl, this.engine?.provider),
        tracker: cacheTracker,
        compactor,
        onMetrics: reportCacheMetrics,
      }),
      createToolAccuracyExtension({
        cwd,
        fileTracker,
        loopGuard,
        getActiveTools: () => this.activeToolNames(),
        onMetric: reportToolAccuracy,
      }),
      this._createToolOutputClampExtension(),
    ];

    const loader = new pi.DefaultResourceLoader({
      cwd,
      agentDir: this.agentDir,
      settingsManager,
      noExtensions: true,
      noContextFiles: true,
      additionalSkillPaths: [DIRS.skills],
      systemPromptOverride: (base) => `${this.buildSystemPrompt()}\n\n${base || ""}`.trim(),
      appendSystemPrompt: [this.buildAppendix()],
      extensionFactories: extensions,
    });
    await loader.reload();

    const sessionManager = pi.SessionManager.create(cwd, DIRS.sessions);
    const { session } = await pi.createAgentSession({
      cwd,
      agentDir: this.agentDir,
      modelRuntime: runtime,
      model,
      settingsManager,
      sessionManager,
      resourceLoader: loader,
      tools: this.activeToolNames(),
      customTools: resolvedCustomTools,
      thinkingLevel: this.thinkingLevel || "off",
    });

    enhanceSessionToolAccuracy(session, { cwd, fileTracker, onMetric: reportToolAccuracy });

    if (runtime !== this.engine.modelRuntime) {
      session.dispose?.();
      throw new Error("模型连接刚刚切换，请重试。");
    }
    this._sessionRuntime = runtime;
    this.session = session;
    this.loader = loader;
    this._extensions = extensions;
    this._fileTracker = fileTracker;
    this._loopGuard = loopGuard;
    try {
      this.sessionPath = sessionManager.getSessionFile?.() || null;
    } catch {
      this.sessionPath = null;
    }
    log.info(`session ready for ${this.runnerKey}@${this.sessionId} role=${this.role} model=${model.provider}/${model.id} tools=${this.activeToolNames().join(",")}`);
    return session;
  }

  _createGuardExtension() {
    const key = this.runnerKey;
    return (pi) => {
      pi.on("tool_call", async (event) => {
        if (!this.readOnly) return undefined;
        const name = String(event?.toolName || "");
        if (MUTATING_TOOLS.includes(name)) {
          log.warn(`${key} (read_only) attempted ${name}; blocked`);
          void this._publish("tool_blocked", { tool: name, tool_call_id: event.toolCallId, turn: this.turnCount });
          return {
            block: true,
            reason: `当前会话为只读约束，禁止执行变更类工具 ${name}。`,
          };
        }
        return undefined;
      });
    };
  }

  _createToolOutputClampExtension() {
    const runnerKey = this.runnerKey;
    const sessionId = this.sessionId;
    const thresholdChars = Number(process.env.FUSION_SPOOL_THRESHOLD_CHARS || 8192);
    const useLegacy = process.env.FUSION_SPOOL_FORMAT === "legacy";
    return (pi) => {
      pi.on("tool_result", async (event) => {
        if (!TOOL_OUTPUT_CLAMP.enabled) return undefined;
        if (event.toolName === "task_file_read" && event.details?.paged === true) return undefined;
        if (!Array.isArray(event?.content)) return undefined;
        let hasClamped = false;
        const newContent = [];
        for (const block of event.content) {
          if (block && block.type === "text" && typeof block.text === "string" && block.text.length > thresholdChars) {
            hasClamped = true;
            const res = useLegacy
              ? clampToolOutput(block.text, { maxChars: thresholdChars, toolName: event.toolName, toolCallId: event.toolCallId, fileSpace: this.fileSpace, roomId: sessionId })
              : spoolToolOutput(block.text, { thresholdChars, toolName: event.toolName, toolCallId: event.toolCallId, fileSpace: this.fileSpace, roomId: sessionId });
            newContent.push({ type: "text", text: res.text });
          } else {
            newContent.push(block);
          }
        }
        if (hasClamped) {
          log.info(`[${runnerKey}] spooled large tool output for ${event.toolName}`);
          return {
            content: newContent,
            details: { ...(event.details || {}), is_clamped: true, is_spooled: !useLegacy },
          };
        }
        return undefined;
      });
    };
  }

  async _publish(kind, payload) {
    if (!this.events?.publish) return;
    try {
      await this.events.publish({
        topic: `harness.${this.runnerKey}.${kind}`,
        sender: this.runnerKey,
        payload,
        thread_id: `session:${this.sessionId}`,
      });
    } catch (err) {
      log.warn("failed to publish event", kind, err?.message || err);
    }
  }

  /* --------------------------------------------------------------- turn run */

  async run(input = {}) {
    const previous = this._runPromise || Promise.resolve();
    let release;
    const current = new Promise((resolve) => {
      release = resolve;
    });
    this._runPromise = current;
    try {
      await previous.catch(() => {});
      return await this._runTurn(input);
    } finally {
      release();
      if (this._runPromise === current) this._runPromise = null;
    }
  }

  async _runTurn({ prompt, signal, onEvent, reminders = [], thinkingLevel, strictThinkingLevel = false } = {}) {
    const startedAt = Date.now();
    const deferred = [...this._pendingReminders.splice(0), ...(Array.isArray(reminders) ? reminders : [])];
    const facts = this._contextFacts();
    const sig = JSON.stringify(facts);
    if (sig !== this._lastFactsSig) {
      this._lastFactsSig = sig;
      if (facts.length) deferred.push({ kind: "上下文", content: facts.map((f) => `[${f.kind}] ${f.content}`).join("\n") });
    }
    const promptText = appendDeferredReminderToPrompt(String(prompt ?? ""), deferred);
    const toolsUsed = [];
    const toolCalls = [];
    const segments = [];
    const deltas = [];
    let authoritativeText = "";
    let usage = normalizeUsage(null);
    let usageRaw = null;
    let error = null;
    let aborted = false;
    let firstTokenAt = null;
    let modelId = null;
    const emit = (event) => {
      if (!onEvent) return;
      try {
        onEvent(event);
      } catch (err) {
        log.debug("onEvent listener failed", err?.message || err);
      }
    };
    this._activeEmit = emit;

    if (signal?.aborted) {
      this._activeEmit = null;
      const abortReason = signal.reason ? (signal.reason instanceof Error ? signal.reason.message : String(signal.reason)) : "turn aborted";
      return { text: "", usage, usageRaw: null, ms: 0, toolsUsed: [], toolCalls: [], segments: [], aborted: true, error: abortReason };
    }

    let session, effort;
    try {
      this.turnCount += 1;
      session = await this.ensureSession();
      signal?.throwIfAborted();
      try {
        effort = scopeTaskEffort(session, thinkingLevel);
      } catch (err) {
        if (session === this.session) this.resetSession();
        throw err;
      }
      if (strictThinkingLevel && effort && effort.details.status !== "configured") {
        throw new Error(formatUnsupportedEffortError(effort, session));
      }
      const activeModel = session.routedModel?.model || session.model;
      modelId = activeModel?.id || this.modelId || this.engine?.defaultModelId || null;
      emit({ type: "start", model: modelId || null });
      await this._publish("turn_started", { runner: this.runnerKey, session_id: this.sessionId, turn: this.turnCount });

      const unsubscribe = session.subscribe((event) => {
        try {
          const type = event?.type;
          if (type === "message_update") {
            const inner = event.assistantMessageEvent;
            if (inner?.type === "text_delta") {
              if (firstTokenAt === null) firstTokenAt = Date.now();
              const delta = String(inner.delta || "");
              if (delta) {
                deltas.push(delta);
                emit({ type: "text_delta", delta });
              }
            } else if (inner?.type === "thinking_delta") {
              const delta = String(inner.delta || "");
              if (delta) emit({ type: "thinking_delta", delta });
            }
            return;
          }
          if (type === "message_end" && event.message?.role === "assistant") {
            const text = assistantText(event.message);
            if (text.trim()) {
              segments.push(text);
              emit({ type: "text_segment", text });
            }
            authoritativeText = text || authoritativeText;
            if (event.message.usage) {
              const sample = this._rawProviderUsage;
              this._rawProviderUsage = null;
              const source = sample?.model === event.message.model && sample
                ? { ...sample.usage, cost: event.message.usage.cost }
                : event.message.usage;
              usageRaw = event.message.usage;
              usage = normalizeUsage(source);
              const stats = extractUsageCacheStats(source);
              const model = session.routedModel?.model || session.model;
              const contextModel = model?.id === (event.message.model || model?.id) ? model : this.engine?.getModel?.(event.message.model);
              this._publish("request_usage", {
                turn: this.turnCount,
                model: event.message.model || model?.id || null,
                context_window_tokens: contextModel?.contextWindow || null,
                total_prompt_tokens: stats.totalPromptTokens,
                output_tokens: stats.outputTokens,
                cache_reported: stats.cacheReported === true,
                cache_hit_tokens: stats.cacheHitTokens,
                cache_write_tokens: stats.cacheWriteTokens,
              });
              emit({ type: "usage_sample", usage, raw: usageRaw, model: event.message.model || model?.id || null });
            }
            return;
          }
          if (type === "compaction_end" && event.result && !event.aborted) {
            emit({ type: "compacted", reason: event.reason || null });
            this._publish("context_compacted", { turn: this.turnCount, reason: event.reason || null });
            return;
          }
          if (type === "tool_execution_start") {
            if (firstTokenAt === null) firstTokenAt = Date.now();
            const name = String(event.toolName || "");
            toolsUsed.push(name);
            const item = {
              tool_call_id: event.toolCallId || null,
              name,
              args: toolInputOf(event.args),
              args_preview: summariseArgs(event.args),
              started_at: Date.now(),
              ok: null,
              ms: null,
            };
            toolCalls.push(item);
            emit({ type: "tool_start", tool: name, args: item.args, toolCallId: item.tool_call_id });
            this._publish("tool_invoked", { runner: this.runnerKey, tool: name, args: item.args_preview, tool_call_id: item.tool_call_id, turn: this.turnCount });
            return;
          }
          if (type === "tool_execution_update") {
            emit({ type: "tool_update", tool: event.toolName, toolCallId: event.toolCallId, partial: event.partialResult });
            return;
          }
          if (type === "tool_execution_end") {
            const name = String(event.toolName || "");
            const found = toolCalls.find((call) => call.tool_call_id === event.toolCallId);
            if (found) {
              found.ok = !event.isError;
              found.ms = Number(event.durationMs) || (Date.now() - found.started_at);
              found.result_summary = summariseResult(event.result);
            }
            emit({
              type: "tool_end",
              tool: name,
              toolCallId: event.toolCallId,
              error: Boolean(event.isError),
              ms: event.durationMs,
              result: summariseResult(event.result),
            });
            this._publish("tool_result", {
              runner: this.runnerKey,
              tool: name,
              ok: !event.isError,
              tool_call_id: event.toolCallId,
              turn: this.turnCount,
              ms: event.durationMs ?? null,
            });
            return;
          }
          if (type === "auto_retry_start") {
            log.warn(`${this.runnerKey} retrying (${event.attempt}/${event.maxAttempts}): ${event.errorMessage}`);
            emit({ type: "retry", attempt: event.attempt, maxAttempts: event.maxAttempts, error: event.errorMessage });
            return;
          }
          if (type === "agent_end") {
            const messages = Array.isArray(event.messages) ? event.messages : [];
            const lastAssistant = [...messages].reverse().find((m) => m?.role === "assistant");
            if (lastAssistant) {
              const text = assistantText(lastAssistant);
              if (text) authoritativeText = text;
              if (lastAssistant.usage && !usage.total) {
                usageRaw = lastAssistant.usage;
                usage = normalizeUsage(lastAssistant.usage);
              }
            }
          }
        } catch (err) {
          log.warn("session event handler failed", err?.message || err);
        }
      });

      const onAbort = () => {
        aborted = true;
        try {
          void session.abort();
        } catch (err) {
          log.warn("abort failed", err?.message || err);
        }
      };
      if (signal) signal.addEventListener("abort", onAbort, { once: true });

      try {
        signal?.throwIfAborted();
        const pending = session.prompt(promptText);
        if (pending && typeof pending.then === "function") await pending;
      } finally {
        if (signal) signal.removeEventListener("abort", onAbort);
        try {
          unsubscribe();
        } catch {
          /* ignore */
        }
        if (signal?.aborted || aborted) {
          aborted = true;
          const abortReason = signal?.reason
            ? (signal.reason instanceof Error ? signal.reason.message : String(signal.reason))
            : "turn aborted";
          if (!error) error = abortReason;
          if (session && !session.isIdle) {
            try {
              session.dispose?.();
            } catch {
              /* ignore */
            }
            this.session = null;
          }
        }
      }

      if (!authoritativeText && deltas.length) authoritativeText = deltas.join("");
      if (!authoritativeText) {
        const fallback = session.getLastAssistantText?.();
        if (fallback) authoritativeText = String(fallback);
      }
      // A partial segment captured before an abort/error is still part of the result.
      if (segments.length === 0 && deltas.length) segments.push(deltas.join(""));
    } catch (err) {
      error = String(err?.message || err);
      if (signal?.aborted || aborted) {
        aborted = true;
        const abortReason = signal?.reason
          ? (signal.reason instanceof Error ? signal.reason.message : String(signal.reason))
          : "turn aborted";
        if (!error) error = abortReason;
      }
      log.error(`${this.runnerKey} turn failed: ${error}`);
    } finally {
      this._activeEmit = null;
      try {
        effort?.restore();
      } catch (err) {
        if (session === this.session) this.resetSession();
        error ||= `恢复思考强度失败：${err.message || err}`;
      }
    }

    const endedAt = Date.now();
    const telemetry = computeTurnTelemetry({ startedAt, firstTokenAt, endedAt, usage });
    const ms = telemetry.total_ms;
    const finalText = String(authoritativeText || "").trim();
    return {
      text: finalText,
      segments: segments.map((s) => String(s || "").trim()).filter(Boolean),
      usage,
      usageRaw,
      ms,
      telemetry,
      ...(effort ? { task_effort: effort.details } : {}),
      toolsUsed,
      toolCalls,
      model: modelId,
      error: error || undefined,
      aborted: aborted || undefined,
    };
  }

  /** Hot-swap the active tool set without recreating the session. */
  setActiveTools(names) {
    if (!Array.isArray(names)) return this.activeToolNames();
    this.toolAllowlist = names.filter((name) => typeof name === "string");
    const next = this.activeToolNames();
    if (this.session) {
      try {
        this.session.setActiveToolsByName(next);
      } catch (err) {
        log.warn("setActiveToolsByName failed", err?.message || err);
      }
    }
    return next;
  }

  resetSession() {
    if (!this.session) return false;
    try {
      this.session.dispose?.();
    } catch (err) {
      log.warn("resetSession dispose failed", err?.message || err);
    }
    this.session = null;
    this.loader = null;
    return true;
  }

  async setModel(modelId) {
    this.modelId = modelId || null;
    const model = this.engine?.getModel?.(modelId);
    if (!model || !this.session) return false;
    try {
      await this.session.setModel(model);
      return true;
    } catch (err) {
      log.warn("setModel failed", err?.message || err);
      return false;
    }
  }

  dispose() {
    this._disposed = true;
    try {
      this.approval?.clearSession?.({ roomId: this.sessionId, botId: this.runnerKey });
    } catch (err) {
      log.warn("approval clearSession failed", err?.message || err);
    }
    try {
      this.session?.dispose?.();
    } catch (err) {
      log.warn("session dispose failed", err?.message || err);
    }
    this.session = null;
    this.loader = null;
  }
}

export function createHarnessRunner(options) {
  return new HarnessRunner(options);
}

export default HarnessRunner;
