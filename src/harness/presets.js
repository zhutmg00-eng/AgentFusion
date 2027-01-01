/**
 * Task presets for the single-harness architecture.
 *
 * 自然对话化（docs/product-update/01-natural-dialog.md §02）后预设只是兼容层：
 *   - 协作执行并入默认行为（DEFAULT_PRESET_KEY 保持 collaborate，话术改为自然对话）；
 *   - 文档交付 / 资料审阅 / 深度调研分别映射到 document / review / deep-research 技能
 *     （PRESET_SKILL_MAP），主模型从技能索引按需加载具体步骤；
 *   - 桌面操作由浏览器与计算机工具承担（operate 保留 allowBrowser/allowComputer）；
 *   - 子代理仍由主模型按需委派（allowSubagents 默认开）。
 * 旧客户端仍可提交原有 preset 值，旧会话保留既有权限；新客户端可省略 preset。
 *
 * A preset is NOT a group of agents. Every task runs on one harness (one main
 * agent session). A preset only configures that harness:
 *   - `prompt`             — extra system-prompt block for this kind of work
 *   - `readOnly`           — hard-block write/edit/bash/powershell + desktop tools
 *   - `disabledToolsets`   — tool names/toolsets removed at the end of the chain
 *   - `allowSubagents`     — whether the native `subagent` tool is mounted
 *   - `subagents`          — optional allow-list of agent profile names
 *   - `allowBrowser` / `allowComputer` — desktop automation tools (still approval-gated)
 *   - `allowTaskFileWrite` — whether `task_file_save` / `task_file_move` are mounted
 */

export const TASK_FILE_TOOLS = Object.freeze({
  read: ["task_file_list", "task_file_read"],
  write: ["task_file_save", "task_file_move"],
});

export const COMMON_GUIDE = `# 工具与交付
- 当前工作区（cwd）就是绑定的项目目录；相对路径相对它解析。
- 读文件优先用 read/grep/find/ls；修改用 edit/write；需要真实执行构建、测试或脚本时用已授权的终端工具（Windows 优先 powershell；需要 Bash 语法时用 bash）。
- 任务附件与交付物在任务文件空间里，用 task_file_list 查看、task_file_read 按 file_id 读取、task_file_save 保存（返回 file_id）。引用文件时用 file_id 或明确路径。
- 技能索引见下方「可用技能」；需要某个技能的完整步骤时用 skill_invoke 按名字加载（skill_list 可再看一遍清单）。
- 需要跨回合记住事实时用 memory 工具（session：本任务；global：所有任务）。
- 不要编造工具结果。工具失败或未获批准时如实说明原因与下一步建议。`;

export const SUBAGENT_GUIDE = `# 子代理（subagent）
- 你有一个原生子代理工具 subagent。它在隔离的上下文窗口里运行，只把最终结果和用量返回给你。
- 适合委派：独立的只读检索（explore）、多线并行取证（researcher）、独立审查或验证（reviewer）、边界清晰的实现子任务（worker）。
- 不值得委派：一两步就能完成的小事、需要来回澄清的对话、必须由你亲自统一决策的工作。
- 并行：用 tasks 一次启动多个子任务（最多 8 个，最多 4 个并发）；有先后依赖时用 chain，后一步用 {previous} 引用前一步结果。
- 委派时把目标、范围、验收标准和已知上下文写清楚；子代理看不到当前对话。收到结果后由你核对并整合，不要原样转述。`;

function preset(def) {
  return Object.freeze({
    readOnly: false,
    disabledToolsets: [],
    allowSubagents: true,
    subagents: null,
    allowBrowser: !def.readOnly,
    allowComputer: false,
    allowTaskFileWrite: true,
    appendResearchPrompt: false,
    ...def,
  });
}

// 只解释用户消息开头的完整命令，不处理附件、正文中的路径或未知命令。
export function parseModeCommands(input) {
  let text = String(input ?? "").trim();
  let plan = false, goal = false;
  while (text.startsWith("/")) {
    const match = /^\/(plan|goal)(?=\s|$)/i.exec(text);
    if (!match) break;
    if (match[1].toLowerCase() === "plan") plan = true;
    else goal = true;
    text = text.slice(match[0].length).trimStart();
  }
  return { text, plan, goal };
}

export const HARNESS_PRESETS = Object.freeze({
  collaborate: preset({
    key: "collaborate",
    label: "协作执行",
    tagline: "自然对话 · 按需委派子代理",
    description: "默认工作方式：普通问题直接回答，需要时再查资料、写报告、改项目或委派子代理。",
    prompt: `与用户在同一段对话里协作：讨论、查资料、写报告、修改项目可以随时切换，不需要用户预先选择工作方式。普通问题直接回答，不要逐条做意图分类，也不要输出与任务无关的客套。需要动手（改文件、跑命令、委派子代理）时先核对用户授权范围；用户只说「先分析」就按保守范围（只读）开展，表达含糊时保持既有约束。委派子代理时写清目标、范围与验收标准，结论核对后再交付，不把未经验证的声明当作事实。`,
    disabledToolsets: [],
    allowSubagents: true,
  }),
  document: preset({
    key: "document",
    label: "文档交付",
    tagline: "按 document 技能撰写可下载的文档",
    description: "以文档交付为目标时加载 document 技能，按其流程撰写并用任务文件保存交付物；不修改项目源码。",
    prompt: `本对话以文档交付为目标：先用 skill_invoke 加载 document 技能，按其步骤梳理资料与读者、写出结构清晰的 Markdown 文档，用 task_file_save 保存最终稿并返回 file_id（尊重用户指定的文件名）。不修改项目源码或执行命令；需要查证时可委派 explore / researcher 只读子代理。`,
    disabledToolsets: ["exec", "file_write"],
    allowSubagents: true,
    subagents: ["explore", "researcher", "reviewer"],
  }),
  review: preset({
    key: "review",
    label: "资料审阅",
    tagline: "按 review 技能只读审查 · 给出带证据的发现",
    description: "以审阅为目标时加载 review 技能：只读检查指定材料或变更，交付带位置与依据的审阅报告。",
    prompt: `本对话以资料审阅为目标：先用 skill_invoke 加载 review 技能，按其步骤确定审查范围、逐项核对并给出带位置（路径:行号或 file_id）与依据的发现。源文件一律保留；需要并行核对时可委派 explore / reviewer / researcher 只读子代理。最后用 task_file_save 保存审阅报告，回复中结论先行。`,
    readOnly: true,
    disabledToolsets: ["exec", "file_write", "mcp", "plugins", "web"],
    allowSubagents: true,
    subagents: ["explore", "reviewer", "researcher"],
  }),
  research: preset({
    key: "research",
    label: "深度调研",
    tagline: "deep-research 技能 · 分线取证 · 附来源",
    description: "以深度调研为目标时按 deep-research 技能分线取证与核对，交付带来源与未解决问题的调研报告。",
    prompt: `本对话以深度调研为目标：按内置 deep-research 技能流程先界定问题、时间范围与证据标准，再拆分互不重复的调研线。用 subagent 工具并行委派 researcher 子代理取证（复杂课题可先让 explore 梳理已有材料或让 reviewer 核对关键结论），再由你汇总核对。任务附件用 task_file_list / task_file_read 按 file_id 读取；只使用已授权的只读材料和公开来源，不得为了联网授予权限、跑命令或登录网站。没有可用的只读搜索工具时，如实说明仅基于附件/项目材料，并列出待验证事项。最后用 task_file_save 保存 Markdown 报告（结论先行，附来源、时间范围、未解决问题）。`,
    readOnly: true,
    disabledToolsets: ["exec", "file_write"],
    allowSubagents: true,
    subagents: ["researcher", "explore", "reviewer"],
    appendResearchPrompt: true,
  }),
  plan: preset({
    key: "plan",
    label: "先规划再执行",
    tagline: "首轮只读探索 · 交付《计划.md》· 批准后执行",
    description: "先探索并交付计划，用户批准后才动手执行；有歧义时用 ask_user 向用户澄清。",
    prompt: `本对话以「先规划再执行」进行，分两个阶段：
【第一阶段：规划】批准前项目只读，只能在任务文件空间保存计划。先弄清目标与现状（读文件、检索、必要时委派只读子代理）；关键信息含糊或需要用户决策时，用 ask_user 提出完整、可直接回答的问题。然后用 task_file_save(name="计划.md", deliver=true) 正式交付《计划.md》（含：目标、分步步骤、每步的验收标准、风险与依赖），回复中给出计划摘要并明确说明「等待批准」。批准前只交付计划，不修改项目，也不开始执行。
【第二阶段：执行】系统标明进入执行阶段后，按《计划.md》逐步执行，执行中遇到与计划冲突的事实可再次用 ask_user 确认；完成后对照计划逐项核对并用 task_file_save(deliver=true) 正式交付结果。`,
    allowSubagents: true,
  }),
  goal: preset({
    key: "goal",
    label: "目标驱动",
    tagline: "迭代自查 · 达标交付 · 附验收自查",
    description: "给定目标与验收标准，代理迭代推进并逐轮自查，全部达标才交付等验收。",
    prompt: `本对话以「目标驱动」进行：用户给出目标与验收标准，你迭代推进直到达标。
- 开工前：先用 goal_criteria(action="set_criteria") 把验收标准逐条保存；标准含糊时先用 ask_user 与用户对齐，不要自行猜测关键标准。
- 每轮迭代：执行可验证的推进，并用 goal_criteria(action="update_item") 逐条更新状态（pending / passed / failed / blocked）和可核验证据（test_result / artifact_version / source），在回复末尾给出「达标进度」；缺少有效证据或证据已过期时不能算通过，并说明未通过原因。
- 全部达标后才用 task_file_save(name="结果.md", deliver=true) 交付《结果.md》，内含结果、逐条验收自查（含证据位置）与遗留事项；最终验收权始终归用户。
- 连续两轮无实质进展时停下来：用 ask_user 说明卡点请用户决策，或如实转告阻塞原因，不要无限循环。`,
    allowSubagents: true,
  }),
  operate: preset({
    key: "operate",
    label: "桌面操作",
    tagline: "已授权的浏览器与桌面工具",
    description: "用已授权的浏览器与桌面操控工具完成任务并核对结果，不写文件系统、不跑终端命令。",
    prompt: `本对话以桌面操作为目标：直接使用已授权的浏览器与桌面操控工具完成任务并核对交付结果。不要写文件系统或执行终端命令；桌面接管与敏感操作会在审批面板中请求确认，被拒绝时如实说明。需要保存结果时用 task_file_save。`,
    disabledToolsets: ["exec", "file_write"],
    allowSubagents: false,
    allowBrowser: true,
    allowComputer: true,
  }),
});

export const DEFAULT_PRESET_KEY = "collaborate";

/**
 * 预设 → 技能迁移映射（docs/product-update/01-natural-dialog.md §02「原有五种预设如何迁移」）：
 * 文档交付交给 document 技能、资料审阅交给 review 技能、深度调研交给 deep-research 技能；
 * 协作执行并入默认行为（无对应技能）、桌面操作由浏览器与计算机工具承担。
 * 键是旧 preset key，值是技能名；没有映射的预设走默认行为。
 */
export const PRESET_SKILL_MAP = Object.freeze({
  document: "document",
  review: "review",
  research: "deep-research",
});

/** 旧 preset 值对应技能时给出加载指引；否则返回 null（默认行为）。 */
export function presetSkillPointer(presetKey) {
  const skill = PRESET_SKILL_MAP[String(presetKey || "").trim().toLowerCase()];
  return skill || null;
}

/* --------------------------------------------------------------- 只读闸门 */

/**
 * 只读（本轮 / 会话）在工具执行层的硬拒绝名单：
 *   - 终端与文件写入：write / edit / bash / powershell 及常见别名；
 *   - 桌面副作用：browser_* / computer_*（浏览器导航之外的一切桌面接管）；
 *   - 间接写入经由终端/插件路径已被上面覆盖（mcp__/plugin__ 变更类工具在注册层
 *     被 filterDynamicTools({readOnly}) 排除，不进入工具面）。
 * 会话文件空间（task_file_save / task_file_move）**不在**名单里：交付物空间与项目
 * 文件分开管理，只读会话仍可保存报告（见 01-natural-dialog.md「把结论另存为报告，源码别动」）。
 * 应用自身保存消息与标题不走工具闸门，与代理写文件天然分开。
 */
export const READ_ONLY_DENY_TOOL_NAMES = Object.freeze([
  "write", "edit", "bash", "powershell", "shell", "command", "exec", "terminal", "pwsh",
]);
export const READ_ONLY_DENY_TOOL_PREFIXES = Object.freeze(["browser_", "computer_"]);
export const TASK_FILE_WRITE_TOOL_NAMES = Object.freeze([...TASK_FILE_TOOLS.write]);

/** 只读约束是否拒绝该工具（纯函数，注册层与执行层共用同一份名单）。 */
export function isReadOnlyDeniedTool(name) {
  const clean = String(name || "").trim().toLowerCase();
  if (!clean) return false;
  if (READ_ONLY_DENY_TOOL_NAMES.includes(clean)) return true;
  return READ_ONLY_DENY_TOOL_PREFIXES.some((prefix) => clean.startsWith(prefix));
}

/** 是否属于动态扩展工具（MCP / Plugin）。 */
export function isDynamicExtensionToolName(name) {
  const clean = String(name || "").trim().toLowerCase();
  return clean.startsWith("mcp__") || clean.startsWith("plugin__");
}

/** 只读拒绝规则的 tool match 模式（hooks.js matchTool 的 `|` + glob 语法）。 */
export const READ_ONLY_DENY_MATCH = [...READ_ONLY_DENY_TOOL_NAMES, "browser_*", "computer_*"].join("|");
export const READ_ONLY_STRICT_DENY_MATCH = [...READ_ONLY_DENY_TOOL_NAMES, "browser_*", "computer_*", ...TASK_FILE_WRITE_TOOL_NAMES].join("|");
export const TASK_FILE_WRITE_DENY_MATCH = TASK_FILE_WRITE_TOOL_NAMES.join("|");

/**
 * 只读（scope = "turn" | "session" | "preset"）的 hooks 拒绝规则（原始形状）。
 * 由调用方经 normalizeRule 规整后塞进工具闸门的规则表（src/hooks.js createToolCallGate
 * 的第一步静态策略，先于插件与审批），因此「明确的禁写在第一次工具执行前生效，
 * 审批与插件都不能放行」。
 * allowTaskFileWrite=true 表示「源码只读，另存报告」；false 表示「任何文件都不要改」。
 */
export function readOnlyDenyRule(scope = "session", { allowTaskFileWrite = true } = {}) {
  const kind = scope === "turn" ? "turn" : scope === "preset" ? "preset" : "session";
  const label = scope === "turn" ? "本轮只读" : scope === "preset" ? "预设只读" : "会话只读";
  const strict = allowTaskFileWrite === false;
  return {
    id: `builtin.read-only.${kind}`,
    event: "tool_call",
    match: strict ? READ_ONLY_STRICT_DENY_MATCH : READ_ONLY_DENY_MATCH,
    action: "deny",
    reason: strict
      ? `${label}（禁止修改任何文件）：已禁用项目写入、终端、桌面操作及任务文件写入工具。`
      : `${label}：已禁用写入、终端与桌面操作类工具。任务文件（交付物）不受影响，可用 task_file_save 保存报告。`,
    builtin: true,
  };
}

/** 仅禁止代理写入任务文件空间（task_file_save / task_file_move）的拒绝规则。 */
export function taskFileWriteDenyRule() {
  return {
    id: "builtin.task-file-write-disabled",
    event: "tool_call",
    match: TASK_FILE_WRITE_DENY_MATCH,
    action: "deny",
    reason: "当前会话已禁止代理写入或移动任务文件（task_file_write=false）。",
    builtin: true,
  };
}

/** Heading of the skills index block (`<available_skills>`), H-11 (a). */
export const SKILLS_INDEX_TITLE = "# 可用技能";
/** One-line description cap per skill (Alma `<available_skills>`: ≤90 chars). */
export const SKILLS_INDEX_DESC_CHARS = 90;

/** Collapse whitespace/newlines to single spaces (a skill description is one line in the index). */
function oneLine(text) {
  return String(text ?? "").replace(/\s+/g, " ").trim();
}

/** First line of a description, capped at {@link SKILLS_INDEX_DESC_CHARS} with an ellipsis. */
function describeSkill(skill) {
  const firstLine = oneLine(String(skill?.description ?? "").split(/\r?\n/)[0]);
  if (firstLine.length <= SKILLS_INDEX_DESC_CHARS) return firstLine;
  return `${firstLine.slice(0, SKILLS_INDEX_DESC_CHARS - 1)}…`;
}

/**
 * Render the skills index for the system prompt (H-11 a): one line per skill,
 * `- name: description` (description = first line, ≤90 chars), **sorted by
 * name** so the block is a stable prefix no matter which directory order the
 * scanner produced. Pure: the list is passed in (the harness scans the skill
 * directories), never read from disk here. Returns "" for an empty list so
 * callers can drop the section entirely.
 * @param {Array<{ name: string, description?: string }>} skills
 * @returns {string}
 */
export function skillsIndexBlock(skills) {
  const byName = new Map();
  for (const skill of Array.isArray(skills) ? skills : []) {
    const name = String(skill?.name ?? "").trim();
    // Duplicate names (two dirs with the same skill) collapse to one line:
    // the scanner already prefers the first hit, so keep that one here too.
    if (!name || byName.has(name)) continue;
    byName.set(name, describeSkill(skill));
  }
  const list = [...byName].map(([name, description]) => ({ name, description }))
    .sort((a, b) => (a.name < b.name ? -1 : a.name > b.name ? 1 : 0));
  if (!list.length) return "";
  const lines = list.map((skill) => `- ${skill.name}: ${skill.description}`.trimEnd());
  return [SKILLS_INDEX_TITLE, ...lines].join("\n");
}

/** Validate a preset key; unknown falls back to undefined. */
export function getPreset(key) {
  const clean = String(key || "").trim().toLowerCase();
  return Object.hasOwn(HARNESS_PRESETS, clean) ? HARNESS_PRESETS[clean] : null;
}

/** Public API list of presets. */
export function listPresets() {
  return Object.values(HARNESS_PRESETS).map((p) => ({
    key: p.key,
    label: p.label,
    tagline: p.tagline,
    description: p.description,
    read_only: p.readOnly,
    allow_subagents: p.allowSubagents,
    subagents: p.subagents ? [...p.subagents] : null,
  }));
}

export function presetPrompt(preset) {
  const parts = [COMMON_GUIDE];
  if (preset?.allowSubagents !== false) parts.push(SUBAGENT_GUIDE);
  if (preset?.prompt) parts.push(preset.prompt);
  return parts.join("\n\n");
}

export default HARNESS_PRESETS;
