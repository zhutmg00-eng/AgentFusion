# Alma 架构与评测体系研究（06-architecture-eval）

> 研究对象：`github.com/yetone/alma` @ `95894901`，本地 clone `D:\AgentFusion\temp\alma-src`。
> 覆盖范围：进程/分层架构、数据与状态层、实时同步、工程纪律（postmortem + CI fence）、评测体系（eval/frontierharness）与外部评价。
> 与其他 5 路的分工：上下文、工具、记忆、循环编排、技能系统不在本文范围；本文只谈**架构骨架**与**评测/工程方法**。
> 说明：本地 clone 是浅克隆（`git log --oneline --all | wc -l` = 1），因此**没有提交历史线索**；所有"为什么"结论只能来自仓库内文档与代码注释。

---

## 0. 仓库规模（先建立体感）

| 分量 | 规模 | 证据 |
| --- | --- | --- |
| 顶层目录 | 37 项（23 个代码/文档目录） | `ls -d */` |
| Go 原生桌面 `desktop-native/` | 3,435 个 `.go`，**694,062 行**（不含 `third_party/`） | `find desktop-native -name "*.go" -not -path "*/third_party/*"` |
| Node 后端 `electron/` | 全部 `.ts` 合计 **217,974 行**；`server.ts` 单文件 **47,631 行**，`database-sqlite.ts` 11,227 行，`database-schema.ts` 1,749 行 | `wc -l electron/*.ts \| sort -rn` |
| Go 服务端 `server-go/` | 4,675 个 `.go`，**230 个 internal 包** | `ls server-go/internal \| wc -l` |
| iOS / Android | 956 个 `.swift` / 923 个 `.kt` | `find ios-native -name "*.swift"` |
| postmortem | **816 篇编号 + README = 817 个文件，共 125,152 行** | `ls postmortem \| wc -l`；`cat *.md \| wc -l` |
| CI | 6 个 workflow，`tests.yml` 178 行、5 个 job | `.github/workflows/` |

一个单人主导的项目把桌面端写成 69 万行 Go 原生代码，同时保留 47k 行的 Node 后端、并已在用绞杀者方式把它移植到 Go——这是本文最需要解释的工程现象。

---

## 1. 进程 / 分层架构

### 1.1 三层：Go 客户端 / Node 后端 / shared 契约

**机制**：`CLAUDE.md:7-33` 给出一张"你要改什么 → 改哪里"的路由表，把全仓收敛成三块：

- `desktop-native/` —— 用户看到的一切（侧栏、聊天、输入框、设置、对话框、菜单、窗口、托盘、快捷键）。Go + MyGo，GPU 绘制。
- `electron/` —— **后端**，也就是 `alma-server` sidecar。注意目录名是历史包袱："its code still lives in `electron/` for history's sake: it runs under Node with `ALMA_HEADLESS=1`, not inside Electron"（`CLAUDE.md:156-159`）。
- `shared/` —— 后端与所有客户端共享的**契约**：locales、thread ledger 规范、relay E2E、API types、主题（`CLAUDE.md:25-27`，`shared/` 共 75 个文件）。

**要点**：

1. 客户端**从不重新实现后端**。"The native client never reimplements the backend: it talks to the same HTTP/WebSocket API on 127.0.0.1:<port> that the Electron renderer and the iOS app use."（`desktop-native/internal/sidecar/sidecar.go:1-9`）
2. React/Electron 渲染层被**物理删除**，不是弃用：`src/`、`web/`、`connected.html` 已移除（`AGENTS.md:7-18`）。规则写成硬约束："Don't add a web/React UI back"（`CLAUDE.md:29-32`）。
3. Electron shell（`electron/main.ts`、`preload.ts`、窗口/托盘/菜单/IPC）被明确标记为 **dead code，不要修也不要扩展**（`CLAUDE.md:33-36`）。
4. 浏览器 Web UI 是**同一份 Go 代码编译成 wasm**：`GOOS=js GOARCH=wasm`，`pnpm build:web`，入口 `desktop-native/main_js.go`（`AGENTS.md:11-16`）。打包时每个包都把它 stage 成 `resources/web`（`cmd/almapack/web.go`）。

**设计意图/亮点**：**一个 UI 实现、四个发布面**（mac/win/linux 原生 + 浏览器 wasm）。这条选择把"跨端一致性"从流程问题变成编译问题——不存在"桌面改了这个按钮、Web 忘了改"的可能。对我们（AgentFusion 已有 Go+MyGo 原生壳 + `web/` 浏览器工作台）是直接可抄的结构性收益。

### 1.2 sidecar 启动/附着策略（`desktop-native/internal/sidecar/`）

**机制**：`sidecar.go:11-13` 的包注释就是策略全文："如果已有服务在应答（Electron app，或用户自己跑的 alma-server）就连上去；否则启动一个并在退出时停掉。"共 4,864 行 Go、30+ 个文件，全在这件事上。

启动顺序（`sidecar.go:104-130`）：① `fa6ReapOrphan` 收掉上次崩溃留下的自家孤儿；② `fa6ClaimInfo` 判断端口上的是 daemon、更新残留的自家进程、还是别人的进程；③ `fa6Held(port)` 端口被占但不应答时主动换 `port+1`（`sidecar.go:118-123`），因为 "the server would move up a port by itself, away from where the app waits"；④ `fa6FixPath` 恢复 login shell 的 PATH（对应 Electron 时代的 `fix-path`）；⑤ `resolveLaunch()` 解析启动方式。

`Resolve()` 优先级（`sidecar_launch.go:100-120`）：`ALMA_SERVER_CMD` → 打包内的 `runtime/node + lib/server.mjs` → 打包的 `bin/alma-server` 启动器 → 开发态向上找 `bin/server.mjs`。

**其他值得注意的点**：

- **数据目录兼容**（`sidecar.go:73-96`）：Linux 上刻意去读 Electron 的 `$XDG_CONFIG_HOME/alma`，目的是"the native app and the Electron app open the same chats"——**换 UI 不换数据**，用户一键升级无感。
- **`server-go` 优先**：打包目录里同时有 `runtime/node` + `lib/server.mjs` 和 `go/alma-server`，`Launch.GoServer` 标记是否走 Go 前端（`sidecar_launch.go:52-57`）。
- **守护与自愈**：`fa6_supervise.go`（179 行）负责"自家启动的服务挂了要再起来"；`sidecar_version.go`（90 行）在新版 App 启动时判定 daemon 是否过期并重启；`fa6_claim_windows.go` / Linux 的 `fa6_tie_linux.go` 处理平台差异。
- **慢查询后置**：`Options.EnvLater`（`sidecar_launch.go:24-30`）让 keychain 读取**并行**于"找已有服务 + 修复 PATH"，不阻塞启动。

**设计意图**：sidecar 不是"打包进去的子进程"，而是**可附着、可重启、可热替换、可跨版本兼容的本地服务**。这解释了为什么他们能一边把后端从 Node 迁到 Go，一边不打断用户。

### 1.3 为什么是 Go + MyGo —— 诚实结论

- **未找到**仓库内的官方理由文档或提交说明（浅克隆无历史）。`desktop-native/PARITY.md` 是"mygo rewrite 的验收清单"，只讲做了什么，不讲为什么。
- 但从两个文件可以反推出实际驱动力：
  1. **帧预算被当成硬指标**：`docs/perf/baseline-639fe6a95.md:58-68` 的 D0/D6 项直接把 120 Hz 的 8.33 ms 预算写成测试断言（`TestFrameBudget`，stream p95 4.31 ms / scroll p95 6.33 ms / **p99 8.95 ms 已超预算**；未虚拟化的 `cvTeamMessages` 300 行是 24.94 ms = **3× 超预算**）。这类指标只有自绘 GPU UI 才谈得上。
  2. **逐功能 parity + 像素比对**：`PARITY.md:36-40` 记录 "Settings window … pixel-diffed vs Electron (≈1.7%, AA only)"、"Quick Chat … 1.5–3.3%"。也就是**以 Electron 为行为基准，用像素差做验收**。

**注意**：`CLAUDE.md:10-12` 写着一个非常规事实——Electron 安装包会**通过 Electron 自己的更新 feed 把自己升级成原生 App**（`cmd/almapack` 生成 `latest*.yml`，见 `desktop-native/PACKAGING.md:1-8`）。这是"迁移路径"而不是"迁移宣言"：不逼用户重装。

### 1.4 用绞杀者模式把后端从 Node 迁到 Go（`server-go/`）

这是全仓最值得学的一招。`server-go/PLAN.md:1-40` 就是设计文档：

- **目标**：先把测试补全，再"先重写最常用的库，然后让 Go 蔓延到覆盖一切，最后端到端全测"（`PLAN.md:3-4`）。
- **绞杀者（Strangler）**：`cmd/alma-server` **占住公网端口**，已移植的路由自己服务，其余 HTTP + WebSocket **反向代理**给它自己拉起的 Node 子进程（`PLAN.md:38-41`）。`ALMA_GO_ROUTES` 环境变量控制"哪些路由组给 Go"：`all` / `off`（纯代理）/ 列表 / 排除列表（`cmd/alma-server/main.go:2-20`）。
- **准入条件唯一**：`"A route group moves to Go only when its contract tests pass against Go."`（`PLAN.md:41`）
- **黑盒契约测试**：`server-go/contract/`（build tag `contract`），**只通过 HTTP/WS 与 `ALMA_CT_URL` 对话，永不 import 服务端内部**（`PLAN.md:54-56`）。所以**同一套测试同时裁判 Node 与 Go**（`PLAN.md:22-26`）。断言工具还有 `assertShape`（只断字段名与类型，容忍额外字段）、`wsDial`/`ws.mark()`/`ws.waitFor`。
- **规则**："契约测试必须先在 Node 上绿，它才定义行为；测试暴露的 Node bug 只标注 `// NODE-BUG:`，**不许事后改期望值来'修好'它**"（`PLAN.md:43-45`）。
- **双写期的广播一致性**：两个服务共用一个 SQLite（WAL）；当某资源的 WS 广播还由 Node 发出时，**Go 的写入必须让 Node 去广播**（内部端点），"clients must never miss an event"（`PLAN.md:46-48`）。落地上就是 `electron/go-turn-bridge.ts`（3,635 行）+ `electron/server.ts:22424-22460` 的 `applyThreadSyncSideEffects` 被单独抽出来，让 Go 能通过 `POST /__alma_go/turn/broadcast-side-effects` 跑同一套副作用。

**亮点**：把"重写一个 47k 行的服务端"这件高风险的事，拆成了一串**可回退的、有唯一准入判据的、可并行验证的**小步。这对 AgentFusion（`src/api/server.js` 2,947 行，处在同样的"要不要迁"的位置）几乎是模板。

### 1.5 跨端矩阵（各是什么）

| 目录 | 是什么 | 证据 |
| --- | --- | --- |
| `desktop-native/` | Go + MyGo 桌面 App（mac/win/linux），同时是 web wasm 的源码 | `README.md:41`；`CLAUDE.md:20-27` |
| `electron/` | `alma-server`：REST + WS + SQLite(Drizzle) + AI SDK providers + channels + relay + push，**headless Node 后端** | `README.md:42` |
| `server-go/` | `alma-server` 的 Go 移植，**占端口 + 反代 Node** | `README.md:43`；`server-go/PLAN.md:38` |
| `ios-native/` / `android-native/` | Swift 6 + SwiftUI / Kotlin + Jetpack Compose | `README.md:44-45` |
| `relay-server/` | E2E 加密中继的**部署**（中继本体在 `yetone/alma-relay` 开源仓）；Cloudflare Workers + Durable Objects | `relay-server/README.md:1-20` |
| `share-server/` | 会话分享的 Cloudflare Worker（`share.alma.now`），带 D1 migrations 与独立部署 workflow | `share-server/src/worker.mjs` |
| `server-go/internal/cloudsync` | 云端同步包 | `cloudsync.go` |
| `shared/` | 契约层：locales、thread ledger 规范、relay E2E、API types、主题 | `CLAUDE.md:25-27` |
| `website/` | alma.now + VitePress 文档（含 `docs-src/zh/` 中文源） | `website/docs-src/zh/index.md` |

---

## 2. 数据与状态层

### 2.1 SQLite + Drizzle，46 张表

`electron/database-schema.ts` 共 1,749 行、**46 个 `sqliteTable`**（`grep -n "sqliteTable(" \| wc -l`）。核心几张：

- `chat_threads`（`database-schema.ts:539-563`）：`id` / `title` / `model` / `tools`(JSON 或 `'__auto__'`) / `workspaceId` / `isGenerating` / `isIncognito` / `enableArtifacts` / **`parentThreadId`（分叉来源）** / `reasoningEffort` / `skillIds` / **`metadata`（JSON，承载 `activePath` 与 `savedTails`）**。
- `chat_messages`（`database-schema.ts:565-583`）：`parentId`（"Message graph fields"）、`slotId`（**"A logical slot grouping all versions of the same position in a thread"**）、`depth`（root = 0）、`parentToolCallId`（子代理消息挂在哪条 tool-call 上）、`message`（JSON，存 UIMessage）。
- 其余：`workspaces`、`agent_missions`/`agent_runs`/`agent_handoffs`/`mission_sprints`/`sprint_contracts`/`sprint_evaluations`（把"任务—冲刺—契约—评分"建成一等公民表）、`memories*`、`providers`、`remote_hosts`、`prompts`/`prompt_apps`、`channel_mappings`，以及一堆缓存表（`model_capabilities_cache`、`provider_models_cache`、`thread_diff_stats_cache`）。

**迁移纪律**（`CLAUDE.md:211-225`）：用 try-catch `ALTER TABLE` 的轻量迁移，新增字段**必须**同时改 `database-sqlite.ts` 的 `runMigrations()`。注释把后果写死："Without migrations, the app will crash with 'no such column' … Schema changes in `database-schema.ts` alone are NOT enough"。

### 2.2 消息模型：现在路径（activePath）+ 版本槽（slotId）+ 保存的尾巴（savedTails）

这是 Alma 消息模型的核心，也是和我们差别最大的地方。

**机制**：

- 消息不是一条扁平列表，而是一棵**树**（`parentId` + `depth`），但用户看到的是树上的**一条路径**：`chat_threads.metadata.activePath: string[]`（见 `database-sqlite.ts:7200-7203` 的读取）。
- **重试/编辑 = 在同一 `slotId` 容器里新增一个版本**，把旧路径的尾巴存进 `metadata.savedTails[targetMessageId]`（`database-sqlite.ts:7208-7212`）。切换版本就是把 `activePath` 换成另一条。
- `beginReplaceAtSlot(threadId, targetMessageId)`（`database-sqlite.ts:7196-7214`）：定位 target 在 activePath 中的下标 → 把 `[idx+1..]` 存为 savedTail → 把 activePath 截断到 `idx`。返回 `{index, activePath}`。
- 失败回滚是**事务级**的：`rollbackFailedReplacement`（`database-sqlite.ts:7216-7253`）在**一个 `sqlite.transaction()` 里**同时恢复 activePath、删掉 provisional 行，注释写明 "so readers can observe either branch, never a broken prefix between them"。用 `immediate()` 拿写锁。
- `discardFailedAssistantMessage`（`database-sqlite.ts:7255-7283`）：只有**当前 activePath 的最后一条**才有资格被丢弃（"if another write has already extended or switched the branch, leave it untouched"）。删除后同步清理 gallery / FTS / reference links。

**设计意图**：把"重试"建成**数据模型里的一等公民**而不是"删了再发"。副作用是：切版本是 O(1) 的路径替换、旧版本永不丢、并发写入有明确的前置判断。

### 2.3 Thread Message State Ledger —— 跨端共用的一本规则书

**背景**：一个反复回归的 P0 家族——"streamed messages vanish until reload"、"a new message wipes previous turns"——根因是"某条代码路径用陈旧快照整体替换了活的线程状态"（`CLAUDE.md:49-53`）。

**机制**：后台把规则编成一份**可执行规范**，三端各自实现、测试表对齐：

- 参考实现：`shared/lib/threadStateLedger.ts`（482 行）+ `threadStateLedger.test.ts`（788 行）。
- 桌面端：`desktop-native/internal/ledger/ledger.go`（507 行）+ `ledger_test.go`（398 行），头注释直接写"The native port of shared/lib/threadStateLedger.ts … **Keep this file in step with the TypeScript original; ledger_test.go ports its test table**"（`ledger.go:1-10`）。
- iOS：`ios-native/Alma/Chat/ThreadLedger.swift`；Android：`android-native/.../chat/ThreadLedger.kt`（`CLAUDE.md:51-53`）。

**核心不变量**（`threadStateLedger.ts:1-23`）：

> 快照只能删除它**能证明**已过时的消息——要么 id 被 tombstone（显式删除/回滚），要么这份快照来自一个**在该消息最后一次 live write 之后才发起**的服务端请求。其他一切只能合并。缓存对象（无 fetch 时间戳）**永远不许碰消息数组**。

**9 条不可协商规则**（`CLAUDE.md:55-88`）：

1. 永不 `setCurrentThread(<snapshot>)`，必须走 `reconcileSnapshot(prev, snapshot, requestedAt)`，且 `requestedAt` 在 fetch **开始前**取；
2. 删除必须有证据（tombstone 或 fetch 晚于 live write），否则 merge-only；
3. 每条 live WS 写都要 `markLiveWrite(id)`，删除/回滚要 `addTombstone(id)`；
4. 永不从单个事件/快照覆写 `activePathRef`，要么从对账后的列表推导、要么与活路径求并；
5. ChatLayout 里的 `VanishGuard` 会自动修复违规并打 `thread_messages_vanish_guard_triggered` 事件——**看到它就当新的 P0 处理，不许静音**；
6. 改这块必须保持 `threadStateLedger.test.ts` 绿，并**为新场景扩测试**；
7. **广播事件不许语义超载**：状态重置必须带 `reason:'reset'`，客户端把"回合结束"类副作用 gate 在 `reason !== 'reset'`；
8. 路由入口缓存不是"可提交的历史"，普通历史必须等这次导航 entry fence 之后发起的 fetch；
9. **路径替换必须原子**：不许先持久化 `beginReplaceAtSlot()` 再补插新行，必须一个 SQLite 事务。

**实现细节值得抄**（`threadStateLedger.ts:27-100`）：四张有界 Map——`liveWrites`、`tombstones`、`pathDropped`（被权威对账丢掉的，豁免 vanish guard）、`pendingReplacements`（重试期间"旧版本已删、新版本首个广播还没到"的窗口，TTL 5 分钟）。都有 `MAX_ENTRIES = 1000` 的 LRU 裁剪（`bound()`）。

`reconcileSnapshot` 的分支（`threadStateLedger.ts:320-402`）：快照顺序为基 → 两侧都有的取 live 副本当 `liveWriteTime > requestedAt` → 乐观占位符被 `optimisticId` 或 slot 占用认领后丢弃 → live 有而快照无的，晚于 requestedAt 才保留，否则记为 `dropped` 并进 `pathDropped`。

**设计意图/亮点**：把"分布式状态对账"这件容易靠直觉写错的事，收敛成**一份可测试的纯函数 + 一份可测试的时间戳记账**，然后强制四端逐条对齐。这是 Alma 作为 harness 出众的最硬的一块——不是模型强，而是**流式 UI 的正确性被当成协议问题解决了**。

### 2.4 SendKey / 乐观 UI / tombstone（每条消息的 UI 身份）

- 乐观气泡的 id 是 `optimistic-<suffix>`（`ledger.go:36`）。
- 服务端把客户端传来的 `optimisticId` 存进该行 `metadata`，因此**这份行的每一份拷贝都带着它**（`ledger.go:55-63`）。
- `SendKey(m)` = `metadata.optimisticId` 优先，否则 `m.ID`（`ledger.go:65-70`）。规则（`CLAUDE.md:90-104`）：**每条消息的 UI 状态和列表行 key 都必须用 send identity，永不用 raw message id**。原因：从乐观占位符换成服务端真实行时 id 变了，用 id 做 key 的状态会重开 → "sent bubble floats in twice"（postmortem/364）。iOS 是 `ChatMessage.sendKey` / `RowKeys.keyed`，Android 是 `ChatMessage.sendKey` / `RowKeys.of`。
- **入场动效必须由事件赚得**："entry motion is earned by an event (this client's send, a live `message_added`), never inferred at draw time"（`CLAUDE.md:98-101`）。
- 有专门的 fence 测试：`desktop-native/internal/app/sent_float_once_test.go`，CI job 名就叫 "Desktop-native fences"。

### 2.5 与 AgentFusion 的对比

| 维度 | Alma | AgentFusion（现状） | 证据 |
| --- | --- | --- | --- |
| 消息存储 | 树（`parentId`/`depth`）+ 版本槽 `slotId` + `activePath` + `savedTails` | **扁平追加序列**：`harness_messages(session_id, seq, speaker, content, kind, meta_json, ts)` | `src/store.js:159-169` |
| 重试/编辑 | 数据模型一等公民（同 slot 新版本、O(1) 路径切换、旧版本保留） | 无对应结构（需靠 `meta_json` 约定） | — |
| 状态对账 | 独立 ledger 模块 + 时间戳/墓碑/落点记账 + 9 条硬规则 | 未见独立对账层 | — |
| 传输 | WebSocket + 事件类型 + 重连快照 | **SSE**（`/api/events`、`/api/thread/:id/events`，带 `id:<seq>` 光标与心跳/背压） | `src/api/server.js:2,8,15,74-76,1471-1584` |
| 数据目录兼容 | 刻意去读 Electron 的 userData，保证"换壳不换数据" | 单一数据根 | `sidecar.go:73-96` |

**说明**：AgentFusion 现有 SSE + seq 游标的方案在**传输层**是干净的（可断点续传、可背压），但在**消息模型层**缺版本/分支能力；一旦要做"重新生成 / 编辑重发 / 从某条消息分叉"，就会撞上 Alma 花 800 篇 postmortem 才收敛出来的同一类问题。

---

## 3. 实时同步与事件模型

### 3.1 WS 通道与 `broadcastThreadSync`

**通道**（`electron/server.ts:24510-24620`）：`this.wss = new WebSocketServer({ server, verifyClient })`，用 `checkRequest(req)` 在**握手阶段**做来源校验（"CORS does not cover sockets: another page's is refused at the handshake"）。

- `/ws/threads` —— 线程同步主通道；带 `isPhoneRequest` 头会被登记进 `phoneSockets`；被拉黑的设备 `ws.close(4403,'device_revoked')`。
- `/ws/team` —— 团队频道，**同 envelope 加 `team: true`**。
- `/ws/settings` —— 设置/主题同步（含 `theme_preview` 转发给其它客户端）。
- `/ws/providers` —— provider 配置同步。
- 另有 `handleHerdrSocket` / `handleHerdrRemoteSocket` 两条专用通道。
- 有一条 `isGoBridgeRequest(req.headers)` 分支：**Go 服务端用一条连接代表它名下所有 `/ws/threads` 客户端**（`server.ts:24555-24558`）。

**广播**（`server.ts:22316-22347`）：

```ts
private broadcastThreadSync(type, data, options?: {target?, exclude?}) {
    if (!this.applyThreadSyncSideEffects(type, data)) return;   // 副作用闸门
    const message = JSON.stringify({ type, data, timestamp });
    // target 定向发；否则遍历 threadSyncClients，逐个 canSendTo(client, type, label)
}
```

**要点**：

1. 事件 envelope 统一为 `{type, data, timestamp}`（`server.ts:22325`）。
2. **广播是一个"事件总线 + 扇出"**，不是简单的 socket send：`applyThreadSyncSideEffects`（`server.ts:22359-22460+`）在一个地方挂上了 compaction 记账、插件生命周期钩子（`thread.created`/`thread.deleted`）、`alma thread wait` 的回合结果、lead service、personal agent、team channel 转发，以及**回合结束时的 fan-out（goal / recipe / crystal / brief）**。注释解释了为什么：每条 thread create/delete 路径（路由、工具、prompt apps、worktree 清理）都汇流到这里，"so it is the one place the plugin lifecycle hooks can observe them all"。
3. 返回 `false` 可以让广播**根本不出进程**（channel-mapped thread 的 `thread_created/updated` 不推给 UI）。
4. `canSendTo` 提供按客户端/事件类型的订阅过滤。

### 3.2 事件类型（实测分布）

`grep -oh "broadcastThreadSync('<name>'" electron/*.ts` 统计，头部是：`message_updated`(30)、`message_added`(24)、`thread_updated`(16)、`thread_generating`(16)、`context_compacted`(11)、`workspace_created`(10)、`thread_created`(7)、`generation_error`(7)、`context_usage_update`(6)、`message_delta`(3)、`message_deleted`(2)，另有 `todo_update`/`terminal_created|closed`/`remote_host_status`/`board_changed`/`swarm_changed`/`lead_changed`/`legion_changed` 等 30+ 种。

**亮点**：**同一通道承载 UI 事件 + 领域事件**（board/swarm/legion/todo/terminal/remote_host），客户端只需一种订阅模型；副作用层保证"UI 收不到的事件，业务逻辑照样跑"。

### 3.3 重连快照与 `reason:'reset'` 语义

- **重连即补偿**：`/ws/threads` 一连上，服务端立刻 `ws.send(this.generatingSnapshotMessage())`（`server.ts:24566-24573`），注释写明动机："any `thread_generating` events broadcast while it was disconnected are gone forever otherwise"。这是**无状态广播 + 连接期快照**的最小可用模型，不需要 per-client 事件游标。
- **不许语义超载**：`stopGeneration` 在没有活生成时仍要广播（"pressing Stop must always unstick the composer"），但必须带 `reason:'reset'`（`server.ts:26130-26138`）。消费侧因此写 `isGenerating === false && reason !== 'reset'` 才算回合结束（`server.ts:22434`）。注释记录踩坑代价："a bare false here once wiped the regenerate UI ~50ms after retry start (see postmortem/012)"。

### 3.4 手机连桌面：relay + E2E（极简）

- 手机**不直连**桌面：`relay.alma.now` 跑开源的 `alma-relay`，托管在 Cloudflare（Workers + Durable Objects），`LOCATION_HINT=auto` 按地域就近建隧道（`relay-server/README.md:1-30`）。
- **社区账号闸门**：桌面用 HS256 令牌（`aud: alma-relay`、未过期、带 `sub`）注册隧道；无效则 `4401` 关闭，令牌用于计量与吊销（`relay-server/README.md:30-45`）。
- **端到端加密**：`shared/lib/relayE2E/crypto.ts:1-20`——同构 WebCrypto，桌面（Node）与手机（WKWebView）跑同一份代码；握手是 X25519 ECDH + `KDF(dh, code, transcript)` + confirm tag + AEAD 数据帧，"the relay operator (including Cloudflare) cannot read or tamper with the traffic"。中继只转发不透明字节。端到端测试：`scripts/relay-e2e.mjs`、`relay-e2e-crypto.mjs`、`relay-auth-e2e.mjs`。

---

## 4. 工程纪律（这一节最值得抄）

### 4.1 postmortem 文化：816 篇，125k 行，强制先读

**规模**：`postmortem/` 816 篇编号文章 + README，125,152 行。编号从 `001` 到 `800`（最新 `800-an-arcs-flags-run-together.md`）。

**三代格式，可以读出方法论演进**：

1. **001–026**（26 篇）：LLM 按**发布窗口**批量生成，中文表格体。如 `011-theme-system.md:1-14`：事故 ID / 严重级别（P0/P1/P2）/ 影响范围 / 发生时间 / 持续时间 / **修复 Commits 数**。
2. **027–约 5xx**（约 440 篇，“事故概述”表格式，统计得 439 篇含 `## 事故概述`）：`# Postmortem: <标题>` + 事故概述表 + 事故描述 + 根因 + 修复 + 教训。如 `400-herdr-chat-list-blank-lazy-stack.md`（P0，附截图说明与"当时版本"）。
3. **约 5xx–800**（292 篇为 `# <N>：<一句话现象>` 体，其中 122 篇用英文小标题）：**故事化**，如 `790-the-relay-sign-in-ran-out.md`：
   - 元数据行：`2026-12-29 · 用户反馈 · 中继登录 / 桌面端 / iOS / Android`（`790:3`）——**每条都标注来源渠道**（用户反馈 / Discord / X @handle / 内部发现）。
   - 固定六段：`## What happened` → `## Cause` → `## Fix` → `## Checks` → `## Lesson` → `## Not covered`。
   - `## Checks` 里**逐条点名 fence 测试文件名**："`mobilerelay/renew_test.go`：提前续、过期后续、暂时失败重试…"、"桌面 `TestRelaySignIn*`：每种状态的横幅、按钮、通知只发一次，**加四张截图**"、"iOS `RelaySignInTests`、Android `RelaySignInTest`"（`790:31-38`）。
   - `## Lesson` 是**可迁移的箴言**，不写"加强测试"这类空话："会到期的凭证，发出去的那天就要有续期的路。只写了'到期日'而没有人管到期，就是一个定时的故障。"（`790:41-46`）
   - `## Not covered` 明确写**没修什么**（"已经过期超过 60 天的登录换不了"、"旧版手机仍然只显示超时"）——诚实边界。
4. 统计：674 篇含 `## 根因`，307 篇含 `## 检查/Checks/验证`。

**硬约束**：`CLAUDE.md:37-47`——"**在调查问题、修 bug 或实现新功能之前**，永远先在 `postmortem/` 里搜相关报告……Be careful not to repeat the same mistakes."

**诚实的观察**：`postmortem/README.md` 的索引表只到 PM-026（时间写到 2026-01-12），而目录已有 816 篇——**索引已经严重漂移**。自动化的生成跑得比人工索引快。这说明"生成"可以自动化，"编目"仍会债台高筑。

### 4.2 postmortem 的生成与检查被做成 CI（关键创新）

- **`scripts/postmortem-generate.ts`（522 行）+ `.github/workflows/postmortem-generate.yml`（140 行）**：**每次打 tag 发布后自动生成**。脚本用 DeepSeek（OpenAI 兼容端点，`deepseek-v4-pro`）分析两次发布之间的 fix commits 与 diff，生成新报告并**自动开 PR + squash merge**（`postmortem-generate.yml:20-40`；脚本头 `postmortem-generate.ts:1-15`）。
- **`scripts/postmortem-check.ts`（311 行）+ `.github/workflows/postmortem-check.yml`（86 行）**：**发布前检查**。把本次要发的提交与**历史上所有 postmortem 的 rootCauses / lessonsLearned / filesInvolved** 一起喂给 LLM，问"这次改动有没有重犯某个已知事故"。失败时可 `fail_on_issues=true` 阻断（`postmortem-check.yml:75-84`），并在 step summary 里明确免责："These are LLM-analyzed warnings … They may not be actual bugs"。

**亮点**：事故知识不是躺在 Wiki 里的文档，而是一个**每次发布都会自动增长、并在下次发布时自动被检索比对**的资产库。这本质上是把 postmortem 做成了**长期记忆的检索层**，且触发点在 CI 而不依赖人的自觉。

### 4.3 CLAUDE.md 里的硬规则

- **UI 只用 MyGo**（`CLAUDE.md:7-33`）+ "Don't add a web/React UI back"。
- **skill-first architecture**（`CLAUDE.md:35`）："Alma must be skill-first architecture! Never depend on or add any built-in tools — this is how it evolves itself."（这条与技能系统那一路重叠，此处只记录它是**架构级禁令**而非偏好。）
- **先查 postmortem**（`CLAUDE.md:37-47`）。
- **Thread Message State 9 条**（`CLAUDE.md:49-88`），标题直接写 "P0 — MUST follow"。
- **Per-message UI identity**（`CLAUDE.md:90-105`）。
- **迁移双写**（`CLAUDE.md:211-225`）。
- **写完就发版**（`CLAUDE.md:126-141`）："**写完就发版，不要等确认**——攒着不发会漏掉改动"，并要求"所有改动都要立刻提交并发版，中途不要停……不要停下来问'要不要提交/发版'"。流程是 4 步且**要求独立核对线上**："发完必须**独立核对**线上，不以 CI 绿灯为准：`pnpm verify:release --version X.Y.Z`（四份 feed 版本一致、每个 url 200 且字节数与 feed 一致），再确认 mac dmg 可挂载、`spctl` 公证通过"（`CLAUDE.md:137-141`）。
- **署名归因**（`CLAUDE.md:143-155`）：修了用户的 bug 要在 commit subject 末尾写 `(Discord: name)` / `(X: @handle)` / `(GitHub: alma-releases#N)`，供 `node scripts/contributors/cli.mjs` 生成贡献者墙；并明确"**Never an email of a reporter**"。
- `CLAUDE.md` 290 行 + `AGENTS.md` 38 行（明确"**Read `CLAUDE.md`：它是所有 agent 的规则书，不只是 Claude Code 的**"，`AGENTS.md:3-5`）。

### 4.4 测试策略：四层 + 命名化的 "fence"

`README.md:68-78` 给出 5 条命令；`.github/workflows/tests.yml`（178 行）把它固化成 5 个 job：

| job | run-on | 跑什么 | 备注 |
| --- | --- | --- | --- |
| Unit tests | macos-15 | `pnpm exec vitest run` | 文件头注释就是 fence 说明（`tests.yml:3-6`） |
| Native-runtime tests | macos-15 | `pnpm test:native`（`vitest.native.config.ts`，`*.etest.ts`） | "runs vitest under **plain Node 22** so tests exercise the **REAL better-sqlite3 native binding**（e.g. rule-9 replaceAtSlot atomicity tests）"（`tests.yml:63-67`） |
| Go server | ubuntu | 三平台 `go build ./...` + `go vet` + `go test` 13 个包 + **真 Chrome 上的浏览器测试**（`ALMA_TEST_BROWSER=1`） | `tests.yml:95-133` |
| **Desktop-native fences** | macos-15 | `go test ./internal/ledger` + `go test ./internal/app -run 'TestMp｜TestSentMessageFloatsInOnce｜TestArrivedMessageFloatsInOnce｜TestEntryMotionIsEarnedNotDrawn｜TestSendKey'` | 注释："Kept **narrow** so it stays fast and green"（`tests.yml:135-157`） |
| **Android chat fences** | ubuntu | `./gradlew :app:testDebugUnitTest --tests RowKeysTest --tests LiveOrderTest --tests ThreadFetchRaceTest` | `tests.yml:159-178` |

**要点**：

1. **"fence" 是一个被命名的概念**：不是"回归测试"，而是"**某个 `-run` 模式精确锁死的那几条断言**"，专为"每次重写都会丢掉的东西"存在。
2. **刻意窄**：注释说"Kept narrow so it stays fast and green; the full desktop-native suite runs on the test Macs"。CI 里的 fence 只求**永远绿、永远快**，完整套件在测试机上跑。这是很成熟的取舍。
3. **CI 的注释里写历史**：`tests.yml:4-6` 直接说"the unit suite includes threadStateLedger.test.ts, which encodes **every historical shape** of the P0 bug family (PM-011). This workflow exists so that **class of regression can never reach main unnoticed again**."
4. **并发策略也带教训**：`tests.yml:14-18`——"On main a run is left to finish: pushes come faster than the unit tests run, and **cancelling left 47 of 60 runs without a verdict and none green**." 于是 `cancel-in-progress` 只在 PR 上开。
5. 桌面端另有 `desktop-native/scripts/e2e.sh`（headless alma-server + 假流式 LLM + headless UI，PARITY 说 "70+ isolated tests"，`PARITY.md:17`）。

### 4.5 性能基线文化（`docs/perf/baseline-639fe6a95.md`）

- 开头就是**可复现声明**：基线 commit、测量主机（M4 Pro 14 核 64 GB）、工具链版本、真实生产 DB 体量（`chat_threads.db` **988 MB**，26,474 messages，41,501 FTS 行）、合成 fixture（249.7 MB），以及 "**Reproduce All**: `bash scripts/perf-baseline.sh`"（`baseline:1-14`）。
- 有 `EXPLAIN QUERY PLAN` **证据表**（`baseline:15-24`）——先证明索引缺失，再谈优化。
- **反吹牛章节**：“**Honest Assessment: Where 10×–1000× Is Real vs Where '100×' Would Be Bullshit**”（`baseline:104`），明确列出"LLM TTFT、WAN RTT、Metal GPU raster、OS SCStream 属物理/外部上限，**永远不许在这里宣称 100×**"（`baseline:118`）。
- 8 个优化 wave，每个都有"Before → After（同机同 harness）"与"**Rollback Knobs**"（`baseline:122-360`）；还诚实记录**被证伪的假设**："N2 **Falsified as top blocker**"（`baseline:35`）、"D3 **Falsified as major bottleneck**"（`baseline:64`）。

### 4.6 发布与其他 CI

- `release.yml`（49 行）只做一件事：tag 触发后 **dispatch 到 `yetone/alma-releases`** 构建四平台（`CLAUDE.md:132-135`）——源码仓与产物仓分离。
- `deploy-website.yml`（113 行）建 VitePress + 中文落地页 + 两个 Workers + smoke；`deploy-share-server.yml`（76 行）单测 → D1 migrations → 部署 → smoke。
- 贡献者归因：`scripts/contributors/cli.mjs` + `contributors-credits.txt`（补记漏掉的署名）。

---

## 5. 评测体系

### 5.1 `eval/`：容器化基准 harness（面向 Runta Eval）

`eval/README.md`（75 行左右）就是设计说明：

- **定位**：`"Run Alma-the-agent against containerized coding benchmarks and score each task with its own upstream verifier. Alma drives its real agent loop (Bash tool, file daemon, git) inside each task's Docker container — the harness only orchestrates and grades, so the number reflects Alma itself, not a wrapper."`（`eval/README.md:3-8`）
- **per-task 六步**（`eval/README.md:17-28`）：`docker run` 固定镜像（可指向 `--docker-host ssh://macmini` 把重活推给别的机器）→ 注入静态 `node` → **通过 `ssh → docker exec` shim（`ssh-docker-shim.sh` + `ALMA_SSH_BIN`）把容器注册成一个 headless Alma 实例的 remote host** → 建 workspace + thread，**用 `/ws/threads` 发任务指令（和 Alma 自己客户端走同一条通道）** → 轮询到回合结束或超时 → 跑上游 verifier（Terminal-Bench 的 `tests/test.sh` / DeepSWE 的 `model.patch` 对独立 verifier 镜像）。
- **结果可恢复**：每任务一个 JSON，重跑跳过已完成 + `summary.json`。
- **`--expect-provider` 身份护栏**（`eval/README.md:72-74`）："the runner refuses to start unless the port is an isolated eval instance with only this provider and no real history, **so a task can never leak into your day-to-day Alma**"。这是评测隔离很实用的一招。
- **成本洞察**（`eval/README.md` "A note on cost"）：agentic loop 每步重发增长的上下文，**prompt caching 主导成本**；Alma 会发 cache-control 标记并保持 system prefix 稳定，但"whether they take effect is a property of the serving route"。
- 文件：`build-manifest.mjs`（从 Runta/Terminal-Bench/DeepSWE 三仓合成 manifest）、`runner.mjs`、`ssh-docker-shim.sh`。

### 5.2 `eval/frontierharness/`：紧跟官方 FrontierHarness Eval 环境

`eval/frontierharness/README.md` **879 行**，是整仓最详细的一份评测文档。

**核心难题与巧解**（`frontierharness/README.md:8-24`）：

> 官方收录的 harness 都是"装进容器里跑的 CLI"。**Alma 是一个带远程工作区栈的服务端应用**，所以它反着跑：headless server 住在 Runta 运行时宿主上，与 Harbor/Pier 并列；**任务容器作为 Alma 的 remote host 被接上去**。Alma 的 ssh 传输指向 `eval/ssh-docker-shim.sh`，把 `ssh <container> <cmd>` 变成 `docker exec -i <container> sh -c <cmd>`。于是"Alma 在任务上做的每一次读文件、改文件、执行命令，都发生在容器内，**并且走的是 Alma 连真实 ssh 主机用的同一段代码**"。

**模型流量**：Alma → `fw-proxy.mjs`（127.0.0.1，**逐条记录每个响应的 `usage` 块作为独立证据**）→ Fireworks，Runta 出口代理在那儿把 `runta-secret-stub` 换成真 key，"The key never enters the runtime or the checkpoint"（`frontierharness/README.md:21-25`）。

**管线文件**（`README.md:26-40`）：`install-alma.sh`（`--install-script`，装 Node 22 + pnpm、构建 `bin/server.mjs`、跑一次写 provider 与 eval 设置、生成 manifest）、`alma-drive.mjs`（626 行 REST/WS 驱动：`ensure-server`/`configure`/`run`/`stop-server`）、`fw-proxy.mjs`、`alma_fh_common.py`（容器发现、成本、`summarize`）、`alma_harbor_agent.py`、`alma_pier_agent.py`、`run-task.sh`、`eval-deviations.patch`（**与上游管的完整 diff，两个 hunk**）、`control-pi/`（Pi 对照组）。

**极度克制的可复现声明**：`"git apply` 它到上游 `e837a70` 的 clone 上，结果与所跑的**逐字节一致**"（`README.md:38`）；`"run.json records methodology_comparable: false for any run made after the merge, because the published baselines did not record the egress policy they ran under"`（`README.md:76-78`）——**因为环境不可比，就主动把自己的成绩标成 unranked**。同一个 operator checkout、同样的 patch、同样的 `FH_EXTRA_EGRESS` 跑一个 Pi 对照组，才拿到 like-for-like 对比。

**指标定义**（`README.md:107-121`）：`success`/`reward` **直接来自官方 verifier，不二次判定**；tokens 来自 Alma 自己的 per-step trace ledger（`/api/messages/:id/trace`），并**把代理日志复制进每个 job**（`00-summary/fw-usage.jsonl`）交叉核对；`cost_usd` 用 Fireworks Kimi K3 公开价按 token 算，**价格回写进每条结果**（`ALMA_FH_PRICES`，默认 `3,0.30,15` USD/M input-cached-output）；设置档位为"工具调用自动批准 + 关掉 programmatic tool calling + 关分析"，`ALMA_FH_LEAN=1` 还关记忆、技能抽取与建议。

**"声明的偏离"清单**（`README.md:122-477`）：350+ 行、**逐条编号**说明本目录相对已发布 harness 运行的全部差异（第 1 条就是上面那段"Alma 反过来跑"）。这份清单本身就是评测诚信的标杆。

### 5.3 结果

`eval/frontierharness/README.md:651-760`：

| | Alma 2026-09-11 | Alma 2026-09-07 | 已发布最好（Codex） |
| --- | --- | --- | --- |
| Pass rate | **83.3 % (25/30)** | 73.3 % (22/30) | 66.7 % (20/30) |
| Terminal-Bench (21) | 17/21 | 17/21 | 15/21 |
| DeepSWE (9) | 8/9 | 5/9 | 5/9 |
| cost per pass | $2.40 | $2.40 | $3.47 |
| 每个通过任务的中位耗时 | 4 m 32 s | 4 m 26 s | 6 m 43 s |
| 中位 cache hit | 89.7 % | 90.3 % | 88.0 % |
| mean turns | 39.8 | 31.7 | n/a |

原文结论："**Against the twelve published configurations Alma ranks 1 of 13 on pass rate**"（`README.md:689-691`），并主动指出第三方提交（mcode PR #13、KOT PR #9，均 23/30）的对比是"**记录数字的比较，不是环境的比较**"（`README.md:691-694`）。

同样值得注意的诚实度：5 个失败逐条写原因（"Three tasks no published configuration passes were solved"）；**两次被丢弃的 run** 也记录在案——操作机重启、临时目录被清，3 次运行的证据丢失，"so those runs are **not recorded here and no number from them is used above**"（`README.md:696-731`）。

**正在起作用的闭环**：由 2026-09-07 轨迹复盘直接产出的核心 commit（`6e2a4361` 重试 Fireworks NaN、`9739d417` 先写出任务指定的输出文件再改进、`befd1129` 显式 Bash 超时不再 60 s 自动转后台、`7d9ffaaa` 小 PNG 不再重编码成 JPEG、`f911d206` 重试从持久化的部分回合续写、`a33cf9f8` Bash 输出每流截 30k 字符）——**评测轨迹直接变成了产品改动清单**（`README.md:711-720`）。

### 5.4 外部评价（"全球横评前三"）

- **找到了**。《国产Harness黑马冲进全球横评前三！竟是一位独立开发者打造》：
  - 网易镜像（本次成功抓取）：<https://m.163.com/dy/article/LBOSNNOM0556KHRQ.html>，日期 2026-11-15（页面图片路径 `2026/1115`）。
  - 搜狐原文：<https://www.sohu.com/a/1101724122_122980439>（抓取返回 403，只能从搜索摘要确认标题与同文）。
  - 内容要点（搜索摘要）：把包括 OpenCode 在内的 **21 组 Harness 配置**放在一起比较"任务完成能力 + 成本"；点名作者 **yetone**，并提到他是 **Magpie 项目作者**；评价是"Alma 并没有在文件编辑、终端操作等基础工具上做出完全不同的设计，重点放在了**如何降低模型调用成本、让 Agent 记住长期信息、以及如何让一个人更…**"〔摘要截断〕。
- **口径差异要标注**：媒体说"**全球横评前三**"；Alma 仓库自述"**1 of 13**（对 12 组已发布配置）"（`eval/frontierharness/README.md:689-691`）。两者不冲突（不同榜单/日期/harness 集合），引用时应说清出处。
- 未能找到：官方 Runta / FrontierHarness 榜单页面的一手快照（本轮未抓取成功）。

---

## 6. 架构层面：Alma 作为 harness 出众在哪

把上面的观察压缩成 5 条架构侧论点：

1. **UI 是壳，服务端是本体；两者只经由一份契约通信。** 换 UI 语言（React→MyGo）、换 UI 宿主（Electron→原生）、加新端（iOS/Android/浏览器 wasm），后端一行不改。`shared/` 的位置就是这份契约的位置。
2. **正确性被写成可执行的不变量，而不是评审意见。** Thread ledger 的"快照只能删除它能证明的东西"是一句数学，被翻译成纯函数 + 时间戳记账 + 四端测试表 + CI fence。同类问题（气泡浮入两次）也是先抽成 `SendKey` 这条身份规则，再让四端逐字对齐。
3. **迁移是常态，因此"可回退"被设计进架构。** sidecar 可附着可重启；`server-go` 占端口 + 反代 + `ALMA_GO_ROUTES` 开关 + 黑白盒契约测试做唯一准入；Electron 更新 feed 把自己升级成原生 App；native 读 Electron 的 userData 保证数据不丢。**用户永远感觉不到这些在换。**
4. **事件总线而非 RPC**：30+ 种事件走 `/ws/threads` 一条通道，副作用层在广播前跑，重连补一份快照，语义歧义用 `reason:'reset'` 这类显式字段消除——而不是让客户端猜。
5. **评测是产品的一部分，不是外部审计。** 逆向接入官方 harness（把容器当 remote host）、逐条声明偏离、把自评标成 unranked、把轨迹复盘直接变成产品 commit——评测在这里是**改进的输入**。

---

## 7. 可借鉴点（面向 AgentFusion）

AgentFusion 现状参照：Go 宿主 `native/` + MyGo UI、Node 侧 `src/`（`src/api/server.js` 2,947 行，REST **+ SSE**，端口 8720）、受控子进程协议 `src/desktop/entry.js`（回环 + 32 字节 Bearer + Job Object）、SQLite 里 `harness_messages(session_id, seq)` 扁平追加、`tests/` 90 个 `.test.mjs`。

### 建议 1：把 `shared/` 显式化成契约层

AgentFusion 已有 native 客户端和 web 工作台两条 UI 路径。建议照 Alma 立一个 `shared/`（或 `src/contracts/`），把**任何被两端复制的逻辑**（对账、身份、排序、分页游标）抽成纯函数模块 + 一份测试表，native 侧的 Go 实现**必须对着同一张测试表移植**（Alma 的做法是 `ledger.go` 头注释 + `ledger_test.go` 复刻 test table）。收益：避免"Go 写一遍、JS 写一遍、两边行为微妙不同"的长期税。

### 建议 2：给消息模型加"版本槽 + 活跃路径"，把重试/编辑做成一等公民

当前 `harness_messages` 是 `(session_id, seq)` 扁平序列，"重新生成 / 编辑重发 / 从某条消息分叉"只能靠 `meta_json` 约定，很快会变成 Alma 那 9 条规则的反面教材。最小移植：加 `parent_id`、`slot_id`、`depth`；`harness_sessions` 加 `active_path`/`saved_tails`（JSON）；**路径替换 + 新版本插入 + activePath 追加**放进**同一个 SQLite 事务**（Alma 规则 9，`CLAUDE.md:85-88`）。于是"切换版本"= O(1) 路径替换，旧版本永不丢。

### 建议 3：引入"对账账本"而不是"状态同步"，并为 SSE 事件补语义位

AgentFusion 的 SSE 已有 `id:<seq>` 游标与背压，这是好底子（比 Alma 的广播+重连快照更可靠）。缺的是**对账规则**：

- 禁止任何"整份替换消息列表"的路径，改成 `reconcileSnapshot(prev, snapshot, requestedAt)` 的等价物（至少 `requestedAt > 该消息最后一次 live write` 才能删，否则只合并）；
- 为每类事件加**显式语义**，别让客户端靠字段组合推断（`reason:'reset'` 就是这么来的：一次 `thread_generating:false` 曾把 regenerate UI 在重试开始后 50 ms 抹掉，见 `electron/server.ts:26133-26138`）；
- 客户端加一个 `VanishGuard` 式的自愈 + 遥测点，并规定"它的告警一律按新 P0 处理，不许静音"（`CLAUDE.md:71-74`）——刚起步阶段的便宜保险。

### 建议 4：sidecar/子进程策略向"可附着、可重启、可换实现"靠拢

AgentFusion 现在是"宿主拉起 `src/desktop/entry.js` + 回环 + 一次性 Bearer"。建议补三件事（Alma 都有）：① **先探活再启动**（`GET /api/health` 800 ms 超时，`sidecar.go:44-56`），已有健康服务就附着，便于"开发态 + 打包态共存"；② **端口被占但不应答时主动换端口**（`sidecar.go:118-123`），否则宿主在等一个永不应答的端口；③ **崩溃自愈 + daemon 版本判定**（`fa6_supervise.go`、`sidecar_version.go`）与**慢查询后置**（keychain 这类阻塞 IO 放 `EnvLater`，不挡启动）。

### 建议 5：把 postmortem 做成"可检索的长期资产"，并且用 CI 强制两端闭环

不需要一上来就 816 篇。最小可行版本：

- 建立 `postmortem/NNN-<slug>.md`，固定六段：**现象 / 根因 / 修复 / 检查（点名 fence 测试文件） / 教训 / 未覆盖**（照 `790-the-relay-sign-in-ran-out.md` 的骨架）。关键是 `## Checks` 必须写**测试文件名**，`## 未覆盖` 必须写**没修的部分**。
- `CLAUDE.md`/`AGENTS.md` 里加一句"改任何区域前先搜 postmortem"。
- 中期再上自动化：发布前用 LLM 比对"本次 diff vs 历史 rootCauses/lessons"，发布后从 fix commit 生成草稿（Alma 的 `postmortem-check.ts` / `postmortem-generate.ts` 各 300–500 行，可直译）。
- **同时吸取 Alma 的教训**：它的 `postmortem/README.md` 索引只到 PM-026 而目录已有 816 篇——索引会烂。要么让索引持续自动重生成，要么干脆不维护索引、只维护可 grep 的全文与一条 `scripts/postmortem-search`。

### 建议 6：把 "fence" 与评测都做成制度化闭环

**fence**：把最容易反复丢的几条行为**单独抽成 CI job 并命名**（Alma 叫 `Desktop-native fences` / `Android chat fences`），只跑一个 `-run`/`--tests` 模式，注释里写明锁定的是哪个历史 bug。AgentFusion 已有 90 个 `.test.mjs`，建议挑 3–5 条做 fence（流式期间列表不丢消息、审批闸门不可绕过、DPAPI 凭据不回显），**刻意保持窄且永远绿**，完整套件留本地/夜间。

**评测**（Alma `eval/frontierharness/` 可直译的是方法论而非代码量）：指标必须来自**外部 verifier**，评分代码不参与判定；token/成本要有**第二份独立证据**（它用 `fw-proxy.mjs` 的 usage 日志交叉核对 trace ledger）；环境不可比就**主动标 unranked** 并跑对照 harness 拿 like-for-like；评测环境要能**拦住误用**（`--expect-provider` 确保基准任务不会混进日常数据目录）；每次评测后把轨迹复盘**直接写成产品改动 TODO**——Alma 有 6+ 个核心 commit 就是这么来的。

### 一句话总结

Alma 出众的地方不在模型或工具，而在**它把"多端、流式、可重试的对话状态"当成一个需要协议的问题来解决**，并且用 `shared/` 契约、CI fence、可回退迁移、以及带诚实偏离声明的评测，把这份协议钉死。AgentFusion 现在的传输层（SSE + seq + Bearer 隔离）已经干净，最值得补的是**上面三层之上**：消息树/版本槽（建议 2）、对账账本与事件语义（建议 3）、以及 postmortem + fence 的制度化（建议 5、6）。
