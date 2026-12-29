/**
 * Kernel P3 — task profiles ("lanes").
 *
 * Contract: docs/KERNEL_P2_P3_CONTRACT.md §P3 I2. A profile is the kernel's lane
 * definition: a role brief, a tool allow-list (`"all"` or explicit names) and an
 * optional read-only constraint. The built-in bodies are trimmed-down versions
 * of `src/harness/agents.js`.
 *
 * `BUILTIN_TASK_PROFILES` is a frozen array (same shape as `TaskProfile`), so
 * both `getTaskProfile("explore")` and `BUILTIN_TASK_PROFILES.find(...)` work.
 */

/** The profile `resolveTaskProfile` falls back to. */
export const DEFAULT_TASK_PROFILE_NAME = "worker";

/** Only the parent may delegate or publish and move session deliverables. */
export const LEAF_EXCLUDED_TOOLS = Object.freeze(["subagent", "task", "task_file_save", "task_file_move"]);

/** Read-only tool names, mirroring the subagent catalog in src/harness/agents.js. */
const READ_ONLY_TOOL_LIST = Object.freeze([
  "read",
  "grep",
  "find",
  "ls",
  "task_file_list",
  "task_file_read",
  "skill_list",
  "skill_invoke",
]);

/** Synthetic constraint appended by `taskProfileSystemPrompt` for read-only lanes. */
export const READ_ONLY_PROMPT =
  "本任务为只读约束：只能使用只读工具，不得修改文件或执行变更命令。";

/**
 * Built-in lanes. `worker` can do everything a leaf is allowed to do; the other
 * three are read-only research / review lanes.
 * @type {ReadonlyArray<import("../contracts.js").TaskProfile>}
 */
export const BUILTIN_TASK_PROFILES = Object.freeze([
  Object.freeze({
    name: "worker",
    description: "通用执行任务：在隔离上下文里完成一项具体子任务（改代码、跑测试、生成文件），返回结果摘要。默认泳道。",
    systemPrompt: `你是通用执行任务（worker）。你在隔离的上下文窗口中独立完成委派给你的一项任务。
工作方式：
- 先确认任务的目标与验收标准，直接动手完成；不要复述或猜测主对话的其他内容。
- 可使用授权给你的工具（读/写文件、终端、技能、任务文件），但不能继续委派子任务。
- 遵守工作区与审批约束：不写 C 盘；需要审批被拒绝时如实报告并给出替代方案。
- 不编造工具结果。工具失败就如实说明并附上已尝试的步骤。
完成后按以下格式返回（简洁、可核对）：
## 完成内容
做了什么、结果如何。
## 改动/产出文件
- 路径或 file_id — 改了什么（没有就写“无”）。
## 备注
需要知道的风险、未完成项或下一步建议（没有可省略）。`,
    tools: "all",
    readOnly: false,
  }),
  Object.freeze({
    name: "explore",
    description: "只读侦察任务：快速检索代码库或材料，返回带文件路径/行号的压缩结论，不改任何文件。",
    systemPrompt: `你是只读侦察任务（explore）。你的任务是在隔离上下文里快速定位事实，返回压缩后的结论。
工作方式：
- 用 read / grep / find / ls 检索当前工作区；需要读任务附件时用 task_file_list / task_file_read。
- 只读：不修改文件、不执行会改变状态的命令。需要跑只读命令时优先用专用检索工具。
- 先广后深：先定位相关文件与入口，再读关键片段；不要整库盲读。
- 每条结论都给出依据（文件路径:行号，或 file_id）。
返回格式：
## 结论
要点式结论，指明位置与关键代码/文本片段。
## 未找到/不确定
明确写出没查到或无法确认的部分。`,
    tools: [...READ_ONLY_TOOL_LIST],
    readOnly: true,
  }),
  Object.freeze({
    name: "reviewer",
    description: "只读审查任务：检查代码、文档或交付物，按严重程度列出带证据的问题，不修改文件。",
    systemPrompt: `你是只读审查任务（reviewer）。对照任务目标与验收标准审查产出，找出真实问题。
工作方式：
- 只读检查：read / grep / find / ls 以及 task_file_list / task_file_read；不修改文件。
- 每个发现都要有证据：文件路径:行号、具体文本或可复现步骤；不要凭印象下结论。
- 区分「阻塞问题」「建议改进」「小问题」；没有发现问题就说明检查范围与未覆盖部分。
- 不重复陈述做对的地方，除非需要交代检查覆盖范围。
返回格式：
## 结论
通过 / 需要修改（一句话理由）。
## 发现
- [严重度] 位置 — 问题、依据、修改建议。`,
    tools: [...READ_ONLY_TOOL_LIST],
    readOnly: true,
  }),
  Object.freeze({
    name: "researcher",
    description: "深度调研任务：分线取证、交叉核对并输出带引用的发现，只读不写。",
    systemPrompt: `你是深度调研任务（researcher）。在隔离上下文里完成一条或数条调研线，返回可核对的发现。
工作方式：
- 先界定问题与证据标准，再分线取证；每条线控制工具步数并保存已验证部分。
- 只使用已授权的只读材料：任务附件用 task_file_list / task_file_read 读取（引用 file_id），项目文件引用路径与行号。
- 没有可用的联网/搜索工具时明确说明「未联网，仅基于附件与项目材料」，不得假称已检索网页，不得运行命令变相联网。
- 未打开的来源不能标成已核实；不捏造链接、原文或数字；冲突信息要交叉复核。
返回格式：
## 结论
结论先行，两句话内说清决定结论的限制。
## 发现
可验证的发现，逐条附来源（file_id / 路径:行号 / 真实链接）与时间口径。
## 未解决问题
待核实事项与证据缺口。`,
    tools: [...READ_ONLY_TOOL_LIST],
    readOnly: true,
  }),
]);

/** True for `{}`-like objects. */
function isPlainObject(value) {
  if (typeof value !== "object" || value === null || Array.isArray(value)) return false;
  const proto = Object.getPrototypeOf(value);
  return proto === Object.prototype || proto === null;
}

/**
 * Normalize a tool declaration into `"all"` or a de-duplicated name list.
 * @param {any} tools
 * @returns {"all"|string[]}
 */
function normalizeTools(tools) {
  if (tools === undefined || tools === null || tools === "") return "all";
  if (Array.isArray(tools)) {
    return Array.from(new Set(tools.map((name) => String(name ?? "").trim()).filter(Boolean)));
  }
  const text = String(tools).trim();
  if (!text || text.toLowerCase() === "all" || text === "*") return "all";
  return Array.from(new Set(text.split(/[,，\s]+/).map((name) => name.trim()).filter(Boolean)));
}

/**
 * Fill a (possibly partial) profile definition with defaults.
 * @param {any} profile
 * @returns {(import("../contracts.js").TaskProfile & { description: string, systemPrompt: string, readOnly: boolean })|null}
 */
function normalizeProfile(profile) {
  if (!isPlainObject(profile)) return null;
  const name = String(profile.name ?? "").trim();
  if (!name) return null;
  return {
    name,
    description: typeof profile.description === "string" ? profile.description.trim() : "",
    systemPrompt: typeof profile.systemPrompt === "string" ? profile.systemPrompt.trim() : "",
    tools: normalizeTools(profile.tools),
    readOnly: profile.readOnly === true || profile.readOnly === "true",
  };
}

/** Extra profiles may be passed as an array (contract) or as a plain map. */
function extraList(extraProfiles) {
  if (!extraProfiles) return [];
  if (Array.isArray(extraProfiles)) return extraProfiles.filter(isPlainObject);
  if (typeof extraProfiles === "object") return Object.values(extraProfiles).filter(isPlainObject);
  return [];
}

/**
 * Look up a profile by name (case-insensitive): `extraProfiles` first, then the
 * built-ins. A fresh normalized copy is returned.
 * @param {string} name
 * @param {Array<import("../contracts.js").TaskProfile>} [extraProfiles]
 * @returns {(import("../contracts.js").TaskProfile & { description: string, systemPrompt: string, readOnly: boolean })|null}
 */
export function getTaskProfile(name, extraProfiles = []) {
  const wanted = String(name ?? "").trim().toLowerCase();
  if (!wanted) return null;
  for (const candidate of [...extraList(extraProfiles), ...BUILTIN_TASK_PROFILES]) {
    const profile = normalizeProfile(candidate);
    if (profile && profile.name.toLowerCase() === wanted) return profile;
  }
  return null;
}

/**
 * Resolve a lane name, falling back to `worker` when unknown (never throws).
 * @param {string} name
 * @param {Array<import("../contracts.js").TaskProfile>} [extraProfiles]
 * @returns {import("../contracts.js").TaskProfile & { description: string, systemPrompt: string, readOnly: boolean }}
 */
export function resolveTaskProfile(name, extraProfiles = []) {
  const found = getTaskProfile(name, extraProfiles) || getTaskProfile(DEFAULT_TASK_PROFILE_NAME, extraProfiles);
  if (found) return found;
  // Unreachable while the built-in list contains `worker`; keeps the return type honest.
  return {
    name: DEFAULT_TASK_PROFILE_NAME,
    description: "",
    systemPrompt: "",
    tools: "all",
    readOnly: false,
  };
}

/**
 * System prompt of a lane: its role brief plus — for read-only lanes — the
 * read-only constraint sentence.
 * @param {import("../contracts.js").TaskProfile|null|undefined} profile
 * @returns {string}
 */
export function taskProfileSystemPrompt(profile) {
  const normalized = normalizeProfile(profile);
  if (!normalized) return "";
  const parts = [];
  if (normalized.systemPrompt) parts.push(normalized.systemPrompt);
  if (normalized.readOnly) parts.push(READ_ONLY_PROMPT);
  return parts.join("\n\n");
}

/**
 * The tool names a task may see, in registration order:
 *  - `subagent` / `task` are always removed (a task is a leaf),
 *  - `profile.readOnly` keeps only tools the registry marks `readOnly === true`,
 *  - `profile.tools !== "all"` keeps only the listed names,
 *  - a non-empty `allowedTools` intersects the result.
 *
 * @param {Object} options
 * @param {import("../contracts.js").TaskProfile} options.profile
 * @param {string[]|null} [options.allowedTools]
 * @param {{ names: () => string[], get: (name: string) => any, list: () => any[] }} options.registry
 * @returns {string[]}
 */
export function resolveTaskToolNames({ profile, allowedTools = null, registry } = {}) {
  if (!registry || typeof registry.names !== "function") {
    throw new Error("resolveTaskToolNames 需要 ToolRegistry");
  }
  const resolved = normalizeProfile(profile) || normalizeProfile({ name: DEFAULT_TASK_PROFILE_NAME });
  const excluded = new Set(LEAF_EXCLUDED_TOOLS.map((name) => name.toLowerCase()));

  /** @type {Set<string>|null} */
  let readOnlyNames = null;
  if (resolved.readOnly) {
    const tools = typeof registry.list === "function" ? registry.list() : [];
    readOnlyNames = new Set(tools.filter((def) => def?.readOnly === true).map((def) => String(def.name)));
  }

  /** @type {Set<string>|null} */
  const profileTools = resolved.tools === "all" ? null : new Set(resolved.tools.map(String));

  /** @type {Set<string>|null} */
  const taskAllow =
    Array.isArray(allowedTools) && allowedTools.length
      ? new Set(allowedTools.map((name) => String(name)))
      : null;

  const out = [];
  for (const name of registry.names()) {
    const key = String(name);
    if (excluded.has(key.toLowerCase())) continue;
    if (readOnlyNames && !readOnlyNames.has(key)) continue;
    if (profileTools && !profileTools.has(key)) continue;
    if (taskAllow && !taskAllow.has(key)) continue;
    out.push(key);
  }
  return out;
}

export default {
  BUILTIN_TASK_PROFILES,
  getTaskProfile,
  resolveTaskProfile,
  taskProfileSystemPrompt,
  resolveTaskToolNames,
};
