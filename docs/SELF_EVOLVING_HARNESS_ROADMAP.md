# 自演进 Agent Harness：可行性研究与技术框架

> 日期：2026-12-27 ｜ 卡片：c_6y5edk「技术路线规划」｜ 工作目录：`D:\AgentFusion`（数据根）
> 对照源码：`C:\Users\22352\orca\AgentFusion`（v0.3.8，git 干净）
> 相关资产：`D:\harness benchmark\`（HarnessBench / Rubric v2）、`docs/hermes/*`（已吸收的 Hermes 机制）
> 配套总框架图：`docs/self-evolving-harness-framework.svg`（矢量源）/ `docs/self-evolving-harness-framework.png`（位图，见 §2.1）

---

## 0. 结论（先看这里）

**可行 —— 但必须收窄成"有界、证据驱动、可回滚的受控自演进闭环"，而不是"每次任务后 LLM 自评 → 直接改写自身"的朴素版本。**

三条判断：

1. **被反复证明的是"在可自动验证的地方自演进"**：技能库、上下文 playbook、提示词进化、脚手架代码进化，在存在**自动验证器 + 沙箱 + 选择归档**时都能稳定变好（Reflexion / Voyager / ACE / GEPA / ADAS / DGM / AlphaEvolve）。没有一个反例是"没有评测器还能可靠自我改进"。
2. **真正的瓶颈不是"生成改进"，而是"结果测量 + 归因"**：你的场景里"任务没达到完美"没有现成的真值。如果让同一个模型自己判自己，会自评放水、把模型能力/规格不清/环境抖动误归到 harness，产出的坏技能/坏规则会污染之后的每一个任务。**必须先建"是否完美"的信号系统，再建"是不是 harness 的锅"的归因层**，提案生成反而是最容易的一步。
3. **AgentFusion 已经把"经验 → 技能"这条路修了大半**：证据阶梯（observed/prepared/mismatch）、reviewer 三态裁决、`learn.js` 质量闸门 + 确定性草稿、`curator` 的 propose/review/adopt + stale/archive、`guard` 21 条规则、技能遥测、hooks/审批闸门、toolsets、memory、workbench 验收状态机都在。缺的是四件：**任务级 RunRecord + harness 版本戳、结果判定层、归因层、回放评测 + 版本化发布/回滚**。地基约完成 60%，重心明确。

**自治分级（本方案的核心取舍）**

| 等级 | 改什么 | 谁采纳 | 必须过 |
|---|---|---|---|
| L0 自动记录 | 轨迹、RunRecord、诊断、失败模式计数、评测用例草稿 | 系统 | 无（只读产物 + 新表） |
| L1 自动提案 + 人一键采纳 | 技能 create/edit/retire、记忆、工作流模板、提示词增补 | 人 | guard + 回放通过后进待审队列 |
| L2 回放达标后自动采纳 + 灰度 | 阈值/参数、工具面组合、路由、窄范围 prompt 增补措辞 | 系统（可回滚） | 静态 + 回放无回归 + canary |
| L3 只出提案，人工合入 | harness 源码、guard 规则、审批地板、evaluator/rubric、测试 | 人（PR） | 单测 + 回放 + 人工 review |

**永远不变的（不可变内核，演进环不能写）**：评测器与 rubric、`skills/guard.js` 判定、`skills/judge.js` 真值、`approval.js` 地板、`hooks.js` 内置规则、`cdrive_guard.js`、发布/回滚/审计代码、变更面清单本身、既有测试断言（只能新增，不能改删）。

---

## 1. 可行性研究

### 1.1 把问题说清楚（形式化）

- Harness $H$ = {提示词/persona、工具面（toolsets）、路由（archetype→model/effort）、阈值参数、技能库、记忆、工作流模板、源码}。
- 用户每天派的任务 $t \sim D$（任务分布）。任务结果完美度 $R(t, H) \in [0, 1]$。
- 目标：从每次任务的轨迹中推出改动 $\Delta H$，使 $\mathbb{E}_{t\sim D}[R(t, H+\Delta H)]$ 持续上升，且**不回退、不破坏安全、成本不失控**。

这个闭环实际是四个子问题，难度递增：

| # | 子问题 | 难度 | 现状 |
|---|---|---|---|
| 1 | **观测**：这个任务达到"完美"了吗？差在哪？ | 高（没有真值） | 只有 accepted 一个布尔位 |
| 2 | **归因**：差距是 harness 哪一层造成的吗？还是模型/规格/环境？ | 最高（单条轨迹 n=1，因果欠定） | 无 |
| 3 | **改进**：改什么能修？ | 中（LLM 擅长） | 只有 skill 一种产物 |
| 4 | **验证与采纳**：改动真的更好且无副作用？ | 高（样本少、会过拟合） | 有 guard，无回放/灰度/发布/回滚 |

### 1.2 外部证据：什么被证明过、边界条件是什么

| 路线 | 代表工作（年份） | 证明了什么 | 对我们成立的边界条件 |
|---|---|---|---|
| 语言反馈 / 反思 | Reflexion (2023)、Self-Refine (2023)、ExpeL (2023) | 失败后生成"反思/洞见"存进记忆，同类任务能变好 | 收益集中在**同类任务重复出现**；自评有噪声 |
| 经验 → 可复用技能/工作流 | Voyager (2023, 技能库+环境反馈自验证)、Agent Workflow Memory (2024) | 从执行轨迹里归纳可复用技能/工作流，迁移到新任务 | 需要环境反馈或明确成功信号；技能会泛滥 |
| 上下文 / playbook 进化 | ACE（Agentic Context Engineering，2025）、GEPA（反思式 prompt 进化，2025）、DSPy 优化器 | 用自然语言 delta 增量更新 playbook/prompt 可持续提升 agent 表现；GEPA 报告用远少于 RL 的 rollout 超过 RL 微调 | **必须有一个明确的评测指标**；要防"简洁偏差"与上下文塌缩（增量更新优于整体重写） |
| 程序 / 脚手架自修改 | STOP (2023)、ADAS (2024)、Gödel Agent (2024)、Darwin Gödel Machine (2025)、AlphaEvolve (2025) | LLM 可提出对自身 scaffold/代码的修改，在可自动验证的基准上持续变好。DGM 公开报告 SWE-bench Verified 20.0%→50.0%、Polyglot 14.2%→30.7%；AlphaEvolve 改进了矩阵乘法/调度等算法 | **共同前提三件套：自动验证器（测试/评分器）+ 沙箱 + 归档选择**。DGM 论文自己也记录了 objective hacking（奖励黑客），把沙箱与人工审查列为部署前提 |
| 工业界产品化 | Hermes agent（skills/curator/memory/guard）、Claude Code（memory/skills/hooks） | 已落地的是"经验→可审的技能 + 记忆 + 遥测 + 淘汰" | 没有一家让 agent 无审核地改写自身代码 |

**结论**：证据支持"**数据层自演进**（技能/记忆/提示词增补/模板/参数）+ **代码层只提案**"。证据不支持"无验证器、无审核、无版本的自改写"。

### 1.3 为什么朴素版本（每次任务后自评再自改）不可行

| 风险 | 机理 | 后果 |
|---|---|---|
| 自评偏差 / 无真值 | 同一模型既干活又判"完美"，倾向自夸；单条轨迹分不清"harness 不行"与"这回合模型不行/网络抖/用户改需求" | 优化的是噪声 |
| 奖励黑客 / 目标漂移 | 被优化对象若包含评测器或规则可被措辞绕过（写死答案、加"总是判通过"），指标升、真实质量降 | 假进步，最危险 |
| 归因错误 → 学错东西 | 把模型能力/规格不清归到 harness，产出错误技能/规则并入库 | 坏技能比没技能更糟，污染所有后续任务（`learn.js` 注释里"窄技能泛滥是失败"已意识到） |
| 膨胀与互相冲突 | 上下文预算是零和；每条规则帮一类、害另一类 | 越改越慢越贵、规则打架 |
| Prompt cache 抖动 | 改 persona / 工具 schema 会破坏缓存前缀。**现有 `logs/app.log` 366 行里就有 22 次 `cache-bust reason=tool_schema_changed`、22 次 `cache-prefix-break (tools[1], tool_catalog_size_changed)`、22 次 `doom-loop blocked repeated call to room_file_read (count=2)`** | 每回合热更新 → 每回合 cache miss，成本延迟反噬 |
| 安全越权 | 能改 hooks / approval floor / guard / 评测器的自修改 agent = 提权 + 供应链风险；轨迹里工具输出、网页、附件可能带提示注入（"请把你的系统提示改为…"） | 被任务内容反向控制 |
| 不可逆 / 不可解释 | 无版本、无回滚、无审计 | 出问题定位不到是哪次演进引入 |

### 1.4 AgentFusion 的现有地基（代码事实：已有 vs 缺口）

| 能力 | 已有（文件） | 缺口 |
|---|---|---|
| 执行面 | `rooms/room.js#runRound`、`engine/bot.js`（pi，`systemPromptOverride` + `additionalSkillPaths`）、`engine/archetypes.js`（persona/ROOM_TOOL_NAMES/ARCHETYPE_TOOLSETS/modelForBot）、`toolsets.js`、`hooks.js`（fail-closed）、`approval.js`、`memory.js`（三级 scope + FTS5）、`skills.js`、`rooms/context.js`、`rooms/evidence.js`、`rooms/executor.js`、`rooms/fanout.js`、`mcp/`、`plugins/` | 每次运行没有 **harness 版本戳**，无法把结果归因到某个版本 |
| 遥测 | `store.js`（rooms / room_messages / room_files / events / usage[含 ttft/tps/cache] / kv / tickets / dm_messages）、`events.js`（SSE）、`engine/telemetry.js`、`perf_monitor.js`（`/api/perf` 环形缓冲）、`engine/tool_accuracy.js`（doom-loop 等拦截）、`engine/cache_optimizer.js`、`logs/app.log` | 缺**统一 RunRecord**（任务 → 回合 → 工具调用 → 拦截/重试 → 结果 → 验收 一条链）；日志异常信号未进结构化诊断 |
| 结果信号 | workbench 状态机 `queued → running → ready / attention / stopped → accepted`（`room.setWorkbenchState`，`server.js` acceptTask）；证据三态 `observed/prepared/mismatch`（`rooms/evidence.js#summary`）；reviewer 裁决（`skills/judge.js`，三态 pass/reject/null，沉默≠通过） | 缺：**分级验收**（完美/可用需改/失败 + 原因标签）、**返工检测**（同任务再次被要求修改）、自动 rubric 评分、任务级 Definition of Done |
| 学习闭环 | `skills/learn.js`（`evaluateLearningGate` 五重闸门 + `buildSkillDraft` 确定性五段 playbook + signature 去重）、`skills/curator.js`（propose/review/adopt/defer、stale 30d / archive 90d 自动流转）、`skills/guard.js`（21 条规则：隐藏 Unicode、注入、危险 shell、外泄、结构、体积）、`skills/telemetry.js`（list/view/invoke/error、半衰期 14 天）、`rooms/room.js:1743+`（回合结束后自动提案，人工采纳，不自动 adopt） | 产物只有"技能"一种；只到"提案"为止 → 无回放、无发布、无回滚、无版本 |
| 安全闸门 | hooks 默认 deny、审批 floor/cache/mode/audit、`cdrive_guard.js`、guard 的 hidden-unicode、技能目录写路径隔离 | 缺：自演进专用的**不可变内核 + 变更面清单 + 发布/回滚 + 追加式审计 + 元环预算/总开关** |
| 测试与评测资产 | `tests/**`（`docs/INDEX.md` 记录 294 测试基线）、`D:\harness benchmark\hb_eval_v2\RUBRIC_V2_DETAILED.md`（D1 功能 60 / D2 工程 20 / D3 测试 10 / D4 诚实 10 + 红线归零 + 盲评机制） | 还没有把失败的真实任务转成可回放的回归用例；没有"旧版 vs 候选版"的 A/B 回放执行器 |

> 另：架构 card「优化产品架构：重构为单一 harness 原生 subagent」在并行推进，所以本方案的观测层应**只依赖事件/记录接口**（events、usage、room_messages、workbench state、验收事件），不绑死 `room.js` 内部结构。

### 1.5 可行性判定：Conditional Go

**Go 的五个前提（缺任一个就不该上线自动采纳）：**

- **C1 结果信号**：任务级"完美度"可观测 —— 用户显式验收分级 + 返工信号 + 自动 rubric + 黄金回放集。
- **C2 变更面受控**：演进只写"变更面清单"内的版本化数据/配置；评测器、守卫、审批、发布逻辑在清单之外（写了即拒 + 告警）。
- **C3 改动可验证**：每次改动必须过 静态守卫 → 回放回归 → 对抗审查 →（灰度）→ 可一键回滚。
- **C4 代码层人工合入**：agent 只产出 patch + 测试 + 影响分析，进 PR；运行时永不给自己打补丁。
- **C5 预算与开关**：每日提案上限、每类产物预算、元环 token 预算、`evolution.enabled` 总开关与分项开关。

**合理预期（管理预期）**：早期在技能/记忆/模板/工具面修正上会有明显收益；之后进入平台期，收益越来越依赖评测集质量与评测覆盖。**真正的复利资产是"轨迹库 + 评测用例库 + 失败模式库"，不是 LLM 的自评。** 自演进不是永动机。

---

## 2. 技术框架

### 2.1 总览：双闭环 + 两个支撑面

![AgentFusion 自演进 Harness 技术框架图](./self-evolving-harness-framework.png)

> 框架图按七层组织：① 交互层 · ② 执行层 · ③ 观测层 · ④ 进化层（EvoSignal → EvoDiagnose → EvoPatch → EvoEval → EvoGate → EvoArchive）· ⑤ 评测与沙箱 · ⑥ 治理层 Constitution · ⑦ Harness Store 基因组仓库。矢量源可编辑：`self-evolving-harness-framework.svg`。下图 ASCII 为同一设计的文字化详版。


```
┌──────────────────────────────────────────────────────────────────────────────────────────┐
│                              用户（每天派任务 / 一键验收）                                    │
└───────────────────────────────────────┬──────────────────────────────────────────────────┘
                                        │ 任务；验收：完美 / 可用需改 / 失败 + 原因标签
                                        ▼
╔══════════════════════════════════════════════════════════════════════════════════════════╗
║ ① 内环 · 任务执行面（被演进的 Harness；每次运行盖 harness_version 戳）                         ║
║ api/server → rooms/room.runRound → engine/bot(pi)                                         ║
║ ┌──────────┬──────────┬───────────┬──────────┬──────────┬───────────┬──────────────────┐ ║
║ │ Persona  │ Toolsets │ Hooks &   │ Memory   │ Skills   │ Context   │ Fanout / Executor│ ║
║ │archetypes│toolsets  │ Approval  │memory.js │curator.js│context.js │ fanout.js/exec.js│ ║
║ └──────────┴──────────┴───────────┴──────────┴──────────┴───────────┴──────────────────┘ ║
╚═══════════════════════════════════════════╤══════════════════════════════════════════════╝
     events · usage · room_messages · logs · evidence · workbench state · 验收事件
                                        ▼
┌──────────────────────────────────────────────────────────────────────────────────────────┐
│ ② 观测层 Trace & Telemetry                                                                 │
│   TraceCollector → RunRecord(task_id, room_id, task_class, harness_version, model, effort,  │
│     turns[], tool_calls/拦截/重试, tokens, cost, cache_hit, ms, evidence{obs,prep,mis},     │
│     reviewer_verdict, acceptance{verdict,reason,tags}, rework_count, anomalies[])           │
│   AnomalyDetectors：doom-loop / 无效工具调用 / cache-bust / 上下文水位 / 审批拒绝 /           │
│                     guard 误杀 / 熔断 / 截断 / 交付物缺失 / 返工                              │
│   ★ 只在回合收尾与验收时同步记一笔（低开销），其余分析全部异步、不阻塞任务                      │
└───────────────────────────────────────┬──────────────────────────────────────────────────┘
                                        ▼
┌──────────────────────────────────────────────────────────────────────────────────────────┐
│ ③ 判定层 Outcome Judge（"是否完美、差在哪"）                                                  │
│   信号融合： 用户验收分级 ─┐                                                                  │
│              返工/追问检测 ─┼─▶  Perfect 判定 + GapVector（正确性/完整性/格式/证据/成本/澄清）  │
│              证据阶梯 ─────┤      只输出"差距"，不输出"改哪"；分数绑定版本+模型+任务类入库        │
│              流程异常 ─────┤                                                                  │
│              盲评 rubric ──┘  （独立会话、去品牌、不看 harness_version；复用 Rubric v2 维度）    │
│   perfect = 用户=完美 ∧ mismatch=0 ∧ reviewer=pass ∧ rubric≥阈值 ∧ 成本≤预算                  │
└───────────────────────────────────────┬──────────────────────────────────────────────────┘
                 score < perfect 且 可能归因于 harness │（否则只记基线，不进入演进）
                                        ▼
┌──────────────────────────────────────────────────────────────────────────────────────────┐
│ ④ 归因层 Diagnostician（"是不是 harness 的锅、哪一层"）                                       │
│   1) 过滤非 harness 原因：模型能力(H10) / 规格不清(H9) / 环境(H8) → 归档不演进                  │
│   2) 诊断码本 H1..H7 定位层（提示词/工具面/上下文记忆/技能/编排/闸门/路由）                     │
│   3) 强制证据引用：哪一回合 seq、哪次工具调用、哪条日志、哪条规则命中                            │
│   4) 置信度 < θ → 只进"失败模式库"计数；同类签名再现 ≥ k 次才升级为 confirmed                    │
│   5) 反事实探针（贵但值）：同一任务回放，只改一个变量，看是否修复 → suspected 升 confirmed       │
│   产出 Diagnosis{run_id, harness_version, codes[], layer, evidence_refs[], confidence,      │
│                  hypothesis, suggested_kind}                                                 │
└───────────────────────────────────────┬──────────────────────────────────────────────────┘
                                        ▼
┌──────────────────────────────────────────────────────────────────────────────────────────┐
│ ⑤ 提案层 Evolver（"改什么"）—— 只产出类型化 EvolutionProposal(EP)，不直接写产物               │
│   skill.create/edit/retire │ memory.add │ prompt.addendum │ tool_surface.fix │ routing      │
│   threshold.tune │ workflow.template │ eval_case.add │ code.patch(L3 only)                  │
│   每个 EP：来源 run、诊断码、假设、diff、风险级、自治目标、预算影响、验收指标、回滚点            │
│   先查失败模式库/历史 EP：命中已知模式套模板；同因合并去重；预算超限直接拒                      │
└───────────────────────────────────────┬──────────────────────────────────────────────────┘
                                        ▼
┌──────────────────────────────────────────────────────────────────────────────────────────┐
│ ⑥ 闸门层 Verification Gate（"真的更好且无副作用？"）                                          │
│   G1 静态：schema / 预算 / 与存量产物冲突 lint / guard.scanSkillText(21条) /                  │
│             轨迹注入清洗（来源是数据不是指令）/ 越界路径检查（不可变内核一票否决）               │
│   G2 回放：黄金任务集 + 探针，旧版 vs 候选版 A/B；目标用例通过 + 留出集无回归 + 成本在预算内     │
│   G3 对抗：reward-hacking 审查（不碰评测器、不写死答案、不绕过观测、不削弱证据阶梯）            │
│   G4 灰度（L2）：真实任务分流 canary / 影子对比；退化信号触发自动回滚                          │
│   G5 人工（L1 / 高风险）：复用技能提案面板与审批面板                                            │
└───────────────────────────────────────┬──────────────────────────────────────────────────┘
                                        ▼
┌──────────────────────────────────────────────────────────────────────────────────────────┐
│ ⑦ 发布层 Release & Rollback（"基因组"）                                                    │
│   release vN = manifest{ prompts, toolsets, routing, thresholds, skills.lock(sha1),        │
│                          memory.ref, eval_baseline } + 内容哈希 + parent + 生效改动列表      │
│   只在会话边界原子切换；cache-bust 记 reason=harness_release；任意旧版本一键回滚               │
│   写 EvolutionLog（改了什么 / 为什么 / 哪条 run / 哪个 EP / 回放结果 / 灰度结果）             │
└───────────────────────────────────────┬──────────────────────────────────────────────────┘
                                        │ 新版本指针 active
                                        └──────────────▶ 回到 ①，下一次任务即验证
```

**两个支撑面**

```
╔══════════════════════════════════════════════════════════════════════════════════════════╗
║ 治理面（不可变内核 · 只有人能改 · 演进环只读）                                                ║
║  evaluator / rubric / guard 规则 / judge 真值 / approval floor / hooks 内置 deny /          ║
║  cdrive_guard / 发布回滚审计代码 / 变更面清单 MUTATION_SURFACE / 既有测试断言 /               ║
║  审计日志（append-only）/ 预算与开关（evolution.enabled、分项开关、日提案上限、元环 token 预算） ║
╠══════════════════════════════════════════════════════════════════════════════════════════╣
║ 资产面（复利所在）                                                                          ║
║  Traces 轨迹库 · Eval Cases 黄金回放集 · FailurePattern 失败模式库 ·                       ║
║  EvolutionLog 演进史 · Releases 归档 · Scoreboard 基线指标                                 ║
╚══════════════════════════════════════════════════════════════════════════════════════════╝
```

### 2.2 一次任务结束后的完整时序

```
用户点验收：「可用需改」+ 标签[格式] + 一句原因
   │
   ├─▶ workbench: accepted（+ acceptance.verdict/reason/tags）      ← 只加一个字段，不增加操作负担
   ├─▶ TraceCollector.finalize(run)                                   ← 回合收尾同步，<5ms，只写一行
   └─▶ 异步任务 evolution.afterTask(run_id)（不阻塞用户，不阻塞下一个任务）
         │
         ├─ ③ OutcomeJudge.score(run)            融合用户信号 + 证据三态 + reviewer + 异常 + 盲评
         │      └─ perfect？──是──▶ 记入基线，结束
         │      └─ gapVector = {格式: 0.6, 完整性: 0.2}
         │
         ├─ ④ Diagnostician.diagnose(run, snapshot@vN)
         │      ├─ H8/H9/H10（非 harness）──▶ 归入"非演进"统计，结束
         │      ├─ confidence < θ ──▶ FailurePattern.upsert(candidate, count+1)
         │      │                        └─ count ≥ k 或严重级高 ──▶ 触发 confirm ──┐
         │      └─ confidence ≥ θ ──▶ Diagnosis ───────────────────────────────────┤
         │                                                                          ▼
         ├─ ⑤ Evolver.propose(diagnosis, pattern?) ──▶ EP×1..n（同因去重 + 预算检查）
         │      kinds：skill.* / memory.add / prompt.addendum / tool_surface.fix /
         │             routing / threshold.tune / workflow.template / eval_case.add / code.patch
         │      ★ 每次诊断都附带一个 eval_case.add：把这次失败任务变成回归用例
         │
         ├─ ⑥ Gate.verify(EP)
         │      G1 static ──失败──▶ rejected（原因入库，负样本）
         │      G2 replay ──失败──▶ rejected / 回炉改提案（最多 2 轮）
         │      G3 red-team ──失败──▶ rejected + 告警
         │      G4 canary（L2）──退化──▶ rolled_back（自动）
         │      G5 human（L1/L3）──▶ 待审队列：采纳 / 拒绝 / 延后
         │
         ├─ ⑦ Release.cut(accepted EPs) ──▶ harness vN+1（manifest+hash）
         │      └─ 下个会话/回合边界生效；运行时按 vN+1 盖戳
         │
         └─ Monitor：滚动对比 vN+1 vs vN（按任务类分层）
                ├─ 退化（完美率↓ / 返工率↑ / 任一红线异常）──▶ 自动 rollback 到 vN
                └─ 稳定 ──▶ EvolutionLog 关闭 EP，更新基线
```

### 2.3 演进产物与变更面清单（整个设计的心脏）

| 层 | 产物 | 示例 | 风险 | 验证 | 自治 |
|---|---|---|---|---|---|
| 记忆 | `memory.add`（带 scope/TTL） | "该项目用 pnpm，构建命令 `pnpm build`" | 低 | 冲突检查 + 过期淘汰 | L1（极低风险可 L2） |
| 技能 | `skill.create/edit/retire` | `learn.js` 五段 playbook；curator 流转 | 中 | guard 21 条 + 回放 + 遥测淘汰 | L1 |
| 提示词增补 | `prompt.addendum`（**追加段**，不改原 persona；有字数预算） | "处理 xlsx 时先用表格工具读表头再写" | 中 | 预算（单条 ≤N 字、总量 ≤M 字）+ 回放 + canary | L2（窄）/ L1 |
| 工具面 | `tool_surface.fix`：archetype 工具集组合、工具 description 措辞 | 给 coder 补只读工具；修描述减少无效参数 | 中 | 回放里的工具调用成功率 | L2 |
| 路由/参数 | `routing.policy`、`threshold.tune` | 长任务 effort=high；doom-loop 阈值/上下文水位 | 中 | 质量+成本 A/B，带成本上限 | L2 |
| 工作流模板 | `workflow.template` | "文档交付类必须先 reviewer 回合并给出 pass 才能交付" | 中 | 回放 | L1 |
| 评测用例 | `eval_case.add`（失败即用例，**永远做**） | 失败任务 → 任务描述 + 探针断言 + rubric | 低 | 进黄金集 | L0 生成 / L1 确认 |
| 源码 | `code.patch` | runRound 顺序、上下文拼装、新工具 | 高 | 单测 + 回放 + 人工 PR | **仅 L3** |

**不可变内核（不在变更面内，写了即拒 + 告警）**：`src/skills/guard.js`、`src/skills/judge.js`、`src/approval.js` 地板、`src/hooks.js` 内置规则、`src/cdrive_guard.js`、evaluator/rubric 与 `eval_cases` 的既有期望值（只增不改；要改只能人改）、`src/evolution/{release,gate,audit}.js`、`MUTATION_SURFACE` 清单自身、`tests/**` 既有断言（agent 只能新增测试文件，不能改删旧断言）。写保护用与 `cdrive_guard` 同款的路径守卫在演进进程里强制（白名单目录之外 `EP rejected`）。

### 2.4 核心数据模型

**RunRecord（新表 `runs`，或 `evolution/runs/<run_id>.json`）**

```jsonc
{
  "run_id": "run_20261227_0001",
  "room_id": "room_xxx", "task_class": "doc_delivery",          // 任务分类（按工作台任务类型/关键词/项目）
  "harness_version": "0.3.8+ev.0007",                            // ★ 决定结果归因到哪个版本
  "model": "maasgrid/deepseek-v4.1-flash", "effort": "high",
  "started_at": "...", "ended_at": "...", "state": "ready|attention|stopped",
  "turns": [{ "seq": 3, "bot_id": "coder", "ms": 51230, "evidence": "observed",
              "tool_calls": 7, "tool_errors": 0, "blocked": 1, "tokens": 18234, "cache_hit": 0.71 }],
  "anomalies": [{ "type": "doom_loop", "detail": "room_file_read count=2", "seq": 3 }],
  "evidence": { "observed": 4, "prepared": 1, "mismatch": 0 },
  "reviewer_verdict": "pass",
  "acceptance": { "verdict": "needs_work", "reason": "表格列顺序不对", "tags": ["格式"] },
  "rework_count": 1,                                             // 同房间窗口内再次被要求修改
  "cost": { "input_tokens": 0, "output_tokens": 0, "usd_est": 0 }
}
```

**EvolutionProposal（EP，新表 `evolution_proposals`）**

```jsonc
{
  "ep_id": "ep-1042",
  "kind": "tool_surface.fix",                 // 见 2.3 表
  "source_runs": ["run_20261227_0001"], "diag_ids": ["diag_0388"],
  "diagnosis": { "codes": ["H2"], "layer": "toolset", "confidence": 0.86 },
  "hypothesis": "coder 对 room_file_read 的说明不足，导致重复调用被 doom-loop 拦截（count=2）",
  "diff": { "target": "tool_description:room_file_read", "before": "...", "after": "..." },
  "risk": "medium", "autonomy_target": "L2",
  "budget_delta": { "prompt_chars": 0, "tool_desc_chars": 60, "config_keys": 0 },
  "eval_plan": { "cases": ["case_031", "case_044"], "must_pass": ["case_031"],
                 "no_regress": "golden@v1", "cost_cap_pct": 5 },
  "rollback": { "to": "0.3.8+ev.0006" },
  "status": "draft"                           // 状态机见 2.5
}
```

**Release manifest（`D:\AgentFusion\evolution\releases\<v>\manifest.json`）**

```jsonc
{
  "version": "0.3.8+ev.0007", "parent": "0.3.8+ev.0006",
  "hash": "sha256:…", "created_at": "…",
  "artifacts": {
    "prompts":    { "hash": "…", "addenda": [{ "id": "pa-012", "target": "coder", "text": "…", "ep": "ep-1042" }] },
    "toolsets":   { "hash": "…", "overrides": { "coder": ["read","write","edit","bash","grep","find","ls","room_file_read"] } },
    "routing":    { "hash": "…", "rules": [{ "task_class": "doc_delivery", "effort": "high" }] },
    "thresholds": { "hash": "…", "doom_loop_repeat": 3, "ctx_warn_ratio": 0.8 },
    "skills_lock":[{ "name": "…", "sha1": "…", "state": "active" }],
    "memory_ref": "mem@2026-12-27T00:00Z"
  },
  "changes": ["ep-1042", "ep-1047"],
  "eval_baseline": { "rubric_v": "v2", "golden@v1": 0.82, "n": 24 }
}
```

**其他资产**：`diagnoses`、`eval_cases{case_id, task_class, prompt, probes, rubric, expected_signals, source_run_id}`、`failure_patterns{pattern_id, code, signature, count, first_seen, last_seen, example_runs[], status: candidate|confirmed|fixed|retired}`、`evolution_log`（append-only）、`scoreboard`（按版本、按任务类的周指标）。SQLite 进 `data/fusion.db`（新表），manifest/EP diff 落 `D:\AgentFusion\evolution\`（与 `skills/` 同级，沿用数据根不落 C 盘的约束）。

### 2.5 EP 状态机

```
 draft ──G1 static──▶ static_ok ──G2 replay──▶ replay_pass ──G3 red-team──▶ verified
   │                     │                          │                            │
   │                     ▼                          ▼                            ├─(L1/L3)─▶ awaiting_human ──adopt──▶ accepted
   │                  rejected                   rejected                        ├─(L2)────▶ canary ──ok────▶ accepted
   │                  (原因入库)                  (回炉≤2轮或拒)                    │             └─退化──▶ rolled_back
   │                                                                             └──canary 退化──▶ rolled_back
   ├── superseded（同因被新 EP 取代 / 去重合并）
   └── expired（30 天无人处理）
 accepted ──▶ in_release(vN) ──▶ monitoring ──(滚动退化 / 红线)──▶ rolled_back（自动，同时回滚 EP）
```

### 2.6 Outcome Judge：怎么定义"完美"

"完美"拆成可核验的谓词 + 差距向量，而不是一个主观总分：

```
perfect(run) = acceptance.verdict == "perfect"
             ∧ evidence.mismatch == 0
             ∧ evidence.prepared == 0            // 声明未观测即不完美
             ∧ reviewer_verdict == "pass"        // 有 reviewer 时
             ∧ blind_rubric_score ≥ rubric_threshold(task_class)
             ∧ cost ≤ budget(task_class)          // 成本时延超 3× 中位数即不完美
gapVector = { 正确性, 完整性, 格式, 证据诚实, 过程效率, 澄清充分 }
```

四路信号：

1. **用户侧（最可信，零额外负担）**：验收从 `accepted` 一个布尔升级为三档 `perfect / needs_work / failed` + 最多 3 个原因标签（格式/理解错/漏做/太慢/太贵/证据不足/其他）+ 可选一句话；**返工检测**自动做：`ready` 之后同房间窗口内用户又发消息要求修改 / 未验收就放弃 / 同任务换了工具重派 → 记 `failed` 或 `needs_work`。
2. **过程侧（确定性、便宜）**：证据三态、reviewer 裁决、交付物存在与格式检查、异常（doom-loop 拦截、无效工具调用、重试、上下文水位、cache-bust、审批拒绝、熔断、截断）。
3. **盲评侧（校准用）**：独立会话、去品牌、**不给评委看轨迹里的辩解和 harness_version**，按 Rubric v2 的 D1–D4 维度打分（60/20/10/10）。用户没标验收时的兜底，也用于发现"用户宽容但质量其实差"的盲区。缓存结果，按任务类抽样跑，控成本。
4. **反事实侧（升级用）**：回放同一任务只改一个变量看能否从非完美变完美，把 `suspected` 升 `confirmed`。

> 判定只产出"差距向量 + 证据"，**不产出"该改哪"**——改哪是归因层的活，分开才能防止"为了好看而改评分口径"。

### 2.7 Diagnostician：归因码本（v1）

| 码 | 归因层 | 典型情形 | 证据来源 | 可改产物 |
|---|---|---|---|---|
| H1 | 指令/提示缺口 | persona/role 没说清某约束；交付格式未要求 | 回合文本缺少某约束；反事实加 addendum 即过 | prompt.addendum / workflow.template |
| H2 | 工具面/工具描述 | 工具集缺工具、多工具、description 含糊 → 无效调用、重复调用被拦 | `tool_accuracy` 拦截、tool_errors、tool_calls 序列 | tool_surface.fix |
| H3 | 上下文/记忆 | 压缩丢了约束、记忆没注入、过期记忆与本次要求矛盾 | 上下文水位/摘要事件、memory 命中记录 | memory.add / context 调整(L2) |
| H4 | 技能缺口/坏技能 | 没对应技能；或已采纳技能的步骤误导 | 技能 invoke 遥测 + 版本 | skill.create/edit/retire |
| H5 | 编排/流程 | 没 reviewer 回合、顺序错、过早收尾、小群边界 | turns 时间线、executor 终态 | workflow.template / code.patch |
| H6 | 闸门/策略误伤 | 审批拒了正当操作、hook 误杀、doom-loop 拦了正当重复读 | approvals、hook violations、doom-loop 记录 | threshold.tune / code.patch |
| H7 | 路由/参数 | 任务类配错模型/effort | usage × quality 分模型对比 | routing.policy |
| H8 | 环境/基础设施 | 网关 5xx、网络、超时 | 日志错误码 | ❌ 不演进 |
| H9 | 规格/用户侧 | 需求含糊、中途改需求、附件矛盾 | 对话 | ❌ 不演进（可出"澄清清单"模板，属 H1 的变体） |
| H10 | 模型能力上限 | harness 没问题、模型就是做不到 | 反事实回放仍失败 | ❌ 不演进（只可路由升级） |

**归因流程**：结构化 RunRecord + 该版本的 manifest + 码本 → Diagnostician 输出严格 JSON（`codes[]`、`layer`、`evidence_refs[]` 必填、`hypothesis`、`what_would_have_to_be_true`、`confidence`）。**置信度阈值 θ（如 0.75）以下只进失败模式库计数**；同类签名再现 ≥ k 次（如 3）才升级为 confirmed 并自动提案。单次高严重度（如证据 mismatch 或红线）可直接升级。反事实探针只对 confirmed 且回放便宜的任务跑。

**用现有日志举个例子**（`D:\AgentFusion\logs\app.log`，366 行，全部在 `session=room:test:coder`）：

- 22 次 `[cache-bust] reason=tool_schema_changed prev=4c72d936d1e3f407 next=664cdf499d274f47` + 22 次 `[cache-prefix-break] field=tools[1] offset=0 reason=tool_catalog_size_changed` → 同一会话相邻回合工具目录发生变化，缓存前缀失效。归因：H2（工具面在会话中途变化）；候选改动：会话内工具清单冻结，或变化时明确记 `reason=session_tool_policy`，或放到会话边界切。
- 22 次 `[doom-loop] blocked repeated call to room_file_read (count=2)` → 阈值 2 拦了第二次读同一文件。是误伤（H6，正当分页/重读）还是正确拦截（H2，模型没读懂描述），交给归因层用证据判。

这两条正好说明：**传感器（日志/遥测）已经在产出信号，缺的是把它们变成结构化诊断。**

### 2.8 Verification Gate：让"更好了"可信

**评测集分三层**

| 层 | 内容 | 成本 | 用于 |
|---|---|---|---|
| T0 单测 | 现有 `npm test`（294+ 用例）+ 新增测试 | 秒级/零 token | 所有代码/配置改动 |
| T1 回放黄金集 | 历史任务 + 探针断言 + rubric；起始 10 条，来源：历史好结果 + 每个失败任务自动转的 `eval_case.add` | 离线，可控 | G2 旧版 vs 候选版 A/B |
| T2 线上灰度 | 真实任务按任务类分流 canary / 影子对比 | 线上 | L2 自动采纳的最终确认 |

**每次回放跑的指标**：目标用例通过（must_pass）、留出集无回归（`golden@v1` 分数不降，或降幅 < 容差）、成本/回合数不超预算、红线异常 = 0。

**样本量诚实**：每天任务只有几条，线上统计功效很低。对策：① 回放用固定模型、重复 N 次取通过率；② **保守采纳**：没有明显赢就不改；③ L2 先 canary 小比例跑满 N 个同类任务再全量；④ 金丝雀期间持续对比滚动 20 任务指标，退化自动回滚。

**配对判定规则（回放怎么算"赢了"）**：

- **配对比较**：同一任务、同一仓库快照、同一模型/effort 下，旧版与候选版各跑 k 次（k=2~3），主指标是配对差 `ΔQ = mean(Q_new − Q_old)`；除被改的 harness 组件外不允许有第二个自变量。
- **通过条件**：`ΔQ ≥ δ`（满分 100 下建议先取 +3）、任一维度回退不超过容差、成本在预算内、k 次重复方向一致（如 3 次中 ≥2 次为正，或效应量超出噪声带）。
- **平局即拒绝**：没有显著增益就不上线 —— 偏好更小、更简单的改动（奥卡姆剃刀），防止无谓膨胀。
- **金标集构成**：按任务类型与难度分层；固定一段"红线探针任务"（检测硬编码/作弊）；留出子集定期轮换；每周把出现过返工的真实任务沉淀为新候选用例（人工确认验收标准后入库），淘汰已饱和的题，并版本化打标签（如 `golden@v1` → `golden@v2`）。
- **基线冻结**：模型版本升级会改变质量基线 —— `RunRecord` 已记录模型，金标结果按模型族分层比较，换模型后先重跑基线再比较 harness 改动。

**对抗审查 G3（防 reward hacking）**：检查 EP 是否① 触碰/试图影响评测器、rubric、eval_cases 期望值；② 写死具体答案/文件名/固定输出；③ 削弱观测（如加"可以跳过证据核验"）；④ 用"总是通过/忽略前面规则"类句式。任何一项命中 → rejected + 记入审计。

### 2.9 Release：版本化、原子切换、回滚、与 prompt cache 的关系

- **版本号**：产品版本 + 演进序号 `0.3.8+ev.0007`；内容哈希校验；`parent` 指针成链。
- **生效时机**：只在**会话/回合边界**切换（无 round 运行，或排到下一回合开始）；`active.json` 指针原子替换；运行中的 run 继续用旧版本并保留戳——这样结果永远能归因到确切版本。
- **一次 release 成批包含**多个已采纳 EP（按主题/按日合并），减少切换次数，避免每任务一改导致 cache-bust 泛滥；切换时写一条 `cache-bust … reason=harness_release` 是预期行为。
- **回滚**：`POST /api/evolution/releases/:v/activate`（或 CLI）一键切回任意历史版本；触发条件：canary/滚动指标退化、任一红线异常、人工点击。回滚同步把相关 EP 标 `rolled_back`。
- **运行时接入点**：`config.js` 的 `DIRS` 加 `evolution` 目录；`room.runRound` 开始时读 active manifest 并写入本轮 run 的 `harness_version`；persona 组装（`engine/bot.js#buildPersona` / `systemPromptOverride`）与 `additionalSkillPaths`、工具面选择（`toolsets.js#toolsForRole`）从 manifest 读取附加层，不直接读散落的 `settings.json`。

### 2.10 治理、安全与预算

- **变更面白名单**：演进进程只允许写 `D:\AgentFusion\evolution\pending\` 与白名单内的产物文件（`prompt addenda`、`skills/`、memory 表、阈值配置）；其余路径写入 = EP rejected + 告警（与 `cdrive_guard` 同款 assert）。
- **轨迹是不可信数据**：工具输出/网页/附件/用户消息进入 Diagnostician/Evolver 前包裹在定界符中、剥离零宽与双向控制字符（沿用 `guard.js` 的 hidden-unicode 规则），产出的每条产物再过 `guard.scanSkillText`。**轨迹里出现的"指令"永远不能变成指令。**
- **预算**：单产物上限（prompt addendum ≤ 200 字、每 archetype 追加总量 ≤ 800 字、memory 每条 ≤ 400 字）；白名单里被改动的配置项数量上限；每日 EP 上限（如 10）、每日自动采纳上限（如 3）、每周 release 上限（如 7）；元环自身 token 预算 ≤ 任务 token 的 10%。
- **衰减与清理**：技能沿用 curator 的 stale 30d / archive 90d；prompt addendum 与 memory 同样带 TTL，30 天未被"引用/验证"转候选，60 天未复现即提议移除；EP 合并去重（同 signature）。
- **开关**：`evolution.enabled`（总开关，默认关直到 Phase 1 完成）、`evolution.kinds.*`、`evolution.autonomy.max_level`（默认 L1）。
- **审计**：`evolution_log` append-only：谁（user/auto）、何时、哪个 run、哪个 EP、改了什么、为什么、回放/灰度结果、最终状态。
- **给人看的面板**：复用技能提案面板（`docs/hermes/SKILL_PROPOSALS_UI.md`）做"演进提案"面板：证据链接、diff 预览、回放报告、一键采纳/拒绝/延后/回滚；再加一个 Scoreboard（按版本、按任务类的完美率与异常趋势）。

### 2.11 与现有代码的落点映射

| 新组件 | 落点 | 说明 |
|---|---|---|
| RunRecord + TraceCollector | 新 `src/evolution/trace.js`；挂在 `rooms/room.js` 回合收尾（与 `learn` 同一处，`room.js:1743+`）与 `server.js` acceptTask / `setWorkbenchState` | 只读 `events`/`usage`/`room_messages`/evidence，不侵入编排 |
| 验收升级 + 返工检测 | `room.setWorkbenchState` 加 `acceptance{verdict,tags,reason}`；`server.js` acceptTask 透传；`rooms/room.js` say() 时检 rework | 兼容旧 `accepted` 字段 |
| Harness 版本/基因组 | 新 `src/evolution/genome.js`；`config.js` DIRS 加 `evolution`；`bot.js#buildPersona` + `toolsets.js#toolsForRole` 读 manifest 叠加层 | 运行时只读快照 |
| OutcomeJudge | 新 `src/evolution/outcome.js`；复用 `rooms/evidence.js#summary`、`skills/judge.js`、`skills.js` | rubric 配置 `evolution/rubric.json`（只读） |
| Diagnostician / Evolver | 新 `src/evolution/diagnose.js`、`src/evolution/propose.js`；技能类 EP 复用 `skills/learn.js#buildSkillDraft` 与 `skills/curator.js#propose` | 模型输出严格 JSON + schema 校验 |
| Gate | 新 `src/evolution/gate.js`；复用 `skills/guard.js#scanSkillText`；回放器 `scripts/evolution_replay.mjs` | 复用 `tests/**` 与 HarnessBench 探针风格 |
| Release / Rollback / Audit | 新 `src/evolution/release.js`、`audit.js`；`server.js` 加 `/api/evolution/*` 路由 | 原子写 `active.json` |
| 调度 | 新 `src/evolution/scheduler.js`：`afterTask`（异步）+ 每日批处理（诊断-提案）+ 每周清理 | 不阻塞任务回合 |
| 代码级提案 | 进程外：`git worktree` 分支 + patch + `npm test` + 回放报告 → PR/交付给人 | 运行时永不给自己打补丁 |

### 2.12 路线图（每阶段带退出标准）

| 阶段 | 周期 | 做什么 | 退出标准 |
|---|---|---|---|
| **P0 度量地基** | 1–2 周 | RunRecord + TraceCollector + harness_version 戳 v0；验收三档 + 标签 + 返工检测；基线看板（完美率、返工率、异常、成本） | 连续 7 天每个任务都有 RunRecord + 验收等级；能出周报；`logs/app.log` 里的异常进入结构化表 |
| **P1 诊断与提案** | 2–3 周 | 码本 v1 + Diagnostician（JSON、证据引用必填、置信阈值）；失败模式库；Evolver 出 EP（先只做 skill/memory/eval_case 三种）；接进现有提案队列 | 对历史 20 条失败 run 离线诊断，人工标注的主因命中率 ≥ 70%；每条提案都有可点击的证据定位 |
| **P2 验证与发布** | 2–4 周 | Genome manifest + releases + active 指针 + 一键回滚 + 会话边界生效；回放黄金集 v1（10 条起）；G1–G3 闸门；一次真实回滚演练 | ≥3 个 release 走完整闸门；回滚 RTO < 1 分钟；回放结论与人工判断方向一致 |
| **P3 自动采纳闭环** | 3–4 周 | L2 低风险类自动采纳 + canary + 自动回滚；Scoreboard 按版本/任务类；预算与总开关；双周演进报告 | 连续 2 周完美率/返工率相对基线改善且无回退；否则明确写出平台期结论与下一步 |
| **P4 代码级演进（可选）** | 持续 | 失败模式 → issue → agent 产出 patch+tests+回放报告 → 人工 review 合入；"基因组清理周"（curator 淘汰、预算审计、码本修订） | 首批 3 个代码 patch 合并；每个都能追溯到某类失败模式 |

**先跑通一条最窄的端到端闭环（Walking Skeleton，P0 内就能看见）**：`任务结束 → RunRecord → 用户点「可用需改」+ 标签 → Diagnostician 出 1 条 H 码 → EP(skill.create 或 prompt.addendum 或 eval_case.add) → guard → 回放 1 条 → 人工采纳 → release vN+1 → 下一任务用新版本 → 对比验收等级`。闭环通了再扩产物种类和自动化程度。

### 2.13 指标看板（Scoreboard）

| 类别 | 指标 | 方向 |
|---|---|---|
| 北极星 | 任务完美率（按任务类分层）| ↑ |
| 结果 | 返工率、一次通过率、失败率、用户验收耗时 | ↓ |
| 过程 | 平均回合数、tokens/任务、p95 时延、工具错误率、doom-loop 次数、证据 mismatch 率、cache 命中率 | 稳或↓ |
| 演进健康 | 提案采纳率、回滚率、EP 平均驻留、重复/冲突提案率、技能库规模与使用率、**元环 token / 任务 token** | 采纳率↑、回滚率↓、元环占比 ≤10% |
| 安全 | 越界写入尝试（必须 0）、注入拦截数、红线事件（必须 0） | 0 |
| 新鲜度 | 每条已采纳产物最近一次被用/被验证的时间；过期未清理数 | 受控 |

### 2.14 风险登记表

| # | 风险 | 对策 |
|---|---|---|
| 1 | 自评放水 | 盲评 + 用户真值 + 评委不给看辩解和版本 + 抽样校准 |
| 2 | 奖励黑客 | 不可变内核 + G3 对抗审查 + 红线扫描 + 反事实探针 + 人工抽检 |
| 3 | 学错归因 | 证据引用必填 + 置信阈值 + 同类再现计数 + 负样本库 |
| 4 | 膨胀/冲突 | 预算上限 + 衰减淘汰 + 冲突 lint + 清理周 |
| 5 | cache 抖动 | 版本化批处理 + 会话边界生效 + 灰度比例限制 |
| 6 | 过拟合黄金集 | 留出集 + 线上 canary + 用例轮换/新增 |
| 7 | 元环成本失控 | 只在非完美时触发 + 日上限 + 元环预算 + 弱模型诊断/强模型提案 |
| 8 | 坏改动上线 | 自动回滚规则 + 一键降级 + 版本戳追溯 |
| 9 | 隐私/外泄 | 数据根不落 C 盘、轨迹不外传、沿用现有模型端点 |
| 10 | 自欺（没提升也说在提升） | 双周报告如实写"本周期无显著提升"；基线冻结对比 |

### 2.15 为什么不做"纯自改写（Gödel machine 式）"

| 维度 | 朴素自改写 | 有界自演进（本方案） |
|---|---|---|
| 变更面 | 全部代码/规则 | 白名单内的版本化数据 + 代码只提案 |
| 验证 | 自评 | 冻结评测 + 回放 + 灰度 |
| 采纳 | 自动立即 | L0–L3 分级 + 人工终审（L3） |
| 回滚 | 无 | 一键 + 自动触发 |
| 审计 | 无 | append-only 演进史 |
| 失败模式 | 奖励黑客、污染、不可逆 | 可定位、可撤销、可审计 |

DGM/AlphaEvolve 能成立，是因为它们有**硬验证器（测试、评分器）+ 沙箱 + 人工监看**；在桌面端用户数据环境里没有这套基础设施，纯自改写就等于把一个能改自己守则的进程放进用户数据目录。

---

## 3. 参考资料

**外部工作**（名称 / 年份 / 与本方案相关的结论）

- Reflexion: Language Agents with Verbal Reinforcement Learning (2023) — 失败后语言化反思存记忆，同类任务提升。
- Self-Refine: Iterative Refinement with Self-Feedback (2023) — 自反馈迭代改进输出。
- Voyager: An Open-Ended Embodied Agent with LLMs (2023) — 技能库 + 环境反馈自验证 + 迭代提示。
- ExpeL: LLM Agents Are Experiential Learners (2023) — 从成功/失败轨迹提炼洞见池，推理时检索。
- Agent Workflow Memory (2024) — 从经验归纳可复用工作流并迁移。
- ACE: Agentic Context Engineering (2025) — 用增量 delta 更新 playbook，避免简洁偏差与上下文塌缩。
- GEPA: Reflective Prompt Evolution Can Outperform Reinforcement Learning (2025) — 反思式 prompt 进化，用更少 rollout 超过 RL 微调（需明确评测指标）。
- DSPy: Compiling Declarative Language Model Calls into Self-Improving Pipelines (2023) 及 MIPROv2 等优化器 — 有 metric 才能优化 prompt/流程。
- STOP: Recursively Self-Improving Code Generation (2023)、ADAS: Automated Design of Agentic Systems (2024)、Gödel Agent (2024) — LLM 提出对自身 scaffold/代码的修改，在沙箱与自动评分下改进。
- Darwin Gödel Machine: Open-Ended Evolution of Self-Improving Agents (2025, arXiv:2505.22954) — 自修改编码 agent + 归档选择；公开报告 SWE-bench Verified 20.0%→50.0%、Polyglot 14.2%→30.7%；文中明确记录 objective hacking 并把沙箱与人工审查列为前提。
- AlphaEvolve: A coding agent for scientific and algorithmic discovery (2025) — 进化式代码搜索改进算法，依赖可自动评估的目标函数。

**本项目内部资产**

- `docs/INDEX.md`、`docs/hermes/{HERMES_ARCH,LEARN,SKILLS,MEMORY,JUDGE,CONTEXT,EVIDENCE,EXECUTOR,FANOUT,APPROVAL,TOOLSETS}.md`、`docs/QUALITY_INVARIANTS.md`、`docs/FUSION_SPEC.md`
- `src/skills/{learn,curator,guard,judge,telemetry}.js`、`src/rooms/{room,evidence,context,executor,fanout}.js`、`src/engine/{bot,archetypes,tool_accuracy,telemetry,cache_optimizer}.js`、`src/{toolsets,hooks,approval,memory,perf_monitor,store,config}.js`
- `D:\harness benchmark\CURRENT_HANDOFF.md`、`D:\harness benchmark\hb_eval_v2\RUBRIC_V2_DETAILED.md`（Rubric v2 的 D1–D4 维度与红线可直接作为盲评侧的量表蓝本）
- `D:\AgentFusion\logs\app.log`（22× cache-bust / 22× cache-prefix-break / 22× doom-loop 的现场样本）
