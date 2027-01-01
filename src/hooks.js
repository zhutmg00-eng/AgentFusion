import { isDesktopForegroundTool } from "./automation/desktop-consent.js";
/**
 * Hooks: a small policy layer in front of pi tool calls.
 *
 * `<DATA>/.fusion/hooks.json`:
 * ```json
 * {
 *   "hooks": [
 *     { "event": "tool_call", "tool": "write", "action": "deny", "reason": "群内禁止直接写盘" },
 *     { "event": "tool_call", "match": "bash|powershell", "arg": "command", "denyPattern": "rm -rf", "action": "deny" },
 *     { "event": "tool_call", "tool": "write", "arg": "path", "pattern": "^D:/AgentFusion", "action": "allow" }
 *   ]
 * }
 * ```
 *
 * Each rule:
 *   - `tool` / `match`: exact name, `|`-separated list, or glob (`*`).
 *   - `arg` + `pattern` / `denyPattern`: regex over one argument; `pattern` must
 *     match for the rule to fire, `denyPattern` must match too.
 *   - `action`: `deny`/`block` (default) or `allow` (explicitly let the call
 *     through; a later deny still wins because rules are evaluated in order and
 *     the first deny returns).
 *
 * A matching `deny` makes the pi extension return `{block: true, reason}`, so the
 * tool never executes and the model receives the reason as a failed tool result.
 *
 * The engine also enforces one built-in guard that is independent of the file:
 * writing to a `C:` path is refused.
 */
import fs from "node:fs";
import path from "node:path";
import { DIRS, assertNotC, ensureDirs, isCDrivePath } from "./config.js";
import { createLogger } from "./log.js";
import { validateSafeWindowsPath } from "./engine/tool_accuracy.js";
import { isDynamicExtensionToolName, readOnlyDenyRule, taskFileWriteDenyRule } from "./harness/presets.js";

const log = createLogger("hooks");

export const HOOKS_FILE = DIRS.hooksFile;
export const DEFAULT_HOOKS = { hooks: [] };
const MAX_VIOLATIONS = 50;

/** Effective regex for the built-in C:-drive write guard. */
const C_DRIVE_RE = /^\s*[cC]:[\\/]?/;

/** Built-in rules that cannot be edited away from hooks.json. */
export const BUILTIN_RULES = [
  {
    id: "builtin.no-c-drive",
    event: "tool_call",
    match: "write|edit",
    arg: "path",
    denyPattern: "^\\s*[cC]:[\\\\/]?", // any C: drive path
    action: "deny",
    reason: "铁律：禁止写入 C 盘路径。请改用 D 盘工作区或群文件空间。",
    builtin: true,
  },
];

function escapeRegex(text) {
  return String(text).replace(/[.+?^${}()|[\]\\]/g, "\\$&");
}

function globToRegex(pattern) {
  return new RegExp(`^${String(pattern).split("*").map(escapeRegex).join(".*")}$`);
}

/** Match a tool name against a `tool`/`match` pattern. */
export function matchTool(pattern, toolName) {
  const name = String(toolName || "");
  if (pattern === undefined || pattern === null) return true;
  if (Array.isArray(pattern)) return pattern.some((p) => matchTool(p, name));
  const parts = String(pattern)
    .split("|")
    .map((p) => p.trim())
    .filter(Boolean);
  if (!parts.length) return true;
  return parts.some((p) => {
    if (p === "*") return true;
    if (!p.includes("*")) return p === name;
    try {
      return globToRegex(p).test(name);
    } catch {
      return false;
    }
  });
}

function safeRegex(source) {
  if (!source) return null;
  try {
    return new RegExp(String(source));
  } catch (err) {
    log.warn("invalid hook regex ignored", source, err?.message || err);
    return null;
  }
}

/** Normalise one raw rule into the internal shape. */
export function normalizeRule(raw, index = 0, event = "tool_call") {
  if (!raw || typeof raw !== "object") return null;
  const action = String(raw.action || raw.decision || "deny").toLowerCase();
  return {
    id: String(raw.id || `${event}#${index}`),
    event: String(raw.event || event),
    match: raw.tool ?? raw.tools ?? raw.match ?? raw.toolName ?? "*",
    tool_name: raw.tool ?? raw.toolName ?? null,
    action: action === "block" || action === "deny" ? "deny" : action,
    reason: raw.reason || raw.message || null,
    arg: raw.arg || raw.field || null,
    pattern: raw.pattern || raw.matchArg || null,
    denyPattern: raw.denyPattern || raw.deny_pattern || null,
    enabled: raw.enabled === undefined ? true : Boolean(raw.enabled),
    builtin: Boolean(raw.builtin),
    raw,
  };
}

/** Module cache of the last loaded policy file. */
const state = {
  current: null,
  violations: [],
};

/** Read + normalise the hooks file, creating it when absent. */
export function loadHooks(opts = {}) {
  const file = opts.file || HOOKS_FILE;
  ensureDirs();
  let text = null;
  try {
    text = fs.readFileSync(assertNotC(file, "hooks.json"), "utf8");
  } catch {
    text = null;
  }
  if (text === null) {
    try {
      fs.mkdirSync(path.dirname(file), { recursive: true });
      fs.writeFileSync(file, JSON.stringify(DEFAULT_HOOKS, null, 2), "utf8");
      log.info(`created default hooks file ${file}`);
    } catch (err) {
      log.warn("cannot create hooks file", err?.message || err);
    }
    text = JSON.stringify(DEFAULT_HOOKS);
  }
  let parsed = null;
  try {
    parsed = JSON.parse(text);
  } catch (err) {
    log.warn("hooks.json is not valid JSON; policies disabled until fixed:", err?.message || err);
    parsed = { hooks: [] };
  }
  const rules = [];
  const pushAll = (list, event) => {
    if (!Array.isArray(list)) return;
    list.forEach((raw, i) => {
      const rule = normalizeRule(raw, rules.length + i, event);
      if (rule) rules.push(rule);
    });
  };
  if (Array.isArray(parsed?.hooks)) pushAll(parsed.hooks, "tool_call");
  if (Array.isArray(parsed?.preToolUse)) pushAll(parsed.preToolUse, "tool_call"); // legacy shape
  if (Array.isArray(parsed?.tool_call)) pushAll(parsed.tool_call, "tool_call");
  const post = [];
  if (Array.isArray(parsed?.postToolUse)) {
    post.push(...parsed.postToolUse.map((r, i) => normalizeRule(r, i, "tool_result")).filter(Boolean));
  }
  if (Array.isArray(parsed?.tool_result)) {
    post.push(...parsed.tool_result.map((r, i) => normalizeRule(r, i, "tool_result")).filter(Boolean));
  }
  const result = { file, raw: parsed, rules, preToolUse: rules, postToolUse: post };
  state.current = result;
  return result;
}

/** Normalised hook list (loads the file on first use). */
export function listHooks(opts = {}) {
  const loaded = opts.reload ? loadHooks(opts) : state.current || loadHooks(opts);
  return loaded.rules;
}

/** Re-read hooks.json from disk. Returns the normalised rules. */
export function reloadHooks(opts = {}) {
  log.info("reloading hooks");
  return loadHooks(opts).rules;
}

/** The policy document currently in effect (for /api/hooks and the UI). */
export function hooksDocument(opts = {}) {
  const loaded = opts.reload ? loadHooks(opts) : state.current || loadHooks(opts);
  return {
    file: loaded.file,
    enabled: loaded.rules.some((r) => r.enabled && r.action === "deny"),
    count: loaded.rules.length,
    rules: loaded.rules.map((r) => ({
      id: r.id,
      event: r.event,
      match: r.match,
      action: r.action,
      reason: r.reason,
      arg: r.arg,
      pattern: r.pattern,
      denyPattern: r.denyPattern,
      enabled: r.enabled,
      builtin: r.builtin,
    })),
    postToolUse: loaded.postToolUse.length,
  };
}

function argValue(input, arg) {
  if (!input || !arg) return "";
  if (Object.prototype.hasOwnProperty.call(input, arg)) return String(input[arg] ?? "");
  const aliases = { path: ["file_path", "filePath"], file_path: ["path"], command: ["cmd"] };
  for (const key of aliases[arg] || []) {
    if (Object.prototype.hasOwnProperty.call(input, key)) return String(input[key] ?? "");
  }
  return "";
}

/**
 * Evaluate the deny/allow rules for one tool call.
 * @param {{toolName:string, input:object}} event
 * @param {object[]|null} rules normalised rules
 * @param {{includeBuiltin?:boolean}} [opts]
 * @returns {{block:true, reason:string, rule:object}|null}
 */
export function checkToolCall(event, rules = null, opts = {}) {
  const toolName = String(event?.toolName || event?.tool || "");
  const input = event?.input || event?.args || {};
  const includeBuiltin = opts.includeBuiltin !== false;

  // Built-in C: write guard & Windows DOS reserved / NTFS ADS guard (always on)
  if (includeBuiltin && /^(read|write|edit)$/.test(toolName)) {
    const target = argValue(input, "path");
    if (target) {
      if (/^(write|edit)$/.test(toolName) && (C_DRIVE_RE.test(target) || isCDrivePath(target))) {
        return {
          block: true,
          reason: `铁律：禁止写入 C 盘路径（${target}）。请改用 D 盘工作区或群文件空间 room_file_save。`,
          rule: { ...BUILTIN_RULES[0], id: "builtin.no-c-drive" },
        };
      }
      const winCheck = validateSafeWindowsPath(target);
      if (!winCheck.safe) {
        return {
          block: true,
          reason: winCheck.reason,
          rule: { id: `builtin.win-path.${String(winCheck.code || "unsafe").toLowerCase()}`, builtin: true },
        };
      }
    }
  }

  // Built-in C: guard for shell tools: any absolute C: path in the command line.
  if (includeBuiltin && /^(bash|shell|command|exec|powershell|pwsh|terminal)$/i.test(toolName)) {
    const command = argValue(input, "command");
    if (command && /(^|[\s"'`;&|()=])[cC]:[\\/]/.test(command)) {
      return {
        block: true,
        reason: "铁律：命令里包含 C 盘绝对路径，禁止写入或改动 C 盘。请使用工作区相对路径（当前工作区已在 D 盘）。",
        rule: { ...BUILTIN_RULES[0], id: "builtin.no-c-drive-command", match: "bash|shell|command|exec|powershell|pwsh|terminal", arg: "command" },
      };
    }
  }

  const list = Array.isArray(rules) ? rules : listHooks();
  for (const rule of list) {
    if (!rule || rule.enabled === false) continue;
    if (rule.event && rule.event !== "tool_call") continue;
    if (rule.tool_name && rule.tool_name !== toolName) continue;
    if (!matchTool(rule.match, toolName)) continue;
    if (rule.arg) {
      const value = argValue(input, rule.arg);
      if (rule.pattern) {
        const rx = safeRegex(rule.pattern);
        if (!rx) {
          // 坏正则不能变成「这条规则不存在」：deny 规则按 fail-closed 拦下（Hermes 政策门语义）。
          if (rule.action === "deny") {
            return {
              block: true,
              reason: `hooks 规则 ${rule.id} 的 pattern 正则非法，已按 fail-closed 拦截（请修正 .fusion/hooks.json）`,
              rule: { ...rule, invalidPattern: true },
            };
          }
          continue;
        }
        if (!rx.test(value)) continue;
      }
      if (rule.denyPattern) {
        const rx = safeRegex(rule.denyPattern);
        if (!rx) {
          if (rule.action === "deny") {
            return {
              block: true,
              reason: `hooks 规则 ${rule.id} 的 denyPattern 正则非法，已按 fail-closed 拦截（请修正 .fusion/hooks.json）`,
              rule: { ...rule, invalidPattern: true },
            };
          }
          continue;
        }
        if (!rx.test(value)) continue;
      }
    }
    if (rule.action === "deny") {
      return {
        block: true,
        reason: rule.reason || `工具 ${toolName} 被 hooks 规则 ${rule.id} 拦截`,
        rule,
      };
    }
    if (rule.action === "allow") return null;
  }
  return null;
}

/** Post-tool rules matching a tool name (informational; no blocking). */
export function matchPostHooks(toolName) {
  const loaded = state.current || loadHooks();
  return loaded.postToolUse.filter((r) => r.enabled !== false && matchTool(r.match, toolName));
}

function recordViolation(entry) {
  state.violations.push(entry);
  if (state.violations.length > MAX_VIOLATIONS) {
    state.violations.splice(0, state.violations.length - MAX_VIOLATIONS);
  }
}

/** Recent blocked calls (for diagnostics / the settings page). */
export function getViolations(limit = MAX_VIOLATIONS) {
  return state.violations.slice(-Math.max(1, limit));
}

/**
 * Build the reusable `tool_call` decision gate (no pi dependency).
 *
 * 判定顺序（对齐 Hermes：地板先于模式、模式先于人工，见 tools/approval_floors.py:1-8）：
 *   0. 只读拒绝（readOnly 选项，或调用方塞进 rules 的只读规则）：静态 deny，最先判定，
 *      审批与插件都不能放行——「明确的禁写要求应在第一次工具执行前生效」
 *      （docs/product-update/01-natural-dialog.md §02）
 *   1. hooks.json 静态规则 + 内置 C 盘守卫（deny 立即阻断）
 *   2. approval.evaluate()：地板 / 三态缓存 / 模式 → allow | deny | ask
 *   3. ask → 落一条审批单 → **await waitFor()**（UI/API 裁决唤醒；超时或中止按 deny 处理）
 * 第 2/3 步任何异常都 **fail-closed**（拦截并说明原因），绝不因为审批层挂了就放行危险调用。
 *
 * The pi extension (`createHooksExtension`) and the kernel tool guard
 * (`src/harness/kernel_backend.js`) both call this one function, so both paths
 * enforce exactly the same policy.
 *
 * 只读（本轮 / 会话）从两个入口进入这道闸门：调用方把 readOnlyDenyRule 塞进规则表
 * （HarnessSession 每回合重算 runner.hooks），或直接传 opts.readOnly（"turn"/"session"/true）。
 * 两者的拒绝名单都来自 src/harness/presets.js 的 READ_ONLY_DENY_*（与注册层共用一份）。
 *
 * @param {object[]|null} hooks normalised rules; when omitted the file is read on first use
 * @param {{
 *   includeBuiltin?:boolean,
 *   readOnly?:boolean|"turn"|"session", // 只读范围：true 视为 "session"
 *   onViolation?:Function,
 *   approval?:object,                 // createApproval() 实例（src/approval.js）
 *   approvalContext?:{roomId?:string,botId?:string},
 *   approvalTimeoutMs?:number,
 *   pluginManager?:object,
 *   runPluginHook?:Function,
 *   onForegroundApproved?:Function,   // (toolCallId, toolName, input, signal) => boolean
 *   onApprovalRequested?:Function,    // (request, {tool, input, verdict}) => void
 *   onApprovalResolved?:Function,     // ({requestId, outcome, reason}) => void
 * }} [opts]
 * @returns {(event: { toolName?: string, input?: object, args?: object, toolCallId?: string }, ctx?: { signal?: AbortSignal }) => Promise<{ block: true, reason: string }|undefined>}
 */
export function createToolCallGate(hooks = null, opts = {}) {
  let rules = hooks;
  const includeBuiltin = opts.includeBuiltin !== false;
  const allowTaskFileWrite = opts.allowTaskFileWrite !== false;
  const readOnlyScope = opts.readOnly === "turn" || opts.readOnly === "session" || opts.readOnly === "preset"
    ? opts.readOnly
    : (opts.readOnly === true ? "session" : null);
  /** 只读拒绝规则排在规则表最前（同 id 的调用方规则只保留闸门这份）。 */
  const effectiveRules = () => {
    if (!rules) rules = listHooks();
    const rest = Array.isArray(rules) ? [...rules] : [];
    const prefix = [];
    if (readOnlyScope) {
      const ro = normalizeRule(readOnlyDenyRule(readOnlyScope, { allowTaskFileWrite }), 0, "tool_call");
      prefix.push(ro);
    } else if (!allowTaskFileWrite) {
      const tfw = normalizeRule(taskFileWriteDenyRule(), 0, "tool_call");
      prefix.push(tfw);
    }
    if (!prefix.length) return rest;
    const prefixIds = new Set(prefix.map((r) => r.id));
    return [...prefix, ...rest.filter((r) => !prefixIds.has(r?.id))];
  };
  const isReadOnlyActive = (list) => Boolean(readOnlyScope)
    || (Array.isArray(list) && list.some((r) => r && r.enabled !== false && String(r.id || "").startsWith("builtin.read-only.")));
  const isProvenReadOnlyExtension = (event, ctx) => Boolean(
    event?.readOnly === true
    || ctx?.readOnly === true
    || event?.tool?.readOnly === true
    || ctx?.tool?.readOnly === true
    || event?.metadata?.readOnly === true
    || ctx?.metadata?.readOnly === true
    || event?.annotations?.readOnlyHint === true
    || ctx?.annotations?.readOnlyHint === true
    || event?.tool?.metadata?.readOnly === true
    || ctx?.tool?.metadata?.readOnly === true
    || event?.tool?.annotations?.readOnlyHint === true
    || ctx?.tool?.annotations?.readOnlyHint === true,
  );
  const approval = opts.approval || null;
  const approvalContext = opts.approvalContext || {};
  const approvalTimeoutMs = Number(opts.approvalTimeoutMs) > 0 ? Number(opts.approvalTimeoutMs) : 10 * 60 * 1000;
  const pluginManager = opts.pluginManager || null;
  const runPluginHookFn =
    typeof opts.runPluginHook === "function"
      ? opts.runPluginHook
      : pluginManager && typeof pluginManager.runHook === "function"
        ? (ev, payload) => pluginManager.runHook(ev, payload)
        : null;

  const recordBlocked = (toolName, reason, ruleId = null, toolCallId) => {
    log.warn(`tool_call blocked: ${toolName} — ${reason}`);
    recordViolation({ ts: Date.now(), tool: toolName, reason, rule: ruleId });
    try {
      opts.onViolation?.({ tool: toolName, reason, rule: ruleId ? { id: ruleId } : null,
        ...(toolCallId ? { tool_call_id: toolCallId } : {}),
      });
    } catch {
      /* listeners must not break the hook */
    }
    return { block: true, reason };
  };

  return async function toolCallGate(event, ctx) {
    if (!rules) rules = listHooks();
    const toolName = String(event?.toolName || "");
    const input = event?.input || event?.args || {};
    const block = (name, reason, rule) => recordBlocked(name, reason, rule, event?.toolCallId);

    // 0)+1) 静态策略：只读拒绝（如有）+ hooks.json + 内置 C 盘写入/命令守卫
    // （最高优先级，插件与审批都排在后面，不能放行）
    const activeRules = effectiveRules();
    let hit;
    try {
      hit = checkToolCall(event, activeRules, { includeBuiltin });
    } catch (err) {
      log.warn("hook evaluation failed; failing closed:", err?.message || err);
      return block(toolName, `策略校验异常，已按 fail-closed 拦截：${err?.message || err}`, "hooks.error");
    }
    if (hit) return block(toolName, hit.reason || "blocked by hook", hit.rule?.id || null);

    // 0.5) 只读下有副作用的动态扩展（MCP / Plugin）同样在执行层 fail-closed 拒绝：
    // 只有明确声明只读元数据的扩展工具允许通过。
    if (isReadOnlyActive(activeRules) && isDynamicExtensionToolName(toolName) && !isProvenReadOnlyExtension(event, ctx)) {
      return block(toolName, `只读约束：禁止执行可能产生副作用的扩展工具 ${toolName}。`, "builtin.read-only.extension");
    }

    // 1.5) 插件 before_tool_call 钩子链（故障隔离：插件异常绝不影响宿主）
    if (runPluginHookFn) {
      try {
        const pluginRes = await runPluginHookFn("before_tool_call", {
          toolName,
          input,
          context: approvalContext,
        });
        if (pluginRes?.blocked) {
          return block(
            toolName,
            pluginRes.reason || "blocked by plugin hook",
            pluginRes.blockedBy ? `plugin.${pluginRes.blockedBy}` : "plugin.hook",
          );
        }
      } catch (err) {
        log.warn("plugin before_tool_call hook failed (isolated):", err?.message || err);
      }
    }

    // 2) 审批层：地板 → 缓存 → 模式
    const foreground = isDesktopForegroundTool(toolName);
    const browserEval = /^browser_eval$/i.test(toolName);
    if (browserEval && !approval) return block(toolName, "浏览器脚本审批不可用", "approval.browser_unavailable");
    if (!approval) return foreground ? block(toolName, "桌面接管审批不可用", "approval.desktop_unavailable") : undefined;
    let verdict;
    try {
      verdict = approval.evaluate({ tool: toolName, input, ctx: approvalContext });
    } catch (err) {
      return block(toolName, `审批判定失败，已按 fail-closed 拦截：${err?.message || err}`, "approval.error");
    }
    if (browserEval && (!verdict || verdict.decision === "allow")) {
      return block(toolName, "浏览器脚本需要这一次的人工批准", "approval.browser_once");
    }
    if (!verdict || verdict.decision === "allow") return foreground ? block(toolName, "桌面接管需要这一次的人工批准", "approval.desktop_once") : undefined;
    if (verdict.decision === "deny") {
      return block(toolName, verdict.reason || "审批地板拒绝", verdict.rule?.id || verdict.patternKey || "approval.deny");
    }

    // 3) ask：落单 + 等待裁决
    let pending;
    try {
      pending = approval.request({
        tool: toolName,
        input,
        ctx: approvalContext,
        reason: verdict.reason,
        patternKey: verdict.patternKey,
      });
    } catch (err) {
      return block(toolName, `审批单创建失败，已按 fail-closed 拦截：${err?.message || err}`, "approval.error");
    }
    try {
      opts.onApprovalRequested?.(pending, { tool: toolName, input, verdict });
    } catch {
      /* listeners must not break the hook */
    }
    let outcome;
    try {
      outcome = await approval.waitFor(pending.id, { timeoutMs: approvalTimeoutMs, signal: ctx?.signal });
    } catch (err) {
      outcome = { outcome: "deny", reason: `审批等待失败：${err?.message || err}` };
    }
    try {
      opts.onApprovalResolved?.({ requestId: pending.id, outcome: outcome.outcome, reason: outcome.reason });
    } catch {
      /* ignore listener errors */
    }
    if (outcome?.outcome === "allow") {
      if (!foreground) return undefined;
      if (opts.onForegroundApproved?.(event?.toolCallId, toolName, input, ctx?.signal)) return undefined;
      return block(toolName, "桌面接管授权已取消或无法匹配到本次操作", "approval.desktop_once");
    }
    const why =
      outcome?.outcome === "timeout"
        ? `审批超时（${Math.round(approvalTimeoutMs / 1000)}s 内无人裁决）`
        : outcome?.outcome === "aborted"
          ? "调用方已中止，审批作废"
          : outcome?.reason || "人工拒绝";
    return block(toolName, `需要人工审批，未获批准：${why}`, "approval.ask");
  };
}

/**
 * Build the pi inline extension that enforces the hooks. The `tool_call`
 * decision itself lives in {@link createToolCallGate} so the kernel backend can
 * reuse it without going through pi.
 * @param {object[]|null} hooks normalised rules; when omitted the file is read
 * @param {object} [opts] see {@link createToolCallGate} (plus `onPostTool`)
 * @returns {(pi:any)=>void} InlineExtension factory for DefaultResourceLoader
 */
export function createHooksExtension(hooks = null, opts = {}) {
  const toolCallGate = createToolCallGate(hooks, opts);
  const approvalContext = opts.approvalContext || {};
  const pluginManager = opts.pluginManager || null;
  const runPluginHookFn =
    typeof opts.runPluginHook === "function"
      ? opts.runPluginHook
      : pluginManager && typeof pluginManager.runHook === "function"
        ? (ev, payload) => pluginManager.runHook(ev, payload)
        : null;

  return (pi) => {
    pi.on("tool_call", async (event, ctx) => toolCallGate(event, ctx));
    // Keep post-tool hooks observable without changing results.
    pi.on("tool_result", async (event) => {
      const toolName = String(event?.toolName || "");
      const isError = Boolean(event?.isError);
      const matched = matchPostHooks(toolName);
      if (matched.length && opts.onPostTool) {
        try {
          opts.onPostTool({ tool: toolName, isError, rules: matched });
        } catch {
          /* ignore listener errors */
        }
      }
      if (runPluginHookFn) {
        try {
          await runPluginHookFn("after_tool_call", {
            toolName,
            input: event?.input || event?.args || {},
            isError,
            content: event?.content,
            context: approvalContext,
          });
        } catch (err) {
          log.warn("plugin after_tool_call hook failed (isolated):", err?.message || err);
        }
      }
      return undefined;
    });
  };
}

export default createHooksExtension;
