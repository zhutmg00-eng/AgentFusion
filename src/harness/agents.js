/**
 * Subagent profiles ("agent definitions") for the native `subagent` tool.
 *
 * A profile is a small markdown file with YAML-ish frontmatter:
 *
 *   ---
 *   name: reviewer
 *   description: Read-only code review
 *   tools: read, grep, find, ls
 *   model: deepseek-flash        # optional; inherits the harness model when omitted
 *   thinking_level: high         # optional; inherits the harness level when omitted
 *   read_only: true              # optional; hard-blocks write/edit/bash/powershell
 *   ---
 *   System prompt for the child agent...
 *
 * Discovery order (later overrides earlier by name):
 *   1. built-in profiles below (always available)
 *   2. `<DATA>/.fusion/agents/*.md`      — user-level definitions
 *   3. `<project>/.fusion/agents/*.md`   — project-level definitions (trusted local project only)
 *
 * Subagents are leaves: they never receive the `subagent` tool, so delegation
 * cannot recurse. Each child runs in an isolated kernel task session.
 */
import fs from "node:fs";
import path from "node:path";
import { DIRS } from "../config.js";
import { createLogger } from "../log.js";
import { builtinResearchPrompt, parseFrontmatter } from "../skills.js";
import { READ_ONLY_TASK_TOOLS } from "../toolsets.js";
import { READ_ONLY_TASK_GUIDE } from "../kernel/task/profiles.js";

const log = createLogger("harness.agents");

export const SUBAGENT_PREAMBLE = `你是 AgentFusion 的子代理，在隔离的上下文窗口中运行。独立完成主代理委派的子任务，只返回与任务相关的结果与依据；你不能再委派子代理。`;

export const DEFAULT_AGENT_NAME = "worker";
export const AGENT_NAME_RE = /^[a-zA-Z][a-zA-Z0-9_-]{0,39}$/;

const BUILTIN_AGENTS = [
  {
    name: "worker",
    description: "通用执行子代理：隔离上下文里完成一项具体子任务（改代码、跑测试、生成文件），返回结果摘要。默认使用。",
    tools: "all",
    readOnly: false,
    model: null,
    thinkingLevel: null,
    source: "builtin",
    body: `你是通用执行子代理（worker）。你在隔离的上下文窗口中独立完成主代理委派的一项子任务。
工作方式：
- 先确认子任务的目标与验收标准，直接动手完成；不要复述或猜测主对话的其他内容。
- 可使用与主代理相同的工具（只读/写文件、终端、技能、任务文件），但不能继续委派子代理。
- 遵守工作区与审批约束：不写 C 盘；需要审批被拒绝时如实报告并给出替代方案。
- 不编造工具结果。工具失败就如实说明并附上已尝试的步骤。
完成后按以下格式返回（简洁、可核对）：
## 完成内容
做了什么、结果如何。
## 改动/产出文件
- 路径或 file_id — 改了什么（没有就写“无”）。
## 备注
主代理需要知道的风险、未完成项或下一步建议（没有可省略）。`,
  },
  {
    name: "explore",
    description: "只读侦察子代理：快速检索代码库或材料，返回带文件路径/行号的压缩结论，不改任何文件。",
    tools: READ_ONLY_TASK_TOOLS,
    readOnly: true,
    model: null,
    thinkingLevel: null,
    source: "builtin",
    body: `你是只读侦察子代理（explore）。你的任务是在隔离上下文里快速定位事实，给主代理返回压缩后的结论。
工作方式：
${READ_ONLY_TASK_GUIDE}
- 先广后深：先定位相关文件与入口，再读关键片段；不要整库盲读。
- 每条结论都给出依据（文件路径:行号，或 file_id）。
返回格式：
## 结论
要点式结论，指明位置与关键代码/文本片段。
## 未找到/不确定
明确写出没查到或无法确认的部分。`,
  },
  {
    name: "reviewer",
    description: "只读审查子代理：检查代码、文档或交付物，按严重程度列出带证据的问题，不修改文件。",
    tools: READ_ONLY_TASK_TOOLS,
    readOnly: true,
    model: null,
    thinkingLevel: null,
    source: "builtin",
    body: `你是只读审查子代理（reviewer）。对照任务目标与验收标准审查产出，找出真实问题。
工作方式：
${READ_ONLY_TASK_GUIDE}
- 每个发现都要有证据：文件路径:行号、具体文本或可复现步骤；不要凭印象下结论。
- 区分「阻塞问题」「建议改进」「小问题」；没有发现问题就说明检查范围与未覆盖部分。
- 不重复陈述做对的地方，除非需要交代检查覆盖范围。
返回格式：
## 结论
通过 / 需要修改（一句话理由）。
## 发现
- [严重度] 位置 — 问题、依据、修改建议。`,
  },
  {
    name: "researcher",
    description: "深度调研子代理：按 deep-research 流程分线取证、交叉核对并输出带引用的发现，只读不写。",
    tools: READ_ONLY_TASK_TOOLS,
    readOnly: true,
    model: null,
    thinkingLevel: null,
    source: "builtin",
    appendResearchPrompt: true,
    body: `你是深度调研子代理（researcher）。在隔离上下文里完成一条或数条调研线，给主代理返回可核对的发现。
工作方式：
- 按内置 deep-research 流程先界定问题与证据标准，再分线取证；每条线控制工具步数并保存已验证部分。
${READ_ONLY_TASK_GUIDE}
- 没有可用的联网/搜索工具时明确说明「未联网，仅基于附件与项目材料」，不得假称已检索网页，不得运行命令变相联网。
- 未打开的来源不能标成已核实；不捏造链接、原文或数字；冲突信息要交叉复核。
返回格式：
## 结论
结论先行，两句话内说清决定结论的限制。
## 发现
可验证的发现，逐条附来源（file_id / 路径:行号 / 真实链接）与时间口径。
## 未解决问题
待核实事项与证据缺口。`,
  },
];

function parseList(raw) {
  if (Array.isArray(raw)) return raw.map((item) => String(item).trim()).filter(Boolean);
  return String(raw ?? "")
    .split(/[,，\s]+/)
    .map((item) => item.trim())
    .filter(Boolean);
}

function parseBool(raw) {
  if (raw === undefined || raw === null || raw === "") return undefined;
  return ["1", "true", "yes", "on"].includes(String(raw).trim().toLowerCase());
}

function normalizeAgent(def, source, file = null) {
  const name = String(def.name || "").trim();
  if (!AGENT_NAME_RE.test(name)) return null;
  const description = String(def.description || "").trim().slice(0, 300);
  if (!description) return null;
  const rawTools = def.tools === undefined || def.tools === null || def.tools === ""
    ? "all"
    : Array.isArray(def.tools)
      ? def.tools
      : String(def.tools).trim().toLowerCase() === "all" || String(def.tools).trim() === "*"
        ? "all"
        : parseList(def.tools);
  const readOnly = Boolean(def.readOnly) || parseBool(def.read_only) === true;
  const body = String(def.body || def.systemPrompt || "").trim();
  const model = def.model ?? def.model_id ?? null;
  const thinkingLevel = def.thinkingLevel ?? def.thinking_level ?? null;
  return {
    name,
    description,
    tools: rawTools,
    readOnly,
    model: model ? String(model).trim() : null,
    thinkingLevel: thinkingLevel ? String(thinkingLevel).trim() : null,
    source,
    path: file,
    appendResearchPrompt: Boolean(def.appendResearchPrompt),
    body: body || `你是子代理「${name}」。独立完成主代理委派的子任务并简洁返回结果与依据。`,
  };
}

function readAgentFile(file, source) {
  try {
    const text = fs.readFileSync(file, "utf8");
    const { meta, body } = parseFrontmatter(text);
    const name = String(meta.name || path.basename(file, path.extname(file))).trim();
    return normalizeAgent({ ...meta, name, body }, source, file);
  } catch (err) {
    log.warn("failed to read agent definition", file, err?.message || err);
    return null;
  }
}

function agentsInDir(dir, source) {
  const out = [];
  if (!dir) return out;
  let entries;
  try {
    entries = fs.readdirSync(dir, { withFileTypes: true });
  } catch {
    return out;
  }
  for (const entry of entries) {
    if (!entry.isFile() || !/\.md$/i.test(entry.name)) continue;
    const agent = readAgentFile(path.join(dir, entry.name), source);
    if (agent) out.push(agent);
  }
  return out;
}

/** Built-in definitions (fresh copies; used as the base catalog). */
export function builtinAgents() {
  return BUILTIN_AGENTS.map((def) => ({
    ...normalizeAgent(def, "builtin"),
    ...(def.appendResearchPrompt ? { appendResearchPrompt: true } : {}),
  })).filter(Boolean);
}

/**
 * How long a discovered agent catalog stays in memory before the next
 * `listAgents` re-reads the directories. Agent files are edited out of band
 * (there is no writer API), so a short TTL keeps the per-request callers
 * (server.js `/api/agents`, stats) off the disk while still picking up new
 * files within seconds. Callers always get fresh copies, so a mutated return
 * value can never poison the cache.
 */
const AGENTS_CACHE_TTL_MS = 5000;

/** projectDir key → { expiresAt, agents }. */
const agentsCache = new Map();

/** Copy of one agent definition (the `tools` list is copied too). */
function copyAgent(agent) {
  return {
    ...agent,
    ...(Array.isArray(agent.tools) ? { tools: [...agent.tools] } : {}),
  };
}

/** Forget the cached catalogs (tests, or right after writing agent files). */
export function resetAgentsCache() {
  agentsCache.clear();
}

/**
 * Discover every subagent profile.
 *
 * The directory scan (readdir + read + frontmatter parse per `.md`) is cached
 * per `projectDir` for {@link AGENTS_CACHE_TTL_MS}; built-in definitions are
 * always recomputed (pure JS, no I/O). A fresh copy per call keeps the
 * historical contract that callers may freely mutate the result.
 *
 * @param {{ projectDir?: string|null }} [options]
 * @returns {object[]} sorted by name
 */
export function listAgents({ projectDir = null } = {}) {
  const key = projectDir ? String(projectDir) : "";
  const now = Date.now();
  const cached = agentsCache.get(key);
  if (cached && now < cached.expiresAt) return cached.agents.map(copyAgent);

  const byName = new Map();
  for (const agent of builtinAgents()) byName.set(agent.name, agent);
  for (const agent of agentsInDir(DIRS.harnessAgents, "user")) byName.set(agent.name, agent);
  if (projectDir) {
    try {
      const dir = path.join(String(projectDir), ".fusion", "agents");
      for (const agent of agentsInDir(dir, "project")) byName.set(agent.name, agent);
    } catch (err) {
      log.debug("project agent discovery failed:", err?.message || err);
    }
  }
  const agents = Array.from(byName.values()).sort((a, b) => a.name.localeCompare(b.name));
  agentsCache.set(key, { expiresAt: now + AGENTS_CACHE_TTL_MS, agents });
  return agents.map(copyAgent);
}

/** Resolve one profile by name (falls back to the default worker profile). */
export function getAgent(name, options = {}) {
  const agents = listAgents(options);
  const wanted = String(name || DEFAULT_AGENT_NAME).trim().toLowerCase();
  return agents.find((agent) => agent.name.toLowerCase() === wanted)
    || agents.find((agent) => agent.name === DEFAULT_AGENT_NAME)
    || agents[0]
    || null;
}

/** Public/API view of an agent definition (no system prompt body). */
export function agentSummary(agent) {
  if (!agent) return null;
  return {
    name: agent.name,
    description: agent.description,
    tools: agent.tools === "all" ? "all" : [...agent.tools],
    read_only: Boolean(agent.readOnly),
    model: agent.model || null,
    thinking_level: agent.thinkingLevel || null,
    source: agent.source,
  };
}

/** System prompt body for a child agent (researcher keeps the bundled deep-research flow). */
export function agentSystemPrompt(agent) {
  const parts = [agent.body];
  if (agent.name === "researcher" || agent.appendResearchPrompt) {
    const research = builtinResearchPrompt();
    if (research) parts.push(research);
  }
  return parts.filter(Boolean).join("\n\n");
}

/** Compact catalog injected into the `subagent` tool description. */
export function renderAgentCatalog(agents = []) {
  const lines = ["可用子代理类型："];
  for (const agent of agents) {
    const tools = agent.tools === "all" ? "继承主代理工具" : agent.tools.join(",");
    lines.push(`- ${agent.name}: ${agent.description}（工具：${tools}${agent.readOnly ? "；只读" : ""}）`);
  }
  return lines.join("\n");
}

export default { listAgents, getAgent, builtinAgents, agentSummary, agentSystemPrompt, renderAgentCatalog };
