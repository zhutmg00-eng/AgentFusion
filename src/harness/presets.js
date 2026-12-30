/**
 * Task presets for the single-harness architecture.
 *
 * A preset is NOT a group of agents. Every task runs on one harness (one main
 * agent session). A preset only configures that harness:
 *   - `prompt`             — extra system-prompt block for this kind of work
 *   - `readOnly`           — hard-block write/edit/bash/powershell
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
    allowBrowser: false,
    allowComputer: false,
    allowTaskFileWrite: true,
    appendResearchPrompt: false,
    ...def,
  });
}

export const HARNESS_PRESETS = Object.freeze({
  collaborate: preset({
    key: "collaborate",
    label: "协作执行",
    tagline: "通用任务 · 可委派子代理",
    description: "面向本地项目的通用执行：直接读代码、改文件、跑命令，按需用子代理并行推进并交付结果。",
    prompt: `你是当前项目的主代理（harness）。直接理解目标并动手完成，对可并行或需要隔离上下文的子任务用 subagent 工具委派。汇总子代理结论并核对后再交付，不把未经验证的声明当作事实。`,
    disabledToolsets: [],
    allowSubagents: true,
  }),
  document: preset({
    key: "document",
    label: "文档交付",
    tagline: "撰写可下载的 Markdown 文档",
    description: "按目标撰写文档并用任务文件保存交付物，可下载、可验收；不修改项目源码。",
    prompt: `本任务以文档交付为主：先梳理资料与目标读者，再写出结构清晰、可直接使用的 Markdown 文档，用 task_file_save 保存最终稿并返回 file_id（尊重用户指定的文件名）。不要修改项目源码或执行命令；需要查证时可用 subagent(agent=researcher/explore)。对话资料与交付物只使用任务文件工具，不为它们扫描项目目录。`,
    disabledToolsets: ["exec", "file_write"],
    allowSubagents: true,
    subagents: ["explore", "researcher", "reviewer"],
  }),
  review: preset({
    key: "review",
    label: "资料审阅",
    tagline: "只读审查 · 给出带证据的发现",
    description: "检查指定的项目材料或变更，保留源文件，指出具体发现与依据，并用任务文件交付审阅报告。",
    prompt: `本任务是只读审阅：检查用户指定的项目材料或变更，保留源文件。先确定审查范围，再用 grep/read 等只读工具逐项核对；每条发现给出位置（路径:行号或 file_id）、问题、依据与修改建议。需要并行核对时可委派 explore / reviewer / researcher 子代理。最后用 task_file_save 保存审阅报告，并在回复中给出结论先行摘要。`,
    readOnly: true,
    disabledToolsets: ["exec", "file_write", "mcp", "plugins", "web"],
    allowSubagents: true,
    subagents: ["explore", "reviewer", "researcher"],
  }),
  research: preset({
    key: "research",
    label: "深度调研",
    tagline: "多线取证 · 交叉核对 · 附来源",
    description: "按 deep-research 流程分线取证与核对，交付带来源、时间范围与未解决问题的调研报告。",
    prompt: `本任务是深度调研：按内置 deep-research 流程先界定问题、时间范围与证据标准，再拆分互不重复的调研线。用 subagent 工具并行委派 researcher 子代理取证（复杂课题可先让 explore 梳理已有材料或让 reviewer 核对关键结论），再由你汇总核对。任务附件用 task_file_list / task_file_read 按 file_id 读取；只使用已授权的只读材料和公开来源，不得为了联网授予权限、跑命令或登录网站。没有可用的只读搜索工具时，如实说明仅基于附件/项目材料，并列出待验证事项。最后用 task_file_save 保存 Markdown 报告（结论先行，附来源、时间范围、未解决问题）。`,
    readOnly: true,
    disabledToolsets: ["exec", "file_write"],
    allowSubagents: true,
    subagents: ["researcher", "explore", "reviewer"],
    appendResearchPrompt: true,
  }),
  operate: preset({
    key: "operate",
    label: "桌面操作",
    tagline: "已授权的浏览器与桌面工具",
    description: "使用已授权的浏览器与桌面操控工具完成任务，不写文件系统、不跑终端命令，并核对交付结果。",
    prompt: `本任务是桌面操作：直接使用已授权的浏览器与桌面操控工具完成任务并核对交付结果。不要写文件系统或执行终端命令；桌面接管与敏感操作会在审批面板中请求确认，被拒绝时如实说明。需要保存结果时用 task_file_save。`,
    disabledToolsets: ["exec", "file_write"],
    allowSubagents: false,
    allowBrowser: true,
    allowComputer: true,
  }),
});

export const DEFAULT_PRESET_KEY = "collaborate";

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
