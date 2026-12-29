# Kernel P4 / P5 契约（Wave 0 冻结）

> 日期：2026-12-28 ｜ 适用：P4「Mission / Crew 账本 + Handoff」、P5「Sprint Harness」
> 共享常量/typedef：`src/kernel/contracts.js`（新增 `MISSION_STATUS`、`RUN_STATUS`、`HANDOFF_STATUS`、`HANDOFF_WRITE_BACKS`、`SPRINT_STATUS`、`CONTRACT_STATUS`、`HARNESS_PHASES`、`HARNESS_DEFAULTS`、`HandoffPacket`、`MissionRecord`、`RunRecord`、`HandoffRecord`、`SprintCriterion`、`SprintGrade`、`SprintRecord`、`ContractRecord`、`EvaluationRecord`、`HarnessProgressEvent`）
> 前序契约：`KERNEL_P1_CONTRACT.md`、`KERNEL_P2_P3_CONTRACT.md` ｜ 背景：`KERNEL_REARCHITECTURE.md`（§2.2.E / §2.2.F）

## 0. 规则

1. 只写自己名下文件；共享契约需改动时在回报里提出。原生 ESM JS + JSDoc、无第三方依赖、Node ≥ 22.19。
2. 测试第一行 `import "./_helpers/env.mjs";`；临时文件放 `TEST_DATA_ROOT`（`testPath`），`onCleanup` 关闭 sqlite/清理；只跑自己的测试。
3. 可预期失败返回结构化结果；编程错误才 throw。中文提示一致。
4. 完成回报：改动文件、实际运行的测试命令与结果、偏离契约处（显式列出）。

| 负责方 | 独占文件 | 测试 |
| --- | --- | --- |
| J 账本 + 接入 | `src/kernel/mission/store.js`、`handoff.js`、`crew.js`、`index.js`；`src/harness/kernel_subagent_tool.js`、`src/harness/kernel_backend.js`（接入账本 + handoff）；`tests/kernel_mission.test.mjs`、`tests/kernel_mission_integration.test.mjs` | 同左 |
| K Sprint Harness 模块 | `src/kernel/mission/sprint/prompts.js`、`grading.js`、`artifacts.js`、`harness.js`、`index.js`；`tests/kernel_sprint_harness.test.mjs` | 同左 |

P5 模块**不 import** `mission/store.js`（并行开发中）：`SprintHarness` 通过构造参数注入 `store`，测试用内存假 store 实现契约 §P5.4 的接口。Wave 4b 再由集成 agent 把真实的 `MissionStore` + `TaskManager` 执行器接进 `SprintHarness`（`handoff.harness.enabled` 分支）。

---

## P4. Mission / Crew 账本 + Handoff（Agent J）

### 4.1 `handoff.js`

- `summarizeText(value, max = 220)`：压缩连续空白为单空格 → trim → 若超长则截到 `max`，优先在最后 `\n` 或空格处截断（仅当断点 ≥ `max*0.6`），否则硬截 `max-1`，末尾加 `…`。
- `summarizeMarkdown(value, max = 220)`：`\r\n?`→`\n`、每行去尾部空白、3+ 连续换行压成 2 个 → trim → 再走摘要截断。
- `normalizeHandoffPacket(input, fallbackGoal, fallbackPrompt)` → `HandoffPacket`：
  - `goal` = trim(input.goal) || trim(fallbackGoal) || `"Complete the delegated task."`
  - `context`：字符串数组（trim 去空）；若为空 → `[summarizeText(fallbackPrompt, 320)]`
  - `constraints` / `acceptanceCriteria` / `artifactRefs`：字符串数组（trim 去空），可接受被字符串化的 JSON 数组（`"[...]"` 先 JSON.parse，失败则当单元素）。
  - `deliverable` = trim(input.deliverable) || `"Return a concise summary of the work completed and the important outcomes."`
  - `writeBack` ∈ `HANDOFF_WRITE_BACKS`，否则 `"summary"`。
  - `harness`：仅当 `input.harness` 是对象时保留，归一为 `{ enabled?: boolean, maxIterationsPerSprint?: number(1–20), resume?: boolean }`（只保留合法字段）。
- `handoffText(packet)`：无有效字段返回 `""`；否则按顺序输出：
  ```
  <handoff>
  Goal: <goal>
  Context:
  - ...
  Constraints:
  - ...
  Deliverable: <deliverable>
  Acceptance criteria:
  - ...
  Artifacts to inspect:
  - ...
  Write back as: <writeBack>
  </handoff>
  ```
  （空字段省略；有 `harness` 且 enabled 时不写进 `<handoff>` 文本。）
- `taskPromptWithHandoff(prompt, handoffOrPacket)`：接受 packet 或原始 input；先 `normalizeHandoffPacket(...)`（fallbackGoal 用 `""`→默认、fallbackPrompt 用 prompt）→ `text = handoffText`；`text` 为空 → 原 `prompt`；否则 `prompt.trim() ? \`${prompt}\n\n${text}\` : text`。

### 4.2 `store.js` — MissionStore

`new MissionStore({ dbPath, db } = {})`（二选一，否则 throw；自己打开的连接 `close()` 时关闭）。建表（幂等，列名 snake_case，读出转 camelCase）：

```sql
CREATE TABLE IF NOT EXISTS agent_missions(
  id TEXT PRIMARY KEY, thread_id TEXT NOT NULL, root_message_id TEXT NOT NULL,
  title TEXT NOT NULL, objective TEXT NOT NULL, status TEXT NOT NULL DEFAULT 'running',
  shared_summary TEXT, harness_mode TEXT, spec_artifact_path TEXT,
  max_iterations INTEGER, current_phase TEXT, current_sprint_id TEXT,
  created_at TEXT NOT NULL, updated_at TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS agent_runs(
  id TEXT PRIMARY KEY, mission_id TEXT NOT NULL, task_id TEXT NOT NULL UNIQUE,
  agent_id TEXT NOT NULL, agent_name TEXT NOT NULL, parent_run_id TEXT,
  spawned_by_handoff_id TEXT, execution_mode TEXT NOT NULL, model TEXT,
  status TEXT NOT NULL DEFAULT 'queued', input_summary TEXT NOT NULL, output_summary TEXT,
  harness_role TEXT, sprint_id TEXT, attempt_number INTEGER,
  created_at TEXT NOT NULL, updated_at TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS agent_handoffs(
  id TEXT PRIMARY KEY, mission_id TEXT NOT NULL, from_run_id TEXT,
  to_agent_id TEXT NOT NULL, to_agent_name TEXT NOT NULL, to_run_id TEXT,
  status TEXT NOT NULL DEFAULT 'created', packet TEXT NOT NULL, result_summary TEXT,
  created_at TEXT NOT NULL, updated_at TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS mission_sprints(
  id TEXT PRIMARY KEY, mission_id TEXT NOT NULL, sprint_number INTEGER NOT NULL,
  title TEXT NOT NULL, description TEXT NOT NULL, agent_id TEXT,
  status TEXT NOT NULL DEFAULT 'pending', created_at TEXT NOT NULL, updated_at TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS sprint_contracts(
  id TEXT PRIMARY KEY, sprint_id TEXT NOT NULL, version INTEGER NOT NULL DEFAULT 1,
  criteria TEXT NOT NULL, negotiation_log TEXT, status TEXT NOT NULL DEFAULT 'draft',
  created_at TEXT NOT NULL, updated_at TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS sprint_evaluations(
  id TEXT PRIMARY KEY, sprint_id TEXT NOT NULL, contract_id TEXT NOT NULL,
  attempt_number INTEGER NOT NULL DEFAULT 1, generator_run_id TEXT, evaluator_run_id TEXT,
  grades TEXT NOT NULL, overall_passed INTEGER NOT NULL DEFAULT 0, feedback_summary TEXT,
  created_at TEXT NOT NULL, updated_at TEXT NOT NULL);
```

索引：`agent_missions(thread_id, root_message_id)`、`agent_runs(mission_id)`、`agent_handoffs(mission_id)`、`mission_sprints(mission_id)`、`sprint_contracts(sprint_id)`、`sprint_evaluations(sprint_id)`。

方法（输入/输出 camelCase；patch 只接受列出的可写字段，未知字段忽略；`updatedAt` 自动刷新；不存在返回 `null` 不抛）：

- Missions：`getOrCreateAgentMission({ threadId, rootMessageId, title, objective })`（按 `(threadId, rootMessageId)` 查，有则**不覆盖** title/objective，无则建）；`getAgentMission(id)`；`getMissionByThreadRoot(threadId, rootMessageId)`；`updateAgentMission(id, patch)`（title/objective/status/sharedSummary/harnessMode/specArtifactPath/maxIterations/currentPhase/currentSprintId）；`listMissions({ threadId } = {})`（`updated_at DESC`）。
- Runs：`createAgentRun({ missionId, taskId, agentId, agentName, parentRunId=null, spawnedByHandoffId=null, executionMode, model=null, status='queued', inputSummary, outputSummary=null, harnessRole=null, sprintId=null, attemptNumber=null })`；`getAgentRun(id)`；`getAgentRunByTaskId(taskId)`；`updateAgentRun(id, patch)`（status/outputSummary/agentId/agentName/executionMode/model/harnessRole/sprintId/attemptNumber/parentRunId/spawnedByHandoffId）；`listAgentRuns(missionId)`（`created_at ASC, rowid ASC`）。
- Handoffs：`createAgentHandoff({ missionId, fromRunId=null, toAgentId, toAgentName, toRunId=null, status='created', packet, resultSummary=null })`；`getAgentHandoff(id)`；`updateAgentHandoff(id, patch)`（status/resultSummary/toRunId/packet）；`listAgentHandoffs(missionId)`。
- Sprints：`createMissionSprint({ missionId, sprintNumber, title, description, agentId=null, status='pending' })`；`getMissionSprint(id)`；`updateMissionSprint(id, patch)`（status/title/description/agentId）；`getSprintsByMissionId(missionId)`（`sprint_number ASC, rowid ASC`）。
- Contracts：`createSprintContract({ sprintId, version=1, criteria, negotiationLog=null, status='agreed' })`；`getActiveContractForSprint(sprintId)`（status=`agreed` 中 version 最大/后建者）；`listContractsBySprintId(sprintId)`。
- Evaluations：`createSprintEvaluation({ sprintId, contractId, attemptNumber=1, generatorRunId=null, evaluatorRunId=null, grades, overallPassed=false, feedbackSummary=null })`；`getEvaluationsBySprintId(sprintId)`（`attempt_number ASC, rowid ASC`）。
- 聚合：`getHarnessDataByMissionId(missionId)` → `{ sprints, contracts, evaluations }`（Alma 同款；contracts 为该 mission 所有 sprint 的合同，evaluations 同上）；`getMissionWithTimeline(missionId)` → `mission` 字段 + `{ runs, handoffs, sprints, contracts, evaluations, summary:{ totalRuns, completedRuns, failedRuns, activeRuns } }`（active = queued/running；failed = failed/cancelled）。
- `close()` 幂等。

### 4.3 `crew.js`

- `registerTask(store, { taskId, threadId, rootMessageId, description, prompt, agentId, agentName, executionMode, model = null, parentTaskId = null, handoff = null })` → `{ missionId, runId, handoffId, parentRunId }`：
  - `threadId`/`rootMessageId` 为空 → 返回全空字符串（不建档，Alma 同语义）。
  - `mission = store.getOrCreateAgentMission({ threadId, rootMessageId, title: summarizeText(description, 72) || agentName, objective: summarizeMarkdown(prompt, 480) })`。
  - `parentRunId = parentTaskId ? store.getAgentRunByTaskId(parentTaskId)?.id || null : null`。
  - 若该 `taskId` 已有 run：更新 handoff（`packet` 归一化后的 JSON、status `accepted`、resultSummary `null`）、更新 run（agentId/agentName/parentRunId/executionMode/model/status `queued`/inputSummary/`outputSummary=null`）、刷新 mission 状态；返回既有 id。
  - 否则：归一化 `packet = normalizeHandoffPacket(handoff, description, prompt)`；`createAgentHandoff({ missionId, fromRunId: parentRunId, toAgentId: agentId, toAgentName: agentName, status: 'created', packet })` → `createAgentRun({ ..., spawnedByHandoffId: handoffId, status: 'queued', inputSummary: summarizeMarkdown(prompt, 240) })` → `updateAgentHandoff(handoffId, { toRunId: runId, status: 'accepted' })` → `refreshMissionStatus(store, missionId)`。
- `syncTaskStatus(store, taskId, taskStatus)`：run 不存在 → no-op。映射 `running→running`、`completed→completed`、`failed→failed`、`cancelled→cancelled`、其它→`queued`。更新 run.status；若有 handoff：running→`accepted`、completed→`completed`、failed/cancelled→`failed`（其它不动）；刷新 mission 状态。
- `syncTaskResult(store, { taskId, success, result, error })`：run 不存在 → no-op；`outputSummary = summarizeMarkdown(result || error || "", 240) || null`；run.status = success ? completed : failed；handoff：status completed/failed、resultSummary = outputSummary；刷新 mission 状态。
- `refreshMissionStatus(store, missionId)`：读 runs：有 queued/running → mission.status `running`；否则有 failed/cancelled → `failed`；否则全部 completed → `completed`；无 runs → 不改。更新 mission（仅当状态变化也照常 touch updatedAt）。
- `getMissionTimeline(store, missionId)` → 直接委托 `store.getMissionWithTimeline(missionId)`。

### 4.4 `index.js`

```js
export { MissionStore } from "./store.js";
export { registerTask, syncTaskStatus, syncTaskResult, refreshMissionStatus, getMissionTimeline } from "./crew.js";
export { summarizeText, summarizeMarkdown, normalizeHandoffPacket, handoffText, taskPromptWithHandoff } from "./handoff.js";
```

### 4.5 接入（`kernel_backend.js` / `kernel_subagent_tool.js`）

- `kernel_backend`：懒建 `MissionStore({ dbPath: kernelDbPath() })`（同 kernel.db 文件，独立连接；`dispose/closeKernelStores` 一并释放）；把 `missionStore` 传给 `createKernelSubagentTool`。
- `kernel_subagent_tool.js`：
  - 每个 job 支持可选 `handoff`（对象）。参数 schema 扩展：top-level 加 `handoff`（single 模式用），`tasks[]`/`chain[]` 的 item 加 `handoff`（保留 `additionalProperties:false` 并把 `handoff` 属性加进 properties；`handoff` 结构：`{ goal?, context? (string[]|string), constraints?, deliverable?, acceptanceCriteria?, artifactRefs?, writeBack?, harness?: { enabled?, maxIterationsPerSprint?, resume? } }`）。
  - 建任务前：`packet = normalizeHandoffPacket(item.handoff, item 描述, job.task)`（仅当 item.handoff 给出或统一都做都行——**契约**：始终归一化一个 packet 入账；没有 handoff 时也归一化默认包）。
  - `prompt = taskPromptWithHandoff(job.task, packet)` 作为 TaskManager 的 prompt（子代理 prompt 里必须出现 `<handoff>…</handoff>` 文本，若 packet 有内容；默认包一定有 goal/context/deliverable/writeBack，所以总会附加）。
  - `task = taskManager.createTask({ description, prompt, lane: agent, modelId: runner.modelId, meta: { threadId: runner.sessionId, toolCallId, rootMessageId: \`turn:${runner.turnCount}\` } })`。
  - `crew = registerTask(missionStore, { taskId: task.id, threadId: runner.sessionId, rootMessageId: \`turn:${runner.turnCount}\`, description, prompt, agentId: agentName, agentName, executionMode: lane, model: runner.modelId || null, parentTaskId: (来自 ctx.meta?.parentTaskId?) || null, handoff: item.handoff })`；把 `missionId/runId/handoffId` 记到 task.meta（`taskManager` 或 store.updateTask）并可以让 lifecycle payload 带 `mission_id/run_id`（HarnessSession 不消费，无害）。
  - 任务结束（resolve 后，无论 done/error/aborted）：`syncTaskResult(missionStore, { taskId: task.id, success: status==='completed', result, error })`；取消时 `syncTaskStatus(missionStore, task.id, 'cancelled')` 也可。
  - 注意 `rootMessageId`: 用 `turn:${runner.turnCount}`（kernel runner turn count）——同一次 subagent 工具调用（含 parallel 两 job）共享同一 mission；下一回合是新 mission。`runner.turnCount` 在 `_runTurn` 自增，kernel_backend 直接读 `runner.turnCount`。
  - 现有 `kernel_subagent_tool` 的 lifecycle/事件/usage 行为保持不变；`tests/kernel_p2p3_integration.test.mjs` 必须继续全绿。
- 新增 `tests/kernel_mission.test.mjs`（store + handoff + crew 单测）与 `tests/kernel_mission_integration.test.mjs`（mock LLM 端到端）：调用带 `handoff` 的 `subagent`（例如 single 或 parallel），断言：
  - 子代理收到的请求 messages/system 里含 `<handoff>` 与约束/验收文本（mock fetch 检查请求 body 的 messages 内容）；
  - `agent_missions` 1 条（同 turn 两 job 复用）、`agent_runs` 2 条 completed、`agent_handoffs` 2 条 completed 且 `packet.constraints` 等字段正确；
  - mission `status === "completed"`，`getMissionWithTimeline` 的 summary 正确。
  - `tests/kernel_p2p3_integration.test.mjs` 仍通过（没有 handoff 时会附加默认 `<handoff>` 文本——确认该测试不依赖「prompt 中不含 handoff」；若有冲突，以保留其断言为准并在回报里说明）。

### P4 测试最少覆盖

- handoff：默认值、字符串化数组解析、writeBack 非法回退、context 空回退 prompt 摘要、harness 字段归一、handoffText 格式/空内容 ""、taskPromptWithHandoff 拼接/空 prompt。
- store：建表/重开、mission 幂等（同 thread+root 返回同一 id 且不覆盖）、各表 CRUD、patch 忽略未知字段、getActiveContractForSprint 选最高 version agreed、list 排序、getHarnessDataByMissionId、getMissionWithTimeline summary、close 幂等。
- crew：registerTask 新建（mission/run/handoff 三行 + 默认 packet）与重复 taskId 更新、parentTaskId→parentRunId、syncTaskStatus 各映射、syncTaskResult 成功/失败写 output/result summary、refreshMissionStatus 四态、无 run 不报错。
- 集成：见 §4.5。

---

## P5. Sprint Harness（Agent K，纯模块）

### 5.1 `grading.js`

- `gradeEvaluation(criteria, report)` → `{ grades: SprintGrade[], overallPassed: boolean }`：
  - `entries = Array.isArray(report?.grades) ? report.grades.filter(g => g && typeof g === "object") : []`。
  - 遍历每条 criterion（用 `criterion.id`、`criterion.threshold`，缺省 threshold 70）：
    - 匹配 `g.criterionId === criterion.id` 的条数：0 → 失败 `{ passed:false, score:0, feedback:"The evaluator did not grade this criterion." }`；>1 → 同类失败（feedback 改为 "The evaluator graded this criterion more than once."）；取 `g = matches[0]`。
    - `score` 必须 isFinite number，否则 null；`feedback = typeof g.feedback === "string" && g.feedback ? g.feedback : "No feedback provided"`。
    - `passed` 非布尔或 score === null → `{ criterionId, passed:false, score: score ?? 0, feedback: "The evaluator's grade is malformed (passed must be a boolean, score a number). " + feedback }`。
    - 否则 `{ criterionId, passed: Boolean(g.passed) && score >= threshold, score, feedback }`。
  - `overallPassed = grades.length > 0 && grades.every(g => g.passed) && report?.overallPassed !== false`（**不信报告里的 true**，只把它当否定票）。
- `settleEvaluation(criteria, run, report, reportPath)` → `{ grades, overallPassed, feedbackSummary }`：
  - `run.success !== true` → 全部 criterion `{passed:false, score:0, feedback:"The evaluator run failed."}`，overallPassed false，feedbackSummary `"The evaluator run failed" + (run.error ? `: ${run.error}` : "")`（**不管磁盘上有没有旧报告**）。
  - `report?.grades` 非数组 → 全部 `{passed:false, score:0, feedback:"Evaluator did not write evaluation file."}`，overallPassed false，feedbackSummary `"Evaluator did not write " + reportPath + ". Ensure the evaluator uses the Write tool."`。
  - 否则 `gradeEvaluation(criteria, report)` + `feedbackSummary = typeof report.feedbackSummary === "string" && report.feedbackSummary ? report.feedbackSummary : null`。

### 5.2 `artifacts.js`

`createArtifactStore({ dataRoot })` 返回对象（方法都同步）：
- `missionDir(missionId)` = `path.join(dataRoot, "missions", missionId)`；`sprintDir(missionId, sprintNumber)` = `<missionDir>/sprints/sprint-${sprintNumber}`；`attemptDir(missionId, sprintNumber, attempt)` = `<sprintDir>/attempt-${attempt}`。
- `writeSpecArtifact(missionId, content)` → `<missionDir>/spec.md`；`readSpecArtifact(missionId)`；`writeContractArtifact(missionId, sprintNumber, version, criteria)` → `<sprintDir>/contract-v${version}.json`（JSON `{version, criteria}`，2 空格缩进）；`writeGeneratorArtifact(missionId, sprintNumber, attempt, content)` → `<attemptDir>/generator-output.md`；`writeEvaluationArtifact(missionId, sprintNumber, attempt, grades, overallPassed, feedbackSummary)` → `<attemptDir>/evaluation.json`；`writeSummaryArtifact(missionId, content)` → `<missionDir>/summary.md`。所有写操作自动 `mkdirSync(recursive:true)`，返回路径。
- `readJsonArtifact(filePath)` → 解析或 `null`：文件不存在/读失败 → null；先 trim 并去掉首尾 markdown 围栏（```json / ``` 包裹）；`JSON.parse` 失败则做**轻量修复**后重试：去 BOM、把中文引号/弯引号替换为直引号（仅当整体解析失败时尝试）、去对象/数组尾逗号（`,\s*([}\]])` → `$1`）、去 `//` 行注释；仍失败 → `null`（不抛）。修复时不要破坏字符串内合法的逗号/引号——仅在解析失败路径才做；测试覆盖简单尾逗号、围栏、不可修复返回 null。

### 5.3 `prompts.js`

四个函数，返回中文字符串（保留必要英文 key/schema 原样）：
- `buildPlannerPrompt(userBrief, artifactDir, agentCatalog?)`：
  - 严格照 Alma 语义（见背景 §2.2.F）：角色（战略产品规划者）、`## 用户简报` 放 userBrief、步骤（分析→架构→拆 3–10 个按依赖排序的 sprint→可验证验收标准→可探索代码库/联网）、可选 `## 可用专家` 放 agentCatalog（引导用其 id 填 `agent_id`，不确定填 developer；无 catalog 时要求每 sprint `agent_id: "developer"`）。
  - 必须写 `<artifactDir>/sprints.json`：JSON 数组，每项 `{ number, title, description, agent_id, criteria: [{ id, description, threshold, weight, source }] }`；schema 示例必须出现在提示里。
  - 验收标准硬规则（必须含同义条款）：用户给出的标准**原文不可改写**并标 `source:"user"`；**不得重新定义成功**（必败条件保持必败，不许换成“记录失败即通过”）；planner 追加的标准标 `source:"planner"` 且少（没有依据的样式/格式要求不要加）；只有一条明确标准时不要凑数；标准必须能用工具验证（shell/读文件/HTTP）。
  - 第二步：写完后给用户一份干净的中文规格摘要（产品标题/概述/架构要点/sprint 计划概览）；规则：sprint 要小（5–15 个文件改动）、第一个 sprint 是地基、`sprints.json` 是唯一事实来源。
- `buildGeneratorPrompt(sprint, criteria, { specPath, contractPath, prevEvalPath? }, priorFeedback?)`：
  - 角色：实现 Sprint N 的软件工程师；包含 sprint 标题/描述、契约标准列表（`- [id] description (threshold: X/100, weight: Y)`）、上下文文件路径（产品规格 specPath、契约 contractPath、prevEvalPath 若给）。
  - priorFeedback（`{ grades, feedbackSummary, attemptNumber }`）存在时：标题 `## Previous Attempt N Failed — Evaluator Feedback`；失败项 `### Failed Criteria (FIX THESE):` 每行 `- [criterionId] feedback (Score: x)`；通过项 `### Passed Criteria (DO NOT REGRESS):` 同格式；`### Evaluator Summary`；结尾“修复失败项同时保持已通过项不回退”。
  - 工作流 6 步（读规格/契约 → 读代码 → 计划 → 实现 → 自检 → 总结）；自检要求：每个标准自己跑测试/查文件/调接口验证；独立 evaluator 会挑刺。
- `buildEvaluatorPrompt(sprint, criteria, { specPath }, evaluationFilePath)`：
  - 角色：独立、严格的质量评估者；“与生成者分离”“模型倾向自夸”“不要信任生成者自述”；标准列表带 `(USER-STATED)` 标注（source === "user" 时）。
  - 流程：每条标准 读代码/文件 → 至少跑一条验证命令（test/curl/grep 等）→ 记录具体证据 → 0–100 打分 → 只在 score ≥ threshold 时 passed。
  - 规则：空证据=自动 0 分失败；“看起来没问题”无命令=失败；部分实现按完成度给部分分；要么过阈值要么失败不四舍五入；无法验证（如服务未启动）记 0 分并说明原因；USER-STATED 按字面判，不得重解释/弱化/替换，若字面检查失败即失败。
  - 上下文 specPath；验证方式（Glob/Grep/Read/Bash 跑测试/检查实际代码而非摘要）；输出：写 `evaluationFilePath` JSON `{ grades:[{criterionId,passed,score,feedback}], overallPassed, feedbackSummary }`，再给用户一份中文 QA 报告。
- `buildSummaryPrompt(missionTitle, sprintResults)`：`sprintResults: Array<{ sprint: {sprintNumber,title}, passed, attempts }>`；输出 `## Mission Summary: <title>`、`### Results` 每行 `- Sprint N "title": PASSED|FAILED（attempts===0 ? "passed in a previous run, evaluation on record" : `${attempts} attempt(s)`）`、`### Overall: passed/total sprints passed`、要求总结（做了什么、关键决定、未完成缺口、下一步建议）。

测试断言：包含 userBrief/路径/标准行；`source:"user"` 出现 USER-STATED；priorFeedback 的 FIX THESE / DO NOT REGRESS / 分数；planner 的关键硬规则短语（可用正则宽松匹配：原文不可改写、source.*user、source.*planner、3-10、sprints.json、5-15）；summary 文案与 attempts===0 特殊说明。

### 5.4 `harness.js` — `SprintHarness`

```js
new SprintHarness({
  store,             // MissionStore 接口子集（注入；见下）
  artifacts,         // createArtifactStore(...) 的返回对象
  executeAgent,      // async (req) => ({ success, result?, error?, usage? })
  onProgress = null, // (event: HarnessProgressEvent) => void
  maxIterationsPerSprint = HARNESS_DEFAULTS.maxIterationsPerSprint,  // 5
})
```
- `store` 需要实现（仅这些）：`getSprintsByMissionId(missionId)`、`getEvaluationsBySprintId(sprintId)`、`createMissionSprint({missionId, sprintNumber, title, description, agentId})`、`updateMissionSprint(id, patch)`、`createSprintContract({sprintId, version, criteria, status})`、`getActiveContractForSprint(sprintId)`、`createSprintEvaluation({sprintId, contractId, attemptNumber, grades, overallPassed, feedbackSummary})`、`updateAgentMission(id, patch)`。
- `executeAgent(req)`：`req = { description, prompt, subagentType, agentProfileId, harnessRole: "planner"|"generator"|"evaluator", sprintId?, attemptNumber?, signal? }`；返回 `{ success, result?, error? }`。
- `async runMission({ missionId, userBrief, signal = null, maxIterationsPerSprint } = {})` → `{ success, result, error? }`：
  1. 初始化：`maxIter = clamp(maxIterationsPerSprint || this.maxIterationsPerSprint || 5, 1, 20)`；`store.updateAgentMission(missionId, { harnessMode:"sprint-harness", maxIterations: maxIter, currentPhase:"planning" })`（失败仅 warn，不中断，和 Alma 一致）；`missionDir = artifacts.missionDir(missionId)`。
  2. 规划或续跑：
     - `existing = store.getSprintsByMissionId(missionId)`；非空 → 续跑：`planList = artifacts.readJsonArtifact(path.join(missionDir, "sprints.json")) || []`；`criteriaByNumber = new Map(planList.map(s => [s.number, s.criteria]))`；逐个 sprint：若 status === "passed" 则查 `store.getEvaluationsBySprintId(s.id)`，无任一条 `overallPassed` → `store.updateMissionSprint(s.id, { status: "pending" })` 且本地 status 改 pending；组装 `{...sprint, status, rawCriteria: criteriaByNumber.get(s.sprintNumber)}`。`emitProgress({phase:"planning", detail: \`Resuming mission — ${passedCount}/${sprints.length} sprints already passed${resumeFrom ? `, continuing from sprint ${resumeFrom.sprintNumber}` : ""}\`})`；`store.updateAgentMission(missionId, { currentPhase: "generating" })`。
     - 否则 → 规划阶段：`updateAgentMission({currentPhase:"planning"})`；progress `{phase:"planning", detail:"Running planner agent to produce product specification"}`；prompt = `buildPlannerPrompt(userBrief, missionDir, null)`（P5 不接专家目录；传 null）；`res = await executeAgent({ description:"Plan product specification", prompt, subagentType:"Plan", agentProfileId:"planner", harnessRole:"planner", signal })`；`!res.success` → throw `Planner failed: ${res.error || "Unknown error"}`；`sprintList = artifacts.readJsonArtifact(path.join(missionDir, "sprints.json"))`；不是非空数组 → 按文件是否存在抛不同信息（同 Alma 文案：`Planner wrote ... but it could not be parsed as a non-empty sprint array...` / `Planner did not write sprints.json to ...`）；`specPath = artifacts.writeSpecArtifact(missionId, res.result || "")`；逐项 `store.createMissionSprint({ missionId, sprintNumber: s.number, title: s.title, description: s.description, agentId: s.agent_id || null })` 并带 `rawCriteria: s.criteria`；`updateAgentMission(missionId, { specArtifactPath: specPath })`；progress `Planner produced N sprints`。
     - `sprints.length === 0` → throw `"Planner produced no sprints"`。
  3. Sprint 循环（按 sprints 顺序）：`signal?.aborted` → break；`sprint.status === "passed"` → push `{ sprint, passed:true, attempts:0 }` 并 continue；否则 `runSprint`：
     - `updateMissionSprint(sprint.id, { status: "active" })`；
     - 契约：`criteria = normalizeCriteria(sprint.rawCriteria, sprint)`：非空数组逐项 `{ id: c.id || \`c${i+1}\`, description, threshold: typeof number ? c.threshold : 70, weight: typeof number ? c.weight : 1, ...(c.source === "user" || c.source === "planner" ? { source: c.source } : {}) }`；空则回退单条 `{ id:"c1", description:\`Sprint ${n} "${title}" is fully implemented and working\`, threshold:70, weight:2 }`。`store.createSprintContract({ sprintId: sprint.id, version: 1, criteria, status: "agreed" })`；`artifacts.writeContractArtifact(missionId, sprint.sprintNumber, 1, criteria)`；`contractId = store.getActiveContractForSprint(sprint.id)?.id || "unknown"`。
     - `priorFeedback = null`；for attempt 1..maxIter：
       - `signal?.aborted` → throw `"Harness cancelled"`；
       - 生成：`updateAgentMission(missionId, { currentPhase:"generating", currentSprintId: sprint.id })`；progress `{ phase:"generating", detail:\`Sprint N attempt M\`, sprintNumber, attemptNumber }`；`specPath = \`${missionDir}/spec.md\``；`contractPath = artifacts 的 contract-v1.json 路径`（`path.join(missionDir, "sprints", \`sprint-${n}\`, \`contract-v${1}.json\`)` 与 artifact 写入一致）；`prevEvalPath = priorFeedback ? path.join(missionDir,"sprints",`sprint-${n}`,`evaluation-${priorFeedback.attemptNumber}.json`) : undefined`；prompt = buildGeneratorPrompt(sprint, criteria, { specPath, contractPath, prevEvalPath }, priorFeedback)；`gen = await executeAgent({ description:\`Build Sprint ${n} (attempt ${m})\`, prompt, subagentType:"coder", agentProfileId: sprint.agentId || "developer", harnessRole:"generator", sprintId: sprint.id, attemptNumber: attempt, signal })`；`artifacts.writeGeneratorArtifact(missionId, n, attempt, gen.result || gen.error || "")`；`!gen.success` → throw `Generator failed on Sprint ...`。
       - 评估：`updateAgentMission(..., { currentPhase:"evaluating", currentSprintId: sprint.id })`；progress `Evaluating Sprint ...`；`evalFilePath = path.join(missionDir,"sprints",\`sprint-${n}\`,\`evaluation-${attempt}.json\`)`；**`fs.rmSync(evalFilePath, { force: true })`**；`prompt = buildEvaluatorPrompt(sprint, criteria, { specPath }, evalFilePath)`；`ev = await executeAgent({ description:\`Evaluate Sprint ${n} (attempt ${m})\`, prompt, subagentType:"general-purpose", agentProfileId:"evaluator", harnessRole:"evaluator", sprintId: sprint.id, attemptNumber: attempt, signal })`；`report = ev.success ? artifacts.readJsonArtifact(evalFilePath) : null`；`settled = settleEvaluation(criteria, ev, report, evalFilePath)`；`artifacts.writeEvaluationArtifact(missionId, n, attempt, settled.grades, settled.overallPassed, settled.feedbackSummary)`；`store.createSprintEvaluation({ sprintId: sprint.id, contractId, attemptNumber: attempt, grades: settled.grades, overallPassed: settled.overallPassed, feedbackSummary: settled.feedbackSummary })`；progress `Sprint N attempt M: x/y criteria passed ✓/✗`；
       - `settled.overallPassed` → `updateMissionSprint(sprint.id, { status:"passed" })` → return `{ passed:true, attempts:attempt }`；
       - 否则 `priorFeedback = { grades: settled.grades, feedbackSummary: settled.feedbackSummary, attemptNumber: attempt }`；progress `{ phase:"generating", detail:\`Sprint N attempt M failed, retrying...\` ... }`。
       - 循环完 → `updateMissionSprint(sprint.id, { status:"failed" })` → return `{ passed:false, attempts:maxIter }`。
     - 结果 push；`!result.passed` → progress `{ phase:"failed", detail:\`Sprint N failed after X attempts. Halting.\`, sprintNumber }` 然后 **break**（后续未处理的 sprint 标 skipped）。
  4. 收尾：未处理 sprint（不在结果集）→ `updateMissionSprint(s.id, { status:"skipped" })`；`allPassed = results.every(r => r.passed) && results.length > 0`（全过才算成功；若一个都没跑且 empty 已在上抛错）；`summary = buildSummaryPrompt(String(userBrief||"").slice(0,200), results)`；`artifacts.writeSummaryArtifact(missionId, summary)`；phase = allPassed ? completed : failed；`updateAgentMission(missionId, { currentPhase: phase, status: allPassed ? "completed" : "failed" })`；`passedCount`；`resultMsg = \`Mission ${allPassed ? "completed" : "partially completed"}: ${passedCount}/${sprints.length} sprints passed.\``；progress(phase,resultMsg)；返回 `{ success: allPassed, result: resultMsg + "\n\n" + summary, error: allPassed ? undefined : \`${sprints.length - passedCount} sprint(s) failed\` }`。
  5. 顶层 catch：`store.updateAgentMission(missionId, { currentPhase:"failed", status:"failed" })`（warn on error）；返回 `{ success:false, result:"", error: String(err.message || err) }`。
  - `emitProgress` 回调异常必须吞掉；`updateAgentMission` 失败只 warn（不中断）。
  - 支持 `signal`：在挑 attempt 前检查 `signal.aborted` 并在生成/评估调用里透传 `signal`；abort 会走到 catch 返回 success:false（error 含 cancelled/aborted）。
  - 并发锁：模块级/实例级 Set 记录运行中的 missionId，同一 mission 已在跑时 `runMission` 立即返回 `{ success:false, result:"", error:"Mission harness is already running for this mission" }`；finally 清除。
- `sprint/index.js` 导出：`SprintHarness` from harness.js、`gradeEvaluation, settleEvaluation` from grading.js、`createArtifactStore` from artifacts.js、`buildPlannerPrompt, buildGeneratorPrompt, buildEvaluatorPrompt, buildSummaryPrompt` from prompts.js。

### P5 测试最少覆盖（`tests/kernel_sprint_harness.test.mjs`，全部离线；临时目录用 TEST_DATA_ROOT/testPath）

- grading：缺条目、重复条目、passed 非布尔、score 非有限数、score 低于阈值、等于阈值、`overallPassed:false` 显式否定、全过但缺一条、`settleEvaluation` run 失败→全失败、report 缺 grades、feedbackSummary 空转 null、feedbackSummary 正常保留。
- artifacts：路径布局（missionDir/sprintDir/attemptDir/spec/contract/generator/evaluation/summary 文件存在与内容）；readJsonArtifact：正常 JSON、```json 围栏、尾逗号修复、弯引号修复、不可修复返回 null、文件不存在 null。
- prompts：包含 brief/路径/标准行/USER-STATED（source user）、priorFeedback 的 FIX THESE / DO NOT REGRESS / (Score:)、planner 硬规则关键短语、summary 的 attempts===0 文案、总体计数。
- harness（内存假 store 实现 §5.4 接口 + 假 executeAgent 脚本）：
  1. Happy path：planner 写 sprints.json（在 executeAgent 里往 `${missionDir}/sprints.json` 写）→ generator 调用 → evaluator 写 evaluation-1.json → 全过 → mission completed；断言 store 记录（sprints/contracts/evaluations）、artifact 文件（spec/generator-output/evaluation/summary）、progress 相位顺序、executeAgent 的 description/agentProfileId/harnessRole、contract criteria 保留 source。
  2. 重试：第一次 evaluator 给一条低分失败 → attempt 2 的 generator prompt 含 FIX THESE 与失败反馈 → 第二次通过；attempts=2；evaluations 两条。
  3. 失败停机：maxIterationsPerSprint=2，两次都失败 → mission failed，sprint failed，后续 sprint 标 skipped，summary 写出，error 含 failed。
  4. 续跑：预置 store 两个 sprint（1 passed 且有 overallPassed evaluation；2 pending）+ 磁盘 sprints.json → planner 不被调用（executeAgent 记录 harnessRole 序列无 planner）；sprint1 被跳过（attempts 0）；sprint2 执行；再测 passed 但无通过评估记录 → 被重置 pending 并重跑。
  5. 旧评估文件：磁盘预先放一个 passing `evaluation-1.json`，evaluator 本次运行失败（或写失败分）→ 结果不得通过（文件被先删 + settle 判失败）。
  6. 规划失败：planner 成功后 sprints.json 缺失 → 返回 success:false，error 含 “did not write”；planner 返回 success:false → error 含 “Planner failed”。
  7. 契约回退：sprint 无 criteria 时生成默认 c1（threshold 70 weight 2），contract 写入；criteria 缺 threshold/weight 时补充默认值。
  8. 并发锁：同 mission 第二次 runMission 返回 already running（可通过 executeAgent 里触发第二发调用验证）。
  9. signal 中止：中途 abort → success:false，mission phase/status failed。
  10. emitProgress 回调抛错不影响运行。
- 只跑 `node --test tests/kernel_sprint_harness.test.mjs`；不改其它文件。

---

## Wave 4b（下一步集成，不在本轮模块 agent 范围）

- 把 `SprintHarness` 接进 `kernel_subagent_tool` 的 `handoff.harness.enabled` 分支：`executeAgent` 用 TaskManager 建任务（planner/generator/evaluator 档案）+ crew 账本记 `harness_role`；scope 进度事件映射到主线程事件；`resume` 语义（有未完成 mission 时复用 missionId）。
- 端到端 mock LLM 测试：`subagent {handoff:{harness:{enabled:true}}}` → planner 写 sprints.json → generator 跑出文件 → evaluator 写 evaluation JSON → mission completed；以及续跑证据校验。
