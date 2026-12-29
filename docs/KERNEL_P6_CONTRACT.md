# Kernel P6 契约（去 pi）

> 日期：2026-12-29 ｜ 适用：P6「自研 provider 传输 + 自研内置工具 + 移除 pi 依赖与默认切换」
> 前序：`KERNEL_P1_CONTRACT.md`、`KERNEL_P2_P3_CONTRACT.md`、`KERNEL_P4_P5_CONTRACT.md` ｜ 背景：`KERNEL_REARCHITECTURE.md` §4 P6

## 0. 规则

1. 只写自己名下文件；需要改共享/既有文件时先确认在自己的清单里。原生 ESM JS + JSDoc，无**新增**第三方依赖。Node ≥ 22.19。
2. 测试第一行 `import "./_helpers/env.mjs";`；临时文件放 `TEST_DATA_ROOT`（`testPath`）；只跑自己的测试 + 指定的回归测试。
3. 不得让真实网络进入测试：所有 LLM 请求用本地 `http.createServer` 或 `globalThis.fetch` mock。
4. 回报：改动文件清单、实际运行的测试命令与结果摘要、偏离契约处。

| 负责方 | 独占文件 | 测试 |
| --- | --- | --- |
| L 传输与引擎 | `src/kernel/model/adapters/{openai_chat.js,openai_responses.js,anthropic.js,index.js}`、`src/kernel/model/engine_transport.js`、`src/engine/runtime.js` | `tests/kernel_provider_transport.test.mjs`（新）；既有 `tests/provider_runtime.test.mjs`、`provider_settings.test.mjs`、`models_discovery.test.mjs` 必须继续通过 |
| M 内置工具 | `src/kernel/tools/builtins/`（`index.js` + 各工具实现文件） | `tests/kernel_builtins.test.mjs`（新） |
| N 集成（后续） | `src/harness/kernel_backend.js`、`src/harness/runner.js`、`src/api/server.js`、`src/config.js`、`scripts/build_portable.mjs`、`package.json`、`package-lock.json`/`bun.lock`（如可）、删 `src/engine/pi.js`、相关 tests 更新、文档 | 全量 `npm test` |

L 与 M **不改** `kernel_backend.js` / `runner.js` / `engine/pi.js`（N 负责切换与删除）。L 的 `engine/runtime.js` 改动要保证当前 pi 路径仍能工作吗？——**不要求**：N 会同时改 `kernel_backend.js`（改用 `engine.modelGateway`）与 `runner.js`（去掉 pi 路径），所以在 L 完成后、N 完成前局部测试可能失败，以 N 的最终全量测试为准。但 L 自己必须让 `provider_runtime.test.mjs` 等通过（用 `engine.modelRuntime` 兼容对象）。

---

## L. Provider 传输 + 无 pi 的 engine/runtime.js

### L1. 协议适配器形状

`src/kernel/model/adapters/*.js`：每个协议导出工厂 `createXxxAdapter()`，返回 `{ api, async *stream({ model, request, apiKey, fetchImpl, signal }) }`，产出 `src/kernel/contracts.js` 的 `ModelStreamEvent`（与 `ModelGateway` 契约一致，**必须**以恰好一个 `finish`（带权威 `message`）或一个 `error` 结束）。

- `model`：`runtime.normalizeModel()` 产出的归一化模型对象（`id/api/baseUrl/contextWindow/maxTokens/reasoning/compat/thinkingLevelMap...`）。
- `request`：kernel `ModelRequest`（`system/messages/tools/thinkingLevel/maxOutputTokens/sessionKey/signal`）。
- `apiKey`：string（回环无 key 时为空串）。
- `fetchImpl`：发起请求用的 fetch（**动态**：默认 `(...args) => globalThis.fetch(...args)`，不要在建 engine 时捕获旧引用——测试会替换 `globalThis.fetch`）。

**通用要求**
- 发请求：`POST <端点>`，`redirect: "error"`，`headers` 用 `Headers` 实例（至少 `content-type: application/json`；有 key 时带认证头）；处理非 2xx：读/丢弃 body（不要让错误里出现 key），产出 `{ type:"error", message, retryable: status===408||429||status>=500, code: status }`，不抛。
- 流解析：读 `response.body`（web ReadableStream/async iterable 皆可）逐块解码，按 `\n\n` 切 SSE 帧；容忍 CRLF、多行 `data:`、`[DONE]`、注释行、跨 chunk 切分；连接中止时产出 error（aborted，retryable false）。非 SSE 的 JSON 响应（有些兼容网关在 `stream:true` 时仍回 JSON）可选支持，不支持则 error。
- 最终 `KernelAssistantMessage`：`content` 只放 `text` / `thinking` / `tool_call` 块；`stopReason` ∈ `stop|length|tool_calls|error|aborted|unknown`；`usage` 用 contracts 的 `KernelUsage` 字段（见 `emptyUsage`）；`model` 填 `model.id`；`timestamp`。
- 工具参数：模型返回的 arguments 字符串 parse 成对象；parse 失败时 `args={}` 且 `argumentsError` 带原文摘要（与 pi adapter 同约定）。没有参数时 `{}`。

#### L1.1 `openai_chat.js`（api: `openai-completions`，含所有 OpenAI 兼容端点、自定义回环、Gemini 的 `/v1beta/openai`）
- URL：`${model.baseUrl.replace(/\/$/,"")}/chat/completions`；认证：`Authorization: Bearer ${apiKey}`（apiKey 非空时）。
- 请求体：
  - `model: model.id, stream: true`
  - `messages`：kernel → OpenAI：`system`（request.system）作为首条 `{role:"system", content}`（若 `model.compat?.supportsDeveloperRole === true` 可用 developer；默认 system）；`assistant` 的 text/thinking/tool_call → `{role:"assistant", content: 文本或 null, tool_calls:[{id,type:"function",function:{name,arguments:JSON.stringify(args)}}]}`（有 thinking 时对 deepseek 可加 `reasoning_content`；无文本且无 tool_call 时 `content:""`）；`tool` 消息 → `{role:"tool", tool_call_id, content: 文本}`；`user` 消息：string 或 text/image 块（image 转 `{type:"image_url", image_url:{url:"data:<mime>;base64,<data>"}}`）。
  - `tools`：`[{type:"function", function:{name, description, parameters}}]`（无工具则不带该字段）。
  - token 字段：`maxOutputTokens` 有值时用 `model.compat?.maxTokensField === "max_completion_tokens" ? "max_completion_tokens" : "max_tokens"`；否则用 `model.maxTokens`？——**不要硬塞 max_tokens**（避免某些网关报错）：只在 request.maxOutputTokens 给出时带。
  - 思考强度：`request.thinkingLevel` 且模型 reasoning 且 `model.compat?.supportsReasoningEffort !== false` 时，带 `reasoning_effort`（映射：off→不传；minimal→"minimal"？按 pi 行为保守：low/medium/high 原样，xhigh/max→"high" 或按 `model.thinkingLevelMap` 映射值；deepseek 的 thinkingLevelMap 已经给 minimal/low→low、medium/high→high、max→max）。`model.compat?.thinkingFormat === "deepseek"` 时也可带 `thinking: {type: enabled}`（按现有 `provider_effort_matrix.test.mjs` 的 mock 断言来对齐——**必读该测试**并让其断言在 N 切换后可通过）。
  - `stream_options: { include_usage: true }` 仅当 `model.compat?.supportsUsageInStreaming !== false` 且不是已知拒绝的端点？保守：默认不带或仅对回环/兼容网关带；按测试需要调整。
  - `sessionKey` 需要时带 `prompt_cache_key`（参考 `supportsPromptCacheKey`；可与 N 协调，非必需）。
- 解析：
  - `choices[0].delta.content`（string 或内容块数组）→ `text_delta`；`delta.reasoning_content` / `delta.reasoning` → `thinking_delta`；`delta.tool_calls[]`（`index` 聚合；`id`/`function.name`/`function.arguments` 分片）→ `tool_call_start/delta/end`（index 对应 id 用 `call_${index}_${id||""}` 稳定占位，结束时以最终 id 为准；若 id 变化允许同 index 只发一次最终 `tool_call_end`，但 `finish.message` 必须用最终 id）。
  - `finish_reason`：`stop`→stop、`length`→length、`tool_calls`/`function_call`→tool_calls、其他→unknown。
  - `usage`（chunk 顶层或 `choices[0].usage`；DeepSeek `prompt_cache_hit_tokens`/`prompt_cache_miss_tokens`；OpenAI `prompt_tokens_details.cached_tokens`）→ `usage` 事件并放进最终 message.usage；换算按 contracts `KernelUsage`（input = 未命中输入；cacheRead = 命中；totalPromptTokens = input+cacheRead+cacheWrite；output；total = total_tokens 或加和；cost=0；cacheHitRatePct）。
  - `data: [DONE]` 结束；若之前已有 finish_reason 就直接产出 finish 事件（最终 message 由累计 text/thinking/tool_calls 构成；若流结束时没有 finish_reason 按含 tool_calls→tool_calls，否则 stop）。
  - HTTP 200 但 `{error:{message}}` JSON → error 事件（消息不含 key）。

#### L1.2 `openai_responses.js`（api: `openai-responses`）
- URL `${model.baseUrl}/responses`；认证同 chat（`Headers` 实例，`authorization: Bearer <key>`）；`redirect:"error"`。
- 请求体：`{ model: model.id, stream: true, input: <转换后的 items>, ...(request.system ? { instructions: request.system } : {}), ...(maxOutputTokens ? { max_output_tokens } : {}), tools?: [...] }`；`input` 转换：user → `{role:"user", content:[{type:"input_text", text}]}`（图片 input_image）；assistant → `{role:"assistant", content:[{type:"output_text", text}]}` + tool_call → `{type:"function_call", call_id:id, name, arguments: JSON}`；tool → `{type:"function_call_output", call_id: toolCallId, output: text}`；tools → `[{type:"function", name, description, parameters}]`。真实 Responses API 接受这个形状（input items 数组）。
- SSE 解析（按测试 `provider_runtime.test.mjs` 的 opencode Responses 用例）：`response.output_text.delta` → `text_delta`；`response.reasoning_summary_text.delta`/`response.reasoning_text.delta` → `thinking_delta`；`response.output_item.added`（item.type === "function_call"）→ `tool_call_start`（id = item.call_id || item.id, name = item.name）；`response.function_call_arguments.delta` → `tool_call_delta`；`response.output_item.done`（function_call）→ `tool_call_end`（args=JSON.parse(item.arguments||"{}")）；`response.output_text.done` 可忽略（已有 delta；若没有 delta 且有 `text` 需补发 text）；`response.completed` → 从 `response.output` 构造最终 AssistantMessage（message item 的 `content[].type==="output_text"` 文本、function_call items；usage: `input_tokens`/`output_tokens`/`input_tokens_details.cached_tokens`；缺 output 时用已累计内容）→ 先 `usage` 再 `finish`（reason：有 function_call → tool_calls；`response.status === "incomplete"` 且 `incomplete_details.reason==="max_output_tokens"` → length；否则 stop）；`response.failed` / `error` → error 事件。
- 兼容 `response.created` 等忽略。

#### L1.3 `anthropic.js`（api: `anthropic-messages`）
- URL：`${model.baseUrl.replace(/\/$/,"")}/v1/messages`（注意 `providerTransportFor` 给 anthropic 的 baseUrl 是 origin，如 `http://127.0.0.1:3425`；若 baseUrl 已以 `/v1` 结尾则拼 `/messages`）。
- 头：`x-api-key: apiKey`（有 key 时）、`anthropic-version: 2023-06-01`、`content-type: application/json`；**不要**带 `Authorization`；`redirect:"error"`。
- 请求体：
  - `model: model.id, max_tokens: request.maxOutputTokens || Math.min(model.maxTokens || 8192, 8192), stream: true`
  - `system: request.system`（非空时）
  - `messages`：system 不进 messages；user/assistant 交替（连续同角色合并为一条）；user：string → `[{type:"text",text}]`（含 image → `{type:"image",source:{type:"base64",media_type,data}}`）；tool 消息 → 放进 user 的 `content` 中 `{type:"tool_result", tool_use_id, content: text, is_error:true?}`；assistant：text→`{type:"text",text}`、thinking→`{type:"thinking",thinking,text?}`（或忽略 thinking 块）、tool_call→`{type:"tool_use", id, name, input: args}`。
  - `tools`：`[{name, description, input_schema: parameters}]`。
  - 思考强度：`request.thinkingLevel` 非 off 且 model.reasoning 时 `thinking: { type:"enabled", budget_tokens: N }`（按 level 映射：low 1024 / medium 4096 / high 8192 / xhigh+ 16384，不超过 max_tokens-1；`max_tokens` 至少 budget+1024）；`output_config?: {effort}` 可选——不需要可略。
- SSE：`message_start`（message.usage.input_tokens 等记录，可发 usage?）；`content_block_start`（index → block：`text` / `thinking` / `tool_use`(id,name)）→ tool_use 发 `tool_call_start`；`content_block_delta`：`text_delta` → text_delta；`thinking_delta` → thinking_delta；`input_json_delta` → tool_call_delta；`content_block_stop`（tool_use）→ tool_call_end（args 解析，空为 {}）；`message_delta`（`delta.stop_reason` → stop: end_turn/stop_sequence→stop，max_tokens→length，tool_use→tool_calls，refusal→stop；`usage.output_tokens`）；`message_stop` → 先 usage 再 finish（最终 message 由累计块构成；usage：input = input_tokens，cacheRead = cache_read_input_tokens，cacheWrite = cache_creation_input_tokens，output = output_tokens）；`error` → error 事件（retryable: overloaded/api_error/rate_limit→true）。

### L2. `src/kernel/model/adapters/index.js`

```js
export { createOpenAiChatAdapter } from "./openai_chat.js";
export { createOpenAiResponsesAdapter } from "./openai_responses.js";
export { createAnthropicAdapter } from "./anthropic.js";
export function adapterForModel(model) → { api, stream }  // 按 model.api 选：openai-completions→chat，openai-responses→responses，anthropic-messages→anthropic；未知→chat
```

### L3. `src/kernel/model/engine_transport.js`

```js
export function createEngineTransportAdapter({ resolveModel, defaultModel, getApiKey, getFetchImpl, defaultModelId }) → { async *stream(request) }
export function createEngineModelGateway(engineLike) → ModelGateway   // 可选辅助
```
- `stream(request)`：`model = (request.modelId ? resolveModel(request.modelId) : null) || defaultModel || resolveModel(request.modelId)`；没有 → 单个 error 事件 `no model available: <id||"">`（retryable false）。
- 调 `adapterForModel(model).stream({ model, request: { ...request, modelId: model.id }, apiKey: getApiKey?.() || "", fetchImpl: getFetchImpl?.() || dynamicGlobalFetch, signal: request.signal })` 并原样转发事件。
- `ModelGateway` 由 `src/kernel/model/gateway.js` 提供。

### L4. `src/engine/runtime.js` 重写（去 pi，保留公共 API）

- **删除** `import { loadPi } from "./pi.js"` 以及所有 `ModelRuntime`/`buildRuntime`/`boundRuntime`/`retiredRuntimes`/pi 调用。不得 import 任何 `@earendil-works/*`。
- 保留全部现有导出（`normalizeModel`、`buildModelsJson`、`writeModelsJson`、`readModelsFile`、`fetchGatewayModels`、`providerTransportFor`、`inferModelMeta`、`createEngine`、`PROVIDER_ID`、`PROVIDER_NAME`、`DEFAULT_GATEWAY_MODEL`、`MODELS_FILE`、`AUTH_FILE`、`normalizeProviderSettings`、`PROVIDER_ENDPOINTS`、默认导出），行为兼容（`fetchGatewayModels` 的测试全部继续过）。
- `createEngine(opts)` 返回的 engine 对象保持字段：`models/getModel/modelsFile/provider/gatewayUrl/gatewayStatus/reloadModels/ensureModel/setDefaultModel/defaultModel/defaultModelId`，并新增：
  - `engine.modelGateway`：`ModelGateway`（`src/kernel/model/gateway.js`）包装 `createEngineTransportAdapter({ resolveModel: (id)=>modelById(id), defaultModel: defaultModelRef(), getApiKey: ()=>config.apiKey, getFetchImpl: ()=> globalThis.fetch, defaultModelId: () => defaultModelRef()?.id })`；每次 publish/refresh 更新。
  - `engine.modelRuntime`：**自有兼容对象**（不是 pi），至少实现：
    - `getModel(providerId, id)`（providerId === PROVIDER_ID 且 id 存在当前模型列表 → 返回该 model）。
    - `completeSimple(model, context, options?)`：校验 `model` 属于当前 active connection 且是本代 runtime 注册过的（`provider === PROVIDER_ID`、id 在当前列表、`baseUrl` 与当前配置一致、runtime 世代匹配）否则 `throw new Error("Model is not registered for the active API connection")`（测试断言 `/not registered/`）；把 pi 风格 context（`{ systemPrompt?, messages: pi-style[], tools? }`，其中 pi message roles 为 `user|assistant|toolResult|system`、块 `{type:"text",text}|{type:"thinking",thinking}|{type:"toolCall",id,name,arguments}`）转 kernel ModelRequest，走 `engine.modelGateway.stream`，收集最终 assistant message，转成 pi 风格 `AssistantMessage`：`{ role:"assistant", content:[{type:"text",text}|{type:"thinking",thinking}|{type:"toolCall",id,name,arguments}], stopReason: "stop"|"length"|"toolUse"|"error"|"aborted"（tool_calls→toolUse）, usage: {input,output,cacheRead,cacheWrite,totalTokens,cost:{input,output,cacheRead,cacheWrite,total}}, api: model.api, provider: PROVIDER_ID, model: model.id, timestamp, ...(失败时 errorMessage) }`。出错时返回 `{stopReason:"error", errorMessage, content:[]}` 而不是抛（与 pi 一致）；校验失败/未注册则 throw（现有测试断言）。
    - `streamSimple(model, context, options?)`：async generator，尽量逐事件映射 `start / text_start / text_delta / text_end / toolcall_start / toolcall_delta / toolcall_end / done / error`（至少是合法 pi 事件序列；供兼容调用；测试不强制）。
    - 世代失效：每次 `reloadModels`/配置变更后，旧的 `engine.modelRuntime` 引用调用 `completeSimple/streamSimple` 必须抛 `/not registered/`（现有测试：`saved = engine.modelRuntime` → reload 成无效配置 → `saved.completeSimple(model, context)` throws）。
- 现有 `provider_runtime.test.mjs` 必须**原样通过**（不要改该测试）：包括本地 HTTP 服务器 `/v1/chat/completions` 路径与 Bearer 头、`globalThis.fetch` 动态替换生效、OpenCode Responses 用例 POST `<base>/responses`、`Headers.get("authorization")`、`redirect === "error"`。
- 其它测试如 `provider_settings.test.mjs`、`models_discovery.test.mjs` 也必须通过。若发现 `tests/chat_effort.test.mjs`、`provider_effort_matrix.test.mjs` 因 N 尚未切换而不适用，可先不管；但请阅读 `provider_effort_matrix.test.mjs` 的 mock 断言，把 `openai_chat` 的 `reasoning_effort`/`thinking` 请求形状对齐，方便 N 切换后通过。
- 新测试 `tests/kernel_provider_transport.test.mjs`：
  - 用本地 `http.createServer` 或 fake fetch 覆盖：openai-chat 文本流、tool_calls 分片流（含 index/id 聚合）、usage/cache tokens、finish_reason length、HTTP 429→retryable error、AbortSignal；anthropic 文本/thinking/tool_use SSE、usage cache 字段、错误事件；openai-responses 文本/function_call/usage/response.completed、response.failed；`createEngineTransportAdapter` 无模型报错、模型路由。
  - 另测 `engine.modelGateway.stream` 走本地 mock server 成功产出 finish。

---

## M. 自研内置工具（`src/kernel/tools/builtins/`）

导出（`src/kernel/tools/builtins/index.js`）：
```js
export function createBuiltinTools(cwd, options = {}) → KernelToolDef[]
```
- 返回 8 个工具，name 与 pi 一致：`read, write, edit, bash, powershell, grep, find, ls`；都是本契约的 `KernelToolDef`（`{name,label,description,parameters,readOnly,concurrency,execute(args, ctx)}`）：
  - `read/write/edit/bash/powershell`：`readOnly:false`，`concurrency:"exclusive"`（或 read 可 safe，但保守 exclusive 亦可）；
  - `grep/find/ls/read`：`readOnly:true`，`concurrency:"safe"`（与 kernel_backend 之前标记一致）。
- 参数 JSON Schema 与 pi 工具保持兼容（模型/测试沿用旧参数名）：
  - read: `{path(string, required), offset?(number 1-indexed), limit?(number)}`
  - write: `{path(string, required), content(string, required)}`
  - edit: `{path(string, required), edits(array of {oldText,newText}, required)}`；另兼容单条 `{path, oldText, newText}` 输入（若 edits 缺失且 oldText/newText 给出则当作一条）。
  - bash: `{command(string, required), timeout?(number 秒，可选)}`
  - powershell: `{command(string, required), timeout?(number 秒)}`
  - grep: `{pattern(required), path?, glob?, ignoreCase?, literal?, context?, limit?}`
  - find: `{pattern(required), path?, limit?}`
  - ls: `{path?, limit?}`
- 行为要点：
  - 路径相对 `cwd` 解析（绝对路径允许）；`cwd` 为空时用 `process.cwd()`。
  - `read`：UTF-8 文本；`offset/limit` 按行（1-indexed，默认从 1 开始，默认最多 2000 行 / ~100KB 并提示截断）；不存在的文件/目录给出明确错误；大文件不要 OOM（至少按行切）。输出可带行号（`  12| text` 或 `12: text` 均可，保持稳定）。
  - `write`：自动 `mkdirSync(dirname, {recursive:true})`；覆盖写入 UTF-8；返回成功文案（含路径与字节数）。
  - `edit`：按**原始文件**匹配所有 edits（不可重叠）；每个 `oldText` 必须**恰好出现一次**（0 次→错误“未找到匹配”；>1 次→错误“不唯一/多处匹配”）；任一条失败则**不写入**；全部成功后写回并返回成功文案（含替换条数）。支持多行 oldText。
  - `bash`：用子进程 shell 执行（Windows 用 `bash.exe` 若可用，否则 `cmd.exe /d /s /c`；POSIX 用 `/bin/sh -c` 或 `process.env.SHELL -c`）；cwd = cwd；返回合并 stdout+stderr 文本（截断到合理上限如 50KB，可提示）；退出码非 0 时 `isError:true` 但保留输出；`timeout` 秒到则杀进程并 `isError:true`；**不要**做审批（审批由 guard/executor 负责）。
  - `powershell`：Windows 上 `powershell.exe -NoProfile -NonInteractive -Command`；非 Windows 返回 `isError:true` 说明；同上输出/退出码/超时。
  - `grep`：纯 JS 递归（不依赖外部 rg）：从 `path`（默认 cwd，可为文件或目录）收集文件（跳过 `.git`、`node_modules`、目录过大时保守上限如 20000 文件）；`glob` 过滤相对路径（支持 `*.ts`、`**/*.json`）；`literal` 时按字面匹配否则 `new RegExp(pattern, ignoreCase?"i":"")`（非法正则→`isError`）；输出 `相对路径:行号: 文本`，`context` 前后行用 `相对路径-行号: 文本` 并以 `--` 分隔；`limit` 默认 100 条匹配；无匹配返回“未找到匹配”（非错误）。
  - `find`：纯 JS 递归 glob（支持 `*`、`**`、`?`、`a/**/b`；`*.ts` 对任意层级 basename 匹配），跳过同上忽略目录；路径相对 cwd 排序；默认 limit 1000；无结果提示。
  - `ls`：列目录（文件 + 目录，目录加 `/` 后缀，按名称排序，默认 limit 500）；不存在/非目录→`isError`。
  - 返回形状遵循 `KernelToolReturn`（`content` string 或 text 块数组，可选 `details`/`isError`）；编程错误（工具被误用）返回 `isError:true`，不要抛。
- 测试 `tests/kernel_builtins.test.mjs`（临时目录用 `testPath("builtins", ...)`，测试结束清理）：8 个工具每个的正常路径 + 错误路径；write→read→edit 往返（edit 唯一匹配、失败不改文件）；grep 的 literal/ignoreCase/glob/context/limit；find 的 `**/*.json`/`*.txt`；ls 排序与目录后缀；bash `echo`（或 node -e 跨平台）；`createBuiltinTools(cwd)` 返回 8 个名字齐全且 `readOnly/concurrency` 标记正确；工具 `execute(args, {signal,cwd})` 的 signal 已中止时返回错误/尽快退出。
- 不改 `kernel_backend.js`（N 会把 `BUILTIN_TOOL_FACTORIES`/`loadPi()` 换成 `createBuiltinTools(cwd)`）。

---

## N. 集成（下一波，不在 L/M 范围）

1. `kernel_backend.js`：内置工具改用 `createBuiltinTools(cwd)`；gateway 改用 `runner.engine.modelGateway`（或 `createEngineModelGateway`）；删除 `loadPi`/`piModule`/`pi_adapter` 引用；`kernelEnabled()` 恒为 `true`。
2. `runner.js`：删除 pi 路径（`_createSession`、pi 扩展：hooks/cache/tool-accuracy/clamp 扩展工厂、`loadPi` import、`createHooksExtension` import）；`ensureSession` 只走 `_createKernelSession()`；`SUBAGENT_PREAMBLE` 仍导出（kernel_backend 用）；清理只被 pi 路径使用的 import（保留 kernel 路径仍用到的，如 `appendDeferredReminderToPrompt`、`PrefixCacheTracker/PrefixReusingCompactor` 若仅 pi 用则一并删）。
3. 删除 `src/engine/pi.js`；`src/config.js` 去掉 pi 相关候选路径/`PI_*` 环境变量注入（保留 `bootstrapEnv()` 函数名与数据目录重定向；`main.js` 调用点保留）；`src/api/server.js` 的 `kernelLabel/kernelVersion` 改为 `AgentFusion Kernel <KERNEL_VERSION>`（不再读 pi 包版本）；`scripts/build_portable.mjs` 移除 pi 打包步骤/允许列表里的 `@earendil-works/*` 说明；`package.json` 删除 `@earendil-works/pi-coding-agent`；lockfile 同步（能离线更新就更新，否则回报说明）。
4. 旧会话导入：`createKernelBackend` 创建**新** KernelSession 时，若 `runner.store?.listHarnessMessages(runner.sessionId)` 有历史 user/assistant 文本消息，则一次性导入为 message 条目（只取文本、跳过空内容；最多最近 N 条/总长上限；已导入过的 session 不重复——用 session metadata 标记 `seededFromHarness:true`；已有消息条目则跳过）。旧 pi JSONL 文件保留不动（只读回放）。加测试。
5. 测试更新：`tests/harness_core.test.mjs` 中 pi 专属断言（`harness.sr_*` 事件）改成 kernel 语义（子代理在 `task:` 会话/`kernel_tasks`），其余 pi e2e 必须在新内核下通过；`tests/kernel_harness_integration.test.mjs` 的 `kernelEnabled()` 开关测试改为恒 true；`models_discovery`/`provider_effort_matrix`/`chat_effort` 等如果因内核切换失败，修到通过（不要删测试断言，除确属 pi 内部实现细节的断言）；`tests/provider_runtime.test.mjs` 应原样通过。
6. 文档：README/`docs/HARNESS_ARCH.md`/`docs/INDEX.md` 更新为 kernel 内核说明（FUSION_KERNEL 不再是必需的开关；pi 不再依赖），`docs/KERNEL_REARCHITECTURE.md` 标注 P6 完成。
7. 验收：`rg -n "@earendil-works/pi" src package.json` 无结果（脚本/文档里如需保留历史说明可只留在 docs）；`npm test` 全量通过；`node src/main.js` 启动 smoke 简单检查（可选）。
