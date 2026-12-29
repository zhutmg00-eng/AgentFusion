# AgentFusion 内核重构 · 技术路线设计

> 日期：2026-12-28 ｜ 状态：**P0–P6 已全部完成**（P6 2026-12-29：内核成为唯一默认路径，pi 依赖/加载/扩展胶水已删除，`FUSION_KERNEL` 开关不再需要）
> 参考源码：[yetone/alma](https://github.com/yetone/alma) `main` @ `32a1423`（2026-12-28）
> 设计图：[架构图](kernel-rearchitecture.svg)（[PNG](kernel-rearchitecture.png)）· [路线图](kernel-roadmap.svg)（[PNG](kernel-roadmap.png)）
>
> **落地现状（P6 之后）**：`src/kernel/` 是唯一内核——会话存储（node:sqlite）、`ModelGateway` + 自研协议适配器（`model/adapters/`，无 pi）、自研内置工具（`tools/builtins/`：`read/write/edit/bash/powershell/grep/find/ls`）、回合/上下文压缩/守护/任务（`kernel_tasks`）/mission/Sprint Harness；`HarnessRunner.ensureSession()` 只走 `src/harness/kernel_backend.js`，`src/engine/pi.js` 与 `@earendil-works/pi-coding-agent` 依赖已删除，`package.json` 不再有 pi。
> **当前实现与运行图**见 [单一 Harness 架构](HARNESS_ARCH.md#当前运行路径)，包括原生事件、压缩边界、取消和续跑语义。
> 各阶段契约：`KERNEL_P1_CONTRACT.md`、`KERNEL_P2_P3_CONTRACT.md`、`KERNEL_P4_P5_CONTRACT.md`、`KERNEL_P6_CONTRACT.md`。
>
> 下文 §1–§4 保留为**设计期快照**（描述当时的 pi 现状与迁移计划）；其中提到的 `FUSION_KERNEL` 开关、pi 扩展胶水、pi 打包步骤都已随 P6 移除。

本文只借鉴 Alma 的**自有 agent harness**：`server-go/internal/turns` 的原生回合运行时、`electron/tools/task*` 的子代理任务运行时、Crew/Mission 账本与 `missionHarness`（Sprint Harness）。**不涉及 herdr**、ACP 外部代理、Native UI、i18n 等其它模块。

---

## 0. 结论（先看这里）

1. **pi 只适合做“最小循环内核”，继续往上堆扩展已经不划算。** 当前 AgentFusion 的回合执行、会话树、压缩、重试都在 pi 的 `AgentSession` 里；hooks、缓存优化、工具准确度、输出截断、只读守卫全部靠 pi 扩展事件挂钩（`src/harness/runner.js` 里的 `createHooksExtension` / `createCacheOptimizerExtension` / `createToolAccuracyExtension` / guard / clamp 扩展）。控制权在外部，每加一个能力都在对抗 pi 的事件模型。
2. **Alma 的 harness 不是“更强的循环”，而是三层分明：Turn 运行时（一步）→ Task 运行时（一个子任务）→ Mission / Sprint Harness（一个可验证的交付）。** 它的价值在于：回合健壮性（看门狗、续推、截断修复）、上下文可控（用量驱动压缩 + 防抖动）、子任务持久化（后台、插话、恢复、TaskOutput）、以及“规划→契约→生成→独立评测→确定性判分”的闭环。这正好补上 pi 缺的、也是我们自演进路线缺的。
3. **重构走“外壳不变、内核替换”的绞杀者路线**：`HarnessManager → HarnessSession → HarnessRunner` 对外签名、HTTP/SSE 契约、UI 第一阶段全部不动；新增 `src/kernel/`，用 `FUSION_KERNEL=0/1` 并存旧 pi 路径与新内核，按 P0–P6 逐阶段验收与回退。模型传输（`ModelGateway`）第一阶段用适配器包装现有 `ModelRuntime`，最后一阶段再自研并移除 pi 依赖。
4. **分七个阶段**：P0 设计冻结 → P1 Kernel 最小闭环（Session + Turn + Tools）→ P2 上下文与压缩 → P3 Task 运行时 → P4 Mission 账本 / Handoff → P5 Sprint Harness → P6 去 pi 默认切换。P4/P5 是编排支线，可在另一个 worktree 与 P6 并行；关键路径是 P0→P1→P2→P3→P6。

---

## 1. 现状：pi 内核为什么不够

### 1.1 当前架构（代码事实）

| 层 | 位置 | 说明 |
| --- | --- | --- |
| 入口 | `src/main.js` | 动态加载模块（pi 要求在加载前 `config.bootstrapEnv()`） |
| 模型 | `src/engine/pi.js`、`src/engine/runtime.js` | 加载 `@earendil-works/pi-coding-agent@1.5.0` bundle；用 pi `ModelRuntime` 建模型目录/凭据/流式传输，代理出一个锁定的 gateway fetch |
| 会话 | `src/harness/runner.js` | `HarnessRunner` 持有一个持久 pi `AgentSession`：`createAgentSession({ modelRuntime, tools, customTools, resourceLoader, ... })`；`session.prompt()` 跑回合，`session.subscribe()` 映射事件 |
| 扩展胶水 | 同上 | hooks 审批、只读守卫、缓存优化、工具准确度、输出 clamp 全部是 pi 扩展（`api.on("tool_call" | "tool_result" | "before_provider_request" | "provider_stream_event")`） |
| 子代理 | `src/harness/subagent.js` | 单个 `subagent` 工具：`single` / `parallel`（≤8 任务、≤4 并发）/ `chain`；每个子代理是独立 `HarnessRunner` + pi 会话，**本轮工具调用内同步等待**，结果拼接返回 |
| 任务/会话状态 | `src/harness/session.js`、`src/harness/manager.js` | `HarnessSession` 状态机 `idle → queued → running → ready / attention / interrupted / accepted`；时间线、任务文件空间、事件（持久化 + 临时流） |
| 基础设施 | `src/hooks.js`、`src/approval.js`、`src/toolsets.js`、`src/skills.js`、`src/memory.js`、`src/mcp/`、`src/plugins/`、`src/automation/` | 审批地板/缓存/熔断/审计、工具集、技能、记忆、MCP、插件、浏览器/桌面工具 |
| 前端 | `web/`（无构建 ESM）、`desktop/`（Electron 壳） | 时间线、工具行、子代理卡片、审批卡片、检查器；SSE 增量 |

### 1.2 结构性局限（不是 bug，是内核边界造成的）

1. **回合循环不可控**：step 预算、看门狗、自动续推、截断工具调用重试、错误分类与 fallback、steering 队列，全在 pi 内部；我们只能通过扩展在边上旁听/改写。`runner.js` 目前只能对 `message_update` / `message_end` / `tool_execution_*` / `auto_retry_start` 做映射。
2. **会话事实来源双份**：pi 用 JSONL 会话树，我们用 SQLite 存事件/时间线；两套状态需要对齐，压缩、分支、回放只能听 pi 的。
3. **压缩是黑盒**：只能在 `.pi/settings.json` 里写策略、事后读 `compaction_end`；不能做“用量锚定的压缩决策、防抖动、保留尾部、把压缩写成可审计条目”。
4. **子代理是一次性函数调用，不是任务**：没有持久任务记录，没有后台运行、超时提升、`TaskOutput` 等待、运行中插话（send）、停止、恢复（resume），也没有“完成后自动唤醒父会话”。并发与链式只是当前工具的参数语法。
5. **没有“跨多次子任务”的编排层**：没有 mission / run / handoff 账本，没有交接包，没有“规划→契约→生成→独立评测→重试/续跑”的闭环；这正是我们三条长期任务（自演进 harness、开源 harness 架构报告、竞品跟进）最缺的能力。
6. **升级与调试受制于人**：pi 是外部依赖，事件名、扩展 API、内部状态（`session.agent.state`、`routedModel` 等）都可能随版本变化；出错时栈跨进 pi bundle，排查困难。

---

## 2. Alma harness 拆解（只取可借鉴部分）

### 2.1 分层总览

| 层 | Alma 源码（`@32a1423`） | 职责 |
| --- | --- | --- |
| Turn 运行时 | `server-go/internal/turns/runner.go`、`native.go`、`compaction*.go`、`compact_decide.go`、`runlimits.go`、`watchdog.go`、`steerfold*.go`、`retry*.go` 等 | 一个回合的 streamText 循环：模型调用、步循环、工具执行（原生 Go 快路径 + Node 桥）、流式事件、看门狗、steering、自动续推、压缩决策、用量与 tracing |
| Task 运行时 | `electron/tools/task.ts`、`taskSchema.ts`、`taskManager.ts`、`taskOutput.ts`、`taskResolve.ts`、`foregroundTaskPromotion.ts`、`subagentControl.ts`、`subagentCompaction.ts`、`subagentResume*.ts`、`subagentStreaming.ts`、`allocator/agentExecutor.ts`；Go 侧 `native_task.go`、`task_run.go`、`task_setup.go`、`task_finish.go`、`subagent.go` | 持久任务记录、子代理循环、后台/提升、等待、插话、停止、续跑、预算、工具白名单、进度流 |
| 专家档案 | `electron/tools/managedAgents.ts`、`shared/lib/managedAgents.ts` | 7 个内置专家（designer / product-manager / developer / researcher / operator / planner / evaluator），支持自定义档案；role brief、focus、delegatesTo、model、reasoning_effort |
| Crew / Mission 账本 | `shared/lib/agentCrew.ts`、`electron/tools/agentCrewService.ts`、`server-go/internal/agentcrew/*`、`server-go/internal/tasks/*` | mission（线程 + 根消息）→ run → handoff；状态刷新、时间线、交接包归一化 |
| Sprint Harness | `electron/tools/missionHarness.ts`、`harnessPrompts.ts`、`harnessGrading.ts`、`harnessArtifacts.ts` | 阶段机：planning → generating → evaluating → completed/failed；Planner / Generator / Evaluator 编排；确定性判分；产物落盘；续跑 |
| 工具与安全 | `electron/tools/toolHooks.ts`、`toolCallRepair.ts`、`outputBudget.ts`、`overflowStore.ts`、`readOverflowArchive.ts`、`native*`、`server-go/internal/turns/repeatcall.go`、`runaway.go` | hooks、参数修复、输出预算/溢出归档、重复调用检测、失控保护 |
| 上下文 | `compact_decide.go`、`compaction.go`、`compaction_*.go`、`cutshort_compaction.go`、`promptcache.go`、`tokenlimit_local.go`、`subagent_compact_gate.go` | 回合前压缩决策、步间压缩、摘要、保留尾部、防抖动、缓存控制、子代理压缩门 |

### 2.2 必须借鉴的机制（逐条）

#### A. Turn 运行时：让回合“跑得完、停得下、不空转”

- **状态机 + 步预算**：`runner.go` 的 `maxSteps = 100`；`maxGenerationTime = 4h` 总看门狗；`stepsTimeout / fenceTimeout / traceTimeout / bridgeCallTimeout` 各有上限；工具活动会重置静默看门狗（`Activity`）。
- **同气泡自动续推**：`shouldAutoContinue` 判定 `tool-calls` / `length` / 调用多于结果 / 截断等情形自动继续；`defaultAutoContinue = 10` 封顶。
- **空转与截断修复**：`announcedNextStep` 识别“说要做却不调用工具”（“我来看一下：”“Let me check…”）并发 nudge，`maxAnnouncedContinues = 4`；`brokenLeakNudge` 处理把工具调用写成破碎文本标记，最多 2 次；工具调用被上游截断连续重试最多 2 次（`maxCutOffContinues`），并给出可操作的收尾文案。
- **Steering / 同回合插入**：`SteerTurn` 把用户新消息在下一次模型调用前折入当前回合，而不是另起回合。
- **原生工具快路径 + 回退桥**：`native.go` 对常见成功路径（Read/Write/Edit/Grep/Glob 等）在 Go 内完成，其余交回 Node。设计启示：工具执行器要做“能力分层 + 回退”，而不是把一切塞进一个函数。
- **逐 step 记账**：`stepmsgs.go` / `stepusage.go` / `trace.go` 把每步 token、finish reason、工具名记入 tracing（`agent_op_traces`），API 侧可回放。

#### B. 上下文压缩：默认自动，决策可解释

- **回合前决策**（`compact_decide.go`）：结合上一次实测 usage、自那以后追加内容的“锚定估算”、wire/估算比值、摘要后启发式、反抖动状态机、保留索引与 churn guard；返回 `{shouldCompact, wireRatio, rememberWireRatio, thrash, logs}`，状态留在 Node。
- **步间压缩**：`MIN_STEPS_BETWEEN_COMPACTIONS = 2`；摘要调用不流式，用 `compactionHeartbeatEvery = 5s` 维持看门狗；压缩结果作为条目持久化并广播。
- **子代理压缩**：单独的 gate（`subagent_compact_gate.go`），子代理在自己的上下文中独立压缩。
- **设计启示**：压缩必须是“决策（纯函数/可测）→ 摘要调用 → 写入压缩条目 → 重建模型消息”四步，而非在循环里偷偷替换历史。

#### C. Task 运行时：子代理是“任务”，不是一次函数调用

- **Task 工具入参**（`taskSchema.ts` / `task.ts`）：`description`（3–5 词）、`prompt`、`subagent_type` 或 `agent_id`（或 `handoff.harness.enabled`）、`model`、`reasoning_effort`、`resume`、`run_in_background`、`max_steps`（10–500，默认 100）、`handoff`。
- **持久任务记录**（`taskManager.ts`）：状态 `created/resumed/running/completed/failed`，含结果、错误、时间戳；`max_steps` 到达时注入 `finalReportNudge` 要求写最终报告，而不是静默截断。
- **前台/后台**：`run_in_background: true` 立即返回任务 id；前台调用可被**超时提升**为后台（`foregroundTaskPromotion.ts`），等待中的用户新消息也会让等待提前返回并提示“任务仍在运行”。
- **控制面**：`TaskOutput(task_id, block, timeout)` 阻塞/非阻塞取结果；`subagent send` 在运行中发消息（模型下一步前读到）、`subagent stop` 停止、`subagent list` 看真实状态；**运行中不可 resume，已完成/中断才可 resume**（`taskResume` 语义 + 明确文案）。
- **对抗遗忘与空转**：子代理有独立上下文、独立压缩门、工具白名单（`SUBAGENT_TOOL_SETS`）、泳道/档案系统提示；叶子约束（子代理不递归）。
- **解释一件事**：Alma 的 `parallel` 不是工具参数，而是“同一消息里发多个 Task 调用”，由图执行层并行调度；我们的 `subagent` 工具保留现有 `single/parallel/chain` 语法作为语法糖，底层落到任务运行时。

#### D. Handoff 包：委派要有结构

`shared/lib/agentCrew.ts` 定义 `AgentHandoffPacket`：

```ts
{ goal, context[], constraints[], deliverable, acceptanceCriteria[], artifactRefs[], writeBack: 'summary'|'artifact'|'decision'|'patch' }
```

- 没填的字段有合理默认（goal 回退到 description，context 回退到 prompt 摘要等）；
- **关键教训**（`taskHandoffPrompt.ts` 注释）：交接包曾只存账本不给模型，导致约束/验收标准丢失。现在 `taskPromptWithHandoff()` 把 `<handoff>…</handoff>` 直接拼进子代理的 prompt（服务端 Go 也写同样文本）。**我们必须在 P4 一开始就做成“既入账、又入 prompt”。**

#### E. Mission / Crew 账本：可追踪、可回放

表结构（SQLite，Drizzle）：

| 表 | 关键字段 |
| --- | --- |
| `agent_missions` | `thread_id`、`root_message_id`、`title`、`objective`、`status`（running/blocked/completed/failed）、`shared_summary`、`harness_mode`、`spec_artifact_path`、`max_iterations`、`current_phase`、`current_sprint_id` |
| `agent_runs` | `mission_id`、`task_id`（唯一）、`agent_id/name`、`parent_run_id`、`spawned_by_handoff_id`、`execution_mode`、`model`、`status`、`input_summary`、`output_summary`、`harness_role`、`sprint_id`、`attempt_number` |
| `agent_handoffs` | `mission_id`、`from_run_id`、`to_agent_id/name`、`to_run_id`、`status`（created/accepted/completed/failed/cancelled）、`packet`（JSON）、`result_summary` |
| `mission_sprints` | `mission_id`、`sprint_number`、`title`、`description`、`agent_id`、`status`（pending/active/passed/failed/skipped） |
| `sprint_contracts` | `sprint_id`、`version`、`criteria`（JSON）、`negotiation_log`、`status`（draft/agreed/superseded） |
| `sprint_evaluations` | `sprint_id`、`contract_id`、`attempt_number`、`generator_run_id`、`evaluator_run_id`、`grades`（JSON）、`overall_passed`、`feedback_summary` |

- `registerTask`（Node 的 `agentCrewService.ts` / Go 的 `internal/agentcrew`）在**每次 Task 调用**时：`getOrCreateMission(threadId, rootMessageId)` → 建 handoff → 建 run → handoff 置 `accepted`；若该 task 已有 run，则更新而不是重复插入。
- 完成/失败时 `syncTaskResultToCrew` 更新 run 与 handoff，并 `refreshMissionStatus`：有 running/queued 则 running；有 failed/cancelled 则 failed；全部 completed 才 completed。
- 这套账本同时是 UI Crew 时间线的数据源。

#### F. Sprint Harness：把“完美”变成可验证的闭环

- **严格 opt-in**：`handoff.harness.enabled` 只在用户明确要求计划式/分阶段/正式验收时启用；提示词明确写“不要因为任务看起来大就自动启用”、“不要把 harness/sprints/contracts 这些内部词说给用户”。`harness mode` 时主代理**前台等待**它在群里/线程里跑完（后台完成时若线程空闲可自动唤醒）。
- **阶段机**：`planning → generating → evaluating → completed/failed`；每次推进都 `updateMissionPhase`（带 `current_sprint_id`）+ `emitProgress`（`HarnessProgressEvent`：`phase/detail/sprintNumber/attemptNumber`）+ 失败即 `status = failed`。
- **Planner**（`harnessPrompts.ts#buildPlannerPrompt`）：
  - 写 `<missionDir>/sprints.json`（3–10 个 sprint，每个含 `number/title/description/agent_id/criteria[]`），再输出一份给人看的 spec 摘要（我们另存 `spec.md`）。
  - 每条 criterion：`id/description/threshold(默认 70-80)/weight/source`。
  - **不可谈判的规则**：用户明确给出的验收标准必须原文拷贝、标 `source: "user"`，不可弱化/改写；不能把必败条件换成“记录失败即可通过”；planner 追加的 criterion 必须标 `source: "planner"` 且少而克制；只有一条明确标准时就只写一条，不许凑数。
  - sprint 要小（每个 5–15 个文件改动），第一个 sprint 是地基。
  - 用 `agentCatalog` 给每个 sprint 指派最匹配的专家（默认 developer）。
- **Generator**（`buildGeneratorPrompt`）：拿到 spec 路径、contract 路径、上一次评估路径（如有）；上一次失败的 criteria 列在 “FIX THESE”，已通过列在 “DO NOT REGRESS”，附评估摘要；要求自检后交付。
- **Evaluator**（`buildEvaluatorPrompt`）：与生成者**完全分离**；不信任生成者的自述；每条 criterion 必须读代码、跑至少一条验证命令、留下具体证据、打 0–100 分，`score >= threshold` 才算过；空证据=0 分；“看起来没问题”不算过；无法验证=0 分并说明；`(USER-STATED)` 条目按字面判定，不得重解释/弱化。
- **确定性判分**（`harnessGrading.ts`）：
  - 判定结果由代码按 contract 计算，**不采用报告里的 `overallPassed` 作为真相**；
  - 每条 criterion 必须恰好被评分一次；缺失、重复、`passed` 非布尔、`score` 非有限数 → 该条判失败；
  - `overallPassed = 所有条通过 && 报告未显式写 false`；
  - 评测文件在评测前 `rmSync`，并且“评测运行失败 ⇒ 全部失败”，避免续跑时旧的成功文件冒充本次结果。
- **重试与停机**：每个 sprint 最多 `maxIterationsPerSprint` 次（默认 5，范围 1–20）；通过 → 下一个；失败 → 整个 mission **停机**（后续 sprint 标 `skipped`），最后生成 `summary.md`；mission 成功要求**所有** sprint 通过。
- **续跑**（`runMissionHarness`）：已有 sprint 记录时跳过 Planner；`passed` 必须有“存在一条 `overallPassed` 的 evaluation 记录”作证据，否则改回 `pending` 重跑；失败/跳过重开时重置；已有运行中的 harness 时拒绝重复启动；重启后陈旧的 running mission 标记失败；线程上下文注入一条 system-notice 提醒主代理“若要继续此 mission，用 `handoff.harness={enabled:true,resume:true}` 重新打开”。
- **产物**（`harnessArtifacts.ts`）：`~/.config/alma/missions/<missionId>/` 下 `spec.md`、`sprints.json`、`sprints/sprint-N/contract-v1.json`、`attempt-M/generator-output.md`、`evaluation.json`、`summary.md`。JSON 读取会剥离 ```json 围栏并用 `jsonrepair` 容错。
- **事件/接口**：progress 事件、phase 字段、sprint 状态都进 DB 与 UI；任务调用本身只返回最终 `{success, result, error}`。

#### G. 跨模块但很值得抄的习惯

- **线程账本规则**（`CLAUDE.md`）：客户端绝不直接用过期快照覆盖活状态（先 `reconcileSnapshot`），快照只能删除有证据的消息（tombstone / 请求时间晚于最后写入），实时写入要 `markLiveWrite`，activePath 只能从合并后的列表推导；广播事件不复用语义（reset 要带 reason）。→ 对应我们内核对“持久化事件 / 临时流 / 快照”的纪律。
- **技能优先**（`CLAUDE.md`：“Alma must be skill-first architecture! Never depend on or add any built-in tools”）：内核只留通用原语，新能力走 skill/CLI/MCP。→ 对 AgentFusion 的启示：内核工具面要收敛，浏览器/桌面/汇报类能力继续走 skills/MCP/插件，而不是塞进内核。
- **SQLite 为事实来源 + 产物目录**：结构化数据（mission/run/sprint/contract/eval）在库，大文本/中间产物在固定目录；JSON 读取容错。

### 2.3 不照搬的部分

Go/Node 双运行时桥、ACP/herdr 接入、MyGo 原生 UI、i18n、远端 relay、embedding 记忆、跨端 ledger 实现细节、`agent_missions` 的 `shared_summary`（当前只存不用）等。我们只取机制语义，用 AgentFusion 现有的 Node ESM + SQLite + 事件总线 + `web/` 实现。

---

## 3. 目标架构：AgentFusion Kernel（v1）

![内核架构](kernel-rearchitecture.svg)

### 3.1 分层与代码落位

```
web/ + desktop/  ── 不变 ──►  src/api/server.js（HTTP + SSE，契约不变）
                                   │
                    src/harness/*（Manager / Session / Runner 门面，签名不变）
                                   │  FUSION_KERNEL = 0(旧 pi) | 1(新 Kernel)
        ┌──────────────────────────┴──────────────────────────┐
        │                  src/kernel/                         │
        │  turn/      TurnRunner · Step Loop · Watchdog ·      │
        │             Steering · Retry/Fallback · Auto-continue │
        │  context/   PromptBuilder · TokenBudget · Compactor · │
        │             cache/prefix helpers                     │
        │  tools/     ToolRegistry · ToolExecutor · builtins/   │
        │  session/   KernelSession · SessionStore(SQLite)      │
        │  model/     ModelGateway · adapters/                  │
        │  task/      TaskManager · TaskRunner · control        │
        │  mission/   CrewService · MissionStore · SprintHarness│
        └──────────────────────────────────────────────────────┘
                                   │
      SQLite（现有 store.js） · <DATA>/missions/ · 模型服务 · MCP/插件/技能/审批/hooks
```

### 3.2 模块职责与关键接口

> 全部用原生 ESM JavaScript + JSDoc typedef（延续仓库无构建步骤的约定）。

#### (1) `src/kernel/session/` — 会话事实来源

- 表：
  - `kernel_sessions(id, cwd, model_id, leaf_entry_id, created_at, updated_at, metadata JSON)`
  - `kernel_entries(seq INTEGER PK, session_id, entry_id, parent_id, kind, payload JSON, created_at)`，`kind ∈ message | tool_call | tool_result | compaction | model_change | turn_start | turn_end | steering | label`
- 模型可见消息由 `leaf` 沿 `parent_id` 回溯生成；遇到 `compaction` 条目就以其 summary 替换更早区间。
- 天然支持分支/fork/回放，重启后从 `leaf` 继续。
- 旧 pi 会话：新内核**只读回放**；首次新消息可选一次性导入（把 pi JSONL 活跃分支映射成 `kernel_entries`），不强制迁移。

```js
class KernelSession {
  constructor({ store, id, cwd, modelId, systemPromptParts, toolRegistry, hooks, approval, events });
  append(kind, payload, { parentId } = {});      // 写入条目并推进 leaf
  messagesForModel();                            // 应用压缩后的模型消息
  prompt(input, opts);                           // → TurnHandle（一次回合）
  steer(text); followUp(text); abort(reason);    // 队列与中止
  subscribe(listener); dispose();
}
```

#### (2) `src/kernel/model/` — ModelGateway

- 统一 `stream(request) -> AsyncIterable<ModelStreamEvent>`；事件：`text_delta`、`thinking_delta`、`tool_call_start/delta/end`、`usage`、`finish`、`error`。
- v1 适配器：**只包装现有 `ModelRuntime` 的 `stream/streamSimple` 传输**，保留现有 provider 配置、网关锁定 fetch、usage 归一（`extractUsageCacheStats`/`normalizeUsage`）。这是过渡期唯一允许残留的 pi 依赖。
- v2（P6）：自有 `openai-compat`、`responses`、`anthropic`、`gemini`、`custom` 适配器，用现有 `src/engine/provider_config.js` 的端点/兼容标志；用录制的 SSE fixture 做协议测试。
- `ModelCatalog` 复用 `src/engine/runtime.js` 的模型目录/窗口/能力元数据。

```js
// request
{ model, system, messages, tools, thinkingLevel, signal, maxOutputTokens }
// yield
{ type: 'text_delta', text } | { type: 'tool_call', id, name, args } | { type: 'usage', usage } | { type: 'finish', reason }
```

#### (3) `src/kernel/turn/` — TurnRunner

- 一轮 = `prepare → (model step → tool steps)* → finalize`；步循环与工具执行全在内核，不再经扩展事件。
- 护栏沿用 Alma 实证值：默认 `maxSteps = 100`（可配置 10–500）；总看门狗 4h；静默看门狗（可配置，工具活动会重置）；`AbortSignal` 立即中止并持久化部分输出。
- 健壮性：
  - 重试：网络错误/限流/5xx 指数退避，可选 fallback 模型；
  - `shouldAutoContinue` 等价逻辑：工具调用未结算、输出被 `length` 截断、完成原因未知但有工具调用；
  - announced-next-step nudge（可配置，中文/英文规则先简化为“结尾冒号/以‘我来/让我/Let me’开头且无工具调用”→ 推一次，连续上限 4）；
  - 截断工具调用重试上限 2（连续）并附收尾文案；
  - 工具参数轻量修复（引用/尾逗号/字符串化数组等，参考 `toolCallRepair.ts`）。
- 队列：`steer` 在“本 step 的工具结果写回后、下一次模型调用前”折入；`followUp` 在本轮结束后自动起下一轮。
- 返回形状与现有 `HarnessRunner.run()` 完全一致：`{ text, segments, usage, usageRaw, ms, telemetry, toolsUsed, toolCalls, aborted, error, ... }`，事件类型沿用 `start / text_delta / thinking_delta / text_segment / tool_start / tool_update / tool_end / usage_sample / compacted / retry`。

#### (4) `src/kernel/tools/` — ToolRegistry + ToolExecutor

- `ToolDef = { name, description, parameters(JSON Schema), safety: 'read'|'write'|'execute'|'network'|'desktop', concurrency: 'safe'|'exclusive', execute(args, ctx) -> { content, isError?, details? } }`。
- 注册来源：内置（read/write/edit/bash/grep/find/ls…）、任务文件空间（task_file_*）、skills/memory、`subagent`（映射到 TaskManager）、MCP（`server__tool`）、插件、浏览器/桌面动态工具。
- 执行管道（严格顺序）：**schema 校验/修补 → 只读/禁用/白名单过滤 → hooks 判定 → 审批（地板/缓存/熔断/审计，复用 `approval.js`）→ 执行（可并发调度）→ 结果归一 + 截断/溢出落盘（复用 `clamp.js`）→ 写入 `tool_result` 条目 → 发事件**。只读硬约束（`MUTATING_TOOLS`）同时作用于注册表过滤与执行器兜底。
- 保留现有 `tool_accuracy`（循环守卫、文件读追踪）与 `cache_optimizer`（工具排序、前缀追踪）为内核内纯函数/中间件，不再做成 pi 扩展。
- 新工具默认不进内核：优先 skill / MCP / 插件（Alma 的 skill-first 经验）。

#### (5) `src/kernel/context/` — 上下文引擎

- `PromptBuilder`：复用 `buildSystemPrompt()/buildAppendix()/presetPrompt()` 的片段组装；动态上下文（`_contextFacts`、deferred reminders、resumable-mission notice）作为“注入条目”而非改写系统提示，保持前缀稳定。
- `TokenBudget`：模型窗口、输出预留、压缩触发水位（默认对齐现有 pi 设置）、单工具结果上限。
- `Compactor`：
  - 回合前检查 + 步间检查（两次压缩至少间隔 2 步）；
  - 决策输入：上次实测 usage、估算增量、wire/estimate 比、反抖动计数、保留尾部 N 条；
  - 摘要调用不流式，期间用 5s 心跳维持看门狗；
  - 产出 `compaction` 条目（summary + keepFrom + reason + usage）→ 之后 `messagesForModel()` 生效；
  - 保留现有 `PrefixReusingCompactor` 的思路处理 prompt 缓存前缀。
- `ContextMonitor` 直接读预算/用量，保持现有检查器展示。

#### (6) `src/kernel/task/` — Task 运行时

- 任务记录（`kernel_tasks` 或复用现有子代理 run 记录扩展）：`id, thread_id, parent_task_id, description, prompt, lane, agent_id, model, reasoning_effort, max_steps, status(created/running/completed/failed), result, error, session_id, usage, created_at, updated_at, mission_id, run_id, handoff_id`。
- `TaskRunner`：每个任务是独立 `KernelSession`（自己的条目分支、压缩、用量），系统提示 = 泳道提示 + 受管档案 brief；工具面 = 泳道白名单 ∩ 父级禁用集 ∩ 只读约束；叶子（不允许再 spawn，或由配置决定）；到 `max_steps` 注入最终报告提示。
- 控制面：
  - 前台：await；等待超时（默认 60–120s，可配置）自动**提升后台**并向父回合返回 `running + 提示`；父会话收到用户新消息时中断等待但不杀任务；
  - 后台：立即返回任务 id；完成后写结果并（父会话空闲时）自动唤醒父会话；
  - `TaskOutput({task_id, block, timeout})`；`subagent_send`（运行中插话）、`subagent_stop`、`subagent_list`；`resume`（仅非运行态；运行中返回明确指引文案）；
  - 并发限制（沿用单父最多 8 任务 / 4 并发，可配置）；单个任务结果/总输出上限沿用 50KB / 120KB；
  - 进度事件：`subagent_started / subagent_activity / subagent_delta / subagent_finished`（沿用现有 SSE 事件名），附带 `run_id`、任务 id。
- 兼容：现有 `subagent` 工具（single / parallel / chain）实现为任务语法糖：`single = create+await`；`parallel = 多个 create + Promise.allSettled`；`chain = 串行，{previous} 注入`。对模型与前端无感。

#### (7) `src/kernel/mission/` — 账本、Handoff 与 Sprint Harness

- 账本表与花色对齐 Alma（字段可微调，语义一致）：`agent_missions / agent_runs / agent_handoffs / mission_sprints / sprint_contracts / sprint_evaluations`（见 §2.2.E）。
- 每次 Task 调用：`registerTask` 写 mission/run/handoff；`handoff` 归一化 + 默认值；**同时把 `<handoff>` 文本拼进子代理 prompt**（目标/上下文/约束/交付/验收/参考物/写回方式）。
- Sprint Harness（`src/kernel/mission/sprintHarness.js`）：
  - 触发：`handoff.harness.enabled === true`（或界面显式“计划式构建”入口）；`maxIterationsPerSprint` 1–20 默认 5；`resume` 仅当用户要求继续未完 mission；
  - 阶段/事件/DB 更新/产物目录与 §2.2.F 一致，数据根改到 `<DATA>/missions/<missionId>/`；
  - Planner / Generator / Evaluator 提示词按 §2.2.F 语义重写为中文（保留 `source: user|planner`、阈值、证据、不可改写用户标准等硬规则）；
  - 判分纯函数 `gradeEvaluation` / `settleEvaluation` 独立成模块，配单测（缺项、重复、畸形、显式 false、旧文件、运行失败）；
  - 续跑：证据校验（passed 必须有通过评估）、重置 failed/skipped、防重复、陈旧 running 清理、resumable notice 注入；
  - 事件：`mission_progress`（phase/detail/sprintNumber/attemptNumber）写入持久事件与临时流；API 快照暴露 missions/runs/handoffs/sprints。

### 3.3 事件与兼容映射

| 现有事件（不变） | 新内核来源 |
| --- | --- |
| `session.<id>.turn_event`：`start / stream / text_segment / tool_start / tool_update / tool_end / subagent_* / usage_sample / compacted / retry` | TurnRunner / TaskRunner 直接 emit（临时，`seq:null`） |
| `harness.<runnerKey>.*`：`turn_started / request_usage / context_compacted / tool_invoked / tool_result / tool_blocked / tool_accuracy / cache_checked / approval_*` | 内核 `_publish` 等价物（持久） |
| `session.<id>.message / state_changed / turn_started / turn_completed / file_*` | `HarnessSession` 不动 |

`HarnessRunner`（门面）保留 `run / ensureSession / resetSession / dispose / setModel / activeToolNames / buildSystemPrompt / buildAppendix` 等方法；内部按 `FUSION_KERNEL` 选择 pi 或 Kernel 实现，把内核事件转成现有 `onEvent` 形状。

### 3.4 关键设计决策

| # | 决策 | 理由 |
| --- | --- | --- |
| D1 | 内核用 **原生 ESM JS + JSDoc**，不引入 TS/Go | 仓库无构建步骤；Node 22；与现有 `src/` 一致；性能瓶颈不在 JS 循环 |
| D2 | 会话用 **SQLite 追加式树**，彻底替代 pi JSONL | 现有 store 已是事实来源；天然分支/回放/崩溃恢复；避免双份状态 |
| D3 | `ModelGateway` 先适配后自研 | 第一阶段把变更面锁在循环/会话/工具；provider 协议差异大，录制 fixture 后再替换 |
| D4 | 一个回合循环，`ToolExecutor` 集中做安全 | 审批/只读/hooks 必须先于副作用；不再依赖扩展事件时序 |
| D5 | Task 是**持久一等对象**，`subagent` 是语法糖 | 后台/续跑/插话/等待是刚需；兼容现有工具面 |
| D6 | 压缩 = 决策 + 摘要 + 条目 | 可测、可审计、防抖动、不破坏缓存前缀 |
| D7 | Mission/Sprint 表对齐 Alma 语义，但放现有 SQLite | 复用 store/migration；字段名可 CLI 友好 |
| D8 | 绞杀者迁移 + `FUSION_KERNEL` 开关 | 每阶段可独立回退；UI/接口零改动；旧会话只读 |
| D9 | 编排严格 opt-in | 重型闭环只在用户明确要求时启用，避免小任务被流程拖死 |
| D10 | 新能力优先 skill/MCP/插件 | Alma 的 skill-first 教训；内核只留通用原语 |

### 3.5 数据模型与目录

- SQLite 新增表：`kernel_sessions`、`kernel_entries`、`kernel_tasks`（或扩展现有 run 表）、`agent_missions`、`agent_runs`、`agent_handoffs`、`mission_sprints`、`sprint_contracts`、`sprint_evaluations`。迁移按现有 `store.js` 模式幂等建表/加列。
- 产物目录：`<DATA>/missions/<missionId>/{spec.md,sprints.json,summary.md}`、`sprints/sprint-N/contract-v1.json`、`attempt-M/{generator-output.md,evaluation.json}`。
- 任务文件空间 `FileSpace`（`<DATA>/harness/files/<sessionId>/`）保持不变。

---

## 4. 路线图 P0–P6

![路线图](kernel-roadmap.svg)

> 阶段编号表示依赖顺序，不是工期承诺。每个阶段都是独立 PR/提交序列，门禁 = **现有测试全绿 + 本阶段新测全绿 + 开关回退演练**。

### P0 设计冻结（本轮）
- **交付**：本文件 + 架构图/路线图；内核接口 typedef/JSDoc；当前测试基线快照；`FUSION_KERNEL` 开关约定。
- **出口**：用户评审通过；接口命名与数据表定稿；确认 P1 范围。

### P1 Kernel 最小闭环
- **范围**：`session/`（SQLite 条目树）、`model/`（包装现有 `ModelRuntime` 的流式适配）、`turn/`（TurnRunner + Step Loop + Watchdog + 重试 + 中止）、`tools/`（ToolRegistry + Executor，接现有内置/自定义工具、hooks、审批、clamp、工具准确度守卫）；`HarnessRunner` 双后端。
- **验收**：
  - mock LLM（本地 HTTP 或 stub gateway）覆盖：多步工具调用、并行安全工具、参数错误修复、中止保留部分输出、瞬时错误重试、`length` 续推；
  - `npm test` 全绿（含 `harness_core` 端到端委派测试走新内核）；
  - 新路径运行时不再加载 pi 的 `AgentSession`（`grep createAgentSession src/kernel` 为空）。

### P2 上下文与压缩
- **范围**：`PromptBuilder`、`TokenBudget`、`Compactor`（回合前 + 步间 + 保留尾部 + 冷却）、压缩条目与消息重建、`ContextMonitor` 数据改接内核；按需重写 `cache_optimizer` 中依赖 pi 扩展的部分为纯函数/中间件。
- **验收**：长对话 mock 测试在阈值处压缩并可回放；两次压缩至少间隔 2 步；压缩后上下文估算低于水位；系统提示/工具顺序稳定（前缀未变）；上下文面板数值与内核一致。

### P3 Task 运行时
- **范围**：`task/`（TaskManager、TaskRunner、控制面：后台/提升、TaskOutput、send/stop/list、resume、预算与收尾提示、并发限制）；内置泳道（worker/explore/reviewer/researcher 或向 Alma 的 general-purpose/Explore/Plan/coder 看齐，保留现有档案文件兼容）；`subagent` 工具迁移为任务语法糖。
- **验收**：子代理崩溃后从记录恢复/续跑；运行中 send 在下一次模型调用前被读到；前台等待超时后提升为后台且父回合不被卡死；后台完成可唤醒空闲父会话；`single/parallel/chain` 结果格式与现有测试一致；≥9 个任务触发上限。

### P4 Mission 账本 / Handoff
- **范围**：mission/run/handoff 表与 `registerTask` 语义；handoff 归一化 + 默认值 + 拼进 prompt；状态刷新；API 快照与 SSE 时间线字段；Crew 面板最小读取（可后置）。
- **验收**：每次 Task 调用产生 1 mission（同线程同根消息复用一个）、1 run、1 handoff；失败/取消/完成状态正确刷新；handoff 文本出现在子代理 prompt；时间线快照测试。

### P5 Sprint Harness
- **范围**：`missionHarness` 编排、三份提示词（中文）、契约归一化与版本、产物目录、确定性判分纯函数与单测、重试/停机/汇总、续跑（证据校验/重置/防重复/stale 清理/resumable notice）、opt-in 入口与进度事件、最小 UI 展示。
- **验收**：
  - 判分单测覆盖：缺条目、重复条目、非布尔 passed、非有限 score、阈值边界、报告显式 `overallPassed:false`、运行失败、旧评估文件（先删）；
  - 续跑：passed 无评估记录 → 重跑；failed/skipped 重开 → pending；运行中重复触发被拒；
  - 失败 sprint 停机且后续 `skipped`；全过才 `completed`；
  - mock 全链路：planner 写 sprints.json → generator → evaluator → 重试 → summary。

### P6 去 pi 与默认切换
- **范围**：自有 provider 适配器（先覆盖仓库实际支持的端点类型：OpenAI Chat 兼容、Responses、Anthropic、Gemini、自定义回环）；删除 `src/engine/pi.js`、pi 扩展胶水、`@earendil-works/pi-coding-agent` 依赖；旧会话只读回放/可选导入；文档更新；默认 `FUSION_KERNEL=1`。
- **验收**：`package.json` 无 pi 依赖、`grep -r "@earendil-works/pi" src` 为空；`npm test` 全绿；打包/安装冒烟（`npm run smoke`、`e2e_packaged.mjs`）通过；`FUSION_KERNEL=0` 回退仅保留为一次性应急（随后可删）。

---

## 5. 测试与验收矩阵

| 层 | 测试类型 | 关键用例 | 放置 |
| --- | --- | --- | --- |
| ModelGateway | 协议 fixture | 文本流、思考流、多工具调用、usage/cache、finish_reason、错误帧 | `tests/kernel_model.test.mjs` |
| TurnRunner | 单元 + mock LLM | 多步工具、并行安全工具、中止、重试、续推、截断重试、步上限 | `tests/kernel_turn.test.mjs` |
| SessionStore | 单元 | 追加、分支、回放、压缩条目重建、重启恢复 | `tests/kernel_session.test.mjs` |
| ToolExecutor | 单元 | 校验、只读拦截、审批通过/拒绝、hooks、截断溢出、循环守卫 | `tests/kernel_tools.test.mjs` |
| Compactor | 单元 | 水位触发、步间隔、冷却、保留尾部、摘要条目、缓存前缀 | `tests/kernel_context.test.mjs` |
| Task | 单元 + 集成 | 后台、提升、TaskOutput、send/stop、resume、并发上限、崩溃恢复 | `tests/kernel_task.test.mjs` |
| Mission/Crew | 单元 | registerTask 幂等、状态刷新、handoff 默认值、prompt 注入、快照 | `tests/kernel_mission.test.mjs` |
| Sprint Harness | 单元 + 集成 | 判分负例、重试/停机、续跑证据、stale 评估、opt-in 门禁 | `tests/kernel_harness.test.mjs` |
| 兼容回归 | 现有套件 | `harness_core` / `harness_api` 及全量 `npm test`；打包冒烟 | 原位 |

统一原则：**只对持久化事实与纯函数断言**（条目、表行、判分结果、事件序列），不测 UI 细节；所有 mock LLM 用本地 HTTP fixture，不花在线额度。

---

## 6. 风险与护栏

| 风险 | 影响 | 缓解 |
| --- | --- | --- |
| provider 协议差异（Responses/Anthropic/Gemini/自定义） | P1/P6 流式解析错误 | P1 先用现有 `ModelRuntime` 传输；P6 前录制真实 SSE fixture 做适配器测试；按 provider 灰度 |
| 会话迁移与旧数据 | 历史会话打不开 | 旧 pi 会话只读回放；新内核使用既有 `events`/时间线；可选一次性导入，不删原文件 |
| prompt 前缀抖动破坏缓存 | 成本/延迟上升 | 系统提示与工具顺序固定；动态上下文走注入条目；压缩写成条目；记录缓存命中率对照 |
| 工具面变大、循环失控 | 上下文膨胀、死循环 | 工具输出截断/溢出落盘；只读/写分类；循环守卫、步上限、看门狗；新能力优先 skill/MCP |
| 长任务无人值守失败 | 半成品/脏状态 | 任务/ mission / sprint / contract / evaluation 全落库；续跑只信证据；陈旧 running 清理；明确停机与 `skipped` |
| 迁移期双实现漂移 | 行为不一致 | 同一 `harness_core` 契约测试跑两个后端；内核事件经门面归一；每阶段可回退 `FUSION_KERNEL=0` |
| 对 Alma 的机械照搬 | 复杂度失控 | 只借机制语义，不搬 Go/Node 桥、herdr、MyGo 等；P4/P5 严格 opt-in |

---

## 7. 参考源码索引（Alma @ `32a1423`）

- Turn 运行时：`server-go/internal/turns/runner.go`、`native.go`、`subagent.go`、`task_run.go`、`task_setup.go`、`task_finish.go`、`compact_decide.go`、`compaction.go`、`runlimits.go`、`watchdog.go`、`steerfold.go`、`repeatcall.go`、`runaway.go`
- Task / 子代理：`electron/tools/task.ts`、`taskSchema.ts`、`taskManager.ts`、`taskOutput.ts`、`taskResolve.ts`、`foregroundTaskPromotion.ts`、`subagentControl.ts`、`subagentCompaction.ts`、`subagentResume*.ts`、`subagentStreaming.ts`、`taskHandoffPrompt.ts`
- Mission / Crew：`electron/tools/agentCrewService.ts`、`electron/tools/managedAgents.ts`、`shared/lib/agentCrew.ts`、`shared/lib/managedAgents.ts`、`server-go/internal/agentcrew/*`、`server-go/internal/tasks/*`
- Sprint Harness：`electron/tools/missionHarness.ts`、`harnessPrompts.ts`、`harnessGrading.ts`、`harnessGrading.test.ts`、`harnessArtifacts.ts`
- 线程账本与工程约定：`CLAUDE.md`（Thread Message State / skill-first）、`shared/lib/threadStateLedger.ts`

> 对应 URL 前缀：`https://github.com/yetone/alma/blob/32a142347d1303e38b76fc2d3bf5d1e43849d359/<path>`
