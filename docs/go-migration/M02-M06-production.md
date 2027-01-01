# M02–M06 桌面模型推理请求默认由 Go 执行

2027-01-02，基线为本地 main 的 `9f219ae`。工作区已有文档整理、迁移清单和规范。本批保留原有修改，按用户要求推进正式接管。进度见[清单](README.md)，历史见[更新包审查](review-20270102.md)。

## 接管范围和唯一写入方

本批以一次模型请求为边界，覆盖三种协议的请求体、HTTP 发送、供应商 SSE、响应和单请求用量。桌面生产路径与 `--native-pilot` 的合成项目、试用数据库保持隔离。

1. [正式入口](../../native/cmd/agentfusion/backend.go)默认打开 Go 模型执行。宿主与 [Node 入口](../../src/desktop/entry.js)在原有控制管道协商 `go-v1`。协商失败终止启动。没有新增端口或常驻进程。
2. [模型运行时](../../src/engine/runtime.js)仍在 Node 解析模型目录、配置、能力和凭据。每次发布目录都把同一启动选择注入[传输适配器](../../src/kernel/model/engine_transport.js)。经该网关的主会话、子代理、辅助请求共享这条路径。模型列表刷新和设置中的独立连接验证仍走 Node。
3. [Node 管道](../../src/desktop/model_bridge.js)将本次的模型、凭据和请求传给 [Go 宿主](../../native/internal/host/model_bridge.go)。[Go 网关](../../native/internal/kernel/gateway/gateway.go)调用 Chat Completions、Responses 或 Messages，解析事件和本次用量。模型请求和事件逐片传输，完整事件消费后再取下一个。关闭、取消和提前结束消费会终止上游请求。
4. Node 保留回合控制、工具和审批、会话 HTTP/SSE、跨请求用量汇总与数据库写入。没有数据库升级或第二个账本写入方。M01 和 M07 尚未整体接管，M15a 仅覆盖模型控制帧。独立 API 路径保持原样。

[桌面协议](../DESKTOP_PROTOCOL.md)记录协商、上限和取消规则。[健康接口](../API.md)通过 `gateway.model_transport` 报告实际执行方，在设置 → 关于 → 模型请求可查。

## 验收与可复现证据

使用非 C 盘独立临时目录、合成输入和回环模拟网关。没有访问用户会话、真实 API Key 或付费服务。

- **离线对照**。先复跑 Node 模型专项 103 项和对应 Go 包。两端读取 [SSE](../../native/internal/kernel/sse/testdata/)、[Chat 请求](../../native/internal/kernel/chat/testdata/)、[Chat 响应](../../native/internal/kernel/chatresp/testdata/)、[Responses](../../native/internal/kernel/responses/testdata/)、[Messages](../../native/internal/kernel/messages/testdata/) 和[用量](../../native/internal/kernel/usage/testdata/)的共享样本。
- **隔离试用**。[管道测试](../../native/internal/host/model_bridge_test.go)通过真实子进程并发发送三种协议的合成大请求，验证每种各一次 POST、鉴权、跨帧中文往返、旧服务拒绝、重复帧和错误脱敏。[Node 回归](../../tests/migration_desktop_model.test.mjs)验证按需读取、交错请求的取消、断管、乱序和关闭。
- **正式入口**。[桌面控制器回归](../../native/internal/app/m1_e2e_test.go)通过真实 Node、DPAPI、模拟 Chat 网关和隔离会话库，核对发送方、回复、停止到达上游、重启读回会话和密钥、两方向切换后再发请求。Go 收到 503 后仅一次 POST。[便携包测试](../../native/cmd/agentfusion/packaged_test.go)检查随包服务的鉴权和退出，再用正式启动参数、默认路由和已保存的模拟连接发送只读消息，验证实际 Go POST 及内容。
- **完整回归**。`npm run test:migration` 通过 555 项 Node 对照及 Go 测试和 vet，已纳入宿主和协议包。`npm test` 通过 1479 项功能测试与 6 项独立 SQLite 基准。`go -C native test -count=1 ./...`、`go -C native vet ./...`、`go -C native tool mygo vet ./...`、`npm run build`、`npm run smoke` 和 `git diff --check` 均通过。

## 差异、回退和退出

- 当前桌面 Go 管道最多并发 16 个请求，每个请求上限 64 MiB，单个事件上限 32 MiB。管道只在内存中传递敏感数据，生产帧写入器不留发送历史。模型连接沿用桌面直连策略。
- 供应商适配器保留原始错误分类。管道返回给回合层时将错误标为不可自动重试，包括 429 与 5xx。先核对供应商状态再决定是否重新提交。运行中不切换执行方。
- 完全退出后运行 `.\AgentFusion.exe --model-backend=node` 回退，使用同一数据根。下次普通启动恢复 Go。回退开关由桌面入口维护。未验证真实供应商账单、所有厂商自定义扩展、安装版升级或移除 Node 后的运行。旧适配器仍供独立 API 和显式回退使用，待这两处依赖退出并完成升级与回滚验收后再移除。

## 下一项 M07a

桌面模型接管代码提交为 `a8b50e2`。提交前后复核了五组目录样本、三项桌面模型管道测试及 Go 目录、网关、宿主和桌面控制器相关用例。详细操作见[待办清单](README.md#m07a)。现有样本不覆盖全部配置和模型能力，M07 尚未完成。

从 [运行时](../../src/engine/runtime.js) 的目录发现、`publish` 和手动验证分支开始，复核 [Go 目录](../../native/internal/kernel/catalog/)的模型能力、供应商兼容配置、同名模型切换和在途请求隔离。先核对主、辅与子代理的配置快照。若出现凭据跨源、已发请求重放、用量重复或工具权限变化，停止扩大接管范围。保留本批生产路由和唯一写入方。
