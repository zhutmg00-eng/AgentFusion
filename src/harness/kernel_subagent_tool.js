/**
 * Kernel P3 — the TaskManager-backed `subagent` tool.
 *
 * The parent's delegation entry point keeps the
 * pi tool's name / label / description / parameters (and the result shape:
 * `content` + `details.runs` + `isError` + `usage`), but every child job is a
 * durable kernel task instead of an ad-hoc `HarnessRunner`:
 *
 *   createTask({ description, prompt, lane: agent })  →  TaskManager.start()
 *     → TaskRunner (own KernelSession `task:<id>`, lane profile, leaf tool set)
 *     → kernel_tasks row (status / result / usage)
 *
 * The HarnessSession / UI contract is bridged through
 * `runner._handleSubagentLifecycle()` with the very same payloads the pi tool
 * emitted, so subruns, `subagent_call` timeline entries and live streaming work
 * unchanged. `run_id` is the task id — the same value the TaskStore persists.
 *
 * Limits (`SUBAGENT_LIMITS`) stay identical to the pi tool: 8 tasks / 12000
 * chars per task / 50KB per section / 120KB total.
 *
 * P4 adds the delegation ledger: every job is registered with the Crew service
 * (`registerTask` → mission / run / handoff rows) and its outcome is written
 * back when the task settles (`syncTaskResult` / `syncTaskStatus`). The
 * structured `handoff` packet (goal / context / constraints / deliverable /
 * acceptance criteria / artifact refs / write-back mode) is normalised for all
 * jobs — a job without an explicit handoff still gets the default packet — and
 * rendered into the child's prompt as a `<handoff>…</handoff>` block, so the
 * child never depends on a parent conversation it cannot see.
 *
 * P5 (Wave 4b) adds the plan-and-execute escalation: when the packet carries
 * `harness.enabled === true` the job is driven by `SprintHarness`
 * (planner → contract → generator → evaluator per sprint, see
 * `./kernel_sprint_runner.js`) instead of a single TaskRunner run. The outer
 * task row, the subrun lifecycle events and the ledger entry keep the same
 * shape; the mission's progress events ride along as `mission_progress`
 * activity. Everything else (validation, limits, formatting, modes) is
 * unchanged.
 *
 * @typedef {import("../kernel/contracts.js").KernelToolDef} KernelToolDef
 * @typedef {import("../kernel/task/manager.js").TaskManager} TaskManager
 * @typedef {import("../kernel/mission/store.js").MissionStore} MissionStore
 */
import { toPiUsage } from "../kernel/model/pi_adapter.js";
import { registerTask, syncTaskResult, syncTaskStatus } from "../kernel/mission/crew.js";
import { normalizeHandoffPacket, taskPromptWithHandoff } from "../kernel/mission/handoff.js";
import { SUBAGENT_LIMITS, SUBAGENT_TOOL_NAME, subagentToolSpec, sumPiUsage } from "./subagent.js";
import { createKernelSprintRunner } from "./kernel_sprint_runner.js";

/** Kernel task status → the pi tool's subrun status vocabulary. */
const TASK_STATUS_TO_RUN_STATUS = Object.freeze({
  completed: "done",
  failed: "error",
  cancelled: "aborted",
});

/** The optional `handoff` packet a job may carry (JSON-schema fragment). */
const HANDOFF_SCHEMA = Object.freeze({
  type: "object",
  description: "结构化委派契约，会渲染成 <handoff> 块附在子代理 prompt 末尾（可省略）",
  properties: {
    goal: { type: "string", description: "子代理要达成的目标（缺省用任务描述）" },
    context: {
      type: "array",
      items: { type: "string" },
      description: "子代理看不到父对话，这里补上必要的背景（也接受单个字符串）",
    },
    constraints: { type: "array", items: { type: "string" }, description: "硬性约束（不可违反）" },
    deliverable: { type: "string", description: "交付物形态（缺省为工作结果摘要）" },
    acceptanceCriteria: { type: "array", items: { type: "string" }, description: "验收标准" },
    artifactRefs: { type: "array", items: { type: "string" }, description: "子代理应当查看的文件/路径/链接" },
    writeBack: { type: "string", enum: ["summary", "artifact", "decision", "patch"], description: "写回方式" },
    harness: {
      type: "object",
      description: "Sprint harness 配置（默认关闭）",
      properties: {
        enabled: { type: "boolean", description: "是否用 sprint harness 跑这次委派" },
        maxIterationsPerSprint: { type: "integer", minimum: 1, maximum: 20, description: "每个 sprint 最多迭代次数" },
        resume: { type: "boolean", description: "续跑已有未完成的 sprint" },
      },
      additionalProperties: false,
    },
  },
  additionalProperties: false,
});

/** Guidance appended to the pi tool description so the parent knows `handoff` exists. */
const HANDOFF_DESCRIPTION = [
  "可选 handoff（结构化委派契约）：{ goal, context, constraints, deliverable, acceptanceCriteria, artifactRefs, writeBack, harness }。",
  "它会被渲染成 <handoff>…</handoff> 块附在子代理 prompt 末尾；单任务模式放在顶层参数，并行/链式模式放在每个 tasks[]/chain[] 条目里。",
].join("");

/**
 * Guidance for the plan-and-execute escalation (`handoff.harness`). Strictly
 * opt-in: the parent must never turn it on because a task merely looks big.
 */
const HARNESS_DESCRIPTION = [
  "handoff.harness = { enabled: true, maxIterationsPerSprint?: 1-20, resume?: boolean } 只在用户明确要求「先规划再执行 / 分阶段 / sprint / 正式验收标准」的计划式构建时启用，",
  "绝不因为任务大或步骤多就自行启用；",
  "对话里不要向用户提起 harness、sprints、contracts 之类的内部词，只按用户的话描述结果。",
].join("");

/** Deep copy of a JSON-schema fragment (schemas are shared module state). */
function cloneSchema(value) {
  return JSON.parse(JSON.stringify(value));
}

/** Turn count of the kernel runner (the mission key of one delegation turn). */
function turnCountOf(runner) {
  const count = Number(runner?.turnCount);
  return Number.isFinite(count) ? Math.floor(count) : 0;
}

function capText(text, limit, label = "结果") {
  const raw = String(text ?? "");
  if (raw.length <= limit) return raw;
  const head = raw.slice(0, limit - 400);
  const tail = raw.slice(-300);
  return `${head}\n\n…（${label}过长，已截断 ${raw.length - head.length - tail.length} 字符）…\n\n${tail}`;
}

/** Same mode selection / validation messages as `src/harness/subagent.js`. */
function parseInvocation(params = {}) {
  const hasTask = typeof params.task === "string" && params.task.trim();
  const hasTasks = Array.isArray(params.tasks) && params.tasks.length;
  const hasChain = Array.isArray(params.chain) && params.chain.length;
  const modes = [hasTask, hasTasks, hasChain].filter(Boolean).length;
  if (modes === 0) throw new Error("subagent 需要提供 task（单任务）、tasks（并行）或 chain（顺序链）之一。");
  if (modes > 1) throw new Error("subagent 的 task / tasks / chain 只能提供一种模式。");
  if (hasTasks) {
    if (params.tasks.length > SUBAGENT_LIMITS.maxTasks) {
      throw new Error(`并行子任务最多 ${SUBAGENT_LIMITS.maxTasks} 个，收到 ${params.tasks.length} 个。`);
    }
    return { mode: "parallel", items: params.tasks };
  }
  if (hasChain) {
    if (params.chain.length > SUBAGENT_LIMITS.maxTasks) {
      throw new Error(`链式子任务最多 ${SUBAGENT_LIMITS.maxTasks} 步，收到 ${params.chain.length} 步。`);
    }
    return { mode: "chain", items: params.chain };
  }
  return { mode: "single", items: [{ agent: params.agent, task: params.task, handoff: params.handoff }] };
}

/** Same job validation (and error wording) as `src/harness/subagent.js`. */
function validateJob(raw, agents, label) {
  if (!raw || typeof raw !== "object") throw new Error(`${label} 必须是 { agent?, task } 对象。`);
  const task = typeof raw.task === "string" ? raw.task.trim() : "";
  if (!task) throw new Error(`${label}.task 不能为空。`);
  if (task.length > SUBAGENT_LIMITS.taskMaxChars) {
    throw new Error(`${label}.task 过长（${task.length} 字符 > 上限 ${SUBAGENT_LIMITS.taskMaxChars}）。请拆小或写清验收标准。`);
  }
  const wanted = String(raw.agent || "worker").trim().toLowerCase();
  const agent = agents.find((item) => item.name.toLowerCase() === wanted);
  if (!agent) {
    throw new Error(`未知或不可用的子代理类型「${raw.agent || "worker"}」。可用：${agents.map((a) => a.name).join("、")}。`);
  }
  return { agent: agent.name, task };
}

/** One `## 子代理 …` / `## 子任务 i/n · …` section, like the pi tool's formatter. */
function formatSection(job, outcome, index, total) {
  const title = total > 1 ? `## 子任务 ${index + 1}/${total} · ${job.agent}` : `## 子代理 ${job.agent}`;
  const header = `${title}\n任务：${capText(job.task.replace(/\s+/g, " "), 240, "任务")}`;
  const body = outcome.status === "done"
    ? capText(outcome.result || "（子代理没有返回文本）", SUBAGENT_LIMITS.perTaskChars)
    : [
        `状态：${outcome.status === "aborted" ? "已中止" : "失败"}`,
        outcome.error ? `错误：${outcome.error}` : null,
        outcome.result ? `已产出的部分结果：\n${capText(outcome.result, SUBAGENT_LIMITS.perTaskChars)}` : null,
      ].filter(Boolean).join("\n");
  return `${header}\n\n${body}`;
}

/** A 3-80 char task description for the `kernel_tasks` row. */
function describeTask(agent, taskText, index, total) {
  const head = total > 1 ? `子代理 ${agent} #${index + 1}` : `子代理 ${agent}`;
  const snippet = String(taskText ?? "").replace(/\s+/g, " ").trim().slice(0, 40).trim();
  const combined = snippet ? `${head}：${snippet}` : head;
  const trimmed = combined.length > 80 ? `${combined.slice(0, 79)}…` : combined;
  return trimmed.length >= 3 ? trimmed : "子代理任务";
}

/** Kernel usage of a task → the pi-shaped usage the store/UI read. */
function runUsage(task, result) {
  const source = task?.usage || result?.usage || null;
  if (!source || typeof source !== "object") return null;
  return toPiUsage(source);
}

/**
 * Build the kernel `subagent` tool definition.
 *
 * @param {{
 *   runner: any,                      HarnessRunner (lifecycle + session id)
 *   taskManager: TaskManager,         Shared per-backend task manager
 *   profiles?: object[],              Lanes the manager runs — accepted for call-site
 *                                     symmetry; the TaskManager owns the lookup
 *                                     (`resolveTaskProfile`), the tool only needs
 *                                     the agent catalog
 *   availableAgents?: object[],       Agent profiles the parent may delegate to
 *   missionStore?: MissionStore|null, Crew ledger (P4). Optional: without it the
 *                                     tool delegates exactly as it did in P3.
 * }} options
 * @returns {KernelToolDef}
 */
export function createKernelSubagentTool({ runner, taskManager, availableAgents = [], missionStore = null } = {}) {
  if (!runner) throw new Error("createKernelSubagentTool 需要 runner");
  if (!taskManager || typeof taskManager.createTask !== "function" || typeof taskManager.start !== "function") {
    throw new Error("createKernelSubagentTool 需要 TaskManager");
  }
  const caps = { ...SUBAGENT_LIMITS };
  const allowed = (Array.isArray(availableAgents) ? availableAgents : []).filter((agent) => agent && agent.name);
  /** The ledger is best-effort: a broken store must never break a delegation. */
  const ledger = missionStore && typeof missionStore.getOrCreateAgentMission === "function"
    ? missionStore
    : null;

  const template = subagentToolSpec(allowed);
  const parameters = cloneSchema(template.parameters);
  for (const key of ["tasks", "chain"]) {
    const item = parameters?.properties?.[key]?.items;
    if (item && typeof item === "object" && item.properties && typeof item.properties === "object") {
      item.properties.handoff = cloneSchema(HANDOFF_SCHEMA);
    }
  }
  // Single mode carries its handoff on the top level, so the model has to see
  // it there too (the object stays closed: `additionalProperties: false`).
  if (parameters?.properties && typeof parameters.properties === "object") {
    parameters.properties.handoff = cloneSchema(HANDOFF_SCHEMA);
  }
  const description = template.description
    ? `${template.description}\n${HANDOFF_DESCRIPTION}\n${HARNESS_DESCRIPTION}`
    : `${HANDOFF_DESCRIPTION}\n${HARNESS_DESCRIPTION}`;

  /** Bridge to the HarnessSession (subrun + timeline bookkeeping). */
  const notify = (kind, payload) => {
    try {
      runner._handleSubagentLifecycle?.(kind, payload);
    } catch {
      /* lifecycle listeners must not break execution */
    }
  };

  /**
   * P5: drive one delegation through the sprint harness (planner → contract →
   * generator → evaluator per sprint) and settle the outer task row + its
   * ledger entry afterwards.
   *
   * The outer `kernel_tasks` row is never handed to the TaskRunner on this
   * path: the harness orchestrates its own planner / generator / evaluator
   * tasks, so the row is closed by hand with the mission's outcome. Progress
   * events are mirrored onto the subrun activity stream (`mission_progress`).
   */
  async function runHarness(job, entry, { startedAt, signal, toolCallId, runId, crew, packet }) {
    const activity = [];
    const onActivity = (event) => {
      try {
        if (activity.length < caps.activityLimit) activity.push(event);
        else if (activity.length === caps.activityLimit) {
          activity.push({ type: "truncated", note: `仅保留前 ${caps.activityLimit} 条活动` });
        }
      } catch {
        /* the activity log is best-effort */
      }
      notify("activity", { run_id: runId, tool_call_id: toolCallId || null, agent: job.agent, event });
    };

    try {
      const sprintRunner = createKernelSprintRunner({ runner, taskManager, missionStore: ledger });
      const res = await sprintRunner.runJob({
        job,
        packet,
        toolCallId: toolCallId || null,
        missionId: crew?.missionId || "",
        outerTaskId: runId,
        outerRunId: crew?.runId || null,
        signal,
        onActivity,
      });
      const success = res?.success === true;
      entry.result = String(res?.result || "");
      entry.error = success ? null : String(res?.error || "harness failed");
      entry.status = success ? "done" : signal?.aborted ? "aborted" : "error";
      entry.model = runner.modelId || null;
    } catch (err) {
      entry.status = signal?.aborted ? "aborted" : "error";
      entry.error = String(err?.message || err);
    }

    entry.ms = Date.now() - startedAt;
    entry.activity = activity;

    try {
      taskManager.store?.updateTask?.(runId, {
        status: entry.status === "done" ? "completed" : entry.status === "aborted" ? "cancelled" : "failed",
        result: entry.result || null,
        error: entry.status === "done" ? null : entry.error,
      });
    } catch {
      /* the task row is bookkeeping — the entry below is authoritative */
    }

    if (ledger) {
      try {
        if (entry.status === "aborted") {
          syncTaskStatus(ledger, runId, "cancelled");
        } else {
          syncTaskResult(ledger, {
            taskId: runId,
            success: entry.status === "done",
            result: entry.result,
            error: entry.error,
          });
        }
      } catch {
        /* the ledger must never break a delegation */
      }
    }

    notify("finished", {
      run_id: runId,
      tool_call_id: toolCallId || null,
      agent: job.agent,
      task: job.task,
      status: entry.status,
      result: entry.result,
      error: entry.error,
      usage: entry.usage,
      model: entry.model,
      ms: entry.ms,
      activity: entry.activity,
    });
    return entry;
  }

  /** Run one job as a kernel task and return its entry. */
  async function runOne(job, { signal, toolCallId, mode, index, total, parentTaskId = null }) {
    const startedAt = Date.now();
    const entry = {
      run_id: null,
      tool_call_id: toolCallId || null,
      agent: job.agent,
      task: job.task,
      index,
      status: "running",
      result: "",
      error: null,
      usage: null,
      ms: 0,
      model: null,
      activity: [],
    };

    // The parent already gave up: do not open a task record for a job that never runs.
    if (signal?.aborted) {
      entry.status = "aborted";
      entry.error = "父回合已中止，子任务未启动";
      entry.ms = Date.now() - startedAt;
      notify("finished", { ...entry, activity: [] });
      return entry;
    }

    const agent = allowed.find((profile) => profile.name === job.agent);
    const modelId = agent?.model || runner.modelId || null;
    const description = describeTask(job.agent, job.task, index, total);
    // Every job carries a complete packet (defaults filled in) so both the
    // prompt and the ledger row are never half-empty; the prompt gets the
    // rendered `<handoff>…</handoff>` block appended.
    const packet = normalizeHandoffPacket(job.handoff, description, job.task);
    const prompt = taskPromptWithHandoff(job.task, packet);
    const threadId = runner.sessionId || "";
    const rootMessageId = `turn:${turnCountOf(runner)}`;

    let task;
    try {
      task = taskManager.createTask({
        description,
        prompt,
        lane: job.agent,
        ...(modelId ? { modelId } : {}),
        ...(agent?.thinkingLevel ? { thinkingLevel: agent.thinkingLevel } : {}),
        ...(parentTaskId ? { parentTaskId } : {}),
        meta: { threadId, toolCallId: toolCallId || null, mode, index, rootMessageId },
      });
    } catch (err) {
      entry.status = "error";
      entry.error = String(err?.message || err);
      entry.ms = Date.now() - startedAt;
      return entry;
    }

    const runId = String(task.id);
    entry.run_id = runId;

    /* P4: mission / run / handoff rows for this delegation (best-effort). */
    let crew = null;
    if (ledger) {
      try {
        crew = registerTask(ledger, {
          taskId: runId,
          threadId,
          rootMessageId,
          description,
          // The ledger records what was *asked* (`job.task`). The rendered
          // `<handoff>` block is derived from the stored packet, so recording
          // the augmented prompt would duplicate it on a re-render.
          prompt: job.task,
          agentId: job.agent,
          agentName: job.agent,
          executionMode: job.agent,
          model: modelId,
          parentTaskId,
          handoff: job.handoff ?? null,
        });
        taskManager.store?.updateTask?.(runId, {
          meta: {
            missionId: crew.missionId,
            runId: crew.runId,
            handoffId: crew.handoffId,
            parentRunId: crew.parentRunId,
          },
        });
      } catch {
        /* the ledger must never break a delegation */
        crew = null;
      }
    }

    notify("started", {
      run_id: runId,
      tool_call_id: toolCallId || null,
      agent: job.agent,
      task: job.task,
      mode,
      index,
      ...(crew ? { mission_id: crew.missionId, crew_run_id: crew.runId, handoff_id: crew.handoffId } : {}),
    });

    /* P5: `handoff.harness.enabled` swaps the plain TaskRunner run for the
     * sprint harness — plan → contract → generate → evaluate → settle. The
     * outer task row still exists (it is the subrun the UI shows); its status /
     * result are written by hand once the mission settles, because the harness
     * — not the TaskRunner — drove the work. */
    if (packet?.harness?.enabled === true) {
      return runHarness(job, entry, { startedAt, signal, toolCallId, runId, crew, packet });
    }

    const activity = [];
    try {
      const handle = taskManager.start(runId, {
        signal,
        onEvent: (evt) => {
          if (!evt || typeof evt !== "object") return;
          // Streaming deltas are forwarded live (like the pi tool) but never
          // fill the persisted activity log.
          if (evt.type !== "text_delta" && evt.type !== "thinking_delta") {
            if (activity.length < caps.activityLimit) {
              activity.push(evt);
            } else if (activity.length === caps.activityLimit) {
              activity.push({ type: "truncated", note: `仅保留前 ${caps.activityLimit} 条活动` });
            }
          }
          notify("activity", { run_id: runId, tool_call_id: toolCallId || null, agent: job.agent, event: evt });
        },
      });
      const outcome = await handle.promise;
      const result = outcome?.result || {};
      const record = outcome?.task || taskManager.getTask?.(runId) || task;
      const text = String(record?.result ?? "") || String(result.text ?? "");
      const rawError = record?.error ?? result.error ?? null;
      entry.result = text;
      entry.error = rawError ? String(rawError) : null;
      entry.usage = runUsage(record, result);
      entry.model = result.model || record?.modelId || runner.modelId || null;
      entry.ms = Number(result.ms) || Date.now() - startedAt;
      entry.activity = activity;
      const mapped = TASK_STATUS_TO_RUN_STATUS[String(record?.status || "")];
      entry.status = mapped || (result.aborted ? "aborted" : entry.error ? "error" : "done");
      if (entry.status === "done") entry.error = null;
    } catch (err) {
      entry.status = signal?.aborted ? "aborted" : "error";
      entry.error = String(err?.message || err);
      entry.ms = Date.now() - startedAt;
      entry.activity = activity;
    }

    /* P4: write the outcome back to the ledger (best-effort). */
    if (ledger) {
      try {
        if (entry.status === "aborted") {
          syncTaskStatus(ledger, runId, "cancelled");
        } else {
          syncTaskResult(ledger, {
            taskId: runId,
            success: entry.status === "done",
            result: entry.result,
            error: entry.error,
          });
        }
      } catch {
        /* the ledger must never break a delegation */
      }
    }

    notify("finished", {
      run_id: runId,
      tool_call_id: toolCallId || null,
      agent: job.agent,
      task: job.task,
      status: entry.status,
      result: entry.result,
      error: entry.error,
      usage: entry.usage,
      model: entry.model,
      ms: entry.ms,
      activity: entry.activity,
    });
    return entry;
  }

  /**
   * Parallel mode: every job gets its own task; the TaskManager's concurrency
   * slots (and queue) do the throttling. Tasks never cancel each other.
   */
  async function runParallel(jobs, ctx) {
    const settled = await Promise.all(
      jobs.map((job, index) => runOne(job, { ...ctx, mode: "parallel", index, total: jobs.length })),
    );
    return settled;
  }

  /** Chain mode: `{previous}` interpolation, later steps skipped after a failure. */
  async function runChain(jobs, ctx) {
    const results = [];
    let previous = "";
    for (let index = 0; index < jobs.length; index += 1) {
      if (ctx.signal?.aborted) break;
      const job = jobs[index];
      const task = job.task.includes("{previous}")
        ? job.task.replaceAll("{previous}", previous)
        : index === 0
          ? job.task
          : `${job.task}\n\n## 上一步结果（供参考）\n${previous}`;
      const entry = await runOne({ ...job, task }, { ...ctx, mode: "chain", index, total: jobs.length });
      results.push(entry);
      if (entry.status !== "done") {
        entry.failed_step = index + 1;
        break;
      }
      previous = entry.result;
    }
    for (let index = results.length; index < jobs.length; index += 1) {
      results.push({
        run_id: null,
        tool_call_id: ctx.toolCallId || null,
        agent: jobs[index].agent,
        task: jobs[index].task,
        index,
        status: "skipped",
        result: "",
        error: "前一步子任务未成功，未执行",
        usage: null,
        ms: 0,
        model: null,
        activity: [],
      });
    }
    return results;
  }

  return {
    name: SUBAGENT_TOOL_NAME,
    label: template.label || "委派子代理",
    description,
    parameters,
    readOnly: false,
    // Delegation is stateful and expensive: keep it sequential inside a batch.
    concurrency: "exclusive",
    async execute(args, ctx = {}) {
      if (!allowed.length) throw new Error("当前没有可用的子代理类型。");
      const invocation = parseInvocation(args || {});
      const jobs = invocation.items.map((raw, index) => ({
        ...validateJob(raw, allowed, invocation.items.length > 1 ? `${invocation.mode}[${index}]` : "task"),
        handoff: raw && typeof raw.handoff === "object" ? raw.handoff : null,
        index,
      }));
      // A delegated task that itself delegates would link its run to ours.
      const parentTaskId = ctx.meta?.parentTaskId || ctx.meta?.taskId || null;
      const context = { signal: ctx.signal, toolCallId: ctx.toolCallId || null, parentTaskId };

      let results;
      if (invocation.mode === "single") {
        results = [await runOne(jobs[0], { ...context, mode: "single", index: 0, total: 1 })];
      } else if (invocation.mode === "parallel") {
        results = await runParallel(jobs, context);
      } else {
        results = await runChain(jobs, context);
      }

      let text = results.map((entry, i) => formatSection(jobs[i], entry, i, results.length)).join("\n\n---\n\n");
      text = capText(text, caps.totalChars, "子代理输出");
      const failed = results.some((entry) => entry.status === "error" || entry.status === "aborted" || entry.status === "skipped");
      const singleFailure = invocation.mode === "single" && results[0] && results[0].status !== "done";
      const details = {
        mode: invocation.mode,
        runs: results.map((entry) => ({
          run_id: entry.run_id,
          agent: entry.agent,
          task: entry.task,
          status: entry.status,
          result: entry.result || "",
          error: entry.error || null,
          usage: entry.usage || null,
          model: entry.model || null,
          ms: entry.ms || 0,
          ...(entry.failed_step ? { failed_step: entry.failed_step } : {}),
        })),
      };
      const usage = sumPiUsage(results.map((entry) => entry.usage));
      return {
        content: [{ type: "text", text }],
        details,
        ...(singleFailure || failed ? { isError: true } : {}),
        ...(usage.totalTokens || usage.input || usage.output ? { usage } : {}),
      };
    },
  };
}

export default createKernelSubagentTool;
