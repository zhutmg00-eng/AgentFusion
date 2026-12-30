# Alma 的 agent loop、编排调度与成本优化

> 源码：`D:\AgentFusion\temp\alma-src`，yetone/alma @ `95894901`。路径相对仓库根。
> **先纠正题面**：`electron/loop.ts` **不是** agent loop，是「按间隔重跑一条 prompt」的线程定时器（`loop.ts:1-33`）；
> 真正的 turn 循环在 Go：`server-go/internal/turns/runner.go:1661` 的 `for {}` + `ai.StreamText`（`:1737`）。
> electron 侧的 `repeatedToolCall.ts` / `cutOffStreak.ts` / `settle-step-parts.ts` 等多是**Go 的孪生或兜底**
> （文件头写 `go-bridge(xxx)` / `Mirrored by server-go/...`），由 golden/vector 测试互钉。本文以 Go 为准，TS 侧注同源文件。

---

## 1. Turn 循环结构
### 1.1 三层嵌套
```
外层 for {}            runner.go:1661   一次 attempt = 一次 streamText 调用（由 auto-continue 驱动）
 └─ ai.StreamText      runner.go:1737   SDK 多步循环，step = 一次模型请求
     └─ PrepareStep    runner.go:1747   每 step 前：压缩 / 扩工具 / 净化消息 / 换 header
```
外层继续跑的条件（`runner.go:2447-2469`）——**模型 finish=stop 但任务未完时，塞一条 `<system-reminder>`
用户消息再重开 streamText**，而不是结束 turn：`current = append(continuationBase(), ai.ModelMessage{Role:"user",
Parts: []ai.ModelPart{{Type:"text", Text: "<system-reminder>"+nudge+"</system-reminder>"}}})` 然后 `iterCancel(); continue`。
5 种 nudge 分支在 `:2450-2463`：断线重发 / 宣告未执行 / runaway / 参数截断 / `length` 截断。

### 1.2 步数与迭代上限
| 上限 | 值 | 位置 |
|---|---|---|
| 单次 streamText 步数 | **100** | `runner.go:379`，进 `stopWhen` `:1675` |
| 外层 auto-continue | **10**（env `ALMA_MAX_AUTO_CONTINUE`） | `runner.go:389-397` |
| 「宣告下一步」续跑 | 4 | `runner.go:2641` / `electron/announced-next-step.ts:13` |
| 子代理步数 | 默认 100，范围 10–500 | `shared/lib/managedAgents.ts:349-351` |
| Turn 时长/费用上限 | `chat.maxTurnMinutes` / `chat.maxTurnCostUsd` | `turns/runlimits.go:24-64` → `stopWhen` `runner.go:1680` |
| 整轮看门狗 | 4h | `runner.go:375` `maxGenerationTime` |

`stopWhen := stopConditions(stepLimit(len(steps) >= maxSteps+compaction.extraStep()), geminiCompletion, t.steeringPending)`
（`runner.go:1674-1678`，`stopConditions` `:2625-2630`）：Gemini 的 AttemptCompletion 一票终止；
**有 steer 就优雅收尾本 step 循环**。两级预算 + 压缩可「借」一步（`compaction.extraStep()`）；
ACP 代理降级为 `len(steps) >= 1`（`:1700`，agent 自跑工具循环）。

### 1.3 工具回灌与空转保护
- 每 step 前：`widenActiveTools(o)` / `keepLoadedTools()` / `noteDeferredToolsLoaded()`（`runner.go:1770-1795`）；`DeferToolCalls: t.deferToolCallsForSteer(...)`（`:1750`，见 §3.3）。
- `OnStepFinish` 广播 `context_usage_update`（`:1910-1925`）。
- 「无可见文本 + 无工具执行」→ `LLM_EMPTY_STREAM`（`:2478-2494`）；channel 纯通知例外（`:2482`）。
- 护栏挂在流式快照上，每来一帧检一次（`runner.go:2049-2058`）：`loops.check(parts)`（推理自循环）与 `t.repeats.check(parts)`（重复工具调用），彼此独立、各有计数。

---

## 2. 循环护栏与异常恢复
### 2.1 重复工具调用 `repeatedToolCall.ts` / `repeatcall.go`
`REPEATED_CALL_MAX = 20`（`repeatedToolCall.ts:10`，Go 镜像 `turns/repeatcall.go:19`，调用点 `runner.go:2053`）。
key = `tool + input + state + output`，**去掉 `*Ms` / `*At` 计时字段**（`:34-48`）——轮询结果变了就算新调用，不误杀；
`check(parts)` 到 20 次连击返回 `RepeatedToolCallError`（`:51-74`）。
亮点：错误文案**故意不含数字与网络词**，免得被重试分类器当成瞬时错误（`:12`）。

### 2.2 推理自循环 `reasoningloop.go`
`loopWindow=32KB / needle=200 / minSpan=4000 / minRepeats=4 / checkEvery=512`（`:16-22`）。
算法（`:30-53`）：末尾 200 字节做 needle 找回最小周期，回溯算 span，要求 `span>=4000 && span>=4*period`。
**只认逐字重复**，避免误伤「思考里绕回同一话题」；`loopGuard.check:61-79` 按 part 索引缓存已检长度。

### 2.3 工具参数 runaway `runaway-tool-input.ts`
`RUNAWAY_WINDOW = 16*1024`、`RUNAWAY_MAX_PERIOD = 256`、`CHECK_EVERY = 1024`（`:15-19`）；
拦截器 `stopRunawayToolInput:87-129`（Go 镜像 `runaway.go`）：某工具参数退化成同一单元重复满 16KB 就**掐断流**。
事故（`:3-9`）：`run_script` 的 `code` 退化成 `"time"`，流了 106KB / 15 分钟。拦截后**不报错**：
调用留作 cut-off，`runawayNudge:71-73` 让模型重写；连续超限才 `runawayStopMessage:76-78` 停 turn。

### 2.4 参数被 provider 截断 `cut-off-tool-input.ts` + `cutOffStreak.ts`
`findCutOffToolInput:12-31` 找最后 `state === 'input-streaming'` 的工具 part；
`MAX_CUT_OFF_CONTINUES = 2`（`cutOffStreak.ts:9`），`CutOffStreak.exceeded:20-27` 连续计数、非截断即清零。
Go：`runner.go:2415-2430` + `:2654`。关键区分：**「被我们掐的」vs「传输中被断的」**——都表现为 cut-off，
但只有自己掐的才查 runaway（`:2409-2413`：`takeRunawayToolInput(findCutOffToolCallID(lastRaw))`）。

### 2.5 思考中断 / 宣告下一步 `announced-next-step.ts`
`MAX_ANNOUNCED_CONTINUES = 4`、`ANNOUNCED_NUDGE`（`:13-16`）；判据 `CN_ACT`/`EN_ACT` 正则 +
`SIGN_OFF = ['先到这','先这样','盯着','留意','等你','让我知道']`（收尾语不算宣告）+
`CONDITIONAL = /如果|要是|的话|...|if |would you|should i/`（条件提议不算宣告）（`:18-22`）。
Go 版 `runner.go:2661-2700`（`announcedNextStep:2674`，被工具调用即清零 `:2431-2436`）。
痛点原话：「它会说好的，然后就没有下文了」。另有 `stepBrokeOff`（`:2442`，跑过工具后中途断思）。

### 2.6 Gemini 中途停 `completionRecovery.ts`
`CompletionRecovery:11-41` 有**两个独立 limit=3 的预算**（`takeStepReminder` / `shouldRetry`）；注释 `:9-10`
说明坑：「共用预算时 3 个普通工具步就能把恢复预算吃光」。`shouldRetry` 要求
`calledOtherTools && !calledCompletion && !hasFinalAnswer && finishReason ∉ {error, content-filter}`。
`usesAttemptCompletion:52-54` 只对 Gemini 文本模型且非 ACP 生效。Go：`runner.go:2381-2400`。

### 2.7 卡死 / 流断：三层看门狗
| 机制 | 值 | 位置 |
|---|---|---|
| 空闲超时自动倍率 | `base*4`，cron `*5` | `stream-idle-timeout.ts:18-20` |
| 双计时器（流式 / 工具执行） | 工具执行中 10 分钟 | `stream-inactivity.ts:5`、`:100-341` |
| keepalive 死 socket 计时器 | 只在收到过 keepalive 后才武装 | `stream-inactivity.ts:192-215` |
| 本机卡顿免责 | 事件循环卡 > 半窗口就再给一窗，最多 3 次 | `stream-inactivity.ts:8`、`:176-188` |
| 传输层断链 | `terminated/socket hang up/ECONNRESET/UND_ERR_SOCKET`，沿 cause 链 4 层 | `stream-termination.ts:4-19` |

计时器被每次 yield 重置（`stream-inactivity.ts:264-280`）；`abortReasonRef` 记 `inactivity_timeout` /
`tool_execution_timeout` 供 trace 归因（`:150-152`）。`stream-termination.ts:1-3`：「故意不含 aborted」——
我们自己的 abort（steer、压缩重启）不算传输故障。

### 2.8 chunk 损坏 / 代理乱流
- `repairUIMessageChunks`（`uiMessageChunkRepair.ts:14-51`）：孤儿 `text-delta` **先补一个 start**，未开 part 的 `end` 直接丢，
  `finish-step` 清空 open 集合（SDK 在 step 边界忘掉所有 part）。Go 侧同函数用在子代理流（`subagent.go:687`）。
- `withStreamingFallback`（`streaming-fallback.ts:170-187`）：`generateText` 被代理回成 SSE 时改走 `doStream` 并把流
  折叠回 generate 结果（`collectStreamAsGenerateResult:54`），只对这一种错误生效（`:41-47`），「nothing is retried twice」（`:17-19`）。

### 2.9 重试分类、退避与续跑
`fatalProviderError`（`retry-classify.ts:38-65`）：`ECONNREFUSED/ENOTFOUND`、4xx（除 408/409/429/499）、
配额文案（`USAGE_LIMIT` 正则含中文 `:39-40`）→ 重试无意义，立即失败。`RETRY_AFTER_CAP_MS = 60_000` 与
`retryAfterExceedsCap:120`：provider 要求冷却超上限时「重试只会锤端点」。配套 `computeSdkRetryDelayMs`
（`retry-status.ts:157`，2000×2^n，Retry-After 覆盖）、`sanitizeRetryMessage`（`:50`，脱敏 `sk-…`/`Bearer`，
剥 SDK 的 `Failed after N attempts` 包装后截 120 字符 `:38`）、`withStreamRetryObserver`（`:201`，发 `generation_retry` 事件）。
重试是**续跑不是重来**：`retryPromptAfterFailedAttempt`（`retryResume.ts:98-143`）判断失败期间 history 是否被压缩——
压过就 rebase 到数据库新视图，否则增量 fold-in；两者都过 `withoutUnfinishedReplyTail:188` 摘掉半截回复尾巴。

### 2.10 启动恢复 / 重复回复
`INTERRUPTED_TOOL_WINDOW_MS = 30min`、`STUCK_GENERATION_WINDOW_MS = 2h`、`RECOVERY_LOOP_WINDOW_MS = 10min`、
`RECOVERY_MAX_ATTEMPTS = 2`（`startupRecovery.ts:17-23` = **崩溃循环熔断**）；判定 `shouldResumeAfterRestart:35-52`
（bot lane 例外 `:47`）。`dedupeReplies.ts:19-22`：`CHUNK_SIZE=400`、通知突发 `60s/3 条`、连发 `15min/3 次`；
压缩/恢复注入行算边界不参与去重（`:41-50`）。

---

## 3. 中途转向（steer）
### 3.1 服务端保证「用户消息永不与生成赛跑」
- 队列 `pendingSteeringMessages = new SteeringQueues<UIMessage>()`（`server.ts:4589`；类 `generation-registry.ts:119-175`，
  `set()` 即同步给 Go 并触发 `onQueued`，用于把前台 Task 提升为后台 `:128-134`）。
- 路由不变量 `shouldAttemptSteerFold`（`generation-routing.ts:21-23`）：`hasUserMessage && !retryOfMessageId && !replaceMessageId`
  （retry/edit 合法分支，豁免）。理由：客户端 `localIsLoading` 会滞后于服务端 `isGenerating`（auto-continue 边界、重试、
  刚落地的工具），必须由**服务端**保证不并发（`:10-16`）。
- 落点 `server.ts:22798-22817`：`steer_generation` 直接 fold；普通 `generate_response` 也尝试 fold，
  但落在 background-resume turn 上要让位（停自动 turn 给用户干净新 turn）；personal 主会话走 `forkBusyMainTurn`
  （**永不让用户等**，另起一次 run，`:22801`）。

### 3.2 注入方式：折叠而不是中断重来
- 有 steer → `stopWhen` 中的 `t.steeringPending()`（`runner.go:1677`，实现 `:2823`）让当前 step 循环优雅收尾。
- 折叠基底 `continuationBase`（`steerFold.ts:23-33`）：**取「最近一步发出时的请求」+「那一步之后的回答」**。
  事故（`:14-18`）：压缩只替换了 step 请求里的历史，用旧 `current + 全部 response` 会把压缩前历史带回来
  ——11 字符消息把上下文从 48k 推到 254k。
- ACP 例外 `steeredPrompt`（`steerFold.ts:47-48`）只送用户消息（ACP 自带 session，带无结果的 tool call 会报
  `Tool results are missing`）。转换走完整附件/视觉管线：`steeringModelMessages:29-42`。
- 折叠动作（`steerfold.go:1-33`）：取队列 → 转 model messages → 压入 turn.messages → 结算残留气泡
  （TS `settle-step-parts.ts:7-18`：残留 `streaming` 的 reasoning/text part 标 `done`）→ 迁移 in-flight 注册到新
  assistant 行；`markSteeringDelivered:183-190` 回写队列状态。

### 3.3 最省 token 的一招：有 steer 就延后本次工具调用
```go
// steerfold.go:170-180（StreamTextOptions.DeferToolCalls，runner.go:1750）
return func(toolName string) (bool, any) {
    if toolName == attemptCompletionTool || t.isAborted() || !t.steeringPending() { return false, nil }
    return true, steerSkippedToolOutput   // 工具不执行，结果位置塞一段合成说明
}
```
不取消请求、不重放历史：模型收到「被打断」的合成结果，下一 step 就看到用户新消息。

### 3.4 换模型与 ACP 软取消
`steermodel.go:36-51`：turn 运行中线程换模型 → 不 fold，结束本 turn，让 steer 起全新 follow-up turn
（重新 prepare system prompt / tools / providerOptions），否则「切换只在下一轮生效」。
`acpSteerPoll = 250ms`（`acp.go:61`）：轮询 pending steer，命中调 `CancelForSteer`（ACP `session/cancel` 软取消），
收尾据此结算气泡（`runner.go:1920-1946`、`:2472-2474`）。

### 3.5 子代理也能被中途喂话
Node：`applySubagentSteers(task.id, messages)` 在每步 `prepareStep` 前插入（`agentExecutor.ts:2194`），
`beginSubagentRun`（`:1729`）持有 run 供 `alma subagent send/stop` 触达（ACP 子代理标 `runMode='acp'`，`:1760`）。
Go：`live.apply(o.Messages)`（`subagent.go:560`、`:607`）。

---

## 4. 后台 / 被动运行
### 4.1 cron（Go 主导）
- 调度 `schedule.go:289-330`：`cronerMaxDelay = 30s`，**每 30 秒醒一次双检**（`wait = min(due-now, 30s)`，
  到点且 `!blocking` 才 spawn；croner 库最长只能睡 30s）。
- 执行 `run.go:172 executeIsolated` / `:265 executeMainSession`；模型解析顺序
  `payload.model → bot.Model → chat.defaultModel → pickModel()`（`:58-67`、`:160`）。
- 限流失败 `cronLimitBackoffMS = {5min,15min,45min}` + `cronLimitMaxRuns = 4`（`:626-632`）；配额文案正则与
  `retry-classify.ts` 同源且含中文（`:96-100`）——命中就 snooze，不烧掉 3 次急重试。
- 一次性 job 先消费再跑（`executeOneShot:45-63`）。

### 4.2 线程级 loop（题面那一份 `electron/loop.ts`）
`MIN_INTERVAL_MS=1min` / `MAX_INTERVAL_MS=24h`（`:41-42`）、`LOOP_EXPIRY_MS=7天`（`:43`）、
`MAX_LOOP_ITERATIONS=200`（`:44`）、`DEFAULT_INTERVAL_MS=10min`（`:92`）。
`decideLoopTick:145-147`：`if (opts.busy) return { action:'wait', msRemaining: loop.intervalMs }`。
设计意图（`:20-30`）：**过期 slot 直接跳过不排队**（「错过 10 次轮询只该检查 1 次」）；app 常驻所以要过期
（终端里的 loop 随终端死，这里的不会——「下周还在花钱」）；不做模型自定节奏（「deliberately skill-first — no new built-in tools」）。

### 4.3 heartbeat
配置 `heartbeatService.ts:25-51`：`intervalMinutes=30`、`activeHours 8-23`、`groupPatrol{cooldown 30min, quiet 5min,
maxGroupsPerTick 3}`、可指定专用 `model`。`tick()`（`:401-682`）五步：①**在途互斥**——有 `activeHeartbeatThreadId`
就跳过，线程被删或超 `HEARTBEAT_ACTIVE_STALE_MS = 20min` 视为回复不会来而解锁（`:407-418`）；②读
`~/.config/alma/HEARTBEAT.md`（`:431-440`）；③群聊巡检（夜 23–8 不扰、`skippedCount>0` 过滤、冷却+安静期双闸，`:444-471`）；
④附加 hint（情绪刷新/自省/旅行，`:509-520`）；⑤**省钱路由**——常规心跳用 `config.model ?? 工具模型`，
只有每日自省用主模型（`:630-649`，`usedToolModel = !isReflection` `:658`）；⑥经 `/ws/threads` 发 `generate_response`，
`source:'heartbeat'`（`:662-675`）。无事回 `HEARTBEAT_OK` 不出警报（`heartbeatReply.ts`，默认 prompt `:57-58`）。
定时器可由 Go 外部驱动（`externalTimer:101-107`）。

### 4.4 其他后台件
| 机制 | 说明 | 位置 |
|---|---|---|
| `active-work.ts` | 压缩摘要里**永不丢的「我正在干什么」**：`## Active work` 八字段 + 落盘 `threads/<id>/active-work.md`，压缩后首轮附 `resumeHint()`（「继续未完成项，不要重新开始」） | `:15-31`、`:55-59` |
| `active-tasks.ts` | 活跃任务表进 **`once` 块**，未变则历史里只出现一次 | `:1-13` |
| `thread-auto-archive.ts` | 闲置 N 天自动归档（默认关），每小时扫；豁免收藏/置顶/generating/ToDo/cron/team | `:1-30` |
| `scheduledSend.ts` | 「额度重置后自动发一句 继续」：一次性 loop，落线程 metadata，忙则等 idle | `:1-19` |
| `services/backgroundTaskResume.ts` | 后台 Task 完成后自动 resume 会话 | `electron/services/` |

---

## 5. 多代理编排（managed agent crew）
### 5.1 「managed agent crew」到底是什么
`shared/lib/managedAgents.ts` 两层概念：
- **ManagedAgentProfile**（`:10-34`）：id / 名称 / 类别 / `executionMode` / summary / focus / **`delegatesTo`** /
  prompt / 可选 `model`、`reasoningEffort`、`fastMode` 的**专家档案**。内置 9 个（`DEFAULT_MANAGED_AGENT_PROFILES:118`：
  designer、product-manager、developer、researcher、operator、planner、evaluator…），`delegatesTo` 构成委派图。
- **AgentOrchestrationSettings**（`:36-58`）：`enabled`、`allowSubagentDelegation`、`subagents`、
  `subagentFastMode(inherit|on|off)`、`subagentMaxSteps(100)`。
- **crew 账**：`tools/agentCrewService.ts:25-60 registerTaskCrewContext` 把每次 Task 调用写成 mission / run / handoff
  三层行；父 run 靠 `toolHooksContext.sessionId === "subagent:<taskId>"` 反查（`:12-23`）；`taskManager.ts:5` 写回结果。

### 5.2 主代理如何派生子代理
唯一入口是 **Task 工具**（`tools/task.ts`）：`subagent_type | agent_id`、`prompt`、`max_steps`、`run_in_background`、
`model`、`reasoningEffort`、`resumeFrom`、`handoff{goal,deliverable,constraints,writeBack,harness}`
（落库列见 `turns/native_task.go:217-437`）；`agent_id` 映射执行通道并注入角色 brief（`task.ts:26-28`）。
工具描述里写死的编排风格（`task.ts:70-82`、`:55-58`、`:68`）：
- **默认按需动态委派**：「不要预排一个固定 roster 一个个跑」；
- **Sprint Harness（Planner→Generator→Evaluator）必须显式 opt-in**（`handoff.harness.enabled`），
  「NEVER enable it on your own judgement of task complexity」；
- **并行 = 一条消息里多个 Task 调用**（foreground 也并行），「Parallelism alone is never a reason to use run_in_background」；
- 后台子代理可 `alma subagent send/stop/list`（`:61`）；`resume` 复用 agent id 保留完整上下文（`:60`）。

### 5.3 子代理步数预算（最值得抄的一段）
```go
// subagent.go:1023-1030（TS 孪生 emptySubagentResult.ts:69-78 budgetStep）
if maxSteps < 10 || stepNumber >= maxSteps-1 || stepNumber < maxSteps-(maxSteps+4)/5 { return "" }
left := maxSteps - 1 - stepNumber
return fmt.Sprintf("Step budget: this is step %d of %d. %d more step(s) may call tools; "+
    "after that you must write your final answer. ", ...) +
    "Lock in finished work first — for code, run the checks and save ... before starting anything new."
```
- **最后一步只能写报告**：`finalReportStep:1014-1019` 在 `stepNumber == maxSteps-1` 设 `ToolChoice = none` + nudge。
- 反应式压缩上限 `MAX_REACTIVE_COMPACTIONS = 2`（`subagent.go:556` / `agentExecutor.ts:2161`）；压缩后仍超阈值就
  **暂停用量触发的自动压缩**（`compact_decide.go:345-366`）防抖动。`stepBrokeOff` 重问上限 `maxBrokenOffReasks`（`:810-819`）。

### 5.4 进度回报与实现分布
`OnStepFinish` 发 `step` 事件（`subagent.go:678-682`）；`recordToolProgress` 把每次工具调用写成进度日志行
（文本 `brief()` 截断 `:1032-1040`）。父线程看流式增量：`SubagentDeltaTracker` 逐帧 diff 发
`subagent_message_added/completed`（`agentExecutor.ts:2250-2270`、`subagentStreaming.ts:9-22`）；子代理的
model/effort 打在 stream context 上供 Task 卡片显示（`:31-45`）。后台子代理完成触发 **background-resume turn**。
内建 lane 的循环在 Go（`subagent.go:592` `ai.StreamText` + `StopWhen` 剩余步数），Node 侧同构（`agentExecutor.ts:2180-2223`）。
桥：`POST /__alma_go/subagent/run` 返回 **NDJSON 事件**，`call` 事件由 `/subagent/reply` 回（`go-subagent-bridge.ts:1-10`）；
Node 保留工具、模型选项、进度事件、usage、plugin hook。走 Node 的情形：coder 无显式模型且选了 Claude Code/ACP、
插件 provider、Go 建不出的模型、非函数调用模型（`turns/task_run.go:12-16`）。

### 5.5 更外围的编排
| 模块 | 是什么 | 位置 |
|---|---|---|
| `lead` | 以 Alma 为 lead，用 herdr pane 驱动**外部编码代理**（claude/codex/pi/omp/amp/opencode/devin/hermes/agy/grok/codebuddy）；子状态 `starting/working/needs_you/done/idle/error/stopped/missing` | `lead/core.ts:1-20` |
| `legion` | 小队编制：角色 `cmd/eng/rev/sco`、阵型 `relay/pincer/race/cover`、模板 `standard/light/assault` | `legion/core.ts:1-18` |
| `swarm` | 协作板：coordinator/worker，成员状态取自 herdr pane，带**卡死监控** | `swarm/core.ts:1-20` |
| `team` | 团队主机：成员只能读写 `team_channels` 线程；消息带 `teamAuthor`；「Nothing here reaches into a member's machine」 | `team/core.ts:1-15` |
| `personal`/`herdr` | 个人主会话（可 dispatch 后台跑）；herdr = 本地多代理终端宿主 + 远程隧道 | `electron/personal/`、`electron/herdr*/` |

即：**进程内有一套 managed agent crew；lead/legion/swarm 是另一套把外部 CLI 代理编成队**。

---

## 6. 成本与模型路由（省 token / 省钱的清单）
### 6.1 为什么有独立的 `toolModel`
`PREFERRED_TOOL_MODELS`（`tool-model.ts:6-13`）= `openai: gpt-4o-mini`、`anthropic: claude-haiku-4-5`、
`google: gemini-2.5-flash`…；`PROVIDER_PRIORITY = ['openai','anthropic','google','openrouter','custom','plugin']`。
取值 `getEffectiveToolModel:23-46`：**`settings.toolModel.model` 优先**，否则 `getAutoDetectedToolModel:73` 自动探测；
被 **81 处**调用（主要是 channels 的标题/摘要/工具分析）。它就是**便宜快的辅助通道**：所有非主链路调用
（标题、摘要、工具/技能选择、记忆改写、命令风险、心跳）都走它，不烧主模型额度；ACP provider 被排除
（`:110-112`「它们自己管工具」）。

### 6.2 辅助调用显式关掉思考
- `aux-reasoning.ts:1-13` 记录真实损失：推理模型留在 provider 默认（OpenAI/Codex medium）会**烧穿 2s head start
  与 1.5s rewrite 预算**，picks 白花钱还被丢。
- `AuxThinking = 'least'|'medium'|'high'|'model'`（`:65-69`，来自 `settings.toolModel.thinking`），默认 `least`：
  OpenAI 类取最低 effort 且 `reasoningSummary: null`（`:53-55`）；Gemini 3.x `thinkingLevel:'low'`、
  2.5 Flash `thinkingBudget:0`、2.5 Pro 只能压到 128（`:41-47`）。
- `withThinkingDisabled`（`aux-thinking-off.ts:12-18`）写 `thinking:{type:'disabled'}`；`thinkingOffFields`
  （`thinking-off.ts:22-32`）按模型名决定关思考字段（DeepSeek/Doubao → `thinking disabled`，Qwen hybrid →
  `enable_thinking:false`，glm 4.05–5.02 → disabled），**总是推理的模型不给**（`:16` 正则排除）。
- `model-overrides.ts:26-38`：per-model `extraBody`（如 `chat_template_kwargs.enable_thinking=false`）合并进所有请求体。

### 6.3 推理档位归一化
`resolveReasoningEffort`（`effective-reasoning-effort.ts:14-26`）：`!supportsReasoning → 'off'`，否则
`requested ?? threadEffort ?? projectDefault ?? 'medium'` 再 `snapReasoningLevel(effort, levels)`。
自动 turn（background-resume / steering follow-up / cron）没有自己的 effort，以前落到 `medium`，
不接受 `medium` 的模型（GLM「use low, high or max」）每次续跑都失败（`:1-9`）——现在「线程自己的选择优先」+ snap。
`reasoning-levels.ts:19-27` 为没有目录的 provider 补 `low…max`（**故意不推断 ultra**，那是 Codex 客户端预设）。

### 6.4 前缀稳定 = 命中 prompt cache
- `mergeAutoSelection`（`autoSelectionOrder.ts:15-19`）：本轮选中的技能/工具**只往尾部追加**。以前把本轮 picks 放前面，
  任何一轮选了不同子集都会重排 `<available_skills>` →「依旧是百分百掉缓存」（Discord: Margma）。
- `picksNewAutoSelection`（`:34-36`）：`background-resume` 这类服务端来源**不许新增 picks**
  （工具在 prompt 最前，加一个 = 整段重写进 cache）。
- cache 标记：`runner.go:1565-1570` `applyCaching(current, EffectiveProviderType)` + `buildSystemWithCacheControl`
  （system + 最后 2 条消息打 cache_control）；严格上游拒收时降级（`cachecontrol.go:15-27`：4xx body 点名就去掉标记
  **重发一次**并记住该端点）。

### 6.5 只把用得到的工具放到线上
`activeToolSet.ts:1-17` 两条硬不变量：**activeTools 绝不能是完整目录**（PM-011：~145 个工具全发，每个 provider
都在为它烧 token，还触发 Anthropic tool-count 检查）、**always-on 工具绝不能悄悄掉**。
`ALWAYS_ACTIVE_TOOL_KEYS = ['ToolSearch','AskUserQuestion',…]`（`:22`）；
`TOOL_COMPANIONS = {Bash:[BashOutput,KillShell], Task:[TaskOutput]}`（`:34-37`）保证「发起工具永远带收尾工具」，
其余靠 ToolSearch 按需激活。`turn-tool-set.ts:43 gateTurnToolSet` 是技能门/工具键/手选工具门；手选时连
ToolSearch 都去掉（`:22-29`）。

### 6.6 网关亲和性：`x-session-id`
`subagentSessionId(parent, runId)` = `${parent}:subagent:${runId}`（`llm-session.ts:12-32`）；
`runInLlmSession` 用 `AsyncLocalStorage` 把 threadId 带到本 turn 的所有旁路调用，`withSessionHeader` 写
`x-session-id`。收益：不写时网关（Magpie 账号轮换）会把同一 chat 的**并发子代理全塞到同一账号**；
每个 run 一个 id 后「各拿一个账号、各保各的 cache」。

### 6.7 硬性花费闸门与「宁可多等」
- 每 turn 时间/费用上限 `chat.maxTurnMinutes` / `chat.maxTurnCostUsd`（`runlimits.go:24-64`，按
  `ModelPricing{input,output,cacheRead,cacheWrite}` 算 `:69-80`）；**超限那一步照常收尾（工具结果保留）**，然后以
  `turnLimitMessage` 结束（`:3-8`）。
- cron 配额退避（§4.1）；空闲超时放宽到 4×/5×（§2.7）——**宁可多等，不要反复切断重发**
  （`stream-idle-timeout.ts:6-16` 是「一断再断，Bot 从不说话」的事故复盘）。
- Fast/priority 档按 step 发 header（`runner.go:1650`、`:1753 stepFastHeaders`）；`subagentFastMode`
  （`managedAgents.ts:39-43`）「**免得 Fast 聊天把每个子代理都按 fast 价格计费**」。
- 分析预算宁弃不等：`pre-turn-analysis.ts:30-31` `ANALYSIS_HEAD_START_MS = 2_000`、
  `MEMORY_REWRITE_BUDGET_MS = 1_500`，超时就放弃并退回用户原话。

### 6.8 用量账本
`usage-tracking.ts:6-18`：以前 usage 页只统计 `usage_records`（按 assistant message），**工具模型和跑别的模型的
子代理从不产生 message 行**所以看不见。现在 `wrapGenerate/wrapStream` 给每次调用写 `aux_usage_records`
（`purpose: tool|subagent|vision|channel`，`:18`；`flattenProviderUsage:37-50` 含 cacheRead/cacheWrite/reasoning）。

---

## 7. 并发与取消
- **注册表的记录在册者是 Go**（`server-go/internal/genreg`，thread → `{owner node|go, turnId}`），Node 的
  `activeGenerations` 是镜像（`generation-registry.ts:1-11`），每次变更顺 `/ws/threads` 桥有序发 Go，
  「两个进程在每个帧边界持有同一组 key」（`:9-11`）；generation id 从 `GO_GID_BASE = 2**40` 起（`:39`），
  `assignGenerationId:55-64` 让 Node 用 Go 预留的 id。
- 取消：`Abort:844` / `GenFrames:856` / **`SteerTurn(turnID)(live,bgResume):866`**（steer 与后台恢复共用入口）/
  **`HoldStop(turnID)(release,ok):886`**（「停止」被 hold 到 finalize 落完再放）。
- 线程 fan-out：`threadFanout.ts:1-16`，`alma thread send` 在另一线程当作用户输入跑、`thread wait` 等 idle；
  **不建 job 记录表**——「done」由服务器已有状态推导（live generation、queued steers、pending background-resume、
  后台 shell/subagent、active goal）+ 一份内存「上轮怎么结束」。`THREAD_SEND_MAX_LENGTH = 100_000`（`:19`）。
- 幂等：`answerDuplicateSend` / `sendDedupe.take`（`server.ts:22758-22763`）；finalize 与 steer fold 用
  `goTurnBridge.stopGate(threadId)` 串行（`:22781-22782`）。

---

## 8. `/ws/threads` 广播模型（简要）
- 客户端→服务端：`generate_response` / `steer_generation`（`server.ts:22706`、`:22686`）。
- 连接即得全量快照 `generating_snapshot{ids, compacting, subagents}`（`:24161-24172`），之后所有增量帧在其后。
- 扇出带**背压分级**（`:22485-22511`）：
```ts
if (buffered <= WS_BACKPRESSURE_SOFT_BYTES) return true;
if (buffered > WS_BACKPRESSURE_HARD_BYTES && !this.goBridgeSockets.has(client)) { client.terminate(); return false }
if (DROPPABLE_WHEN_BEHIND.has(type)) return false;   // 只丢「下一帧会完整重述的整态」
```
事故（`:22470-22483`）：一个不读的订阅者把 writev buffer 撑到 `partition_alloc` 杀进程。
**可丢的只有整态快照，generation flags 不可丢**。
- Go 服务器用**一条** loopback 桥 socket 承载它名下所有 `/ws/threads` 客户端（`handleGoThreadsBridge:24189-24205`，
  信封 `{type:'__alma_go', op, clientId}`），这条 socket 永不被背压关闭（关掉会一次断掉所有客户端，曾把 cron
  打成「WebSocket not connected」）；桥连接时全量 sync generation 注册表、steer 队列、stop-hold（`:24199-24204`）。

---

## 9. 可借鉴点（对照 AgentFusion kernel）
> 现状：`src/kernel/` 有 `TurnRunner`、`ModelGateway`、`TaskRunner/TaskManager` 的 subagent 工具、简单 `loopGuard`；
> 无 steer、无心跳/后台任务。

1. **把循环护栏做成一组独立可单测的纯函数守卫，挂在流式快照上，而不是塞进 loop 主体。** Alma 的重复调用
   （`repeatedToolCall.ts:51`）、推理自循环（`reasoningloop.go:61`）、runaway 参数（`runaway-tool-input.ts:87`）、
   截断检测（`cut-off-tool-input.ts:12`）都是 `check(parts) -> Error|null`，彼此不知道对方存在、各有计数器。
   建议把 `src/kernel/loopGuard` 拆成四个卫兵 + 一个数组遍历；错误文案**不含数字与网络词**，免得被重试分类器误判。
2. **两级预算 + 分类 nudge 续跑，而不是「到 100 步就失败」。** 内层 `maxSteps=100`（`runner.go:379`）+ 外层
   auto-continue 10 次（`:389-397`），`announcedNextStep` / `brokeOff` / `length` / `cut-off` 各有独立 nudge 与上限。
   建议 `TurnRunner` 增加 `maxAttempts`（外）与 `maxSteps`（内），并把结束原因分类
   （`empty_stream / announced / cut_off / length / repeated_call / reasoning_loop`），每种给**具体**续跑提示。
3. **steer = 排队 + 折叠 + 「有 steer 就延后本次工具调用」，不取消重来。** 三件事缺一不可：
   (a) 服务端保证用户消息不并发（`generation-routing.ts:21`）；(b) fold 基取「最近一步请求 + 之后回答」
   （`steerFold.ts:23-33`），否则压缩过的历史会被复原；(c) `DeferToolCalls` 在 `steeringPending()` 时跳过工具执行
   并回合成结果（`steerfold.go:170-180`）。已有 `TurnRunner`：先做 (a)+(c)（成本最低），再补 (b)。
4. **两条不同性质的「省钱」：便宜辅助通道 + 前缀稳定。** 辅助调用统一走 `toolModel`（`tool-model.ts:23`）并在
   providerOptions 里**显式关思考**（`aux-reasoning.ts:72`、`thinking-off.ts:22`）；前缀稳定靠「选中集只追加不重排」
   （`autoSelectionOrder.ts:15`）、「服务端触发的 turn 不许新增工具」（`:34`）、「活跃任务表进 `once` 块」
   （`active-tasks.ts:1`）。`ModelGateway` 建议给每条请求打 `purpose(main|aux|subagent|vision)`，
   aux 强制 `reasoningEffort=least` 且默认不带会破坏 cache 前缀的动态段。
5. **子代理的「步数预算三段式」直接照搬 + 并行写进工具描述。** `budgetStep(step, maxSteps, messages)` 返回
   `{toolChoice:'none'} | {messages:[...,note]} | null`（`subagent.go:1014-1030` / `emptySubagentResult.ts:69-78`）：
   最后 1/5 报剩余步数、最后一步禁止工具强制交报告；把「并行 = 一条消息发多个 Task」写进 schema/描述（`task.ts:55-58`）。
6. **后台能力的最小可用集：先做 one-shot 定时 + 看门狗，再做常驻 heartbeat。** 三个零件即可挡住绝大多数
   「无人看管时烧钱/卡死」：(a) 线程级持久化 one-shot（`scheduledSend.ts`，解决「额度重置后自动继续」）；
   (b) 在途互斥 + 陈旧解锁（`heartbeatService.ts:407-418`，20min stale）；(c) 崩溃循环熔断
   （`startupRecovery.ts:20-23`，10 分钟内最多 2 次恢复注入）。都不需要新 UI。

---

### 附：与题面不符 / 未找到的点
- `electron/loop.ts` **不是** agent loop，是线程级定时 loop（§4.2）；仓库**没有** `turn-loop.ts`。
- `settle-step-parts.ts`（18 行）/ `turn-attempt-completion.ts`（61 行）无独立机制：前者把残留 `streaming` part
  标 `done`（steer 折叠后结算气泡），后者只是「是否启用 Gemini AttemptCompletion」的 Go 桥（§2.6）。
- `turn-channel.ts` / `turn-guide.ts` 是**渠道 system prompt 文案**（Telegram 群/私聊、Discord、飞书、微信行为准则），
  与 loop 无关；`turn-hummingbird.ts` 是 QuickChat 的屏幕上下文 prompt 段与其 Go 渲染桥（`:1-29`、`:61-70`）。
- 「外部文章说 Alma 重点是降低调用成本」——§6 九类手段里最能对上的是：独立 `toolModel` + 辅助调用关思考
  （§6.1/6.2）、activeTools 白名单（§6.5）、前缀/缓存稳定性（§6.4/6.6）、「宁可多等不要重发」（§6.7）。
