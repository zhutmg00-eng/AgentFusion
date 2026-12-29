# Kernel P1 契约（Wave 0 冻结）

> 日期：2026-12-28 ｜ 适用：P1「Kernel 最小闭环」四路并行
> 共享类型与常量：[`src/kernel/contracts.js`](../src/kernel/contracts.js)（所有模块只从这里取 shape）
> 架构背景：[`KERNEL_REARCHITECTURE.md`](KERNEL_REARCHITECTURE.md)

## 0. 规则

1. **只写自己名下的文件**（见下表）。不修改任何既有文件、`package.json`、`tests/` 下别人的测试、`.alma/`。需要改共享契约时，在回报里提出，由协调者统一改 `contracts.js`。
2. 原生 ESM JS + JSDoc，不引入第三方依赖，不加 TypeScript/构建步骤。Node ≥ 22.19，可用 `node:sqlite`（`DatabaseSync`）、`node:test`、`node:assert/strict`。
3. 测试文件第一行：`import "./_helpers/env.mjs";`（隔离数据根，禁止写 C 盘），临时数据库放在 `TEST_DATA_ROOT` 下（`testPath("kernel-xxx.sqlite")`），结束时 `onCleanup(() => store.close())`。每个模块只跑自己的测试：`node --test tests/kernel_<模块>.test.mjs`。
4. 失败语义：可预期错误返回 `{ isError: true, ... }`/结构化结果，不要用异常当控制流；只有编程错误才 throw。中文提示保持一致。
5. 完成时回报：改动文件清单、测试命令与结果（原样贴摘要）、任何偏离契约之处（必须显式列出，不接受沉默偏差）。

| 负责方 | 文件（独占） | 测试文件 |
| --- | --- | --- |
| A 会话 | `src/kernel/session/store.js`、`session.js`、`index.js` | `tests/kernel_session.test.mjs` |
| B 模型 | `src/kernel/model/gateway.js`、`pi_adapter.js`、`index.js` | `tests/kernel_model.test.mjs` |
| C 工具 | `src/kernel/tools/registry.js`、`executor.js`、`index.js` | `tests/kernel_tools.test.mjs` |
| D 回合 | `src/kernel/turn/runner.js`、`index.js` | `tests/kernel_turn.test.mjs` |

---

## A. `src/kernel/session/` — SessionStore + KernelSession

### 导出

`src/kernel/session/index.js`：`export { SessionStore } from "./store.js"; export { KernelSession } from "./session.js";`

### SessionStore

```js
new SessionStore({ dbPath, db } = {})   // dbPath 或已有 DatabaseSync（二选一，否则 throw）
```

- 建表（幂等 `CREATE TABLE IF NOT EXISTS`）：
  - `kernel_sessions(session_id TEXT PRIMARY KEY, cwd TEXT, model_id TEXT, leaf_entry_id TEXT, metadata_json TEXT NOT NULL DEFAULT '{}', created_at TEXT NOT NULL, updated_at TEXT NOT NULL)`
  - `kernel_entries(seq INTEGER PRIMARY KEY AUTOINCREMENT, session_id TEXT NOT NULL, entry_id TEXT NOT NULL, parent_id TEXT, kind TEXT NOT NULL, payload_json TEXT NOT NULL, created_at TEXT NOT NULL, UNIQUE(session_id, entry_id))`；索引 `(session_id, seq)`、`(session_id, parent_id)`。
- 方法：
  - `createSession({ id?, cwd = "", modelId = "", metadata = {} } = {})` → session 记录 `{ id, cwd, modelId, leafEntryId, metadata, createdAt, updatedAt }`。`id` 缺省用 `newId("ks")`。
  - `getSession(id)` → 记录或 `null`。
  - `listSessions()` → 记录数组（按 `updated_at` 降序）。
  - `updateSession(id, patch)`：支持 `cwd / modelId / leafEntryId / metadata`（metadata 合并）。
  - `appendEntry(sessionId, kind, payload, { parentId, entryId, createdAt } = {})` → `SessionEntry`。`parentId` 未传时取该 session 当前 `leaf_entry_id`（可为 `null`）；追加后把该 session 的 `leaf_entry_id` 指到新条目并更新 `updated_at`。payload 必须可 JSON 序列化（否则 throw）。`entryId` 缺省 `newId("e")`。
  - `getEntry(sessionId, entryId)` → `SessionEntry | null`。
  - `getBranch(sessionId, leafEntryId?)` → 从根到指定叶（缺省当前 leaf）的 `SessionEntry[]`；叶不存在或不属于该 session 时 throw。
  - `setLeaf(sessionId, entryId)`：校验条目属于该 session，然后更新 `leaf_entry_id` + `updated_at`。
  - `deleteSession(sessionId)`（可选实现）；`close()`（仅关闭自己打开的 db）。
- 并发：所有写操作同步（`DatabaseSync`），无需锁。

### KernelSession

```js
const store = new SessionStore({ dbPath });
const session = KernelSession.create(store, { cwd, modelId, metadata }); // → KernelSession
// 或重新打开：
const session = new KernelSession({ store, id });
```

- 属性：`id`（同 `sessionId`）、`cwd`、`modelId`、`leafEntryId`、`record`。
- 方法：
  - `append(kind, payload, opts)` → 委托 store，并通知订阅者。
  - `appendMessage(message)` → 写入 `kind: "message"`，payload `{ message }`。
  - `getBranch(leafEntryId?)`。
  - `setLeaf(entryId)` → store 更新 + 通知 `leaf_changed`。
  - `setModelId(modelId)`：更新 session 记录，并追加一条 `kind: "model_change"`、payload `{ modelId }` 的条目（返回该条目）。
  - `subscribe(listener)` → 取消函数；事件 `{ type: "entry_appended", entry }`、`{ type: "leaf_changed", leafEntryId }`。
  - `dispose()`（清空订阅者；不关闭共享 store）。

### `messagesForModel()` —— 精确语义（测试按此断言）

1. 取 `branch = getBranch(leaf)`；只考虑 `kind === "message"` 的条目，其消息为 `entry.payload.message`。
2. 若分支上没有 `compaction` 条目：按顺序返回全部 message。
3. 否则取**最后一个** `compaction` 条目（下标 `c`）：
   - `payload = entry.payload`，要求 `typeof payload.summary === "string"`。
   - `keepFromEntryId = payload.keepFromEntryId || null`。
   - 若 `keepFromEntryId` 非空：在 branch 中找到该 `entryId`；必须存在且位于 `c` 之前（否则 throw）。
   - 保留集合 = `keepFromEntryId ? branch.slice(keepIdx) : branch.slice(c + 1)` 中的 message 条目（按 branch 顺序）。
   - 返回 `[ { role: "user", content: [{ type: "text", text: `${COMPACTION_SUMMARY_PREFIX}\n${payload.summary}` }], synthetic: true, timestamp }, ...keptMessages ]`。
4. 往返完整性：消息按原样（不裁剪内容块）存储和取回。

### 测试最少覆盖

建表/重开持久化；append 更新 leaf；branch 线性链；从旧叶 fork 后两条分支互不影响；`setLeaf` 校验；`messagesForModel` 无压缩 / 有压缩 + `keepFromEntryId` / 多次压缩取最后一次 / 非法 `keepFromEntryId` 抛错；`subscribe` 事件；`onCleanup(close)`。

---

## B. `src/kernel/model/` — ModelGateway + pi 传输适配器（v1）

### 导出

`src/kernel/model/index.js`：`export { ModelGateway } from "./gateway.js"; export { createPiTransportAdapter } from "./pi_adapter.js";`

### ModelGateway —— 与具体 provider 无关的包装

```js
new ModelGateway({ adapter, defaultModelId = "" })
gateway.stream(request)   // async generator，产出 contracts.js 的 ModelStreamEvent
```

- 校验 `request.messages` 是数组；`adapter.stream(request)` 必须存在。
- 补全 `modelId = request.modelId || defaultModelId` 后转交 adapter。
- 统一兜底：
  - adapter 抛出的异常 → 转成单个 `{ type: "error", message, retryable }` 事件后结束（不向外 throw）；
  - `AbortSignal` 已取消 → 产出 `{ type: "error", message: "aborted", retryable: false, code: "aborted" }` 并结束；
  - adapter 正常结束但没发 `finish`/`error` → 产出 `{ type: "error", message: "model stream ended without finish", retryable: true }`；
  - `finish`/`error` 之后 adapter 还继续产事件 → 忽略。
- 透传顺序不动：`text_delta / thinking_delta / tool_call_* / usage` 按 adapter 原顺序。

### `createPiTransportAdapter({ runtime, resolveModel, defaultModel })`

把 kernel `ModelRequest` 转成 pi `ModelRuntime.streamSimple(model, context, options)`：

- `resolveModel(modelId)`（由调用方注入，通常 `(id) => engine.getModel(id)`）解析出 pi model；缺省用 `defaultModel`；解析不到 → 产出 error 事件 `{ message: "no model available: <id>" , retryable: false }`。
- `context`：`{ systemPrompt: request.system || "", messages: toPiMessages(request.messages), tools: toPiTools(request.tools) }`。
  - `KernelUserMessage` → `{ role: "user", content, timestamp }`
  - `KernelAssistantMessage` → `{ role: "assistant", content, api: model.api, provider: model.provider, model: model.id, usage: toPiUsage(...), stopReason: toPiStopReason(...), timestamp }`（占位字段要满足 pi-ai `AssistantMessage` 类型，agent 可参考 `node_modules/@earendil-works/pi-ai/dist/types.d.ts`）
  - `KernelToolMessage` → `{ role: "toolResult", toolCallId, toolName, content, isError, details?, timestamp }`
  - `KernelToolSpec` → `{ name, description, parameters }`
- `options`：`{ reasoning: request.thinkingLevel, signal: request.signal, maxTokens: request.maxOutputTokens, sessionId: request.sessionKey }`（`reasoning` 只在给了 thinkingLevel 且不是 `"off"` 时传；其余 undefined 字段不要传）。
- 消费 pi 的 `AssistantMessageEventStream`（async iterable）并翻译为 kernel 事件：
  - `start` → `{ type: "start", model: model.id }`
  - `text_delta` → `{ type: "text_delta", delta }`
  - `thinking_delta` → `{ type: "thinking_delta", delta }`
  - `toolcall_start` → `{ type: "tool_call_start", id: partialBlock.id, name: partialBlock.name }`（`partial` 里对应 `contentIndex` 的块；id 可能尚未生成时给稳定占位 id，并在 `toolcall_end` 用最终 `toolCall.id` 对齐——如果 id 变了要再发一次 `tool_call_end` 的最终 id；测试应覆盖）
  - `toolcall_delta` → `{ type: "tool_call_delta", id, delta }`
  - `toolcall_end` → 解析 `toolCall.arguments`（已是对象）；`{ type: "tool_call_end", id: toolCall.id, name: toolCall.name, args, argumentsError? }`
  - `done` → 把 pi `AssistantMessage` 转成 kernel `KernelAssistantMessage`（`content` 映射：pi `text`→`{type:"text",text}`、thinking→`{type:"thinking",text: block.thinking}`、toolCall→`{type:"tool_call",id,name,args,argumentsError?}`；`stopReason`: `toolUse→tool_calls`、`stop→stop`、`length→length`、`aborted→aborted`、`error→error`，其余 `unknown`）；产出 `usage`（用 kernel `KernelUsage`，见下）然后 `{ type: "finish", reason, message }`。
  - `error` → `{ type: "error", message: reason/error 文本, retryable: 非 aborted }`。
- `usage` 映射：读 pi `AssistantMessage.usage`：`input/output/cacheRead/cacheWrite/totalTokens/cost.total` → kernel 字段（`totalPromptTokens = input + cacheRead + cacheWrite`；`cacheMiss = input`；`cacheHitRatePct = totalPromptTokens ? cacheRead/totalPromptTokens*100 : 0`；`total = totalTokens || input+output+cacheRead+cacheWrite`；`cost` 取 `usage.cost?.total ?? usage.cost ?? 0`；`reasoning` 透传）。
- 注意：`streamSimple` 可能同步 throw（认证缺失等）——要捕获为 error 事件。只依赖注入的 `runtime`，不要 import `src/engine/pi.js`（由调用方注入，便于测试）。

### 测试最少覆盖（不联网）

用一个假 adapter 测 ModelGateway（事件顺序透传、无 finish 补 error、adapter throw→error、abort→error、finish 后多余事件忽略）。用一个**假的 runtime/model**（mock `streamSimple` 返回 async iterable，按 pi 事件类型发 `start/text_delta/toolcall_*/done`）测 `createPiTransportAdapter` 的映射、usage 换算、无模型报错。**不要**加载真实 pi bundle。

---

## C. `src/kernel/tools/` — ToolRegistry + ToolExecutor

### 导出

`src/kernel/tools/index.js`：`export { ToolRegistry } from "./registry.js"; export { ToolExecutor } from "./executor.js";`

### ToolRegistry

```js
new ToolRegistry()
```

- `register(def, { source } = {})`：校验 `name`（`/^[A-Za-z0-9_.:-]{1,80}$/`）、`description`、`parameters`（对象，缺省 `{ type: "object", properties: {} }`）、`execute` 是函数；重名默认覆盖（返回 def），`source` 若 def 没写则用参数。
- `registerMany(defs, opts)`。
- `unregister(name)` → boolean；`clear()`。
- `get(name)` → def | undefined；`has(name)`；`names()`（注册顺序）。
- `list({ allow, deny } = {})` → def 数组；`allow`（数组或 Set）给出时只保留其中名字；`deny` 优先剔除。
- `specs({ allow, deny } = {})` → `KernelToolSpec[]`（只含 `name/description/parameters`；注意 parameters 原样引用/浅拷贝均可）。

### ToolExecutor

```js
new ToolExecutor({
  registry,
  guard,      // 可选：async ({ tool, args, callId, signal, context }) => { allow: boolean, reason?: string, args?: object }
  clamp,      // 可选：async ({ tool, args, callId, result }) => KernelToolResult（返回处理后的结果）
  defaults = {}, // { timeoutMs? } 预留；P1 可不实现超时
})
```

- `execute({ name, args = {}, callId, signal, context = {} })` → `Promise<KernelToolResult>`：
  1. 找工具；未知 → `{ toolCallId: callId || "", toolName: name, content: [{type:"text", text:`未知工具：${name}`}], isError: true, durationMs: 0 }`。
  2. 参数必须是普通对象，否则 `isError` 提示 `参数必须是对象`。
  3. `context` 补全：`{ sessionId, cwd, meta, ...context, toolCallId: callId, signal: signal || context.signal || new AbortController().signal }`。
  4. 若 `context.readOnly === true` 且 `tool.readOnly !== true` → **不执行**，返回 `isError: true, blocked: true`，文本 `当前会话为只读约束，禁止执行变更类工具 ${name}。`。
  5. `guard` 若存在：`await guard(...)`；`allow !== true` → `isError: true, blocked: true`，文本 `工具调用被拒绝：${reason || "未获授权"}`；若 guard 返回新的 `args` 则用它。
  6. `await tool.execute(args, ctx)`；返回值归一化：
     - string → `content: [{type:"text", text}]`
     - `{ content, isError?, details? }`：content 为 string / 单个 block / block 数组；`isError` 默认 false。
     - 抛异常 → `isError: true`，文本 `工具执行失败：${err.message}`（保留中文前缀方便排查）。
  7. 调 `clamp`（若存在）得到最终结果。
  8. 结果补齐 `toolCallId`、`toolName`、`durationMs`（`Date.now()` 差值；用注入的 `now?: () => number` 便于测试，默认 Date.now）。
- `executeBatch(calls, { signal, context, allow, deny } = {})`：
  - `calls: [{ id, name, args }]`；返回 `KernelToolResult[]`，**顺序与输入一致**。
  - `allow/deny` 这里作为附加过滤：不在 `allow`（若给）或在 `deny` 中的调用 → `isError: true, blocked: true`，文本 `工具不可用：${name}`（与 registry.list 语义一致）。
  - 并发：`concurrency === "safe"` 的连续调用可并行（`Promise.all`），`exclusive`（含默认）单独顺序执行；保持结果顺序。
  - 任一调用失败/被拒不影响其它调用；signal 已 abort 时：未开始的返回 `isError: true`，文本 `已中止`（不抛错）。
  - 单批调用数 > `KERNEL_DEFAULTS.maxToolCallsPerStep` 时只执行前 N 个？——**不**：全部执行但按顺序，不截断（上限由 TurnRunner 控制）；契约保持简单。

### 测试最少覆盖

注册/覆盖/过滤/`specs`；未知工具；string 与对象返回值归一；异常→isError；只读拦阻；guard 拒绝与改参数；clamp 调用；`executeBatch` 顺序与 safe 并发（用延时/计数器证明并发）、exclusive 串行、结果顺序、被拒不影响其它、立即 abort。

---

## D. `src/kernel/turn/` — TurnRunner

### 导出

`src/kernel/turn/index.js`：`export { TurnRunner } from "./runner.js";`

### 构造

```js
new TurnRunner({
  session,          // KernelSession
  gateway,          // ModelGateway
  tools,            // ToolExecutor
  systemPrompt = "",           // string 或 () => string
  toolSpecs = () => [],        // KernelToolSpec[] 或 () => KernelToolSpec[]（每步重新取）
  modelId,                     // 缺省 session.modelId
  thinkingLevel,               // 可选
  maxSteps = KERNEL_DEFAULTS.maxSteps,
  maxAutoContinue = KERNEL_DEFAULTS.maxAutoContinue,
  maxAnnouncedContinues = KERNEL_DEFAULTS.maxAnnouncedContinues,
  maxRetries = KERNEL_DEFAULTS.maxRetries,
  retryDelayMs = KERNEL_DEFAULTS.retryDelayMs,
  now = () => Date.now(),
  sleep = (ms) => new Promise((r) => setTimeout(r, ms)),
  hooks = {},       // 预留：{ onStepEnd?, onBeforeModel? } 可不实现
})
```

### 公共方法

- `async run({ input, signal, onEvent, onUpdate } = {})` → `TurnResult`（见 contracts.js）。
  - `input`：string 或 `KernelMessage`（user 消息）。非空时先 `session.appendMessage(userMessage)`，再开始循环。
  - `onEvent(event)` 同步回调（抛错要吞掉，不影响运行）。
  - `signal`：外部 AbortSignal。
- `steer(text)`：运行中把文本作为一条 `synthetic?` 的 user 消息排队，在**当前 step 的工具结果写回之后、下一次模型调用之前**折入（写入 session：先 append `kind:"steering"` 条目 `{ text }`，并 `session.appendMessage({role:"user", content:text, synthetic:true})`？——**契约**：steering 只以 user 消息形式入历史，`kind:"message"`、`synthetic: true`，不再另写 steering 条目；对应事件 `{ type: "steered", text }`）。未运行时调用返回 false；运行中返回 true。
- `abort(reason)`：中止当前回合（触发内部 AbortController，reason 默认 `"turn aborted"`）。返回 boolean。
- `isRunning` getter。

### 运行语义（测试按此断言）

1. `turnId = newId("turn")`；发 `{ type: "start", model }`。`startedAt = now()`。
2. 循环 `steps < maxSteps`：
   a. 取 `messages = session.messagesForModel()`；`specs = typeof toolSpecs === "function" ? toolSpecs() : toolSpecs`。
   b. 调 `gateway.stream({ modelId, system, messages, tools: specs, thinkingLevel, signal })`，逐个消费事件：
      - `text_delta` → 累积 `textDeltas`、发 `{ type: "text_delta", delta }`。
      - `thinking_delta` → 发 `{ type: "thinking_delta", delta }`。
      - `tool_call_start/delta/end` → 发 `{ type: "tool_update", tool: name, toolCallId: id, partial? }`（可只发 `tool_call_end` 对应更新；P1 要求把 `tool_call_end` 以 `tool_update` 形式转发，字段 `{ tool, toolCallId, args }`）。
      - `usage` → 忽略（以 finish.message.usage 为准）。
      - `finish` → 得到 `assistantMessage`（必须含 `content` 数组与 `stopReason`）。若 `assistantMessage.usage` 没有，用游标累积的 usage 补；累计到 turn usage 并发 `{ type: "usage_sample", usage: totalUsage, model }`。
      - `error` → 若 `retryable` 且本 step 还没产生任何内容且 `retryCount < maxRetries`：`retryCount++`，发 `{ type: "retry", attempt: retryCount, maxAttempts: maxRetries, error: message }`，`await sleep(retryDelayMs * retryCount)` 后**重试本 step**（不写 assistant 消息）；否则结束循环并把 `error = message`。
   c. 收到 finish：`session.appendMessage(assistantMessage)`；提取文本块 join 成 `text`；非空 → `segments.push(text)` 且发 `{ type: "text_segment", text }`。`steps++`。
   d. 提取 `toolCalls = content.filter(b => b.type === "tool_call")`。若无工具调用：
      - **auto-continue**：若 `stopReason === "length"` 且 `autoContinueCount < maxAutoContinue`：`autoContinueCount++`，发一条 synthetic user 消息 `请从上次中断处继续。`（`appendMessage`）后继续下一步；
      - 若 `stopReason === "stop"` 且检测到“宣布下一步但没调工具”（`announcedNextStep(text)`：去掉尾部空白/星号/反引号后以 `:` 或 `：` 结尾，或最后一句最后分句匹配中文 `^(我|让我)(这就|马上|立刻|立即|现在|先|来|去|开始|接着|继续)|^让我|^正在|^稍等` 或英文 `^(let me|let's|i'll|i will|i'm going to|i am going to|going to)...`，且最后一句不含 `如果/要是/的话/是否/要不要/if /whether/would you/should i/want me` 等条件词、不以问号结尾、不含“先到这/先这样/先停/盯着/关注/留意/等你/让我知道”）且 `announcedContinues < maxAnnouncedContinues`：`announcedContinues++`，append synthetic user 消息 `你的消息宣布了下一步，但没有调用工具，所以那一步没有发生。现在用工具把它执行；如果确实没有剩余工作，用一句话说明。`，继续下一步；
      - 否则跳出循环（正常结束）。
   e. 有工具调用：取 `callId = block.id`，发 `{ type: "tool_start", tool: name, args, toolCallId: id }`，记录 `TurnToolCallRecord`（`args_preview` 用 `JSON.stringify` 截 800 字；`started_at = now()`）。调 `tools.executeBatch(toolCalls.map(c => ({ id, name, args })), { signal, context: { sessionId: session.id, turnId, cwd: session.cwd } })`。对每个结果：
      - 追加 `KernelToolMessage`（role `"tool"`, toolCallId, toolName, content, isError, details?, timestamp）；
      - 发 `{ type: "tool_end", tool: toolName, toolCallId, error: isError, ms, result: previewText(textOf(content)) }`；
      - 回填 record 的 `ok/ms/result_summary`；`toolsUsed.push(name)`（保持调用顺序、可重复）。
      - 然后循环下一步（steering 若在队列中，在**下一轮 a 之前**作为 user 消息追加，发 `steered`——等价于在工具结果写回后折入）。
   f. `finish.message` 无任何内容且无工具调用 → 视为错误 `模型返回了空响应`（`error` 非空）跳出。
3. 达到 `maxSteps`：结束，`error` 若为空则设为 `"max_steps"`（不覆盖已有 error）。
4. 中止：`signal` 或 `abort()` 触发后，停止流读取与后续步骤；返回 `aborted: true`，`error = abort reason`（若未设），保留已累积文本（`text` 用 deltas 拼接）；**不**把未完成的 assistant 消息写入 session（已经完整 append 的前几步保留）。
5. 返回 `TurnResult`：`text`（所有 `segments` 非空片段用文本块拼成的最终文本——契约：`text = segments.join("\n\n").trim() || textDeltas.join("").trim()`）、`segments`、`usage`（各步 `sumUsage`）、`usageRaw`（最后一步的原始 usage）、`ms = now()-startedAt`、`telemetry` 可省略或 `{}`、`toolsUsed`、`toolCalls`、`aborted`、`error`、`model`、`steps`。
6. `telemetry` 若提供：`{ total_ms, ttft_ms, output_tps }` 可选；P1 可留 `{}`。
7. 一个 TurnRunner 实例可多次 `run()`（串行排队：前一个 run 没结束时再次调用 run 应排队等待，或返回 error？**契约**：实例内置 promise 队列，串行执行）。
8. 测试时不要 sleep 太久：全部通过注入 `sleep: async () => {}` 控制。

### 测试最少覆盖（全部用假 gateway / 假 tool / 临时 session，不联网）

单步纯文本；多步：assistant tool_call → tool message → 下一步纯文本；`toolsUsed/toolCalls/segments/usage` 统计；`length` 自动续推（≤maxAutoContinue）；announced-next-step nudge 与上限；瞬时错误重试成功 & 超过 maxRetries 失败；中止（流中 & 工具中）返回 aborted 且不写半截 assistant；maxSteps 触发 `error === "max_steps"`；steer 在工具结果后折入；未知 finish 原因；空响应错误；连续两次 run 串行执行。断言 session 里 entry 序列与内容一致。

---

## 集成图（Wave 2 由协调者完成）

```
HarnessRunner (FUSION_KERNEL=1)
  → KernelSession(SessionStore) + TurnRunner(gateway: ModelGateway(pi adapter), tools: ToolExecutor(ToolRegistry), toolSpecs, systemPrompt)
  → 事件映射回现有 onEvent / 持久事件
```

本阶段不接 `HarnessRunner`、不碰 `src/harness/runner.js`、不碰 `package.json`。四个模块合入后，协调者先跑各模块测试，再跑全量 `npm test`，然后才进入 Wave 2。
