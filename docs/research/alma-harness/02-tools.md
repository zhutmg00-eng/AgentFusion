# Alma Harness 调研 02 — 工具模型（tool model）

> 源码 `D:\AgentFusion\temp\alma-src`（yetone/alma @ `95894901`），路径相对仓库根。
> 全局前提：工具层是**两半** —— Node（`electron/`）持有工具**定义与策略**，Go（`server-go/` + `desktop-native/`）在 "go-bridge(turns)" 模式下拿走**编排**。大量文件头部写「镜像在 `server-go/internal/xxx`」：Go 复刻了同一套判定，读 Node 时别以为这些函数没跑。

## 0. 速查表

| 问题 | 答案 | 主要文件 |
|---|---|---|
| 内置工具 | 54 个（Shell/文件/Task/Skill/ToolSearch/Web/浏览器 24 个/Presentation ×10） | `electron/tools/builtInTools.ts:64-134` |
| 能力扩展路线 | 52 个 bundled skill + `alma <sub>` CLI，经 `Bash` 执行 | `electron/skills/bundled/*/SKILL.md:4-6` |
| 每轮给模型的工具 | `selectedTools`(全集) 里切出 `activeTools`(小片)，永不为 `undefined` | `electron/tools/activeToolSet.ts:59` |
| 动态筛选 | 三档：Auto 累加历史 picks / 手选（摘 ToolSearch）/ 无 picker 客户端补齐 | `turn-tool-keys.ts:274`、`turn-tool-gate.ts:32`、`clientToolSelection.ts:66` |
| 按需加载 | `ToolSearch`（语义检索 + 30min 缓存）；直呼未加载工具也当一次搜索 | `tools/toolSearch.ts:62-70`、`activeToolSet.ts:104` |
| 权限门 | 6 条 skip 短路 → Always Allow 查表 → 卡片；bash 三段分析（本地规则/工具模型/fail-closed） | `tool-approval.ts:551`、`tools/bash-analyzer.ts:377` |
| 沙箱 | **没有 fs 围栏**（模型可用绝对路径）；隔离靠 per-tool 墙钟超时 + Bash 审批 + 项目信任 | `tools/toolHooks.ts:203-231`、`tools/utils.ts:133` |
| 后台/超时 | 前台 120s 默认、60s 自动提升后台、提升后 600s 上限；后台无界 | `tools/bash.ts:242-267` |
| 输出管理 | 200k 环形缓冲 → 30k 模型预算（头 30%/尾 70%）→ 字段级 profile + 落盘 | `tools/shellManager.ts:336`、`tools/outputBudget.ts:22` |
| 结果落盘/召回 | ① `rtk` 执行时压缩（含 `rtk recall`，二进制内）② `tool-overflow/` 溢出归档 + `Read` 读回 | `tools/rtkBridge.ts:1-13`、`tools/overflowStore.ts:20` |
| 防打转 | 同调用×20 停 / 流中参数退化掐流 / call_id 去重 / 半写 call 续跑 | `repeatedToolCall.ts:10`、`runaway-tool-input.ts:15` |
| 并行 | AI SDK 原生并行（仅 OpenRouter+reasoning 关掉）；一条 message 多 Task 并发；`run_script` 沙箱内 `Promise.all` | `server.ts:31074`、`tools/task.ts:55`、`ptcExecutorTool.ts:1-13` |
| Subagent | `Task` + 结构化 `handoff` 包；静态工具白名单 9 个；`subagent:<taskId>` 识别 | `tools/taskSchema.ts:18-118`、`agentExecutor.ts:404-412` |
| MCP / hooks / 插件 | `{dnsServer}__{tool}` + 大 server 12 工具门限；`~/.config/alma/hooks.json` exit 2 = block；`tool.willExecute/didExecute` 包住所有内置 | `mcp-client.ts:130`、`hooks/hooksManager.ts:1-14`、`tools/toolHooks.ts:363` |

## 1. Skill-first：内置工具还剩什么，边界在哪

**原则原文**（`CLAUDE.md:38`）：*"Alma must be skill-first architecture! Never depend on or add any built-in tools — this is how it evolves itself. … Skills are self-contained and use CLI commands (e.g. `alma browser`) via `Bash`"*。

**但内置并没有清空**：`electron/tools/builtInTools.ts:64-134` 的 `rawBuiltInTools` 有 **54 个键**，注释却写 "Core built-in tools only — everything else is a skill"：

| 类别 | 工具 |
|---|---|
| Shell / 文件 | `Bash` `BashOutput` `KillShell` · `Read` `Write` `Edit`(str_replace\|hashline) `Glob` `Grep` |
| 子任务 / 元 | `Task` `TaskOutput` · `Skill` `ToolSearch` `SlashCommand` `AttemptCompletion` `AskUserQuestion` |
| Web / 浏览器 | `WebSearch` `WebFetch` · `Browser*` ×11（`:82-92`） · `ChromeRelay*` ×13（`:94-108`） |
| UI / 演示 | `widgetReadme` `widgetRenderer` `pieChart` `barChart` · `Presentation*` ×10 |

清理确实发生过的唯一物证：`builtInTools.ts:46` `// Screenshot is now a skill (uses Bash + screencapture), not a built-in tool`。

**实际边界规则 = 「闭合原语内置，集成外置」；CLAUDE.md 的 never-add 是增量纪律，不是存量清零。** 52 个集成类能力在 `electron/skills/bundled/`（browser / computer-use / telegram / discord / xiaohongshu-cli / twitter-cli / google-drive / …，共 52 目录），靠 `Bash` 调 `alma <sub>` CLI。Browser*/ChromeRelay* 仍是**双轨**：`skills/bundled/browser/SKILL.md:20` 优先推 `alma iab` CLI，括号里才提 `Browser*` 工具。

**边界的三个落地锁**：
1. `allowed-tools` frontmatter（`skills/bundled/browser/SKILL.md:4-6` = `Bash`,`Read`；解析见 `skills/skillsManager.ts:75` `allowedTools?: string[]`）。
2. 这些工具**自动投进本轮工具集**：`turn-tool-keys.ts:274`（`turnToolKeys`）末尾逐个 `effectiveToolKeys.push(tool)` —— 注释 *"Skills use CLI commands via Bash (skill-first architecture): Bash + Skill, plus each skill's allowedTools"*。
3. `Skill` 工具本身可被**整根拔掉**：`turn-skill-gate.ts:39` `gateSkillTool()` 在「用户清空 skill 且本轮无 skill」时把 `Skill` 从 catalog delete；`:64` `turnSkillAllow()` 给 id 白名单，`tools/skill.ts:100` 在 **execute 层二次强校验**。理由（`turn-skill-gate.ts:2-11`）：只摘 `<available_skills>` 不管用，模型仍可经 `ToolSearch` 或按名直呼把 `Skill` 拉回来。**卡入口，不卡名单。**

## 2. 工具集（tool set）如何确定

**三段流水线**（`turn-tool-set.ts:43` `gateTurnToolSet()`）：`resolveTurnCatalog()`（全集 builtin+mcp+plugin）→ `gateSkillTool` / `turnSkillAllow` / `keys()` / `gateChosenTools`（skill 门 · 工具键 · 手选门）→ `buildInitialActiveTools()`（线上一小片 `activeTools`）。

**核心不变量**（`tools/activeToolSet.ts:1-20`，两次事故的产物）：① 永不等于全集 —— *PM-011: a missing filter shipped all ~145 tools, … tripping Anthropic's tool-count check on claude-subscription*；② always-on 工具永不悄悄掉 —— *PM-126: … dropped the generative-UI tools*。根因写在 `turn-tool-keys.ts:437`：AI SDK `ai@6` `prepareToolsAndToolChoice` 是 `activeTools != null ? filter : all` —— **留 `undefined` 就把 ~145 个工具全送上 wire**。故 **catalog(`selectedTools`) 恒为全集**（让 ToolSearch 中途能激活任何工具），**`activeTools` 才是线上那一份**。

```ts
// tools/activeToolSet.ts:22,26,34
export const ALWAYS_ACTIVE_TOOL_KEYS = ['ToolSearch','AskUserQuestion','widgetReadme','widgetRenderer','pieChart','barChart'];
export const HEADLESS_ALWAYS_ACTIVE_TOOL_KEYS = ['ToolSearch'];             // alma run：无人应答/无人看画
const TOOL_COMPANIONS = { Bash: ['BashOutput','KillShell'], Task: ['TaskOutput'] };   // 父工具必须带收尾伙伴
```

`activeToolSet.ts:59` `buildInitialActiveTools()` 永远返回小非空集合。

**动态筛选三档**：
- **Auto（`__auto__`）**：`turn-tool-keys.ts:274` 累加线程历史每条消息的 `metadata.autoSelectedTools`（`mergeAutoSelection`）+ 本轮 `analysisTools/analysisMcpTools`。历史 picks **即便本轮分析失败也保留** —— 丢了会「缩小工具列表并丢掉 prompt cache」。
- **手选**：`turn-tool-gate.ts:32` `gateChosenTools()` 只留 picked + always-on + 本轮 skill 工具 + artifact 工具；`:26` `dropToolSearch()` 摘掉 `ToolSearch`（*nothing left for it to find*）。事故：清空所有勾选后模型仍能用 `Write`（Discord「我没选的工具不该能调」）。
- **无 picker 发送（iOS/Android）**：`clientToolSelection.ts:66` `resolveClientToolSelection()` —— 手机端每发都只带 `["__auto__"]`+空 MCP，Node 按「桌面端会怎么解析**这个线程**」补齐。

**大 MCP server 门限** `turn-tool-keys.ts:61` `WHOLE_SERVER_MAX_TOOLS = 12`：*one pick from a 150-tool server put 161 tool definitions, ~58k tokens, on every request of the thread.* 小 server 整包带，大 server 只带被 pick 的单个工具；`withoutExpandedLargeServers()`（`:129`）还会剥掉历史 metadata 里「按旧整包规则写下的全量列表」，防滚雪球。

**长线程：新 pick 只点名不加载**（`turn-tool-keys.ts:71-82`）`LONG_THREAD_TOKENS = 32_000`、`LATER_TOOLS_NAMED = 12`，`laterToolsBlock()` 输出 `<tools_to_load>These tools may fit this message and are not loaded yet: A, B. If you need one, load it with ToolSearch.</tools_to_load>`。理由：**工具在 prompt 最前面**，多塞一个就逼 provider 重读整段对话而非命中共用前缀（GitHub #670）。

**ToolSearch（按需加载通道，确实存在）** `electron/tools/toolSearch.ts`（368 行）：schema `{query, type:'builtin'|'mcp'|'plugin'|'all', limit<=50}`（`:62-70`）；**30 分钟结果缓存**（`:17`），key = 工具快照 sha1（`:27` `stableToolsSnapshotHash`）+ LRU；只能搜出 catalog 里真有的内置名（`turn-skill-gate.ts:56` `searchableBuiltins()`）；已发现工具**留在线程**：`turn-tool-keys.ts:400` 扫历史 `tool-ToolSearch` part 的 `output.tools`。

**「直呼未加载工具」当 ToolSearch 用**（最巧妙的一条）`activeToolSet.ts:104` `deferredToolsCalled()`：模型调了 catalog 里有、本轮未激活的工具 → SDK 抛 `NoSuchToolError` → Alma 激活它，并 `:120` `noteDeferredToolsLoaded()` 把错误结果改写为 `Tool 'Edit' was not loaded yet; it is loaded now. Call it again with the same input.`，`:169` `withoutLoadedToolErrors()` 再把聊天里那张红色错误卡丢掉。对称机制 `:83` `mentionsOverflowArchive()`：上下文出现 `~/.config/alma/tool-overflow` 就把 `Read` 保活，否则模型按提示去 Read 归档时得到 `Model tried to call unavailable tool 'Read'`。

**prompt cache 不变量：线程内工具集只增不减**（`activeToolSet.ts:139-168`）：*the tools sit at the very front of the cached prefix (tools → system → messages), so a tool list that shrinks on a later turn and grows back re-bills the whole conversation each time.* `turnLoadedTools()` 把本轮结束时的 active 写进 assistant 行 `metadata.loadedTools`；`turn-tool-keys.ts:445` 用 `earlierLoadedTools()` 回填。

## 3. 工具执行：权限门 / 超时 / 后台 / 输出

**3.1 唯一「不问人就能定」的入口** `electron/tool-approval.ts:551` `approvalWithoutAsking()`（连 bash 分析器的模型调用都先问它，`:167`）：

```ts
if (shouldSkipApprovalGlobally() ||              // settings.security.autoApproveToolRequests
    shouldSkipApprovalForSubagent(input) ||      // metadata.isSubagent
    shouldSkipApprovalForChannelSource(input) || // telegram/discord/feishu/dingtalk/weixin/cron/heartbeat/dispatch/routed
    shouldSkipApprovalForThread(threadId) || shouldSkipApprovalForCronThread(threadId) ||
    shouldSkipApprovalForTrustedWorkspace(threadId))      // settings.security.trustedWorkspaceIds
  return { approved: true, action: 'allow_once' };
if (hasGrant(input, buildAlwaysAllowPolicyKeys(input))) return { approved: true, action: 'allow_always' };
return null;   // 要问人
```

`autoApproveOn()` `:474`；`trustedWorkspaceIdsOf()` `:508` —— **worktree 继承父项目信任**（`trusted.includes(parent)`）；headless(`alma run`) 由 `ALMA_TOOL_APPROVAL` = `auto`(默认)/`deny`/`ask` 决定（`:552-566`）。

**3.2 对话框工程细节（全是踩坑换来的）**

| 事实 | 位置 |
|---|---|
| 待审请求**并发**下发，不再全局串行（*one dropped response silently wedged the entire approval pipeline*） | `tool-approval.ts:70-73` |
| 默认超时 **24 小时**（不是 2 分钟）；硬上限 120s 仅在 `normalizeTimeoutMs` | `:67` / `:57` |
| 无人应答（`timeout`/`no-window`）→ **拒绝** | `:674` 附近 |
| 等审批时 turn 时钟**暂停**（`beginUserWait`/`userWaitState`） | `:594` |
| 打开 autoApprove 后**已在等的卡片立刻一起通过**（`approveWaitingRequests()`） | `:466` |

**3.3 Always Allow 的粒度 + 破坏性命令例外** `tool-approval.ts:244-251` `DESTRUCTIVE_BASH` 六族正则：`rm -r/-f/--recursive/--force`、`find -delete`、`git reset --hard|clean -f|push --force|branch -D`、`sudo|shred|mkfs`、`dd … of=`、`rmtree|rimraf`。`buildAlwaysAllowPolicyKeys()`（`:257-296`）：

```ts
keys.push(`${source}:${threadScope}:command:${command}`);
if (!isDestructiveBashCommand(command)) keys.push(`${source}:${threadScope}:all`);  // 非破坏性才有 blanket
```

事故（`:236-243`）：一次对 `ls -la 2>&1` 的 Always Allow 授出 `bash:thread:<id>:all`，之后 `rm -rf "$unset"/` 无卡片直接跑（Discord: flydreamu2）。带 threadId 的授予经 `persistGrants()`（`:305`）落库，长任务跨重启存活。

**3.4 Bash 权限门：本地规则 → 工具模型 → 卡片** `tools/bash.ts:154` `bashApprovalGate()`：

```ts
if ((await decideWithoutAsking({...}))?.approved) return;      // 先短路，省一次模型调用
const bashAnalysis = await analyzeBashCommand(command, cwd, …);
if (bashAnalysis.needsPermission && !skipsCardForRisk(bashAnalysis, askOnlyForHighRisk())) { … requestToolApproval({…}) }
```

`tools/bash-analyzer.ts` 三层：① `quickLocalAnalysis()`（`:377`）用 `SAFE_COMMAND_PATTERNS`（`:61`，`ls/pwd/cat/grep/git status/…`）逐段判定，有 `>` 时用 `areAllWriteTargetsInWorkspace()`（`:329`）确认落点，写 `.git/` 或 `.pnpmfile.cjs` 一律 medium（`writesOrders()` `:354`）；② 判不出 → `analyzeBashCommand()`（`:468`）调**工具模型**（`getEffectiveToolModel()`，10s 超时 `:459`，prompt `:413`），返回 `{needsPermission, description, riskLevel: safe|low|medium|high, mightModifyFiles}`；③ **任何失败/解析不出/无模型 → `needsPermission:true, riskLevel:'medium'`（fail-closed）**。另：`askOnlyForHighRiskCommands`（`:24`）+ `skipsCardForRisk()`（`:34`）只对 `byModel === true` 生效 —— **本地规则命中的危险命令永远要问**；`bash.ts:296` `leadBashGate()` 把 lead 会话的 shell 限制到只能跑 `alma` 与文本过滤（`docs/lead.md`）。

**3.5 run_script（PTC）过同一道门** `tools/ptcExecutorTool.ts:1-15`：*`run_script` requests approval once (showing the code), exactly like the Bash tool…; Nested tool calls still flow through each tool's own `execute` (so a dangerous Bash call made from inside the sandbox is still gated by Bash)*。沙箱内黑名单 `:51` `PTC_TOOL_DENYLIST` = `run_script, ToolSearch, widgetReadme, widgetRenderer, pieChart, barChart, Task, AttemptCompletion` —— 注释解释 `Task` 不是不能调，而是它「价值就是实时可观测性」。

**3.6 「沙箱」真相：per-tool 墙钟超时 + 进程级 bun 沙箱，不是 fs 围栏**。`tools/toolHooks.ts:203-231`：`TOOL_TIMEOUT_DEFAULT_MS` 300_000（5min，`ALMA_TOOL_TIMEOUT_MS` 可覆写）/ `TOOL_TIMEOUT_LONG_MS` 14_400_000（4h，Task、subagent、`run_in_background`）/ `TOOL_TIMEOUT_MAX_MS` 1_800_000（30min 硬顶）/ `TOOL_TIMEOUT_GRACE_MS` 15_000（不抢先于工具自带 timeout）。上层是 `Promise.race([invoke(effectiveOptions), timeoutPromise])`，**超时返回模型可读错误字符串、不抛异常**（`:421-441`），注释明写 *mirroring Claude Code's executor* —— 让 loop 继续、模型重规划。计时用 `afterActive(timeoutMs, userWaitState(threadId), …)`：**等审批的时间不算工具头上**。`isLongRunningTool()`（`:234`）认 `Task`/`agent|subagent|workflow`/`run_in_background:true`。

⚠️ **路径沙箱的真实归属**：`electron/pathContainment.ts` 极其严谨（用 `path.relative` 而非 `startsWith`，`realPathLenient` 处理 symlink，`isPathWithin/joinWithin/realPathWithin`），但消费者只有 `fileWatcher.ts / gitService.ts / local-embedding-service.ts / previewServerManager.ts / server.ts` —— **都是客户端 API 路由**。模型的 `resolveWorkspacePath()`（`tools/utils.ts:133`）反而是：

```ts
// Allow absolute paths without workspace restriction
// This enables the AI to access files anywhere on the system (e.g., ~/.zshrc)
if (path.isAbsolute(expandedPath)) return path.resolve(expandedPath);
```

即 **Alma 对模型的隔离靠「Bash 审批 + 项目信任」，不是文件系统围栏**。`electron/bunSandbox.ts:1-70` 是 `run_script` 的真实沙箱：`os.tmpdir()/bun-sandbox/exec-<ts>-<rand>`、默认 `timeout: 30000`、`allowNetwork` 默认 true（npm 解析），**进程级隔离**。

**3.7 Bash 三档时间策略** `tools/bash.ts:242-267`：`AUTO_PROMOTE_MS = 60_000`、`AUTO_PROMOTED_MAX_MS = 600_000`、`DEFAULT_FOREGROUND_TIMEOUT_MS = 120_000`。两条注释值钱：① 自动提升**只在调用方没写 `timeout_ms`** 时发生 —— 显式 timeout 是意愿声明，60s 抢跑会把它变成 no-op（观测到 agent 用 `sleep 90`/`sleep 120` 等自己的搜索，不断被 60s 提升，预算全花在轮询）；② 自动提升**不无限**（600s）—— 一次 cron 提升的 `grep -r` 在 OneDrive 上跑了 10+ 分钟；想真长跑用 `run_in_background`（那个才是无界的）。后台读回 `tools/bashOutput.ts:80`：`block` 默认 true、`timeout` 上限 60_000；`:12` `BASH_OUTPUT_STEERED_MESSAGE` —— *用户中途插话就提前结束等待，让模型先回答用户*。

**3.8 输出大小管理：三层预算** —— shell 环形缓冲 `OUTPUT_LIMIT = 200_000` 字符/流（`tools/shellManager.ts:336`、`:479` `appendWithLimit`，超了丢头）；单次模型可读 `MODEL_OUTPUT_BUDGET = 30_000`、头 30%/尾 70%（`tools/outputBudget.ts:22`、`:31` `clipOutputForModel`）；结构化字段压缩各 profile 不同（`glob` 9000、`mcp` 2600 字符，`tools/toolResultCleaner.ts:255-275`）。`outputBudget.ts:1-19` 是最有说服力的一段注释：某 benchmark 任务第 27 步 prompt 到了 **842k tokens**，每次 completion 25–55s，15 分钟预算只够 40 步 —— *"It did not fail the task; it ran out of clock reading its own scrollback."* 故：*the head carries the command's echo and the first error, the tail carries the verdict; the middle of a 200k-line build log is almost never what the model is reading for. And to say so — output that has been clipped but reports itself complete is a **false receipt**.* `bufferOverflowNotice()`（`:52`）另立一档，区分「缓冲自己丢的」和「我们剪的」。

## 4. 工具调用鲁棒性

**4.1 `repeatedToolCall.ts`**：`:10` `REPEATED_CALL_MAX = 20`。key = tool+input+state+output，**剥掉 `*Ms`/`*At` 计时字段**（`:33` `keyOf`），所以轮询到变化的结果算新调用、不被误杀。一个 guard 跨整个 turn（含 auto-continue），`seen: Set<toolCallId>` 去重。事故：一条 `rm` 连跑 290 次（Discord: Jerry）。错误消息刻意**不含数字和网络词**（`:12`），以免被重试分类器当 transient error。

**4.2 `runaway-tool-input.ts`**：流中参数退化检测。`:15-19` `RUNAWAY_WINDOW = 16*1024`、`RUNAWAY_MAX_PERIOD = 256`、`CHECK_EVERY = 1024`。`:101` `stopRunawayToolInput(stream)` 边收 `tool-input-delta` 边跑 `:26` `repeatingUnit()` 找「最后 16KB 是否同一个 ≤256 字符单元的无限重复」，命中就 `controller.close()` + `reader.cancel()` 并把单元记进 `stopped` map；`:43` `readableUnit()` 把窗口切片还原成可读周期（"e tim"→"time "），供 `:79` `runawayNudge()` / `:84` `runawayStopMessage()` 用。事故：`run_script` 的 `code` 变成 `"time"` 重复，**106 KB 流了 15 分钟**才因连接断掉结束（Discord: Been）。

**4.3 `cut-off-tool-input.ts`**：`:11` `findCutOffToolInput()` 从末尾找 `state === 'input-streaming'` 的 tool part，返回工具名/ID 让调用方**续跑 turn**，而不是静默落一个半写卡片（网关在长参数中途断流）。

**4.4 `tool-call-dedupe.ts`**：`:1-16` 说明 AI SDK 流解析器**不记 id 集合**，代理重发一个已结束的 function call 就会在一个 step 里落两个同 id part（Responses 风格上游直接 400）。`:45` `dedupeToolCallIds(prompt)`：精确重复（同 id 同 tool 同 input 同消息）丢多余 call+result；复用但不同 → 重命名 `${id}_dup_N`，result 按顺序配对。`:129` `dedupeToolCallStream(stream)`：流上去重，**防止 `Bash`/`Write` 在 prompt 侧那趟之前真跑两次**。

**4.5 文本泄漏还原**：`dsml-tool-calls.ts:1-35` 恢复四类 —— DeepSeek V4 DSML（`<｜DSML｜ invoke>`）、DeepSeek V3/R1 special token（`<｜tool▁call▁begin｜>`）、Qwen `<tool_call>`（XML/JSON）、「生成式 UI 工具被写成同名标签」（`<barChart … />`）。`hermes-split-tool-calls.ts:1-14`：思考模型把 `<tool_call>` 开在 reasoning、闭在 answer，`hermesToolMiddleware` 只读 text 所以永不执行 → 该中间件把 call「搬」回 text，`:19` `MAX_SPLIT_TOOL_CALL_HOLD = 64<<10` 防无限挂起。

**4.6 定向引导 `turn-guide.ts`**：`:113` `turnGuidance()`，`:117` 注入 `TOOL DISCOVERY - You have access to a ToolSearch tool…`；同一函数按 `acp`/`artifacts` 拼 `ACP_WORKSPACE_PREVIEW_PROMPT` / `ARTIFACTS_SYSTEM_PROMPT`（`:121-137`）—— ACP 编码 agent 不知道 cwd 是可预览的 Alma workspace，没这段就叫用户「自己起 dev server」。「今日时间线索」刻意放**动态上下文**不进 system prompt：`:2-4` 注释 —— 任何线程一有日期表达式就变，进 system 会让**每个线程的 prompt 前缀都变、cache 全 miss**（alma-releases#444）。

**4.7 step 预算**：主循环 `stopWhen: stepCountIs(...)`（`server.ts:33226`）；ACP 用 `maxSteps: 1` 关掉 AI SDK agentic loop（`server.ts:31233`）；子代理 `maxSteps` 默认来自 `Settings → Agents`（`go-task-run.ts:490`，*normally 100*），`Task` 的 `max_steps` 10–500 覆盖；`emptySubagentResult.ts:45` 在 `maxSteps - 1` 步给提示；`agentExecutor.ts:1810` `MAX_CRASH_RETRIES`。

## 5. 并行与调度

**5.1 主模型侧靠 AI SDK 原生并行**（同一条 assistant message 里的多个 tool call 并发执行，`toolHooks` 的 wrapper 是 async 且**不做串行化**）。Alma 唯一的干预是**关闭**并行：

```ts
// server.ts:31074
const disableParallelToolCalls = provider?.type === 'openrouter' && reasoningEnabled
  && selectedTools && Object.keys(selectedTools).length > 0;
```

→ `server.ts:31150` → `copilot-sdk/responses/openai-responses-language-model.ts:274` `parallel_tool_calls`。即 **OpenRouter + reasoning 组合下显式关并行**。

**5.2 显式并行靠「一条 message 多个 Task」** `tools/task.ts:55,68`：*Foreground is NOT sequential: several foreground Task calls in one message run concurrently and your turn waits for all of them. … If the user specifies "run agents in parallel", you MUST send a single message with multiple Task tool uses (foreground). Parallelism alone is never a reason to use `run_in_background`.* `turn-prompt.ts:542` 补另一面：**不要在子代理还在跑时结束 turn**（否则用户看到一条完成回复、下面挂着未完成的工作）；没活干就 `TaskOutput(block: true)`。

**5.3 程序化并行 = `run_script`**（`ptcExecutorTool.ts:1-13`）：模型写 JS/TS，在 Bun 沙箱内经 loopback 端点把 Alma 的其他工具当函数调（`await almaTool("toolName", {args})`），**只有 `console.log` 回到模型** —— 循环/过滤/`Promise.all`/聚合都在沙箱里做完，中间结果不进上下文。

**5.4 并发标记：未找到** —— Alma **没有** `concurrency: "safe"|"exclusive"` 之类元数据。与调度有关的显式声明只有 `activeToolSet.ts:34` 的 `TOOL_COMPANIONS` 与 `ptcExecutorTool.ts:51` 的 `PTC_TOOL_DENYLIST`。

## 6. Subagent / 任务工具

**6.1 `Task` 入参 = 结构化「交接包」**（`tools/taskSchema.ts:18-118`）：`description`(3–80) / `prompt` / `subagent_type`（枚举 `general-purpose, statusline-setup, Explore, Plan, alma-guide, alma-operator, coder` `:25`）/ `agent_id`（managed specialist：designer/product-manager/developer/researcher/operator）/ `model` / `reasoning_effort` / `resume` / `run_in_background` / `max_steps`(10–500) / **`handoff`**：`goal` `context[]` `constraints[]` `deliverable` `acceptanceCriteria[]` `artifactRefs[]` `writeBack('summary'|'artifact'|'decision'|'patch')` `harness{enabled,maxIterationsPerSprint,resume}`（`:56-113`）。两处细节：`:12` `coerceJson` 在验证前还原被模型 stringify 的嵌套对象（注释：经 MCP/subscription bridge 调时常把 `handoff` 传成 JSON 字符串）；`:119-135` `.superRefine` —— **harness 模式不要求** `subagent_type`/`agent_id`，普通委派必须二选一。

**6.2 子代理拿到什么**（`tools/agentExecutor.ts:1862-1890` 组装顺序）：角色 brief（`getSystemPromptForSubagent`）+ **环境注记**（`buildSubagentEnvironmentNote(task)`，`:595`）+ `<managed_agent_profile>` + `<managed_agent_catalog>` + `<available_skills>`。环境注记是踩坑产物：原来子代理 prompt 没有 cwd，Windows 上 `pwd` 得到 `/d/Programs/...`，第一次 `Read` 就 "File does not exist"（Margma）；现在会写原生拼法的 cwd、Git Bash 的 `/c/...` 与 `C:\...` 双拼法、远程宿主提示。**sessionId 约定** = `subagent:<taskId>`（`:1487/:1697/:1915`），整条链路（`isSubagent` 审批跳过、shell 是否 resume 线程、crew 父子关系）都靠这个前缀识别（`tools/bash.ts:158`）。

**6.3 子代理工具集 = 静态白名单**（`agentExecutor.ts:404-412`）：

```ts
'general-purpose': ['Bash','Glob','Grep','Read','Edit','Write','Skill','WebSearch','WebFetch'],
'statusline-setup': ['Read','Edit'],  Explore / Plan / coder: 同 general-purpose 9 个,
'alma-guide': ['Glob','Grep','Read','Skill','WebSearch','WebFetch'],  'alma-operator': ['Bash','Read'],
```

`:568` `getToolsForSubagent()` 末尾 `injectPtcExecutor(tools)`，理由（`:578-581`）：*a subagent that was taught the tool but never got it improvised broken fallbacks (`alma run_script <file>` via Bash).* 即**技能里教了的工具必须真的给到，否则模型自己造一条坏掉的路**。

**6.4 后台 / 提升 / 恢复**：`agentExecutor.ts:409` 后台分支；`foregroundTaskPromotion.ts`（146 行）做 Task 的前台→后台提升（同 Bash 的 `AUTO_PROMOTE_MS` 思路）；`services/backgroundTaskResume.ts` + `shellManager.ts:372` `countRunningBackgroundShells` 让**后台 shell 完成能重新唤醒线程**（`shellManager.ts:470`：*Thread that launched this shell — set so its completion can resume that thread*）；`subagentResumeHelpers.ts` / `subagentResumeMode.ts` 处理 `resume`。

**6.5 Crew 与周边目录**：`agentCrewService.ts:26` `registerTaskCrewContext()` 把 `taskId/threadId/rootMessageId/description/prompt/agentId/agentName/executionMode/model/handoff` 注册为 mission/run/handoff 三元组并写 crew 时间线；`:23` `getParentAgentTaskIdFromContext()` 从 sessionId 反查父代理。`go-subagent-bridge.ts:1-10`：内置 subagent loop 的 `streamText` 跑在 Go（`server-go/internal/turns/subagent.go`），Node 保留 task/prompt/tools/上下文，Go 每个 tool call 回调 Node（`POST /__alma_go/subagent/reply`）。`lead/ legion/ swarm/ team/ personal/` 是**独立产品面**；与工具层相关的只有 `leadBashGate`（`tools/bash.ts:296`）和 `personal/policy.ts` 的 `gate()`（挂在 `tools/toolHooks.ts:398`）。

## 7. MCP / Hooks / 插件

**7.1 MCP**：id 约定 `{dnsServer}__{sanitizedTool}`（`mcp-client.ts:130` `buildMCPToolId`；`toDnsFormat` `:105`、`sanitizeMCPToolName` `:118`），`__` 被大量当作「这是 MCP 工具」的判据（`turn-tool-keys.ts:320` `tool.split('__')[0]`）。元数据 `MCP_TOOL_META = Symbol.for('alma.mcpTool')`（`:266`）；参数归一 `normalizeMCPToolArgs()`（`:276`）；启动并行 `Promise.allSettled(serverEntries.map(…))`（`:528`）；`DEFAULT_MCP_LIST_TIMEOUT_SEC = 120`（`:140`）、`mcpStartupTimeoutSec()`（`:149`）。MCP 工具自带的 `timeout` 在 `toolHooks.ts:250-256` 被识别：<1000 视为秒、≥10000 视为毫秒，**中间区间不猜**（用默认）。MCP 状态迁 Go：`mcpSeq` + `/__alma_go/mcp`（`:334-381`），`-1` = Node 拥有。

**7.2 Hooks（文件式，Claude Code 风格协议）** `hooks/hooksManager.ts:1-14`：*Loads `~/.config/alma/hooks.json` and registers shell-command handlers into the existing PluginHooksRegistry. … JSON input on stdin; **exit 0 = allow, exit 2 = block**; stdout 可含 `{decision, reason, updatedInput}`*。`DEFAULT_TIMEOUT = 10000`（`:57`）、`DEBOUNCE_MS = 300`、plugin id `__file-hooks__`（`:56`）；`matcher` 是**正则**（`:34`、`:247`），默认 `".*"`。钩子名（`plugins/hooks.ts:335-405`）：`chat.message.willSend/didReceive`、`chat.subagent.didComplete`、`chat.system.transform`、`chat.params.transform`、`tool.willExecute/didExecute/onError`、**`permission.request`**、`thread.created/deleted/activated`。

**7.3 统一闸门** `builtInTools.ts:136` `builtInTools = wrapToolsWithHooks(rawBuiltInTools)`，顺序（`tools/toolHooks.ts`）：① **steer 抢占**（`:346-360`）—— 线程有排队的用户 mid-turn 消息就**跳过本次工具启动**，返回 `STEER_SKIPPED_TOOL_OUTPUT`，让这一步立刻结束、用户的话折进模型；② `tool.willExecute`（`:363`）可 `cancelled` 或改写 `args`；③ 密钥引用还原 `adoptGoSecretRefs` / `restoreSecretRefsInInput`（`:378-380`）；④ 视觉门 `visionToolBlockReason()`（`:382`）—— 模型不能看图时给 `Read` 图片一个明确拒绝；⑤ personal 策略门 `getPersonalAgent()?.gate(toolName, effectiveInput, capturedContext)`（`:398`）—— 放在 hooks 内层，**所以子代理继承同源规则**（注释明说）；⑥ 超时竞赛（§3.6）；⑦ `tool.didExecute` / `tool.onError`（`:445` / `:424`）。

**7.4 插件**：同一 hook 多 handler 按 `priority`（`plugins/hooks.ts:443`）注册，`triggerWithCancel`（`:587`）/`triggerTransform`（`:602`）。插件工具名映射 `pluginToolIdToApiName`（`tools/pluginTools.ts:90`）/`apiNameToPluginToolId`（`:99`），元数据 `PLUGIN_TOOL_META`（`:63`）。**隔离（blind review）** `plugins/isolation.ts:13-22` 的 `CONVERSATION_HOOKS`：对 `metadata.isolated` 线程这些钩子**不投递**（否则 memory 插件会把证据召回进 brief、又把内容同步出去），但 `tool.willExecute` 与 `permission.request` **依然生效**（*"What guards the turn still runs"*）—— 一条很干净的「安全规则 vs 数据流」切分。

## 8. 工具结果落盘 / 召回（两层，别混淆）

### 8.1 第一层：`rtk` —— **执行时**就压缩

`tools/rtkBridge.ts:1-13`：*transparently prefix Bash commands with the bundled `rtk` CLI so that tool output is compressed **at execution time by RTK itself**, rather than by a bespoke TypeScript re-implementation. … `"git status"` → `"/path/to/rtk git status"`*。二进制三级解析（`:56-88`）：`process.resourcesPath/rtk` → `vendor/rtk/<platform>-<arch>/` → 系统路径。`RTK_SUPPORTED_BINARIES`（`:105`）= `git npm pnpm yarn bun cargo grep rg find fd ls`，注释称 **intentionally conservative**（只有 RTK 输出严格更小才包）。复合命令走 `rtk rewrite -- <cmd>`（退出码 0=allow、3=ask、1=no rewrite、2=deny rule），bash 下注入 `rtk() { … }` 函数前缀（`:402` `rtkFunctionPrelude()`），**避免模型写的裸 `rtk` 打到系统上**；缓存 LRU 256 + in-flight 去重，`RTK_REWRITE_MAX_CHARS = 8000`（`:232-235`）。跟踪库 `…/alma/rtk-tracking.db`（`:43` `getRtkDbPath`，与 Claude Code 等分开）；开关 `settings.advanced.rtkEnabled` **默认开**（`rtkBridge.ts:191`、`server.ts:5020-5024`）。

**`rtk recall <hash>` 的实现在 rtk 二进制内部（v1.3.0），Alma 源码里没有。** `grep -rn "rtk recall"` 在 `alma-src` 与 `D:\AgentFusion`（含 `node_modules`）**均未找到**。可确认的链路：rtk 被 vendoring 进发行包（`desktop-native/cmd/almapack/k2_vendor.go:96`、`PACKAGING.md:87-90`，`scripts/download-rtk.ts`），命令被前缀成 `rtk …` 后**输出由 rtk 自己裁剪**并给出 handle，`rtk recall <hash>` 取回（本会话的 `[+795 hidden: rtk recall …]` 就是它）。Alma 侧的关键联动（`rtkBridge.ts:355-357`）：*Only a whole-command prefix (`maybeApplyRtk`) skips the result cleaner: a rewrite may leave a part RTK does not filter, so its output is still trimmed as usual* —— 即 `isRtkPrefixed()`（`:409`）为真时**跳过 Alma 自己的二次压缩**，不重复剪。

### 8.2 第二层：`toolResultCleaner` + `overflowStore` —— 后置压缩并落盘

`tools/overflowStore.ts:1-14`：*When `cleanToolResult` compacts a large string field … the dropped tail is normally lost — and because that content is ephemeral (a network fetch, a command run), recovering it means re-fetching / re-running, which burns tokens. Instead we spill the **full** pre-compaction value to a file and put its path into the compaction marker, so the model can read exactly the slice it needs with `Read offset/limit` or grep.*
- 目录 `:20` `OVERFLOW_DIR = path.join(os.homedir(), '.config', 'alma', 'tool-overflow')`。
- 文件名 `:95` `` `${sanitize(toolName)}-${sanitize(fieldKey??'field')}-${hash}.${extForField(fieldKey)}` ``，`hash = sha1(content).slice(0,12)`（`:94`）→ **内容寻址**，cleaner 的 scale-down 循环重复压缩同一份内容只写一次（`:98-107`）。
- 扩展名 `:54-66`：`stdout/stderr/output/rawOutput → .log`、`markdown → .md`、其余 `.txt`。
- **无大小下限**（`:22-25`：原先 2000 字符下限把「被剪到 900 的 1500 字符结果」的原件丢了，Discord: kenton）。目录上限 `MAX_FILES = 200` / `MAX_TOTAL_BYTES = 100MB`（`:28-29`），最旧优先删 `:132` `pruneOverflowDir()`，`setTimeout(…,0)` 去抖后台执行；开关 `ALMA_TOOL_OVERFLOW !== '0'`（`:32`）。

**模型看到的 marker**（`tools/toolResultCleaner.ts:302`）：

```
…[alma compacted 48213 chars — INCOMPLETE MODEL-VISIBLE OUTPUT; source EOF/page counts are NOT
read coverage. Full output (1200 lines, 51234 bytes) saved to /home/me/.config/alma/tool-overflow/
Bash-stdout-abc.log. For full coverage, Read this existing archive with offset/limit through every
page; grep/sed only establishes excerpt coverage. Do not re-fetch]…
```

无 spill 时兜底 marker 带**按工具定制的 hint**（`:311-315`）：`Read`+`content` → *use offset/limit for the next slice*；`Bash`/`BashOutput`+`stdout|stderr` → *rerun narrower commands or use BashOutput filter*；`WebSearch`+`markdown` → *reduce max_results or disable include_markdown*。一个残酷细节（`:337-341`）：**marker 永不被截断** —— marker 尾部的 spill 路径被切掉就会指向不存在的文件（`"…/tool-overflow/mcp__x__y"` 少了 `-text-<hash>.txt`），Discord: Wakkana。

**读回通路**：`:41` `localOverflowArchivePath()` —— 归档永远在**本机**，即使工作区在远程 SSH 主机；`tools/read.ts` 用它分流，否则路径被送到远程主机永远 "File does not exist"（postmortem 283）。配合 `activeToolSet.ts:83` `mentionsOverflowArchive()` 保证此时 `Read` 是活的。**安全模式**：`toolResultCleaner.ts:7` `TOOL_RESULT_SAFETY_META_KEY = 'alma/outputSafetyMode'`，结果文本可内嵌指令切换压缩强度（`:80` `extractToolResultSafetyDirective()`）—— 即**工具能自己声明「别压我」**。

## 9. 可借鉴点（对照 AgentFusion `src/kernel/`）

现状：`tools/registry.js`(155) `tools/executor.js`(421) `guards/loop_guard.js`(94) `guards/output_clamp.js`(125)；内置 `read/grep/find/ls` 标 `concurrency:"safe"`（`builtins/read.js:103`、`search.js:77,260`、`list.js:63`），`edit/shell/write` 标 `"exclusive"`（`edit.js:187`、`shell.js:358,424`、`write.js:36`）；已有 safe 批并行调度（`executor.js:307-354`）、loopGuard、`clampToolOutput`/`spoolToolOutput`。

**① 加一层显式 `activeTools`（我们没有）**。照抄 `tools/activeToolSet.ts:1-20` 的不变量：catalog 恒为全集（供搜索/按需激活），另有 `activeTools` 切片，**永不返回 `undefined`**、**永不等于全集**（Alma PM-011 一次发 145 个工具被打回），并强制 `ALWAYS_ACTIVE=[tool_search,…]`。同时抄 `TOOL_COMPANIONS`（`Bash→BashOutput/KillShell`）—— 我们现在只有 `shell_exec`，缺 `bash_output`/`kill_shell` 对偶，长命令一卡就无解。

**② prompt cache 视角的「只增不减」+ 长上下文软门槛**。抄 `turnLoadedTools()` + `earlierLoadedTools()`（`activeToolSet.ts:139-168`）：每轮结束的 active 写进 assistant 行 metadata，下一轮回填。再加 `LONG_THREAD_TOKENS`（Alma 取 32K）—— 超阈值后**新工具只点名不加载**，用 `<tools_to_load>…</tools_to_load>` 让模型自己 `tool_search`（`turn-tool-keys.ts:71-82`）。我们有 `src/engine/cache_optimizer.js` 的 Zone A/B 分区，这条特别划算。

**③ 输出落盘：我们现在只有「剪」没有「存」**。`guards/output_clamp.js` 的 `spoolToolOutput` 缺 Alma `overflowStore.ts` 的两个性质：(a) **内容寻址**（sha1:12，重复压缩只写一次，天然幂等）；(b) **marker 不可被截断**（`toolResultCleaner.ts:337` 那条 Discord 事故）。建议 spool 路径改内容寻址文件名，并加硬断言：clamp 后若文本含 spool 路径，二次截断必须保留完整路径；另补 `MAX_FILES`/`MAX_TOTAL_BYTES` 清理（我们现在无目录上限，长期跑会涨）。顺带抄 `outputBudget.ts:22` 的 `30_000` + 头 30%/尾 70%，且**要把「中间删了多少行」告诉模型** —— 我们的 clamp 没做，模型会把截断日志当全量，Alma 称之为 *a false receipt*。

**④ loopGuard 太薄，缺三条独立防线**。现在 `loop_guard.js:47-77` 只有一个 `loopGuard.check → deny`：**(a) 同输入同结果连打 20 次才停**（`repeatedToolCall.ts:10`），key **必须剥掉计时字段**（`*Ms`/`*At`，`:33`）—— 不剥则轮询永不被判重复，剥错则误杀正常轮询，这条最容易实现错；**(b) 参数退化检测**（`runaway-tool-input.ts:15-19`，16KB 窗口 + ≤256 周期 + 逐 1KB 抽检）—— 我们现在对「模型写 100KB 重复字符串」毫无防护，直接吃光上下文和时钟；**(c) call_id 去重**（`tool-call-dedupe.ts:129` 流侧那一半）—— 上游重发同 id 的 function call 时我们可能真跑两次 `shell_exec`/`write`。

**⑤ 审批门：把 skip 条款做成数据，补两个我们缺的概念**。`approvalWithoutAsking()`（`tool-approval.ts:551`）的 6 个 skip 各自独立可测。优先落地：`trustedWorkspaceIds` 且 **worktree 继承父项目信任**（`:508-529`，`trusted.includes(parent)` 一行）；**Always Allow 两级 key**（`thread:<id>:all` / `thread:<id>:command:<cmd>`）+ **破坏性命令永不给 blanket**（`:244-296`，`DESTRUCTIVE_BASH` 六族正则可直接抄，真实事故产物）；**审批等待期间暂停 turn 时钟**（`userWaitState`，`toolHooks.ts:295` `afterActive`）—— 否则「用户睡了两小时」会被算成工具超时；**超时也返回模型可读结果而非 throw**（`toolHooks.ts:421-441`）让 loop 继续（我们的 gate 已 fail-closed，但工具**超时**语义需确认）。另外抄 `bash.ts:242-267` 的「只在没显式 timeout 时才自动提升为后台」。

**⑥ tool-search / 按需加载：我们完全没有，分三批做**。(a) 一个 `tool_search` 内置（schema 直接抄 `tools/toolSearch.ts:62-70`：`{query,type,limit}`），**带 30 分钟结果缓存**，key = 工具快照 sha1（`:27`）；(b) **`deferredToolsCalled()`**（`activeToolSet.ts:104`）—— 模型直呼了 catalog 里存在、本轮未激活的工具时，**把这次失败当一次搜索**，下一步激活并改写错误文案 `Tool 'X' was not loaded yet; it is loaded now. Call it again with the same input.`；不需要用户可见的新工具，纯收益，**优先级最高**；(c) `searchableBuiltins()`（`turn-skill-gate.ts:56`）—— 搜索只能返回「本轮 catalog 里真有」的内置名，否则模型搜出不存在的工具然后一直调它。

### 未找到 / 待确认
- `rtk recall` 实现在 **rtk 二进制 v1.3.0** 内部；Alma 与 AgentFusion 仓库均无该字符串。
- Alma **没有** `concurrency:"safe"|"exclusive"` 元数据（与 AgentFusion 相反）。
- `bashTimeout.ts` / `backgroundResume.ts` 源文件在该 commit 已不存在，只剩同名 `*.test.ts`（实现并入 `tools/bash.ts` → `tools/shellManager.ts` 与 `services/backgroundTaskResume.ts`）。
- `electron/lead|legion|swarm|team` 是独立产品面（skill + 路由），未逐一精读；与工具模型相关的只有 `leadBashGate`（`tools/bash.ts:296`）与 `personal/policy.ts` 的 `gate()`（`tools/toolHooks.ts:398`）。
