# Kernel P2 / P3 契约（Wave 0 冻结）

> 日期：2026-12-28 ｜ 适用：P2「上下文与压缩 + 安全护栏」、P3「Task 运行时」
> 共享类型与常量：[`src/kernel/contracts.js`](../src/kernel/contracts.js)（新增：`COMPACTION_DEFAULTS`、`COMPACTION_*`、`TASK_STATUS`、`KERNEL_TASK_DEFAULTS`、`FINAL_REPORT_NUDGE`、`TaskProfile`、`TaskRecord`、`TaskRunResult`、`CompactionOutcome`、`BudgetMeasurement`）
> 前序契约：[`KERNEL_P1_CONTRACT.md`](KERNEL_P1_CONTRACT.md) ｜ 背景：[`KERNEL_REARCHITECTURE.md`](KERNEL_REARCHITECTURE.md)

## 0. 规则

1. **只写自己名下的文件**（见下表）；不动别人的文件、`package.json`、`docs/`。共享契约需要改时在回报里提出。
2. 原生 ESM JS + JSDoc，无第三方依赖，Node ≥ 22.19（`node:sqlite` 的 `DatabaseSync`、`node:test`、`node:assert/strict`）。
3. 测试第一行 `import "./_helpers/env.mjs";`；临时文件放 `TEST_DATA_ROOT`（`testPath(...)`），用 `onCleanup` 关闭；只跑自己的测试文件。
4. 可预期失败返回结构化结果，不拿异常当控制流；编程错误才 throw。中文提示保持一致。
5. 完成回报：改动文件清单、实际运行的测试命令与结果摘要、偏离契约之处（必须显式列出）。

| 负责方 | 独占文件 | 测试文件 |
| --- | --- | --- |
| G 上下文/压缩 | `src/kernel/context/budget.js`、`prompt.js`、`compactor.js`、`index.js`；`src/kernel/turn/runner.js`（仅允许一处小改，见 §P2-A.4）；`src/harness/kernel_backend.js`（接入压缩） | `tests/kernel_context.test.mjs` |
| H 安全护栏 | `src/kernel/guards/index.js`（可拆 `output_clamp.js`、`loop_guard.js`，全部在 `src/kernel/guards/` 下） | `tests/kernel_guards.test.mjs` |
| I Task 运行时 | `src/kernel/task/store.js`、`profiles.js`、`runner.js`、`manager.js`、`index.js` | `tests/kernel_task.test.mjs` |

H 与 I **不修改任何既有文件**：护栏 / Task 模块先以库的形式交付并自测，Wave 3b 由集成 agent 接入 `kernel_backend.js` / `subagent.js`。G 允许改 `runner.js` 与 `kernel_backend.js`（因为上下文压缩必须立刻生效）。

---

## P2-A. 上下文与压缩（Agent G）

### 导出（`src/kernel/context/index.js`）

```js
export { estimateTokens, estimateMessageTokens, estimateRequestTokens, TokenBudget } from "./budget.js";
export { buildSystemPrompt, PromptBuilder } from "./prompt.js";
export { COMPACTION_SYSTEM_PROMPT, createGatewaySummarizer, Compactor } from "./compactor.js";
```

### A1. `budget.js` — Token 估算与预算

- `estimateTokens(text)`（string）→ number：
  - CJK 字符（`/[\u3400-\u9FFF\uF900-\uFAFF\u3000-\u303F\uFF00-\uFFEF]/g`）每字计 1 token；其余字符每 4 个计 1 token（`other * 0.25`）；`Math.ceil`，最小 0。
- `estimateMessageTokens(message)`：
  - 基础开销 +4。
  - `role:"user"`：`content` 为 string → estimateTokens；为数组 → 每个块：text 块 estimateTokens(text)；image 块计 `COMPACTION_DEFAULTS.imageTokenEstimate`（800）。
  - `role:"assistant"`：text 块 estimateTokens；thinking 块按 text 计；tool_call 块 `estimateTokens(name) + estimateTokens(JSON.stringify(args||{})) + 8`。
  - `role:"tool"`：每个 content 块 text 计 estimateTokens，image 计 800；再 +8。
  - 非法/空消息 → 4。
- `estimateRequestTokens({ system = "", messages = [], tools = [] } = {})` = `estimateTokens(system) + Σ estimateMessageTokens(m) + estimateTokens(JSON.stringify(tools)) + 8 * tools.length`（`tools` 为空时计 0）。
- `class TokenBudget`：
  ```js
  new TokenBudget({ contextWindow, maxOutputTokens = 0, reserveTokens = 0, threshold = COMPACTION_DEFAULTS.threshold })
  get availableInputTokens()   // Math.max(0, contextWindow - Math.max(maxOutputTokens, 0) - Math.max(reserveTokens, 0))
  measure({ system = "", messages = [], tools = [], lastUsage = null } = {}) → BudgetMeasurement
  ```
  - `estimatedTokens = estimateRequestTokens(...)`
  - `measuredTokens`：`lastUsage` 存在时取 `lastUsage.totalPromptTokens || (input + (cacheRead||0) + (cacheWrite||0))`（全为 0 时也视作 0）；否则 0。
  - `effectiveTokens = Math.max(estimatedTokens, measuredTokens)`
  - `ratio = contextWindow > 0 ? effectiveTokens / contextWindow : 0`
  - `shouldCompact = ratio >= threshold`（`contextWindow <= 0` 时 false）
  - 返回对象字段见 contracts.js `BudgetMeasurement`。

### A2. `prompt.js` — 系统提示组装（稳定顺序）

- `buildSystemPrompt(parts)`：数组，过滤 `null/undefined/空字符串（trim 后为空）`，用 `"\n\n"` 连接后 `trim()`。
- `class PromptBuilder`：
  - `constructor(parts = [])`；`setParts(parts)`；`add(part)`；`setSection(name, text)`（同名覆盖保持原位置；`text` 为空/null 时等价 remove）；`removeSection(name)`；`render()` → `buildSystemPrompt([...parts, ...sections 按首次加入顺序])`；`clone()` 可选。
  - 用途：`kernel_backend` 用它拼 `[buildSystemPrompt(), buildAppendix()]`；不改变文本内容。

### A3. `compactor.js` — 压缩决策 + 摘要 + 写入压缩条目

- `COMPACTION_SYSTEM_PROMPT`：中文系统提示，要求把对话压缩成可继续工作的摘要：目标与约束、已完成/已确认的决定与文件路径、关键工具结果（命令/测试结论/报错）、未完成事项与下一步；保留用户明确要求原文要点；不编造；只输出摘要正文。
- `createGatewaySummarizer({ gateway, modelId, systemPrompt = COMPACTION_SYSTEM_PROMPT, thinkingLevel = "off", maxSummaryChars = COMPACTION_DEFAULTS.maxSummaryChars, maxTranscriptChars = COMPACTION_DEFAULTS.maxTranscriptChars })`
  → `async ({ messages, reason } = {}) => ({ summary, usage })`
  - 把 `messages` 转成文本 transcript（逐条：role、文本块全文、thinking 忽略、tool_call 列 `name(args 截断200字)`、tool 列 `toolName → 结果文本截断400字`、图片写 `[image]`），整体截断到 `maxTranscriptChars`（保留头尾或直接截尾均可，但必须写明截断提示）。
  - 用 `gateway.stream({ modelId, system: systemPrompt, messages: [{role:"user", content: transcriptUserPrompt, timestamp}], tools: [], thinkingLevel, signal? })` 调用；累积 `text_delta`；`finish.message` 的文本块也可（若没有任何 text_delta，用 finish.message 里的 text）；取 `usage`。空摘要 → 返回 `{ summary: "", usage }`。
  - gateway 报 `error` 事件 → throw `Error(error.message)`。
  - 摘要超过 `maxSummaryChars` 截断并加 `…`。
- `class Compactor`：
  ```js
  new Compactor({ session, summarize, keepRecentMessages = 4, threshold = 0.8, contextWindow,
                  maxOutputTokens = 0, reserveTokens = 0, minStepsBetweenCompactions = 2 })
  ```
  构造校验：`session` 需要 `getBranch()/append()/messagesForModel()`；`summarize` 必须函数；`contextWindow` 正数；`keepRecentMessages >= 1`。
  ```js
  async maybeCompact({ messages = null, system = "", tools = [], lastUsage = null, step = 0, force = false, reason = "auto" } = {}) → CompactionOutcome
  ```
  逻辑顺序（测试按此断言）：
  1. `branch = session.getBranch()`；`msgEntries = branch.filter(e => e.kind === "message")`。
  2. `msgEntries.length <= keepRecentMessages` → `{ compacted:false, reason:"too_short" }`。
  3. 找最后一条 `kind === "compaction"` 的条目下标 `lastC`；`newSince = branch.slice(lastC+1).filter(e => e.kind === "message").length`（没有 lastC 则跳过节流）。若 `!force && lastC >= 0 && newSince < minStepsBetweenCompactions` → `{ compacted:false, reason:"throttled" }`。
  4. 预算：`budget = new TokenBudget({ contextWindow, maxOutputTokens, reserveTokens, threshold })`；`measured = budget.measure({ system, messages: messages ?? session.messagesForModel(), tools, lastUsage })`；若 `!force && !measured.shouldCompact` → `{ compacted:false, reason:"below_threshold", measured }`。
  5. `keep = msgEntries.slice(-keepRecentMessages)`；`keepFromEntryId = keep[0].entryId`（必须存在于 branch 且在当前位置之前）。
  6. 调 `summarize({ messages: messages ?? session.messagesForModel(), reason: force ? "manual" : reason })`：
     - 抛错 → `{ compacted:false, reason:"summary_failed", error: String(err.message||err), measured }`；
     - 结果 `summary` 为空/仅空白 → `{ compacted:false, reason:"empty_summary", measured }`；
     - `usage` 透传（若有）。
  7. `entry = session.append(ENTRY_KINDS.COMPACTION, { summary, keepFromEntryId, reason: force ? "manual" : reason, ...(usage?{usage}:{}) })`。
  8. 返回 `{ compacted:true, reason: force ? "force" : reason, entry, summary, keepFromEntryId, measured, ...(usage?{usage}:{}) }`。
  - 不缓存内部状态（节流/次数全部从 session 分支推导，重启/续跑后行为一致）。
  - 并发保护可选（若同一 Compactor 并发调用，后到者直接 `{compacted:false, reason:"throttled"}`）。

### A4. 接入（只允许以下改动）

1. `src/kernel/turn/runner.js`：在 `await callHook("onBeforeModel", {...})` 之后、构造 model request 之前，**重新读取** `const effectiveMessages = session.messagesForModel();` 并用它替换请求里的 messages（hook 可能刚写入压缩条目）。其余逻辑与事件不变；现有 25 个 turn 测试必须继续通过。
2. `src/harness/kernel_backend.js`：
   - systemPrompt 改用 `buildSystemPrompt([runner.buildSystemPrompt(), runner.buildAppendix()])`（等价现有拼接）。
   - 每次 prompt 构建：`TokenBudget`（`contextWindow = model.contextWindow || 128000`，`maxOutputTokens = model.maxTokens || 0`，`threshold = COMPACTION_DEFAULTS.threshold`）与 `Compactor`（`session: kernelSession`、`summarize: createGatewaySummarizer({ gateway, modelId: model.id })`、`keepRecentMessages`、`threshold`、`contextWindow`、`maxOutputTokens`、`minStepsBetweenCompactions`）。
   - TurnRunner `hooks.onBeforeModel` 里调用 `compactor.maybeCompact({ messages: payload.messages, system: payload.system, tools: payload.tools, lastUsage: this._lastUsage, step: payload.step })`；`compacted === true` 时把 `this._lastUsage` 置 `null`（下一步用估算）。
   - 在事件翻译 `usage_sample` 时记录 `this._lastUsage = evt.usage`。
   - 会话订阅（构造时 `kernelSession.subscribe`，dispose 时取消）：收到 `entry_appended` 且 `entry.kind === "compaction"` → `_emit({ type: "compaction_end", result: true, reason: entry.payload?.reason || null })`（`_runTurn` 已有 `compaction_end` 分支，会发出 `compacted` 事件并写 `context_compacted` 持久事件）。
   - **不要**在压缩时中断主流程；摘要调用失败由 Compactor 返回 `summary_failed`，回合继续。
   - 用 `tests/kernel_context.test.mjs` 覆盖上述 Compactor / TokenBudget / PromptBuilder / summarizer / TurnRunner 集成（用假 gateway 与真实 KernelSession 即可；不要求 KernelBackend 级 mock pi e2e，Wave 3b 再补）。

---

## P2-B. 安全护栏（Agent H）

`src/kernel/guards/index.js` 导出：

```js
export { createKernelGuards, canonicalizeToolSpecs };
```

### `createKernelGuards({ runner, gate, thresholdChars, useLegacy, loopGuard, onMetric } = {})`

返回 `{ guard, clamp, reset }`，适配 `ToolExecutor` 的 `guard` / `clamp` 中间件（P1 契约 §C）：

- 依赖：
  - `runner`：至少用到 `runner.fileSpace`、`runner.sessionId`（`roomId` 用）、`runner.runnerKey`（可选）。
  - `gate`：`createToolCallGate` 返回的函数（`hooks.js`），签名 `async (event, ctx) => undefined | { block: true, reason }`；缺省 `null`（跳过 gate，只做 loopGuard）。H 的测试用假 gate。
  - `thresholdChars`：默认 `Number(process.env.FUSION_SPOOL_THRESHOLD_CHARS || 8192)`；`useLegacy`：默认 `process.env.FUSION_SPOOL_FORMAT === "legacy"`。
  - `loopGuard`：默认 `new ToolLoopGuard()`（来自 `../../engine/tool_accuracy.js`）；`onMetric(metric)` 可选。
- `reset()`：`loopGuard.reset?.()`（每个用户回合开始时由集成方调用一次）。
- `guard({ tool, args, callId, signal, context } = {}) → Promise<{ allow: boolean, reason?: string }>`：
  1. `loopGuard.check(tool.name, args ?? {})`：`blocked` → `onMetric({type:"loop_prevented", tool: tool.name, count: verdict.count, toolCallId: callId})`，返回 `{ allow:false, reason: verdict.reason }`。
  2. `gate` 存在 → `await gate({ toolName: tool.name, input: args ?? {}, toolCallId: callId }, { signal })`；返回 `block:true` → 返回 `{ allow:false, reason: reason || "工具调用被拒绝" }`。
  3. 返回 `{ allow:true }`。gate 抛错 → 返回 `{ allow:false, reason: "工具调用被拒绝：" + err.message }`（fail-closed）。
- `clamp({ tool, args, callId, result } = {}) → Promise<KernelToolResult>`：
  1. `loopGuard.recordOutcome(tool.name, args ?? {}, !result.isError)`；`onMetric({type:"tool_result", tool: tool.name, ok: bundle})`。
  2. 输出截断：`result.isError` 时是否截断都行，但成功结果必须处理：遍历 `result.content`，对 `type === "text"` 且 `text.length > thresholdChars` 的块：
     - 例外：`tool.name === "task_file_read"` 且 `result.details?.paged === true` → 跳过。
     - `useLegacy ? clampToolOutput(text, { maxChars: thresholdChars, toolName: tool.name, toolCallId: callId, fileSpace: runner?.fileSpace, roomId: runner?.sessionId }) : spoolToolOutput(text, { thresholdChars, toolName: tool.name, toolCallId: callId, fileSpace: runner?.fileSpace, roomId: runner?.sessionId })`
     - 替换该块文本为返回的 `res.text`；若发生替换，结果 `details = { ...(result.details||{}), is_clamped: true, is_spooled: !useLegacy }`。
     - 至少有一个块被替换才改 details。
  3. 任何 clamp 内部异常 → 保留原始 result 返回（不要丢工具结果）。
- `canonicalizeToolSpecs(specs)`：返回新数组，按 `name` 的 code-unit 升序排序（同 name 保持原相对顺序），不改原数组；用于稳定工具顺序/缓存前缀。

### 测试最少覆盖

- guard：loopGuard 连续相同调用达到阈值被拦（用真实 `ToolLoopGuard` 或可断言 check 次数的假对象）；gate 拒绝/允许/抛错 fail-closed；gate 收到正确 event/ctx；reset 后 loopGuard 重新计数。
- clamp：短文本不动；长文本（> thresholdChars，注意 spool/clamp 内部有最小阈值 512，用 ≥ 600 字符）被替换且 details 标记正确；`task_file_read` + `details.paged === true` 跳过；`useLegacy` 分支；fileSpace 为 null 时不抛；clamp 内部抛错时仍返回原 result。
- canonicalizeToolSpecs：顺序稳定、不改原数组、同 name 保序。

---

## P3. Task 运行时（Agent I）

### 导出（`src/kernel/task/index.js`）

```js
export { TaskStore } from "./store.js";
export { BUILTIN_TASK_PROFILES, getTaskProfile, taskProfileSystemPrompt, resolveTaskProfile } from "./profiles.js";
export { TaskRunner } from "./runner.js";
export { TaskManager } from "./manager.js";
```

### I1. `store.js` — TaskStore（SQLite 持久任务记录）

- `new TaskStore({ dbPath, db } = {})`（二选一；无则 throw；自己打开的连接 `close()` 时关闭）。建表幂等：
  ```sql
  CREATE TABLE IF NOT EXISTS kernel_tasks(
    id TEXT PRIMARY KEY, parent_task_id TEXT, thread_id TEXT NOT NULL DEFAULT '',
    session_id TEXT NOT NULL DEFAULT '', description TEXT NOT NULL, prompt TEXT NOT NULL,
    lane TEXT NOT NULL DEFAULT 'worker', agent_id TEXT, model_id TEXT, thinking_level TEXT,
    max_steps INTEGER, status TEXT NOT NULL DEFAULT 'created', result TEXT, error TEXT,
    usage_json TEXT, meta_json TEXT NOT NULL DEFAULT '{}', allowed_tools_json TEXT,
    created_at TEXT NOT NULL, updated_at TEXT NOT NULL
  );
  ```
  索引 `(thread_id)`、`(status)`、`(parent_task_id)`。（实现可按需加列，但上面列必须存在。）
- 方法：
  - `createTask({ id?, parentTaskId = null, threadId = "", sessionId = "", description, prompt, lane = "worker", agentId = null, modelId = null, thinkingLevel = null, maxSteps = null, status = "created", meta = {}, allowedTools = null })` → TaskRecord。`id` 缺省 `newId("task")`；`description`/`prompt` 必须非空 string；`allowedTools`（string[]|null）单独列存储，不在 TaskRecord 顶层暴露（内部用 `task._allowedTools` 或 `getAllowedTools(task)`？——**契约**：`TaskRecord` 增加一个可选字段 `allowedTools: string[]|null`，由 store 读出时放在顶层，JSON 列 `allowed_tools_json`）。
  - `getTask(id)` → TaskRecord | null。
  - `updateTask(id, patch)` → TaskRecord：可更新 status/result/error/usage（JSON）/meta（合并）/sessionId/modelId/thinkingLevel/maxSteps/lane/allowedTools 等；自动刷新 `updatedAt`；不存在返回 null。
  - `listTasks({ threadId, parentTaskId, status } = {})` → TaskRecord[]（`created_at ASC, rowid ASC`；过滤条件都给时可组合）。
  - `close()` 幂等。
- TaskRecord 字段与 contracts.js `TaskRecord` 一致（含 `allowedTools`）。`usage`/`meta` 解析后的对象。

### I2. `profiles.js` — 泳道 / 档案

- `BUILTIN_TASK_PROFILES`：至少 `worker`（`tools:"all"`, `readOnly:false`）、`explore`、`reviewer`、`researcher`（只读；tools 建议 `["read","grep","find","ls","task_file_list","task_file_read","skill_list","skill_invoke"]`；`researcher` 可加一段深度调研提示）。`systemPrompt` 用简洁中文角色说明，可参考 `src/harness/agents.js` 的内置 body（不必逐字抄）。
- `getTaskProfile(name, extraProfiles = [])`：大小写不敏感匹配（先 extra 后 builtin）；未找到返回 null。
- `resolveTaskProfile(name, extraProfiles = [])`：找到则返回，否则回退 `worker`（不抛错）。
- `taskProfileSystemPrompt(profile)`：把 `systemPrompt` 与只读约束（若 `readOnly` 为 true，加一句「本任务为只读约束：只能使用只读工具，不得修改文件或执行变更命令」）拼成字符串。
- 额外档案（自定义）形状同 `TaskProfile`；`tools` 可为 `"all"` 或 string[]。

### I3. `runner.js` — TaskRunner（一次任务的执行）

```js
new TaskRunner({
  store,                 // TaskStore
  sessionStore,          // SessionStore
  gateway,               // ModelGateway
  toolRegistry,          // ToolRegistry（全部可用内核工具）
  makeToolExecutor = ({ registry, task, profile }) => new ToolExecutor({ registry }),
  cwd = "",
  thinkingLevel = "off",
  profiles = [],         // 额外 TaskProfile[]
  systemPrompt = (task, profile) => taskProfileSystemPrompt(profile),
  onEvent = null,        // 可选：透传 TurnRunner 事件，附加 taskId
  now = () => Date.now(),
} = {})
async runTask(taskId, { input, signal, onEvent } = {}) → Promise<{ task: TaskRecord, result: TurnResult, profile: TaskProfile }>
```
- `input`：可选的本次运行的 user 文本（resume 时用）；缺省使用 `task.prompt`。
- 流程：
  1. `task = store.getTask(taskId)`（不存在 throw）。`profile = resolveTaskProfile(task.lane, profiles)`。
  2. 状态置 `running`（清空本次 error；`updatedAt` 更新）。
  3. 会话：`sessionId = task.sessionId || \`task:${task.id}\``；existing = `sessionStore.getSession(sessionId)`；不存在则 `KernelSession.create(sessionStore, { id: sessionId, cwd: task.meta?.cwd || cwd, modelId: task.modelId || "" })`，并 `store.updateTask(id, { sessionId })`；存在则 `new KernelSession({ store: sessionStore, id: sessionId })`。
  4. 工具面（叶子约束 + 档案裁剪）：
     - `allNames = toolRegistry.names()`；
     - **永远剔除** `"subagent"` 与 `"task"`（叶子：任务不能再委派）；
     - `profile.readOnly === true` → 只保留 `toolRegistry.list().filter(t => t.readOnly === true)` 的 name；
     - `profile.tools !== "all"` → 只保留 `profile.tools` 中的 name；
     - 若 `task.allowedTools` 非空 → 再与它取交集；
     - 注册一个**子集 registry**（或同一 registry + allow 过滤；`ToolExecutor` 可传 `allow` 给 executeBatch，但 TurnRunner 调 `tools.executeBatch(calls, {signal, context})` 不传 allow —— 所以 TaskRunner 必须构造只含允许工具的 `ToolRegistry`（或 registry 视图），交给 `makeToolExecutor`）。`turnToolSpecs = () => subRegistry.specs()`。
  5. `TurnRunner` 参数：`session`、`gateway`、`tools: executor`、`systemPrompt: () => systemPrompt(task, profile)`、`toolSpecs`、`modelId: task.modelId || undefined`、`thinkingLevel: task.thinkingLevel || thinkingLevel`、`maxSteps: (task.maxSteps || KERNEL_DEFAULTS.maxSteps) + 1`、`now`、`hooks.onStepEnd`：当 `step === budget` 且本任务尚未发过 nudge → `session.appendMessage({ role:"user", content: FINAL_REPORT_NUDGE, synthetic:true, timestamp: now() })`（`budget = task.maxSteps || KERNEL_DEFAULTS.maxSteps`）。**注意**：TurnRunner 默认 maxSteps=100；budget 默认 `KERNEL_DEFAULTS.maxSteps`（100），加 1 是为了给最终报告留一步。
  6. 运行：`turnRunner.run({ input: input ?? task.prompt, signal, onEvent: wrapped })`；`wrapped` 把事件加 `taskId` 后调用参数 `onEvent || this.onEvent`。
  7. 结果状态：
     - `result.aborted` → status `cancelled`，error = result.error || "已取消"；
     - 否则 `result.error && result.error !== "max_steps"` → status `failed`，error = result.error，且 `result.text` 若为空则 `result` 存空；
     - 否则 status `completed`，result = result.text，error = null（`max_steps` 但有最终文本也视为 completed；若 `max_steps` 且无文本 → failed，error `"max_steps"`）。
     - `usage = sumUsage(prev.usage, result.usage)`；`store.updateTask(id, { status, result, error, usage })`。
  8. 返回 `{ task: store.getTask(id), result, profile }`。异常（run 抛错等）：把任务置 failed + error，再返回/或抛出？——**契约**：捕获后更新 store 为 failed 并返回 `{ task, result: {…最小 TurnResult…} }`（不向调用方抛，除编程错误）。
- 续跑（resume）时：同一 `sessionId` 重开 KernelSession，历史还在；`input` 作为新的 user 消息追加，然后跑。

### I4. `manager.js` — TaskManager（调度与控制面）

```js
new TaskManager({
  store, sessionStore, gateway, toolRegistry, makeToolExecutor?, cwd = "",
  thinkingLevel = "off", profiles = [],
  maxConcurrency = KERNEL_TASK_DEFAULTS.maxConcurrency,   // 4
  maxTasks = KERNEL_TASK_DEFAULTS.maxTasks,               // 8
  promoteAfterMs = KERNEL_TASK_DEFAULTS.promoteAfterMs,   // 60000
  onLifecycle = null,  // (kind, payload) => void，kind: "task_started" | "task_promoted" | "task_finished"
  runnerOptions = {},  // 透传给 TaskRunner
} = {})
```
- `taskRunner = new TaskRunner({ store, sessionStore, gateway, toolRegistry, makeToolExecutor, cwd, thinkingLevel, profiles, ...runnerOptions })`。
- 内部：`live = Map<taskId, { controller, promise, startedAt, turnRunner? }>`、`queue: taskId[]`、`promoted: Set<taskId>`。
- 方法：
  - `createTask(input)`：校验 description（非空 string，≤80 字符？—取 3..80 与 Alma 对齐：trim 后 3–80）、prompt 非空、lane 可解析（`resolveTaskProfile(lane, profiles)` 永远有 worker 回退）。活动任务数（`status ∈ created/running`）≥ `maxTasks` → throw `Error("任务数已达上限（maxTasks）")`。写 store `createTask`（status `created`），返回 record。
  - `start(taskId, { input, signal } = {})`：
    - 若已在 live → 返回现有 promise 的句柄对象 `{ task, status:"running" }`。
    - 调度：若 running 数 ≥ `maxConcurrency` → 入队等待；任务状态保持 `created`（等槽位）。获得槽位后置 `running`、创建 AbortController（链接外部 signal 的 abort → controller.abort）、发 `onLifecycle("task_started", { taskId, lane })`，调 `taskRunner.runTask(taskId, { input, signal: controller.signal, onEvent })`；结束后从 live 移除、发 `onLifecycle("task_finished", { taskId, status, error })`、启动下一个排队任务。
    - 返回 `{ taskId, promise }`（内部句柄）；`promise` resolve 为 `{ task, result, profile }`。
  - `run(input, { wait = true, promoteAfterMs = this.promoteAfterMs, signal, onEvent } = {})` → `Promise<TaskRunResult>`：
    - `task = createTask(input)`；启动（后台）；
    - `wait === false` → 立即返回 `{ task: store.getTask(id), status: "running" }`（若因并发排队尚未开始，状态可能是 created → 统一返回 `{ task, status: "running" }`? 契约：返回当前 record 的 status，若 queued 则 `"running"` 语义上表示已受理；返回 `{ task, status: "running" }` 并注明 task.status 保持实际值）。
    - `wait === true` → 与完成 promise 竞争 `promoteAfterMs` 超时：先完成 → 返回 `{ task, status, result?, error? }`；超时 → `promoted.add(id)`，发 `onLifecycle("task_promoted", { taskId })`，返回 `{ task: store.getTask(id), status: "running", promoted: true }`；任务继续在后台，**不取消**。
  - `taskOutput(taskId, { block = true, timeoutMs = KERNEL_TASK_DEFAULTS.outputTimeoutMs } = {})` → `Promise<{ task: TaskRecord|null, status, timedOut?: boolean, running?: boolean }>`：不存在 → `{ task:null, status:"not_found" }`；已完成/失败/取消 → 立即返回；`block:false` → 当前快照 `{ task, status, running:true }`；`block:true` → 等待（最多 timeoutMs）直到结束或超时（超时返回 `timedOut:true, status:"running"`）。
  - `send(taskId, text)` → 运行中（live 且有 turnRunner 句柄）：`turnRunner.steer(text)` → 返回 `true`；否则 `false`。为拿到当前 turnRunner，TaskRunner 应把 `getActiveTurnRunner?` 或 `onTurnRunner` 回调暴露给 manager（例如 `taskRunner.activeRun(taskId)` 返回 `{ turnRunner }`，或 `runTask` 支持 `onRunner(runner)` 回调——实现者二选一并写进回报）。
  - `stop(taskId)` → live 有任务则 `controller.abort("已手动停止")` 并返回 `true`；否则 `false`。
  - `resume(taskId, { prompt, wait = false, promoteAfterMs, onEvent } = {})`：
    - 任务不存在 → 返回 `{ ok:false, reason:"not_found" }`（或 throw；**契约**：返回 `{ ok:false, reason }`）。
    - 正在运行（live 有）→ 返回 `{ ok:false, reason:"running", message: "任务仍在运行，不能 resume；可先 stop 或 send。" }`。
    - 状态不是 completed/failed/cancelled → `{ ok:false, reason:"invalid_status" }`。
    - 否则重新启动该任务（`start(taskId, { input: prompt })`，input 缺省 `"继续完成该任务，基于当前进度继续。"`？——**契约**：`prompt` 为空时使用 `"继续完成该任务，基于当前进度继续。"` 作为 user input）；`wait` 语义同 `run`：true 等完成/提升，false 立即返回 `{ ok:true, ...TaskRunResult }`。
  - `getTask(id)` / `list({threadId})` 透传 store；`isRunning(taskId)`；`dispose()`：中止全部 live 与 queue。
- 并发/调度细节：排队任务在获得槽位前 `status` 保持 `created`；`wait` 超时只对已开始或排队中的任务都按时间算（超时即 promoted 返回，后台继续等槽位）。`maxTasks` 统计 `created`+`running`。

### 测试最少覆盖（全部离线，假 gateway async generator + 假工具 / 真实 ToolRegistry）

- TaskStore：建表/重开、create/get/update（meta 合并、usage 往返）/list 过滤（threadId/parentTaskId/status）、close 幂等。
- profiles：builtin 四个可取、未知回退 worker、大小写不敏感、extra 覆盖、systemPrompt 含只读声明、工具裁剪（explore 不含 write/edit/bash/subagent；worker 也不含 subagent/task；allowedTools 交集）。
- TaskRunner：
  - 单步纯文本完成：store 状态 completed、result 文本、usage、session 中 user/assistant 消息落库；
  - 多步工具调用；
  - `maxSteps`：budget=2 时第二步后追加 FINAL_REPORT_NUDGE，且允许额外一步产出最终答复 → completed；如果 nudge 后仍无文本 → failed/`max_steps`；
  - 中止 → cancelled；
  - 模型 error → failed；
  - resume：同一 session 追加历史继续；
  - 叶子约束/只读/档案工具裁剪。
- TaskManager：
  - `run` 前台完成返回 completed；
  - **提升**：`promoteAfterMs` 小（如 20ms）+ 假 gateway 慢流（延时）→ 返回 `{status:"running", promoted:true}`，之后 `taskOutput(id,{block:true})` 等到 completed；`onLifecycle` 收到 task_promoted / task_finished；
  - 后台 `run({wait:false})`；`taskOutput` block:false 立即 running，block:true 等完成，timeout 时 timedOut；
  - `send` 在运行中把文本折入下一次模型请求（假 gateway 检查 messages 里出现该文本）；非运行返回 false；
  - `stop` 中止 → cancelled；`resume` 运行中返回 `{ok:false, reason:"running"}`，完成后 resume 成功且沿用同一 session；
  - 并发上限：maxConcurrency=1 时两个 run 串行（记录开始顺序/时间）；maxTasks=1 时第二个 createTask 抛错；
  - dispose 中止全部。

---

## 交付后的 Wave 3b（集成 agent，不在本轮）

- 把 H 的 `createKernelGuards` 接进 `kernel_backend.js` 的 `ToolExecutor`（guard/clamp 合成；移除旧的直接 gate 调用）并补一条「大输出被截断 + loops 被拦」的内核 e2e。
- 把 I 的 `TaskManager/TaskRunner` 接进 `kernel_backend.js` 的 `subagent` 工具路径（`subagent` 工具 → TaskManager；保留 `single/parallel/chain` 语法与事件映射 `subagent_started/activity/finished`；后台任务完成可唤醒父会话），补集成测试。
- 补 `kernel_backend` 层面上下文压缩的 e2e（mock LLM 触发阈值 → 第二次请求只见摘要）。
