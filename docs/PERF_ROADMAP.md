# AgentFusion 性能工程记录与路线（2026-12 第二轮底层优化）

本文档沉淀第二轮系统性底层优化的成果、可复跑基准与剩余技术债务，供后续开发及时发现性能退化。
基线提交：`8ccb6ae`（第一轮 Go 客户端流式优化之上）。

## 一、可复跑基准与测试（防退化护栏）

| 基准/测试 | 位置 | 覆盖 | 运行 |
|---|---|---|---|
| Go 流式增量性能 | `native/internal/app/stream_perf_test.go` | 控制器单增量处理（1000 条历史） | `cd native && go test ./internal/app/ -bench .` |
| thinking 增量回归 | `native/internal/app/stream_thinking_test.go` | 纯思考帧不触发全量投影、不丢不重 | `go test ./internal/app/` |
| detailSignature 指纹 | `native/internal/app/mapping_test.go` + bench | 结构变化→签名变；纯正文增长→不变 | `go test ./internal/app/ -bench Signature` |
| EndedTurns 有界 | `native/internal/state/ended_turns_test.go` | 单会话 64 上限、复活语义、快照不可变 | `go test ./internal/state/` |
| 内核 SQL 基准 | `tests/kernel_store_bench.test.mjs` | getBranch/appendEntry/snapshot 语句数与耗时（300/3000 条） | `npm test` |
| 会话列表扩展性 | `tests/scale_list_cache.test.mjs` | 200 会话×50 条：摘要缓存命中 0 SQL | `npm test` |
| SSE 背压与过滤 | `tests/sse_backpressure_thread.test.mjs` | 慢客户端断连、?thread= 过滤、回放兼容 | `npm test` |
| clamp spool 节流 | `tests/clamp_spool_throttle.test.mjs` | spill 落盘完整性、prune 节流 | `npm test` |
| events 生命周期 | `tests/events_retention.test.mjs` | 保留窗并集语义、分批、幂等 | `npm test` |
| kernel 级联删除 | `tests/kernel_cascade_delete.test.mjs` | 双库清理、孤儿清扫幂等 | `npm test` |
| 消息分页端点 | `tests/api_messages_page.test.mjs` | GET /api/sessions/:id/messages 游标翻页 | `npm test` |

关键确定性断言（数值退化即失败）：getBranch 全链语句数 `1+ceil(N/500)`（旧 N）；contextOnly 5 语句；appendEntry 2 语句/条；工具批 11 语句；3000 条会话每步快照 8 语句。

## 二、本轮完成的优化与量化数据

### Node.js 服务内核

1. **getBranch 批量化**（`src/kernel/session/store.js`）
   全链：O(N) 链式 getEntry → 1 次轻列扫描 + 500/批 payload IN 查询。3000 条：3000 语句 → 7 语句。
   contextOnly：压缩锚点走 `(session_id,kind,seq)` 覆盖索引 + 有界窗口，成本与历史长度无关（300/3000 条会话均为 5 语句、~0.2ms）。
   fork 语义保持：候选按 seq 降序但必须被 parent 链确认（兄弟分支上 seq 更大的压缩不会错误截断本分支，有回归测试）。
2. **appendEntry 5→2 语句** + 工具结果批单事务（`appendEntries`）+ session write-through 缓存（崩溃重启自动退回 DB 路径）。
3. **TurnRunner snapshot 记忆化**（`src/kernel/turn/runner.js`）：leafEntryId → messagesForModel，每步 2-3 次全链走查 → 命中即 0 SQL；工具批先落库再逐条发事件，通道顺序不变。
4. **token 估算增量缓存**（`src/kernel/context/budget.js` + `compactor.js`）：同分支逐步只估新增消息；tools 数组按对象身份 memo 序列化（跨回合命中）；压缩后自动退回一次全扫再恢复增量。估算数值与全量扫描逐字节一致（对账测试）。
5. **工具注册表 per-session 缓存**（`src/harness/kernel_backend.js`）：_runPrompt 每条 prompt 重建 → key 命中复用 + 每条 prompt 刷新 gateway/cwd/thinkingLevel 运行时。失效点：settings PATCH/setProject 走 runner.dispose、setActiveTools 显式失效、MCP/插件管理路由写操作后 `invalidateHarnessRegistries`（server.js）。
6. **bash/powershell 解析 memoize**（`src/kernel/tools/builtins/shell.js`）：每次执行 ~300 次 statSync → 进程内 0 次。
7. **SSE 背压 + thread 过滤**（`src/api/server.js`）：`writableLength > 4MB` 断连销毁（Go 客户端自动重连 + Last-Event-ID 有界回放）；`?thread=` 服务端过滤，不传=旧行为，线格式零变化。
8. **会话列表摘要缓存**（`src/harness/manager.js`）：事件驱动失效（session.<id>.* / thread_id 标记 dirty），热刷新 0 SQL 0ms（200 会话实测 200 SQL → 0），字段形状排序逐字节一致。
9. **watchdog touch 节流**（~1s 窗口）、summary 倒序扫描免拷贝、usageTotals length-memo（`src/harness/session.js`）。
10. **agents 目录 5s TTL 缓存**（`src/harness/agents.js`，`resetAgentsCache()` 供测试/写入方失效）。
11. **clamp spool prune 节流**（60s/20 次，`src/engine/clamp.js`；写盘保留同步——output_clamp 同步消费 out.text）。
12. **events 表生命周期**（`src/store.js` + `src/events.js`）：保留窗 = 最新 50000 行 ∪ 30 天（FUSION_EVENT_RETENTION_* 可调），分批 ≤5000 行，kv 水位，启动 30s + 每小时清扫（unref）。
13. **kernel 级联删除 + 孤儿清扫**（`src/harness/manager.js`）：删会话级联清 kernel.db 条目树与线程事件；`purgeOrphanKernelData()` 幂等，restore 后 30s 自动跑一次。
14. **REST 路径 fs 异步化**（statFile/preview/realpath/静态服务全改 fs/promises，行为与状态码不变）。
15. **消息分页端点（新增）**：`GET /api/sessions/:id/messages?before=<seq>&limit=<n>`（默认 200 上限 500），返回 `{messages[], has_more, next_before}`，直接读 store 全量历史（不受内存 2000 条上限）。

### Go 原生客户端（native/internal，views/components 未动）

1. **thinking 流式增量通道**：纯思考帧不再进 `c.mu` 大锁全量投影；pending 增量槽从单槽扩展为按块 ID 多槽（正文+思考同时挂起），N 帧合并为一次单块替换（`stream_thinking_test.go`：50 帧 → 1 回调、0 全量投影、逐字完整有序）。
2. **detailSignature 结构指纹**：不再把全部历史正文拼进签名。500 块×4KB：1.89ms/11.5MB/1035 allocs → **0.14ms/76KB**（13.8×/151×），每帧 UI 路径从 O(历史文本) 降为 O(块数)。
3. **probeLoop 条件 publish**：仅状态迁移时 publish，空闲期 20s 脉冲消除。
4. **Raw 死拷贝清除**：client 层 16 处赋值 + 14 个死字段 + state summary.Raw + mapping 引用，全项目确认零消费者后删除。
5. **c.sessions 瘦身**：完整 Session（含全部 Messages）→ 9 字段瘦身结构；消息正文只在当前会话 Snapshot 驻留，切回会话由 loadSession 重拉。
6. **刷新并行化**：reloadAll 四请求 / loadSession 两请求 / 设置面板三请求全部并行（手写 WaitGroup，零新依赖）；Health 复用 probeLoop 缓存。
7. **刷新去重**：loadSession 刚安装的会话在防抖刷新中按（代次+mark+updated_at）判定跳过重拉；任何用户动作/断流恢复撤销凭证，新鲜度不降级（`TestRefreshSkipsSessionJustInstalled`）。
8. **生命周期修复**：优雅关闭补 `Close()`（修句柄泄漏）；killProcessTree 兜底改 `taskkill /T /F`（真杀树）；job 挂载失败记日志；pump 读错误分支排水（防子进程管道写满挂死）；EndedTurns 单会话 64 上限（clone 成本从无界降为 O(64×会话数)）。

## 三、验证

- Go：`go vet ./...` 干净；`go test ./...` **223 pass / 12 包**（基线 217）。
- Node：`npm test` **655 pass**（基线 622）；含真实 HTTP 端到端（workspace_flow 等）。
- 所有测试使用 `tests/_helpers/env.mjs` 临时数据根（按 pid+时间戳唯一），未触碰真实会话数据。
- 本轮改动均未提交（供 review；前端并行对话在 views/components 工作区，无文件冲突）。

## 四、剩余性能瓶颈与技术债务（按优先级）

1. **P0 restore 全量内存常驻**：启动时全量加载所有会话（每会话最近 2000 条消息）进内存，千会话场景内存与启动时间线性恶化。需要「列表只载元数据 + 打开时水合」的惰性 restore；配合分页端点（已就绪）才能做 messages 软上限。
2. **P0 thinking 的 O(delta) 渲染需要 views 配合**：当前 thinking 增量走 SetDetail 单块替换（views 内部 rows 重算仍 O(历史)/批）。views 需要多 Live 槽或 `AppendBody(blockID, delta)` 接口（见第四节）。
3. **P1 updated 事件 payload 瘦身**：`session.<id>.updated` 仍带完整 summary（usage 等）持久化进 events 表；改为增量字段可大幅减小 events 体积与序列化成本，但涉及 Go 客户端消费语义，需两端同步改。
4. **P1 跨 prompt 的消息估算 memo**：目前每条 prompt 首测一次全量扫描（Compactor 每 prompt 新建）。把 memo 挂到 session 生命周期需要改 `kernel/turn/runner.js` 的 createTurnCompactor 调用点。
5. **P1 fusion.db 侧消息孤儿**：删除会话时 in-flight 回合仍可能追加迟到 harness_messages 行（既有竞态）；建议加一次性清扫（类似 purgeOrphanKernelData）。
6. **P2 node:sqlite 全同步驱动**：所有写仍在事件循环上（WAL+NORMAL 缓解）。短期可把 appendEvent 改内存队列微任务批量 flush（崩溃窗口丢尾部事件，需契约确认）；中期评估 worker 化。
7. **P2 TaskStore/MissionStore 每 backend 一条连接**：活跃会话多时 sqlite 连接数线性涨，可仿 SessionStore 单例化（低风险）。
8. **P2 usage 表无生命周期**、dm N+1、subruns events_json 全量重写（≤200 条/run，可控）。
9. **P2 SSE 双超时源**：SSE idleTimeout 45s 与 probeLoop OfflineAfter 45s 同值不协调，SSE 内部重连不重置 failingSince，可能出现「流活着但显示 Degraded」一个探测周期。

## 五、需要前端并行对话配合的事项

1. **thinking 增量接口**：views.Model 提供多 Live 槽（按块或按 Kind），或 KindThinking 块也从 Live 渲染，或新增 `AppendBody(blockID, delta)`。现状：controller 已把 thinking 增量合并到单块替换，锁内 O(1)，但每批仍有一次 O(历史) 的 rows 重算在 views 内部。
2. **消息分页**：`GET /api/sessions/:id/messages?before=<seq>&limit=<n>` 已就绪（返回 `has_more`/`next_before` 游标）。前端历史上翻时可采用，为 messages 软上限铺路。
3. **SSE thread 过滤**：`/api/events?thread=<sessionId>` 已就绪（可选）。多会话并行时客户端传自己的 thread 可减少无关事件的反序列化。不传完全兼容。
4. **registry 缓存**：MCP/插件 reload 后工具表面变更最迟下一条 prompt 生效（已接失效钩子）；如需「立即生效」语义再讨论。

## 六、下一轮建议优先级

1. 惰性 restore + messages 软上限（P0，收益最大，需前端分页配合）
2. updated 事件增量字段（P1，两端同步改）
3. 事件持久化批量 flush（P1，需确认崩溃窗口契约）
4. TaskStore/MissionStore 单例化 + SSE 双超时源统一（P2，小而稳）
5. 长时运行 soak：多会话并发 + 断连重连 + 服务进程异常退出，用 perf_monitor 的 eventLoopDelay 直方图与 Go 侧 pprof 挂图（手段已具备，本轮未跑长时程）
