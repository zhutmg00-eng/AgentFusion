# 单一 harness 架构（0.4.0）

0.4.0 推翻了旧版「群聊 / 群主分派 / 小群 / Chief / 私聊」的多智能体产品形态，改为**单一 harness + 原生 `subagent` 工具**：

- 每个任务（会话）只有一个主代理（主 harness），运行在一个持久的 pi `AgentSession` 里。
- 需要并行、隔离上下文或独立审查时，主代理调用原生工具 `subagent`；子代理在各自隔离的 pi 会话里运行，只把最终结果与用量返回主代理。
- 不再有房间成员、角色人设、群主分派、群文件 `file_id` 协议、小群或私聊。任务文件空间（`task_file_*`）仍保留，作为每个会话自己的附件与交付物存储。

## 1. 组成部分

| 模块 | 职责 |
| --- | --- |
| `src/harness/runner.js` | `HarnessRunner`：一个持久 pi `AgentSession`（主代理或子代理）。组装系统提示、工具面、hooks 审批、缓存优化、工具准确度与输出溢出保护；把 pi 事件映射成统一 turn 事件；实现 `_spawnChild` 创建子代理 runner。 |
| `src/harness/session.js` | `HarnessSession`：一个任务。持有消息时间线、任务文件空间、主 runner、子代理运行记录与状态机（`idle → queued → running → ready / attention / interrupted / accepted`）；把事件分为持久化事件与临时流式事件。 |
| `src/harness/manager.js` | `HarnessManager`：会话注册表；启动时从 SQLite 恢复会话（`queued/running` 恢复为 `interrupted`）。 |
| `src/harness/subagent.js` | 原生 `subagent` 工具：`single`（`{agent, task}`）、`parallel`（`{tasks:[...]}`，最多 8 个任务、最多 4 并发）、`chain`（`{chain:[...]}`，`{previous}` 引用上一步结果）。 |
| `src/harness/agents.js` | 子代理档案（agent profile）：内置 `worker` / `explore` / `reviewer` / `researcher`，并发现 `<DATA>/.fusion/agents/*.md` 与 `<project>/.fusion/agents/*.md`。 |
| `src/harness/presets.js` | 任务方式预设：只配置这同一个 harness 的提示、只读约束、禁用的工具集、可用子代理白名单等，不是「一组角色」。 |
| `src/harness/files.js` | 任务文件空间 `FileSpace`：`<DATA>/harness/files/<sessionId>/`，稳定 8 位十六进制 `file_id`，有界分页读取与近 `file_id` 纠错提示。 |
| `src/harness/tools.js` | 模型可调用的自定义工具：`task_file_list/read/save/move`、`skill_list/invoke`、`memory`（`session` / `global` 作用域）。 |
| `src/api/server.js` | HTTP 面：`/api/presets`、`/api/agents`、`/api/sessions*`、`/api/thread/:id/events`、`/api/events`（SSE）以及保留的基础设施路由（审批、记忆、技能、MCP、插件、自动化、项目、设置、模型）。 |

## 2. 子代理（原生 `subagent` 工具）

- **隔离**：每个子代理是一个独立的 `HarnessRunner`（`role: "subagent"`），拥有自己的 pi 会话文件与上下文窗口，看不到主对话，只拿到 `task` 文本。
- **叶子**：子代理永远不会得到 `subagent` 工具，委派不会递归；也不能写任务文件（`allowTaskFileWrite: false`）。
- **工具白名单**：`explore` / `reviewer` / `researcher` 只拿到 `read, grep, find, ls, task_file_list, task_file_read, skill_list, skill_invoke`，并在 `readOnly` 约束下再被 `MUTATING_TOOLS` 过滤；`worker` 继承主代理工具面。子代理的审批身份是 `botId = run_id`，智能模式下 `subagent` / `task_file_*` / `memory` 自动放行，危险操作仍走审批。
- **三种模式**：`single`、`parallel`（工作池，最多 `SUBAGENT_LIMITS.maxConcurrency = 4` 并发、`maxTasks = 8` 个任务；父回合中止时未启动的任务得到明确的 `aborted` 条目）、`chain`（后一步任务可用 `{previous}` 引用前一步结果；没有占位符时自动附上一步结果；某步失败则后续标记 `skipped` 并停止）。
- **失败语义**：子代理失败/抛错时保留已产出的部分文本与错误信息，工具结果 `isError: true`；并行任务互不取消。
- **上限**：单个任务结果 50 KB、总输出 120 KB、单个 `task` 12,000 字符、活动日志 200 条（流式文本/思考增量不进入活动日志）。
- **用量**：子代理返回的 pi `Usage` 由 `sumPiUsage` 求和作为 `subagent` 工具调用的 `usage`；子代理每次运行同时以 `bot_id: "subagent"` 记入用量统计，并在会话快照的 `usage.subagents` 汇总。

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

- `tests/harness_core.test.mjs`：子代理档案、预设工具面、任务文件空间分页、`subagent` 三模式/失败/中止/上限、审批分类、Store 往返、会话状态机、错误/中止/看门狗，以及一个离线真实 pi 会话（mock LLM HTTP）的端到端委派测试。
- `tests/harness_api.test.mjs`：`/api/presets`、`/api/agents`、`/api/health`、`/api/sessions*` 的校验/去重/文件/交付物下载/上下文/消息/验收/删除、重启恢复、审批与记忆的 `session_id` 别名，以及旧群聊路由返回 404。
- 既有测试中与旧群聊形态绑定的用例（上下文监控、深度调研、任务用例、思考强度、HTTP 边界、历史回放等）已改写为会话语义；其余基础设施测试不变。
