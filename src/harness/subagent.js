/**
 * Native `subagent` tool — the only delegation mechanism in AgentFusion.
 *
 * Replaces the old group-chat delegation (rooms / roles / task assignment / subgroups):
 * the main harness calls `subagent`, which spawns isolated child agent sessions and
 * returns their final results as the tool result. Three modes:
 *
 *   - single:   { agent, task }
 *   - parallel: { tasks: [{ agent, task }, ...] }   (max 8 tasks, 4 concurrent)
 *   - chain:    { chain: [{ agent, task }, ...] }   (sequential, `{previous}` interpolation)
 *
 * Children are leaves: they never get the `subagent` tool, so delegation cannot recurse.
 * Failure semantics: a failed child keeps whatever text/diagnostics it produced
 * ("never discard a child's result"); parallel tasks never cancel each other.
 */
import crypto from "node:crypto";
import { agentSummary, renderAgentCatalog } from "./agents.js";

export const SUBAGENT_TOOL_NAME = "subagent";
export const SUBAGENT_LIMITS = Object.freeze({
  maxTasks: 8,
  maxConcurrency: 4,
  perTaskChars: 50 * 1024,
  totalChars: 120 * 1024,
  taskMaxChars: 12000,
  activityLimit: 200,
});

const str = (description) => ({ type: "string", description });

const taskItemSchema = {
  type: "object",
  properties: {
    agent: str("子代理类型名（默认 worker）"),
    task: str("委派给子代理的完整任务说明与验收标准"),
  },
  required: ["task"],
  additionalProperties: false,
};

function newRunId() {
  return `sr_${crypto.randomBytes(4).toString("hex")}`;
}

function capText(text, limit, label = "结果") {
  const raw = String(text ?? "");
  if (raw.length <= limit) return raw;
  const head = raw.slice(0, limit - 400);
  const tail = raw.slice(-300);
  return `${head}\n\n…（${label}过长，已截断 ${raw.length - head.length - tail.length} 字符）…\n\n${tail}`;
}

function emptyUsage() {
  return {
    input: 0,
    output: 0,
    cacheRead: 0,
    cacheWrite: 0,
    totalTokens: 0,
    cost: { input: 0, output: 0, cacheRead: 0, cacheWrite: 0, total: 0 },
  };
}

/** Sum pi-shaped Usage objects returned by child runs. */
export function sumPiUsage(list = []) {
  const total = emptyUsage();
  for (const raw of list) {
    if (!raw || typeof raw !== "object") continue;
    total.input += Number(raw.input) || 0;
    total.output += Number(raw.output) || 0;
    total.cacheRead += Number(raw.cacheRead) || 0;
    total.cacheWrite += Number(raw.cacheWrite) || 0;
    total.totalTokens += Number(raw.totalTokens) || 0;
    const cost = raw.cost && typeof raw.cost === "object" ? raw.cost : {};
    total.cost.input += Number(cost.input) || 0;
    total.cost.output += Number(cost.output) || 0;
    total.cost.cacheRead += Number(cost.cacheRead) || 0;
    total.cost.cacheWrite += Number(cost.cacheWrite) || 0;
    total.cost.total += Number(cost.total) || 0;
  }
  return total;
}

function describeAgentChoice(agent, agents) {
  return agents.some((item) => item.name === agent?.name) ? agent : agents.find((item) => item.name === "worker") || agents[0];
}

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
  return { mode: "single", items: [{ agent: params.agent, task: params.task }] };
}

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

/** Schema shared by the native task tool and the standalone callback API. */
export function subagentToolSpec(agents) {
  const catalog = renderAgentCatalog(agents.map(agentSummary));
  return {
    name: SUBAGENT_TOOL_NAME,
    label: "委派子代理",
    description: [
      "启动在隔离上下文窗口中运行的子代理，并把它完成的最终结果作为工具结果返回。",
      "三种用法（三选一）：",
      "1) 单个：{ agent, task }；",
      "2) 并行：{ tasks: [{ agent, task }, ...] }，最多 8 个任务、最多 4 个并发，适合彼此独立的检索/审阅/实现；",
      "3) 顺序链：{ chain: [{ agent, task }, ...] }，后一步任务里可用 {previous} 引用前一步结果。",
      "子代理看不到当前对话：在 task 里写清目标、范围、已知路径与验收标准。子代理不能再委派子代理。",
      "简单的、一两步能完成的事直接自己做，不要委派。",
      catalog,
    ].join("\n"),
    parameters: {
      type: "object",
      properties: {
        agent: str("子代理类型名（单任务模式；默认 worker）"),
        task: str("委派给子代理的完整任务说明（单任务模式）"),
        tasks: { type: "array", items: taskItemSchema, description: "并行模式：同时启动多个子代理" },
        chain: { type: "array", items: taskItemSchema, description: "链式模式：按顺序执行，用 {previous} 引用上一步结果" },
      },
      additionalProperties: false,
    },
  };
}

/**
 * Create the standalone callback tool for delegation.
 *
 * @param {{
 *   agents: object[],                    // resolved agent profiles available to this harness
 *   spawnChild: (job: {runId:string, agent:string, task:string, index:number}, hooks: {signal?:AbortSignal, onEvent?:Function}) => Promise<object>,
 *   onLifecycle?: (kind: "started"|"finished", payload: object) => void,
 *   limits?: Partial<typeof SUBAGENT_LIMITS>,
 * }} options
 */
export function createSubagentTool({ agents = [], spawnChild, onLifecycle = null, limits = {} } = {}) {
  const caps = { ...SUBAGENT_LIMITS, ...limits };
  const allowed = agents.filter((a) => a && a.name);

  const notify = (kind, payload) => {
    try {
      onLifecycle?.(kind, payload);
    } catch {
      /* lifecycle listeners must not break execution */
    }
  };

  async function runOne(job, { signal, toolCallId, mode, index, total, onUpdate }) {
    const runId = job.runId || newRunId();
    const entry = {
      run_id: runId,
      tool_call_id: toolCallId || null,
      agent: job.agent,
      task: job.task,
      index,
      status: "running",
      result: "",
      error: null,
      usage: null,
      usage_raw: null,
      ms: 0,
      model: null,
    };
    const startedAt = Date.now();
    notify("started", { run_id: runId, tool_call_id: toolCallId || null, agent: job.agent, task: job.task, mode, index });
    try {
      const activity = [];
      const outcome = await spawnChild(
        { runId, agent: job.agent, task: job.task, index, toolCallId: toolCallId || null, mode },
        {
          signal,
          onEvent: (evt) => {
            if (!evt) return;
            // Streaming deltas are forwarded live for the UI but never fill the persisted activity log.
            if (evt.type !== "text_delta" && evt.type !== "thinking_delta") {
              if (activity.length < caps.activityLimit) {
                activity.push(evt);
              } else if (activity.length === caps.activityLimit) {
                activity.push({ type: "truncated", note: `仅保留前 ${caps.activityLimit} 条活动` });
              }
            }
            notify("activity", { run_id: runId, tool_call_id: toolCallId || null, agent: job.agent, event: evt });
            try {
              onUpdate?.({
                content: [{ type: "text", text: `子代理 ${job.agent} 运行中…` }],
                details: { mode, pending: runId },
              });
            } catch {
              /* ignore tool update listener errors */
            }
          },
        },
      );
      entry.result = String(outcome?.text ?? "");
      entry.error = outcome?.error || null;
      entry.usage = outcome?.usage || null;
      entry.usage_raw = outcome?.usageRaw || null;
      entry.model = outcome?.model || null;
      entry.status = outcome?.aborted ? "aborted" : outcome?.error ? "error" : "done";
      entry.ms = Number(outcome?.ms) || Date.now() - startedAt;
      entry.activity = activity;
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
        activity,
      });
      return entry;
    } catch (err) {
      entry.status = signal?.aborted ? "aborted" : "error";
      entry.error = String(err?.message || err);
      entry.ms = Date.now() - startedAt;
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
        activity: [],
      });
      return entry;
    }
  }

  async function runParallel(jobs, { signal, toolCallId, onUpdate }) {
    const results = new Array(jobs.length);
    let next = 0;
    let finished = 0;
    const worker = async () => {
      for (;;) {
        if (signal?.aborted) return;
        const index = next++;
        if (index >= jobs.length) return;
        results[index] = await runOne(jobs[index], {
          signal, toolCallId, mode: "parallel", index, total: jobs.length, onUpdate,
        });
        finished += 1;
        try {
          onUpdate?.({
            content: [{ type: "text", text: `子代理进度：${finished}/${jobs.length} 已完成` }],
            details: { mode: "parallel", finished, total: jobs.length },
          });
        } catch {
          /* ignore */
        }
      }
    };
    const concurrency = Math.max(1, Math.min(caps.maxConcurrency, jobs.length));
    await Promise.all(Array.from({ length: concurrency }, () => worker()));
    // Tasks never started because the parent aborted still get explicit aborted entries.
    for (let i = 0; i < jobs.length; i += 1) {
      if (results[i]) continue;
      results[i] = {
        run_id: jobs[i].runId,
        tool_call_id: toolCallId || null,
        agent: jobs[i].agent,
        task: jobs[i].task,
        index: i,
        status: "aborted",
        result: "",
        error: "父回合已中止，子任务未启动",
        usage: null,
        usage_raw: null,
        ms: 0,
        model: null,
      };
      notify("finished", {
        run_id: jobs[i].runId,
        tool_call_id: toolCallId || null,
        agent: jobs[i].agent,
        task: jobs[i].task,
        status: "aborted",
        result: "",
        error: "父回合已中止，子任务未启动",
        usage: null,
        model: null,
        ms: 0,
        activity: [],
      });
    }
    return results;
  }

  async function runChain(jobs, { signal, toolCallId, onUpdate }) {
    const results = [];
    let previous = "";
    for (let index = 0; index < jobs.length; index += 1) {
      if (signal?.aborted) break;
      const job = jobs[index];
      const task = job.task.includes("{previous}")
        ? job.task.replaceAll("{previous}", previous)
        : index === 0
          ? job.task
          : `${job.task}\n\n## 上一步结果（供参考）\n${previous}`;
      const entry = await runOne({ ...job, task }, {
        signal, toolCallId, mode: "chain", index, total: jobs.length, onUpdate,
      });
      results.push(entry);
      if (entry.status !== "done") {
        entry.failed_step = index + 1;
        break;
      }
      previous = entry.result;
    }
    for (let index = results.length; index < jobs.length; index += 1) {
      results.push({
        run_id: jobs[index].runId,
        tool_call_id: toolCallId || null,
        agent: jobs[index].agent,
        task: jobs[index].task,
        index,
        status: "skipped",
        result: "",
        error: `前一步子任务未成功，未执行`,
        usage: null,
        usage_raw: null,
        ms: 0,
        model: null,
      });
    }
    return results;
  }

  return {
    ...subagentToolSpec(agents),
    async execute(toolCallId, params, signal, onUpdate) {
      if (!allowed.length) throw new Error("当前没有可用的子代理类型。");
      const invocation = parseInvocation(params || {});
      const jobs = invocation.items.map((raw, index) => ({
        ...validateJob(raw, allowed, invocation.items.length > 1 ? `${invocation.mode}[${index}]` : "task"),
        runId: newRunId(),
        index,
      }));
      const ctx = { signal, toolCallId: toolCallId || null, onUpdate };
      let results;
      if (invocation.mode === "single") {
        results = [await runOne(jobs[0], { ...ctx, mode: "single", index: 0, total: 1 })];
      } else if (invocation.mode === "parallel") {
        results = await runParallel(jobs, ctx);
      } else {
        results = await runChain(jobs, ctx);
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
      const usage = sumPiUsage(results.map((entry) => entry.usage_raw));
      return {
        content: [{ type: "text", text }],
        details,
        ...(singleFailure || failed ? { isError: true } : {}),
        ...(usage.totalTokens || usage.input || usage.output ? { usage } : {}),
      };
    },
  };
}

export default createSubagentTool;
