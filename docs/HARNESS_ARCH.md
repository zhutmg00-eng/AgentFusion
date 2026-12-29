# 单一 harness 架构（0.4.0）

0.4.0 推翻了旧版「群聊 / 群主分派 / 小群 / Chief / 私聊」的多智能体产品形态，改为**单一 harness + 原生 `subagent` 工具**：

- 每个任务（会话）只有一个主代理（主 harness），运行在一个持久的 **AgentFusion Kernel** 会话里（`src/kernel/`，P6 起为唯一内核；pi 依赖与 `FUSION_KERNEL` 开关都已移除）。
- 需要并行、隔离上下文或独立审查时，主代理调用原生工具 `subagent`；子代理作为内核任务（`kernel_tasks`）在各自隔离的 `task:<id>` 会话里运行，只把最终结果与用量返回主代理。
- 不再有房间成员、角色人设、群主分派、群文件 `file_id` 协议、小群或私聊。任务文件空间（`task_file_*`）仍保留，作为每个会话自己的附件与交付物存储。

## 1. 组成部分

| 模块 | 职责 |
| --- | --- |
| `src/kernel/` | 自研内核：`session/`（sqlite 持久会话树）、`model/`（`ModelGateway` + 自研协议适配器：OpenAI Chat 兼容 / Responses / Anthropic / 自定义回环）、`tools/`（自研内置工具 `read/write/edit/bash/powershell/grep/find/ls` 与执行器）、`turn/`（回合与重试）、`context/`（token 预算与压缩）、`guards/`（循环守卫、工具输出截断、审批闸门）、`task/`（`kernel_tasks` 子代理任务）、`mission/`（任务/交接台账与 Sprint Harness）。 |
| `src/harness/runner.js` | `HarnessRunner` 组装主代理提示、工具策略和思考强度，将原生事件映射到时间线和指标，返回当前回合结果。 |
| `src/harness/kernel_backend.js` | 连接内核会话、模型网关和工具表，为主任务和子任务装配执行器，按需接入任务与 mission 账本，并负责旧会话历史的一次性导入。 |
| `src/harness/kernel_subagent_tool.js` | 将委派转换为持久任务，处理交接包与子任务事件。计划式构建经 `kernel_sprint_runner.js` 接入 Sprint Harness。 |
| `src/harness/session.js` | `HarnessSession`：一个任务。持有消息时间线、任务文件空间、主 runner、子代理运行记录与状态机（`idle → queued → running → ready / attention / interrupted / accepted`）；把事件分为持久化事件与临时流式事件。 |
| `src/harness/manager.js` | `HarnessManager`：会话注册表；启动时从 SQLite 恢复会话（`queued/running` 恢复为 `interrupted`）。 |
| `src/harness/subagent.js` | 共用的工具描述和独立回调接口，支持 `single`（`{agent, task}`）、`parallel`（`{tasks:[...]}`，最多 8 个任务、最多 4 并发）、`chain`（`{chain:[...]}`，`{previous}` 引用上一步结果）。 |
| `src/harness/agents.js` | 子代理档案（agent profile）：内置 `worker` / `explore` / `reviewer` / `researcher`，并发现 `<DATA>/.fusion/agents/*.md` 与 `<project>/.fusion/agents/*.md`。 |
| `src/harness/presets.js` | 任务方式预设：只配置这同一个 harness 的提示、只读约束、禁用的工具集、可用子代理白名单等，不是「一组角色」。 |
| `src/harness/files.js` | 任务文件空间 `FileSpace`：`<DATA>/harness/files/<sessionId>/`，稳定 8 位十六进制 `file_id`，有界分页读取与近 `file_id` 纠错提示。 |
| `src/harness/tools.js` | 模型可调用的自定义工具：`task_file_list/read/save/move`、`skill_list/invoke`、`memory`（`session` / `global` 作用域）。 |
| `src/api/server.js` | HTTP 面：`/api/presets`、`/api/agents`、`/api/sessions*`、`/api/thread/:id/events`、`/api/events`（SSE）以及保留的基础设施路由（审批、记忆、技能、MCP、插件、自动化、项目、设置、模型）。 |

### 当前运行路径

```mermaid
flowchart TD
  UI[HTTP 与 SSE] <--> HS[HarnessSession · 时间线与状态]
  HS --> HR[HarnessRunner · 会话策略与指标]
  HR --> KB[KernelBackend · 装配依赖]
  KB --> TR[TurnRunner · 逐步执行]
  TR --> CT[KernelSession · 快照与压缩]
  TR --> MS[runModelStep · 流与重试]
  MS --> MG[ModelGateway · 协议适配]
  CT -->|需要摘要时| MG
  TR --> PB[prepareToolBatch · 整批检查]
  PB --> EX[ToolExecutor · 审批与执行]
  EX -->|普通工具| Tool[内置工具与扩展]
  EX -->|subagent| D{委派方式}
  D -->|普通任务| TM[TaskManager · 调度与取消]
  D -->|计划式构建| SP[SprintHarness · 规划、生成与评估]
  SP --> TM
  TM --> TK[TaskRunner · 任务上下文与权限]
  TK -->|独立会话| TR
  TR -. TurnEvent 与 TurnResult .-> KB
```

图中子任务复用同一套回合代码，每个任务都有独立的实例。叶子任务的工具注册表排除二次委派和父会话的交付物写入工具。主会话可以继续用 `task_file_save` 交付。

### 事实来源与故障处理

| 边界 | 运行规则 | 回归测试 |
| --- | --- | --- |
| 回合与界面 | `TurnEvent` 驱动实时展示。最终状态取自 `TurnResult`。取消进入 `interrupted`，错误进入 `attention`，保留本轮部分输出。 | `kernel_harness_integration`、`kernel_turn` |
| 模型与工具 | 模型首次输出前可以重试瞬时错误。Chat 必须返回 `finish_reason` 或 `[DONE]`，Responses 必须返回终态，Anthropic 必须返回 `message_stop`。意外断流不能执行半截调用。 | `kernel_model`、`kernel_provider_transport` |
| 批次与历史 | 执行前检查参数、ID 和 32 个调用的上限。整批被拒后最多重新生成两次。已进入执行器的批次发生异常时逐项记录错误，不自动重放可能有副作用的操作。 | `kernel_turn`、`kernel_tools` |
| 上下文与计量 | `usage_sample.usage` 是回合累计，`stepUsage` 和 `request_usage` 是单次请求。压缩使用当前分支同一模型最近一步的实测值和当前估算值。保留区向前扩展至完整工具批次。取消或分支移动时丢弃正在生成的旧摘要。 | `kernel_context` |
| 任务与调度 | 每个主会话绑定一个调度器。并发位和活动任务上限按调度器计算。排队期间可直接取消。任务耗尽正常步数后另留一步，只能提交文字报告。 | `kernel_task`、`kernel_p2p3_integration` |
| 任务账本与续跑 | 持久化 `lastHarnessTurn`，重建主代理时继续递增。续跑沿用已同意的验收契约，评估编号接续上一次已入账的尝试。生成与评估记录通过 run ID 关联。 | `kernel_mission_integration`、`kernel_sprint_harness`、`kernel_sprint_integration` |

`KernelSession.modelSnapshot()` 只读取最近摘要及其保留范围。常规步骤共用一份快照，只有摘要写入或分支变化才重读。`getBranch()` 仍可回溯完整分支。压缩测试固定了一个 64 条记录的样例，构造请求只读其中 4 条。

对外的 HTTP、SSE 和 SQLite 表结构保持兼容。直接订阅内部 `KernelBackend.subscribe()` 的代码需消费原生 `TurnEvent` 和 `compaction_end`。自演进路线中的提案、回放与发布机制仍独立于这条执行路径。

## 2. 子代理（原生 `subagent` 工具）

- **隔离**：每个子代理是一个独立的内核任务，拥有自己的 `task:<id>` 会话与上下文窗口，看不到主对话，接收任务说明及结构化交接包。
- **叶子**：子代理永远不会得到 `subagent` 工具，委派不会递归；也不能写任务文件（`allowTaskFileWrite: false`）。
- **工具白名单**：`explore` / `reviewer` / `researcher` 只拿到 `read, grep, find, ls, task_file_list, task_file_read, skill_list, skill_invoke`，并在 `readOnly` 约束下再被 `MUTATING_TOOLS` 过滤；`worker` 继承主代理工具面。子代理的审批身份是 `botId = run_id`，智能模式下 `subagent` / `task_file_*` / `memory` 自动放行，危险操作仍走审批。
- **三种模式**：`single`、`parallel`（工作池，最多 `SUBAGENT_LIMITS.maxConcurrency = 4` 并发、`maxTasks = 8` 个任务；父回合中止时未启动的任务得到明确的 `aborted` 条目）、`chain`（后一步任务可用 `{previous}` 引用前一步结果；没有占位符时自动附上一步结果；某步失败则后续标记 `skipped` 并停止）。
- **失败语义**：子代理失败/抛错时保留已产出的部分文本与错误信息，工具结果 `isError: true`；并行任务互不取消。
- **上限**：单个任务结果 50 KB、总输出 120 KB、单个 `task` 12,000 字符、活动日志 200 条（流式文本/思考增量不进入活动日志）。
- **用量**：子代理返回的用量对象由 `sumPiUsage` 求和作为 `subagent` 工具调用的 `usage`；子代理每次运行同时以 `bot_id: "subagent"` 记入用量统计，并在会话快照的 `usage.subagents` 汇总。内核任务自己的用量记在 `kernel_tasks` 行上。

### 子代理档案

`<DATA>/.fusion/agents/*.md`（用户级）与 `<project>/.fusion/agents/*.md`（项目级，后加载覆盖同名）的 frontmatter：

```markdown
---
name: scout
description: 只读侦察
tools: read, grep, find, ls, task_file_list, task_file_read
model: deepseek-flash        # 可选，省略时继承主代理
thinking_level: high         # 可选
read_only: true              # 可选，硬性只读
---
你是 scout……
```

`tools: all` 表示继承主代理工具面（仍受预设禁用与只读约束）。

## 3. 任务方式预设

| key | 名称 | 只读 | 可用子代理 | 说明 |
| --- | --- | --- | --- | --- |
| `collaborate` | 协作执行 | 否 | 全部 | 默认；直接读写项目文件并可用 `subagent` 并行推进 |
| `document` | 文档交付 | 否 | `explore` / `researcher` / `reviewer` | 禁用 `exec`、`file_write`；用 `task_file_save` 保存交付文档 |
| `review` | 资料审阅 | 是 | `explore` / `reviewer` / `researcher` | 禁用 `exec`、`file_write`、`mcp`、`plugins`、`web`；交付审阅报告 |
| `research` | 深度调研 | 是 | `researcher` / `explore` / `reviewer` | 追加内置 deep-research 调研流程；常用 `subagent` 并行委派 `researcher` |
| `operate` | 桌面操作 | 否 | 无 | 禁用 `exec`、`file_write`；启用浏览器/桌面自动化工具（仍需审批） |

只读预设仍允许主代理用 `task_file_save` 把交付物写入会话自己的任务文件空间；它只阻止修改项目源码（`write` / `edit` / `bash` / `powershell`）。

## 4. 事件模型

| 类型 | 例子 | 是否写入 SQLite |
| --- | --- | --- |
| 会话事件 `session.<id>.*` | `created`、`message`、`state_changed`、`updated`、`turn_started`、`turn_completed`、`approval_requested`、`approval_resolved`、`file_saved`、`file_moved`、`file_removed`、`deleted` | 是（`thread_id = session:<id>`） |
| harness 事件 `harness.<runnerKey>.*` | `turn_started`、`request_usage`、`context_compacted`、`tool_invoked`、`tool_result`、`tool_blocked`、`tool_accuracy`、`cache_checked`、`approval_*` | 是（`runnerKey` 为主代理 `main` 或子代理 `run_id`） |
| 临时事件 `session.<id>.turn_event` | `start`、`stream`（约 110ms / 600 字符合批的文本/思考增量，子代理增量带 `run_id`）、`text_segment`、`tool_start`、`tool_update`、`tool_end`、`subagent_started`、`subagent_activity`、`subagent_finished`、`usage_sample`、`compacted`、`retry` | 否（`seq: null`、`ephemeral: true`），仅通过 SSE 实时下发 |

SSE `/api/events` 对持久化事件写 `id: <seq>`，对临时事件不写 `id`，因此重连补发与线程回放（`GET /api/thread/session:<id>/events`）始终有界。

## 5. 保留与移除

**保留**：模型连接与运行时、审批分层（地板/三态缓存/熔断/审计）、工具集（`resolveToolsets`）、技能与守卫/遥测/提案、记忆、hooks、MCP 与插件、桌面自动化、项目绑定与文件浏览、用量/性能/上下文监控、更新检查、C 盘隔离审计。

**移除（HTTP 与界面均不再暴露，旧模块文件已删除）**：`/api/rooms*`、`/api/rooms/:id/messages|say|abort|context`、`/api/bots*`、`/api/avatars*`、`/api/dms*`、`/api/dm/*`、`/api/workbench/tasks*`、`/api/task`、Chief/群主/私聊/成员/小群/群证据接口。旧版 `src/rooms/*`、`src/dm/`、`src/engine/bot.js`、`chief.js`、`archetypes.js`、`src/skills/learn.js`、`judge.js`、前端 `store.js`、`avatars.js`、`views/` 与旧 CSS 已从仓库删除（`context_monitor.js` 移入 `src/harness/` 继续为上下文面板服务）；历史 `rooms`/`bots`/`dm`/`notices` 数据表保留在 Store 中以便旧数据库仍可打开。

## 6. 前端

`web/` 是无构建的 ESM 单页应用：左侧会话列表与项目筛选，主区为工作台（任务方式、目标、附件、项目、思考强度）与会话视图（时间线、工具行、子代理卡片、实时流式文本、审批卡片、继续对话、停止、验收），右侧检查器显示任务文件与上下文用量。状态由 `/api/sessions*` 快照驱动，实时增量来自 SSE `turn_event`。

## 7. 测试

- `tests/harness_core.test.mjs`：子代理档案、预设工具面、任务文件空间分页、`subagent` 三模式/失败/中止/上限、审批分类、Store 往返、会话状态机、错误/中止/看门狗，以及一个离线真实内核会话（mock LLM HTTP）的端到端委派测试（子代理落成 `kernel_tasks` 行与 `task:<id>` 会话）。
- `tests/kernel_*.test.mjs`：内核自身（会话存储、模型网关与协议适配器、内置工具、回合、上下文压缩、守卫、任务、mission、Sprint Harness）与 harness 集成测试；`tests/kernel_legacy_import.test.mjs` 覆盖旧会话历史的一次性导入。
- `tests/harness_api.test.mjs`：`/api/presets`、`/api/agents`、`/api/health`、`/api/sessions*` 的校验/去重/文件/交付物下载/上下文/消息/验收/删除、重启恢复、审批与记忆的 `session_id` 别名，以及旧群聊路由返回 404。
- 既有测试中与旧群聊形态绑定的用例（上下文监控、深度调研、任务用例、思考强度、HTTP 边界、历史回放等）已改写为会话语义；其余基础设施测试不变。
