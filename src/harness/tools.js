/**
 * Model-callable custom tools for the single-harness architecture.
 *
 * These are plain ToolDefinition objects: { name, label, description, parameters, execute }.
 * The group-chat admin tools (members, permissions, task assignment, subgroups) are gone:
 * delegation is the native `subagent` tool (see src/harness/subagent.js).
 *
 * Kept surfaces:
 *   - task_file_*  — bounded, file_id-addressed task file space (inputs + deliverables)
 *   - skill_*      — list / load SKILL.md packages with usage telemetry
 *   - memory       — audited cross-turn memory (session / global scope)
 *
 * task_file_save 的 `deliver` 参数是产物收录的明确交付动作（02/02「收录规则」）：
 * 主代理保存时明确标注为最终交付才进入收录判断；自称完成、粘贴路径都不触发。
 */
import path from "node:path";
import { ArtifactManager, DELIVER_ACTION_AGENT } from "../artifacts/index.js";
import { canonicalFileKey } from "./files.js";

/**
 * 构造稳定、隔离作用域的交付幂等键（BUG-07）：
 * 绑定 sessionId + turnId + stepIndex + toolCallId + canonicalFileKey，
 * 确保不同会话、不同回合、不同步骤复用 "call_0" 等短 ID 时互不吞并，
 * 同时同一逻辑调用重试/重放能稳定命中幂等。
 */
export function buildDeliveryEventKey({ sessionId, turnId = null, stepIndex = 0, toolCallId = null, fileKey = "" } = {}) {
  if (!toolCallId) return null;
  const sid = String(sessionId || "unknown");
  const tid = turnId ? String(turnId) : "standalone";
  const step = Number.isFinite(Number(stepIndex)) ? Math.max(0, Math.trunc(Number(stepIndex))) : 0;
  const fkey = fileKey ? canonicalFileKey(fileKey) : "file";
  return `task_file_save:${sid}:${tid}:s${step}:${String(toolCallId)}:${fkey}`;
}

const ok = (text, details = {}) => ({
  content: [{ type: "text", text: String(text) }],
  details,
});

const fail = (text) => {
  const err = new Error(String(text));
  err.isToolError = true;
  throw err;
};

const obj = (properties, required = []) => ({
  type: "object",
  properties,
  required,
  additionalProperties: false,
});

const str = (description) => ({ type: "string", description });
const bool = (description) => ({ type: "boolean", description });
const num = (description) => ({ type: "number", description });

/**
 * 把一次 task_file_save(deliver=true) 交付成项目产物。收录被拒不算工具失败：
 * 文件已经保存，拒绝原因作为会话内提示返回（02/02「校验不通过时保留会话内错误提示」）。
 */
async function deliverArtifact({ artifacts, fileSpace, rec, actor, eventKey, turnId = null, messageSeq = null, note }) {
  const result = await artifacts.deliver({
    fileSpace,
    fileId: rec.file_id,
    actor,
    action: DELIVER_ACTION_AGENT,
    eventKey: eventKey || null,
    turnId,
    messageSeq,
    note,
  });
  if (!result.ok) {
    return { text: `文件已保存，但未收录为项目产物：${result.reason}`, delivered: null, created: false, version: null };
  }
  if (result.duplicate) {
    return { text: "该交付事件已收录过，未新增版本。", delivered: result.artifact || null, created: false, version: null };
  }
  if (result.unchanged) {
    return { text: "内容与当前正式版一致，未新增版本。", delivered: result.artifact || null, created: false, version: null };
  }
  const version = result.version?.version ?? result.artifact?.current_version ?? 1;
  const where = result.artifact?.project_id ? "" : "（尚未归属项目，可在会话里「归入项目」）";
  return {
    text: `已收录为项目产物 v${version}${where}。`,
    delivered: result.artifact || null,
    created: Boolean(result.created),
    version: result.version || { version },
  };
}

/* ------------------------------------------------------------------ ask */

export const ASK_TOOL_NAMES = Object.freeze(["ask_user"]);
export const GOAL_TOOL_NAMES = Object.freeze(["goal_criteria"]);

/**
 * AF04: goal_criteria 工具 — 主会话持久化管理目标验收标准与可核验证据。
 * 与 /plan 同开且尚未批准时，仅允许 get 与 set_criteria 拟定草稿标准，禁止标记通过。
 */
export function goalCriteriaTools({ onGoalAction } = {}) {
  if (typeof onGoalAction !== "function") return [];
  return [{
    name: "goal_criteria",
    label: "管理目标验收清单",
    description: "管理当前会话的目标验收标准与证据（AF04）：支持 action=get（查看当前进度与过期项）、"
      + "set_criteria（设定或更新验收标准列表）、update_item（更新某条标准的 status=pending|passed|failed|blocked、reason 与 evidence 证据数组）、"
      + "mark_stale（将某条标准标记为需重新验证）。标记 passed 必须附带至少一条有效证据（test_result / artifact_version / source）；"
      + "规划阶段（计划批准前）仅允许拟定标准，不可标记通过。",
    parameters: obj({
      action: str("动作：get | set_criteria | update_item | mark_stale"),
      criteria: {
        type: "array",
        description: "set_criteria 时提供：验收标准列表（每项含 id?、description、source?）",
        items: {
          type: "object",
          properties: {
            id: str("可选短 ID，如 c1"),
            description: str("清晰可验证的验收标准描述"),
            source: str("可选：user | planner | agent"),
          },
          required: ["description"],
        },
      },
      criterion_id: str("update_item / mark_stale 时的标准 ID"),
      status: str("update_item 时的状态：pending | passed | failed | blocked"),
      reason: str("未通过、失败、阻塞或标记过期的原因说明"),
      evidence: {
        type: "array",
        description: "验证证据列表：每条含 kind（test_result | artifact_version | source）及对应字段",
        items: {
          type: "object",
          properties: {
            kind: str("test_result | artifact_version | source"),
            summary: str("证据摘要"),
            command: str("test_result 时的命令"),
            exit_code: num("test_result 时的退出码，0 表示通过"),
            output_excerpt: str("test_result 时的关键输出节选"),
            artifact_id: str("artifact_version 时的产物 ID"),
            version: num("artifact_version 时的正整数版本号"),
            path: str("source 时的项目内文件路径"),
            url: str("source 时的来源链接"),
            line_range: str("source 时的行范围，如 20-45"),
          },
          required: ["kind"],
        },
      },
    }, ["action"]),
    execute: async (_id, params = {}) => {
      const result = await onGoalAction(params);
      if (!result) fail("目标验收清单操作失败");
      const summary = result.plan_draft_only
        ? `规划阶段验收清单草稿：共 ${result.total} 条标准（计划批准前仅拟定标准）`
        : `目标验收进度：${result.passed}/${result.total}${result.stale ? `（${result.stale} 条证据已过期需重新验证）` : ""}`;
      const lines = (result.items || []).map((it) => {
        const tag = it.stale ? "已过期" : it.status;
        return `- [${it.id}] (${tag}) ${it.description}${it.reason ? ` — ${it.reason}` : ""}`;
      });
      return ok([summary, ...lines].join("\n"), result);
    },
  }];
}

/**
 * ask_user 工具（06-interactive-paradigms.md §1）：模型在任务中途向用户提问，
 * 回合挂起，答案作为工具结果返回。挂起/恢复/超时/中止全部由 HarnessSession 的
 * _handleAsk / answerAsk / _settleAsks 管理（对齐审批的挂起-等待骨架）。
 */
export function askUserTools({ onAsk } = {}) {
  if (typeof onAsk !== "function") return [];
  return [{
    name: "ask_user",
    label: "向用户提问",
    description: "任务缺少关键信息或需要用户决策时调用：给出完整可直接回答的问题，可选 2-4 个候选选项。"
      + "用户回答后答案文本作为工具结果返回，回合继续。不要用它确认危险操作（危险操作走审批卡），"
      + "也不要连续提问超过必要次数——能从上下文与文件推断的就不要问。",
    parameters: obj({
      question: str("要问用户的问题：一句完整、可直接回答的话"),
      options: { type: "array", items: { type: "string" }, description: "可选：2-4 个候选答案，每个一行简述（用户点选即作为回答提交）" },
    }, ["question"]),
    execute: async (_id, params = {}, signal) => {
      const question = String(params.question ?? "").trim();
      if (!question) fail("问题不能为空");
      const options = Array.isArray(params.options) ? params.options : [];
      const res = await onAsk({ question, options, signal });
      if (!res) fail("提问未获处理");
      if (res.status === "answered") return ok(`用户的回答：${res.text}`, { answered: res.text });
      if (res.status === "timeout") return ok(res.text, { timeout: true });
      return ok(res.text || "提问已取消。", { status: res.status || "aborted" });
    },
  }];
}

export function taskFileTools({
  fileSpace,
  actor = "assistant",
  allowWrite = true,
  workspaceRoot = null,
  artifacts = null,
  getTurnContext = null,
  onArtifactDelivered = null,
} = {}) {
  if (!fileSpace) return [];
  // 产物管理器：调用方注入或按 fileSpace 的库懒建（快照根默认 <DATA>/harness/artifacts）。
  const artifactManager = artifacts
    || (fileSpace.store ? new ArtifactManager({ store: fileSpace.store }) : null);
  const tools = [
    {
      name: "task_file_list",
      readOnly: true,
      label: "列出任务文件",
      description: "列出本任务文件空间里的文件（附件与交付物）：file_id、文件名、描述。不确定某个文件叫什么时先调用它。",
      parameters: obj({}),
      execute: async () => {
        const files = fileSpace.list();
        const text = files.length
          ? files.map((f) => `- file_id=${f.file_id} · ${path.posix.basename(f.path)}${f.description ? ` — ${f.description}` : ""}`).join("\n")
          : "（任务文件空间为空）";
        return ok(text, { files });
      },
    },
    {
      name: "task_file_read",
      readOnly: true,
      label: "按 file_id 读任务文件",
      description: "按 file_id 分段读任务文件，不丢掉文件中间。已知行号可用 start_line；查关键词用 contains 原样匹配（区分大小写）。若结果有 next，按给定参数继续。不要使用文件路径。",
      parameters: obj({
        file_id: str("文件的 file_id"),
        start_line: { type: "integer", minimum: 1, description: "从第几行开始（默认 1）" },
        line_count: { type: "integer", minimum: 1, maximum: 100, description: "本页最多返回多少行（默认 60）" },
        start_column: { type: "integer", minimum: 1, description: "仅在超长单行的 next 指定时使用，默认 1" },
        contains: str("可选，返回包含该原始文字的行，例如 CURRENT；非正则，区分大小写"),
      }, ["file_id"]),
      execute: async (_id, params) => {
        try {
          const page = fileSpace.readPage({
            fileId: String(params.file_id),
            startLine: params.start_line ?? 1,
            lineCount: params.line_count ?? 60,
            startColumn: params.start_column ?? 1,
            contains: params.contains ?? "",
          });
          const intro = "文件 " + page.path + "（file_id=" + page.file_id + "，共 " + page.total_lines + " 行）";
          const range = page.matched ? "第 " + page.start_line + "–" + page.end_line + " 行" : "此范围无匹配";
          const continued = page.next
            ? "\n\n未读完；继续使用 task_file_read(" + JSON.stringify({ file_id: page.file_id, ...page.next }) + ")。"
            : "";
          const partial = params.contains && page.partial_line
            ? "\n部分匹配行过长，只显示命中附近；要读完整行请去掉 contains 并用该行 start_line。"
            : "";
          const { content, ...details } = page;
          return ok(intro + "；" + range + "。\n\n" + content + continued + partial, {
            ...details,
            paged: true,
            truncated: Boolean(page.next || page.partial_line),
          });
        } catch (err) {
          fail(err?.message || String(err));
        }
      },
    },
  ];

  if (allowWrite) {
    tools.push(
      {
        name: "task_file_save",
        label: "保存任务文件",
        description: "把内容保存到任务文件空间（输入附件与交付物都在这里）。文本用 content；pdf、docx、pptx、xlsx 等二进制成品先用其他工具生成到工作区，再用 source_path 复制进来。保存后返回 file_id 与文件名；放进回复让用户可预览、下载和验收。deliver=true 表示这份文件是明确标注的最终交付（收录为项目产物并记版本）；草稿、中间稿不要标注。",
        parameters: obj(
          {
            name: str("文件名或相对路径，例如 report.md 或 reports/2026-11.md"),
            content: str("文件全文（文本文件必填；使用 source_path 时可省略）"),
            source_path: str("可选：从工作区复制一个已有文件（如 report.pdf / slides.pptx），相对工作区路径或工作区内的绝对路径；填写后可省略 content"),
            description: str("一句话描述这个文件是什么"),
            tags: { type: "array", items: { type: "string" }, description: "标签" },
            deliver: bool("明确标注为最终交付的项目产物（true 时收录版本；默认不收录）"),
          },
          ["name"],
        ),
        execute: async (_id, params) => {
          try {
            const turnCtx = typeof getTurnContext === "function" ? (getTurnContext() || {}) : {};
            const eventKey = params.deliver === true
              ? buildDeliveryEventKey({
                  sessionId: fileSpace.sessionId,
                  turnId: turnCtx.turnId || null,
                  stepIndex: turnCtx.stepIndex ?? 0,
                  toolCallId: _id,
                  fileKey: params.name,
                })
              : null;

            // BUG-07：重放/重复的交付调用必须在写盘前先判幂等，绝不能先覆写活文件再判重。
            if (params.deliver === true && eventKey && artifactManager?.store?.hasArtifactEvent?.(eventKey)) {
              const existingId = fileSpace.fileIdForPath?.(params.name);
              const existingRec = existingId ? fileSpace.get?.(existingId) : null;
              const session = artifactManager.store.getHarnessSession?.(fileSpace.sessionId) || null;
              const existingArt = existingId && typeof artifactManager.store.getArtifactBySessionFileProject === "function"
                ? artifactManager.store.getArtifactBySessionFileProject(fileSpace.sessionId, existingId, session?.project_id || null)
                : (existingId ? artifactManager.store.getArtifactBySessionFile?.(fileSpace.sessionId, existingId) : null);
              return ok(
                "该交付事件已收录过，未新增版本。",
                { ...(existingRec || { path: params.name }), artifact: existingArt || null, duplicate: true },
              );
            }

            const rec = await fileSpace.save({
              name: params.name,
              content: params.content,
              sourcePath: params.source_path,
              sourceRoot: workspaceRoot,
              description: params.description || "",
              tags: params.tags || [],
              actor,
            });
            let deliverNote = "";
            let delivered = null;
            if (params.deliver === true && artifactManager) {
              const outcome = await deliverArtifact({
                artifacts: artifactManager,
                fileSpace,
                rec,
                actor,
                eventKey,
                turnId: turnCtx.turnId || null,
                messageSeq: turnCtx.messageSeq ?? null,
                note: "task_file_save 标注交付",
              });
              deliverNote = " " + outcome.text;
              delivered = outcome.delivered;
              if (outcome.created && delivered) {
                const deliveryRecord = {
                  artifact_id: delivered.artifact_id,
                  version: outcome.version?.version ?? delivered.current_version,
                  file_id: rec.file_id,
                  title: delivered.title,
                  turn_id: turnCtx.turnId || null,
                };
                try { onArtifactDelivered?.(deliveryRecord); } catch { /* best-effort */ }
                try { turnCtx.onDelivered?.(deliveryRecord); } catch { /* best-effort */ }
                await fileSpace.events?.publish?.({
                  topic: "harness.artifacts.updated",
                  sender: actor,
                  payload: {
                    artifact_id: delivered.artifact_id,
                    project_id: delivered.project_id || null,
                    session_id: fileSpace.sessionId,
                    current_version: delivered.current_version,
                  },
                });
              }
            }
            return ok(
              `已保存：file_id=${rec.file_id}，文件名 ${path.posix.basename(rec.path)}。请在回复中给出 file_id 与文件名。${deliverNote}`,
              { ...rec, artifact: delivered },
            );
          } catch (err) {
            fail(err?.message || String(err));
          }
        },
      },
      {
        name: "task_file_move",
        label: "移动/重命名任务文件",
        description: "移动或重命名任务文件，file_id 保持不变。",
        parameters: obj(
          {
            file_id: str("要移动的文件的 file_id"),
            path: str("新的相对路径/文件名"),
            description: str("新的描述（可选）"),
          },
          ["file_id", "path"],
        ),
        execute: async (_id, params) => {
          try {
            const rec = await fileSpace.move({
              fileId: String(params.file_id),
              path: String(params.path),
              description: params.description,
              actor,
            });
            return ok(`已移动：file_id=${rec.file_id}，新位置 ${rec.path}（file_id 不变）。`, rec);
          } catch (err) {
            fail(err?.message || String(err));
          }
        },
      },
    );
  }
  return tools;
}

/* ----------------------------------------------------------------- skills */

export function skillTools({ skills, telemetry, sessionId = null, runnerKey = "main" } = {}) {
  if (!skills) return [];
  const listFn =
    typeof skills.list === "function"
      ? skills.list.bind(skills)
      : typeof skills === "object" && Array.isArray(skills.skills)
        ? () => skills.skills
        : null;
  const getFn = typeof skills.get === "function" ? skills.get.bind(skills) : null;
  if (!listFn) return [];

  const track = (skill, event, extra = {}) => {
    try {
      telemetry?.record?.({ skill, event, roomId: sessionId, botId: runnerKey, ...extra });
    } catch {
      /* telemetry is best-effort */
    }
  };

  return [
    {
      name: "skill_list",
      readOnly: true,
      label: "列出技能",
      description: "列出当前可用的技能（skill）及其用途说明。",
      parameters: obj({}),
      execute: async () => {
        const list = listFn() || [];
        for (const skill of list) track(skill?.name, "list");
        const text = list.length
          ? list.map((s) => `- ${s.name}：${s.description || ""}`).join("\n")
          : "（暂无技能）";
        return ok(text, { skills: list.map((s) => ({ name: s.name, description: s.description })) });
      },
    },
    {
      name: "skill_invoke",
      readOnly: true, // Loads instructions only. Subsequent tool calls are gated separately.
      label: "加载技能指令",
      description: "按名字加载一个技能的完整指令，然后按它的步骤工作。",
      parameters: obj({ name: str("技能名") }, ["name"]),
      execute: async (_id, params) => {
        const started = Date.now();
        const skill = getFn ? getFn(String(params.name)) : (listFn() || []).find((s) => s.name === params.name);
        if (!skill) {
          track(String(params.name), "error", { ok: false, ms: Date.now() - started, detail: "not found" });
          fail(`技能不存在：${params.name}`);
        }
        track(skill.name, "invoke", { ok: true, ms: Date.now() - started });
        return ok(`技能 ${skill.name} 的指令：\n\n${skill.body || skill.content || skill.instructions || ""}`, {
          name: skill.name,
        });
      },
    },
  ];
}

/* ----------------------------------------------------------------- memory */

/**
 * Audited cross-turn memory tool. The public scope vocabulary is session/global
 * (plus target memory/user); internally the store reuses `room` scope rows keyed
 * by the session id so existing memory data/migrations remain compatible.
 */
export function memoryTools({ memory, sessionId, botId = "main" } = {}) {
  if (!memory) return [];
  const scopeOf = (raw) => {
    const scope = String(raw || "").trim().toLowerCase();
    if (["global"].includes(scope)) return "global";
    if (["session", "room", "bot", "task", "harness"].includes(scope) || !scope) return "room";
    return "room";
  };
  const targetOf = (raw) => {
    const target = String(raw || "").trim().toLowerCase();
    return ["memory", "user"].includes(target) ? target : "memory";
  };
  const tagsOf = (raw) => {
    if (Array.isArray(raw)) return raw.map(String).filter(Boolean);
    return String(raw || "")
      .split(/[,，\s]+/)
      .map((t) => t.trim())
      .filter(Boolean);
  };
  const where = (scope) => (scope === "global" ? { scope: "global" } : { scope: "room", roomId: sessionId, botId });

  return [
    {
      name: "memory",
      label: "持久记忆",
      description:
        "读写跨回合的持久记忆。action: save（新增/合并相近内容）、replace（按 id 改写）、remove（按 id 删除）、search（关键词检索）、list（最近条目）。scope: session（本任务）/ global（所有任务）；target: memory（事实）/ user（用户偏好）。",
      parameters: obj(
        {
          action: str("save | replace | remove | search | list"),
          content: str("要记住的内容（save/replace；用陈述句，一条一个事实）"),
          query: str("检索关键词（search）"),
          id: str("记忆 id（replace/remove）"),
          scope: str("session | global，默认 session"),
          target: str("memory | user，默认 memory"),
          tags: str("标签，逗号分隔"),
          pinned: bool("是否置顶（置顶条目优先注入上下文）"),
        },
        ["action"],
      ),
      execute: async (_id, params) => {
        const action = String(params.action || "").trim().toLowerCase();
        const scope = scopeOf(params.scope);
        const target = targetOf(params.target);

        if (action === "save") {
          const entry = memory.save({
            ...where(scope),
            target,
            content: String(params.content ?? ""),
            tags: tagsOf(params.tags),
            pinned: Boolean(params.pinned),
            source: "agent",
          });
          return ok(`已记住（${entry.scope === "global" ? "global" : "session"}/${entry.target}）：${entry.content}`, { entry });
        }
        if (action === "replace") {
          const entry = memory.replace(String(params.id || ""), {
            content: params.content === undefined ? undefined : String(params.content),
            tags: params.tags === undefined ? undefined : tagsOf(params.tags),
            pinned: params.pinned === undefined ? undefined : Boolean(params.pinned),
            source: "agent",
          });
          return ok(`已更新记忆 ${entry.id}`, { entry });
        }
        if (action === "remove") {
          const result = memory.remove(String(params.id || ""), { source: "agent", reason: "agent 主动删除" });
          if (!result?.ok) fail(result?.error || "删除失败");
          return ok(`已删除记忆 ${params.id}`, result);
        }
        if (action === "search") {
          const results = memory.search({
            query: String(params.query ?? ""),
            ...where(scope),
            target,
            limit: 10,
          });
          const text = results.length
            ? results.map((hit) => `- [${hit.entry.id}] ${hit.entry.content}`).join("\n")
            : "（没有匹配的记忆）";
          return ok(text, { results });
        }
        if (action === "list") {
          const entries = memory.list({ ...where(scope), target, limit: 20 });
          const text = entries.length
            ? entries.map((entry) => `- [${entry.id}] ${entry.pinned ? "[置顶] " : ""}${entry.content}`).join("\n")
            : "（暂无记忆）";
          return ok(text, { entries });
        }
        fail(`未知 action：${params.action}（可选 save / replace / remove / search / list）`);
        return null;
      },
    },
  ];
}

export default { taskFileTools, skillTools, memoryTools, askUserTools, goalCriteriaTools };
