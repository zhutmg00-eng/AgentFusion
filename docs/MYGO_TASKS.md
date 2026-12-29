# MyGo 重写任务拆解（并行执行）

依据 [MYGO_DESKTOP.md](MYGO_DESKTOP.md) §5 的阶段划分。原则：**外壳保留（Node 内核与数据语义不动），只换桌面壳**；每条 lane 写域互不重叠，契约先行（[DESKTOP_PROTOCOL.md](DESKTOP_PROTOCOL.md)），合并前各自带证据自测。

## 0. 总览

| 里程碑 | 内容 | 状态 |
| --- | --- | --- |
| M0 · 风险验证 | 固定 MyGo 版本、字体/IME/长流/长 Markdown 压测、多屏缩放、Windows 构建、`ui/syntax` 覆盖、DPAPI 凭据兼容、PDF/Office 样本 | **主体完成**：长 Markdown（#1471）、字体子集+100 增量/秒中文流、IME 组合期 Enter、100–200% 缩放、Windows `mygo build`/体积、`ui/syntax` 99 扩展名比对、DPAPI 凭据兼容均已实测归档（`docs/research/m0-*.md`）；剩余 PDF/Office 样本在 M3 前验证 |
| **W1 · 第一批工程改动（并行）** | ① Node 受控启动 + 协议测试 ② Go 宿主/客户端/状态 ③ MyGo 只读工作台视图骨架 | ✅ 完成 |
| W2 · 宿主接线 | `cmd/agentfusion` 起窗口（MyGo）+ 挂接 host/client/views；数据根解析；单实例双锁；DPAPI 凭据端口；偏好文件 | ✅ 完成（2026-12-29，见 §2） |
| **W3 · M1 最短可用闭环 + M2 起步** | 设置页 v1（模型连接/审批/关于）、新任务面板（预设/项目/资料/request_id 复用）、会话删除/重命名/审批审计、长回复时间线分块与跨块复制、退出保护、M1 真实闭环 E2E、M0 剩余 5 项调研 | ✅ 完成（2026-12-29，见 §3） |
| M2–M5 | 工作台补全 / 文件预览与其余设置区 / 切换发布 / 移除旧链 | 见设计 §5 |

## 1. 本轮并行 lane（W1）

| Lane | 任务 | 写域（只许改这些） | 依赖 | 交付证据 |
| --- | --- | --- | --- | --- |
| **W1-A** | Node 桌面受控入口 + HTTP 鉴权门 | `src/desktop/**`（新增）、`tests/desktop_protocol.test.mjs`（新增）、`src/api/server.js`（仅 `desktop` 选项与请求门） | `DESKTOP_PROTOCOL.md` | ✅ 完成：新测试 11 例 + 边界/集成 3 例通过 |
| **W1-B** | Go 宿主与客户端（不依赖 MyGo UI） | `native/internal/protocol/**`、`native/internal/host/**`、`native/internal/client/**`、`native/internal/state/**`（均新增） | `DESKTOP_PROTOCOL.md`、`desktop/data-root.cjs` | ✅ 完成：`go test ./...` 83 例 / `go vet` 通过 |
| **W1-C** | MyGo 只读工作台视图骨架 | `native/internal/views/**`、`native/internal/components/**`（均新增） | `docs/mygo-prototype/`、`docs/MYGO_SCREENS.md`、MyGo `docs-zh/ui/` | ✅ 完成：`ui.NewTester` 9 例通过 |

共享约束：不改 `native/go.mod` / `go.sum`（已固定 `mygo v1.0.0-beta.18`、`x/sys v0.51.0`；W1-C 补了 MyGo 自身要求的间接依赖 `github.com/go-text/typesetting v0.3.5 // indirect`）；不改 `src/main.js`、`package.json`、`docs/` 既有契约；不引新第三方库；遵守 `DEV_CONVENTIONS.md` §2.3–2.4。

**W1 合并验证（已做）**：`internal/client/entry_integration_test.go` 用 Go host 起真实 `src/desktop/entry.js`、Go client 请求 `/api/health`、错误 token 判 unauthorized、`Shutdown()` 干净退出——通过（数据根用仓库 `temp/`）。

### W1-A · Node 桌面入口

- 新增 `src/desktop/entry.js`（协议壳）与可单测的 `src/desktop/protocol.js`（行长限制、分帧、token 校验）。流程严格按 `DESKTOP_PROTOCOL.md` §3：`--data-root` 校验 → `bootstrapEnv()` → 读 `init` → `startServer({host:"127.0.0.1", port:0, desktop:{token}})` → `ready` → `shutdown`/EOF → `stopped`。
- `src/api/server.js`：`createApp(options)` 保存 `options.desktop`；`createHandler` 在现有 Host/Origin 校验之后、路由分发之前加令牌门；桌面模式禁用静态根与任何 CORS 放行（包括带 Origin 直接 403）；非 `/api/` 路径 404。非桌面模式行为逐字节不变。
- 测试 `tests/desktop_protocol.test.mjs`：spawn 真实入口，临时数据根（`FUSION_TEST_ROOT` 习惯），断言 §7 全部条目（401/403/404、ready 帧字段、version 与 package.json 一致、shutdown/EOF、无 init 不监听不落盘、CLI 不受影响）。
- 验收关键：不能为了测试改 CLI 默认行为；stderr 日志不得混进 stdout。

### W1-B · Go 宿主 / 客户端 / 状态

- `internal/protocol`：控制帧类型（`init/shutdown/ready/stopped/fatal`）、NDJSON 编解码（64 KiB 入帧 / 1 MiB 出帧上限）、token 校验正则。
- `internal/host`：
  - `ResolveDataRoot(env, installDir, …)` 对齐 `desktop/data-root.cjs`（`FUSION_DATA_ROOT` → 安装目录 `agentfusion-data-root.txt`（UTF-8 / BOM UTF-16LE，≤4096 B）→ 默认 `D:\AgentFusion`；拒盘根、拒互相包含、拒异常配置静默回落），带测试向量。
  - `Launch(ctx, Options{NodePath, EntryScript, InstallDir, DataRoot})`：生成 32 字节 token（`crypto/rand`，不落日志），起 `node.exe entry.js --data-root <abs>`，stdin 发 `init`，行读 stdout，10 s 等 `ready`，返回 `Instance{Port, InstanceID, Version, PID, Token, …}`；`Shutdown()` 发 `shutdown` + 等 `stopped` + 8 s 超时；`Close()` 强制回收。
  - Windows Job Object（`KILL_ON_JOB_CLOSE`，`x/sys/windows`）：子进程入 Job，`Close`/父死兜底；控制句柄不泄漏给子工具。非 Windows 构建用 `//go:build windows` 拆文件，保持可编译占位。
  - stderr 持续排空，保留有界尾部日志（供诊断 UI）。
- `internal/client`：`Client{BaseURL, Token}`，`http.Transport` 禁代理、禁重定向、固定回环；`Do` 注入 `Authorization: Bearer`，把 401/403/409/网络错误映射为类型化错误；`Health(ctx)`、`Approvals(ctx)`、`Session(ctx,id)` 等最小只读方法；`Events(ctx, lastEventID)` 自写 SSE 读取器（多行 data、仅 ID 帧、心跳、UTF-8 跨块、>8 KiB 帧、`Last-Event-ID` 请求头、按帧显式 ID 判定持久事件，临时增量不继承上个 ID），用 `httptest.Server` 覆盖。
- `internal/state`：不可变快照 + 纯归并函数（会话列表/当前会话消息/审批计数），带请求代次与去重测试，不碰 UI、不做 I/O。
- 测试：用 `native/internal/host/testdata/` 下的极简 `.js` fixture（实现同一协议）做进程测试，不依赖 W1-A 的代码；测完必须确认无孤儿进程。

### W1-C · MyGo 只读工作台视图（`ui.NewTester` 验收）

- 布局按 `MYGO_SCREENS.md` §1–2：主窗 1320×860（最小 1040×700），左栏 232（项目筛选、新任务、最近会话、审批计数、主题/设置入口），中栏弹性（会话头、消息时间线、输入区），右栏约 300（检查器：文件 / 上下文）；中栏不足 600 时检查器改抽屉。
- 视图模型用纯 Go 数据 + 信号：`views.Model`（项目、会话列表、当前会话、消息块：正文/思考/工具/子代理/审批、文件输入与交付物、连接状态、草稿、当前轮思考强度）。**不 import** `internal/host|client|state`；数据由参数传入。
- 消息渲染用 `markdown.View`（完成态）与 `markdown.Stream`（最后一条流式正文）；工具/子代理按序折叠卡片；审批条只在模型给出审批数据时显示；输入框 `TextArea` 绑定草稿信号，运行中禁用重复提交（回调上抛，由调用方决定）。
- 主题：从 `docs/mygo-prototype/paper.go` / `paper.json` 取 Paper 明暗 token（暖灰背景、橙=等待/运行、绿=交付、红=错误），两套 `ui.Theme`；不运行时读 CSS。
- 测试（`internal/views/*_test.go`）：`ui.NewTester` 在两个宽度下断言：可访问名称/关键文本存在、点击会话切换内容、检查器标签切换、折叠展开、草稿输入、运行态禁用提交、`tt.Untracked()` 为空、无不良 `Remakes`；截图（`tt.Image`）串行。

## 2. W2 · 宿主接线（本轮并行）

| Lane | 任务 | 写域（只许改这些） | 依赖 | 交付证据 |
| --- | --- | --- | --- | --- |
| **W2-A** ✅ | App 壳 + `cmd/agentfusion`：数据根解析、MyGo 单实例/窗口、host 启动 Node、client 写方法、state→views 映射、SSE 泵、Actions、启动/错误页、退出回收 | `native/internal/app/**`（新增）、`native/cmd/agentfusion/**`（新增）、`native/internal/client/**`（只增写方法） | W1 全部 + `docs/API.md` + `docs/MYGO_SCREENS.md` §1–2 | `go build ./cmd/agentfusion`；`go test ./internal/app/... ./internal/client/...`（httptest 假服务 + fake launcher）；MyGo 视图用 `ui.NewTester` |
| **W2-B** ✅ | 平台层：DPAPI `Protect/Unprotect`、数据根排他锁 `AcquireDataRootLock`；偏好存储 `internal/prefs`（版本化 JSON、原子写） | `native/internal/platform/**`（新增）、`native/internal/prefs/**`（新增） | `DESKTOP_PROTOCOL.md` §8 签名 | `go test ./internal/platform/... ./internal/prefs/...`、`go vet` |
| **W2-C** ✅ | 凭据桥：Node `providerCrypto` 适配器 + Go host `crypto_request/response` 处理（`host.Options.Crypto`）+ 两侧测试 | `src/desktop/**`、`tests/desktop_credentials.test.mjs`（新增）、`native/internal/protocol/**`、`native/internal/host/**` | `DESKTOP_PROTOCOL.md` §8 | Node 新测试 + 既有 `desktop_protocol` 不回归；`go test ./internal/protocol/... ./internal/host/...` |
| **W2-D** ✅ | M0 spike：长 Markdown 回复内存/选择（#1471）量化 + 结论 | `native/spikes/longmarkdown/**`（新增）、`docs/research/m0-long-markdown.md`（新增） | MyGo `ui`、`ui/markdown`、`ui/list` | 可复现的 spike 测试 + 报告数字 |

共享约束：不改 `native/go.mod` / `go.sum`；不改 W1 已完成的 `views/components/state` 代码（W2-A 只读消费，缺口写进报告）；不提交 git。

**W2 结果（2026-12-29，已合并接线）**：`go test ./...` **181 通过 / 11 包**，`go vet` 干净；Node 全量 **622 通过 / 0 失败**。新增接线：`cmd/agentfusion` 注入 `platform.Protect/Unprotect` → `host.Options.Crypto`（凭据桥）、`platform.AcquireDataRootLock`（数据根排他锁，退出/重试复用与释放）、`prefs.Load/Save`（主题 + 思考强度；`views.NewModelWithEffort` 构造初值，避免在视图体里写信号）。
- 新增端到端验收：`native/internal/client/credentials_integration_test.go`（真实 entry + Go host DPAPI：保存→不落明文→重启解密→无 Crypto 降级）；`app/prefs_hooks_test.go`（主题/强度钩子）。
- 真机冒烟：`go build ./cmd/agentfusion` 产物启动后窗口标题 `AgentFusion`、Node 子进程入 Job、`.agentfusion.lock` 写入 pid；强杀宿主后 Node 子进程被回收，日志无 MyGo 警告。
- M0 结论（W2-D）：100 KB 回复在 List 一行=整篇时 ≈16.8 MB 常驻 / 8.5k 节点；按 2–4 KB 顶层块分行降到 ≈2.1 MB / 961 节点，首帧 23.5 ms → 4.2 ms；流式中的那条别切块（见 `docs/research/m0-long-markdown.md`）。

- **M0 spike 其余项**（后续）：字体子集 + 中文长流（`Untracked`/`Remakes`）、IME 组合期 Enter 语义、#4234 多屏 DPI、`mygo build` 产物体积与签名首启、PDF/Office 样本（winrt-go vs go-pdfium、excelize/xls、DOCX/PPTX 自研）。
- **M1 起**：真实回合端到端 + 断线重连；之后按设计 §5 的 M2–M5 验收表推进。

## 3. W3 · M1 最短可用闭环 + M2 起步（2026-12-29）

| 模块 | 实现内容 | 交付与验证证据 |
| --- | --- | --- |
| **A. 设置页 v1** | `internal/views/settings.go` + `internal/app/settings.go` + `internal/client/settings.go`：模型连接（服务商/网关地址/只写 API Key 分离「保存连接 / 保存或替换密钥 / 清除密钥」、`POST /api/models/refresh` + `GET /api/models`、手动模型 ID + 额度提示 + `POST /api/models/verify`）、审批（`smart/ask/yolo` 三档 `GET/PUT /api/approval/mode`）、关于（版本去重、内核、目录、`/api/health` 模块 wiring/errors、显式点击才查 `GET /api/update/status`）；其余五区明确标注「下一阶段」无假开关；模型未就绪横幅直达模型连接区 | ✅ `TestSettingsDialogWriteOnlyKeyApprovalAboutAndEscFocus`（含 Esc 返回焦点）、`TestSettingsModelNotReadyBannerOpensModelSection`、`TestControllerSettingsFlow`、`TestSettingsModelsApprovalUpdatePresetsAndSessionMutations` |
| **B. 新任务流程** | `internal/views/newtask.go` + `internal/app/controller.go`：未选中会话/点「新任务」进入新任务面板（复用 `NewTaskKey` 草稿）；1–16000 字符大输入框、任务方式预设（`GET /api/presets`）、可选项目（留空显式发 `project_id:null`）、思考强度（新增「默认」档位省略 `thinking_level` 以兼容非推理/自定义模型）、可选标题、资料条（最多 3 份 / ≤100 KiB / `txt/md/csv/json/yaml/yml/log` / UTF-8 校验，`cmd` 接 `mygo.Dialog.Open`）；32 位小写 hex `request_id` 不可变重试复用、201/200 均打开会话并清表单 | ✅ `TestNewTaskPanelPresetsAttachmentsAndDisableRules`、`TestControllerNewTaskRequestIDReuseAndAttachments` |
| **C. 会话操作补齐** | 会话头删除（原生 `AlertDialog` 说明消息/任务文件/子代理影响 → `DELETE /api/sessions/:id`）、重命名（`ui.Dialog` → `PATCH /api/sessions/:id`）、审批多条计数 + 前台接管 `OnceOnly` 限单次 + 永久允许二次确认 + 409/失败同时刷新待办与 `/api/approvals/audit` 且绝不重放授权；`stop`/`accept` 边界提示与快照校准 | ✅ `TestDeleteRenameApprovalAndExitConfirmDialogs`、`TestControllerDeleteRenameApprovalAuditAndExitGuard` |
| **D. 消息时间线分块** | `internal/views/chunks.go` + `internal/views/workbench.go`：短消息（≤4 KB）与流式最后一条一行一条，长完成回复按 `ui/markdown/parser` 顶层块切为 2–4 KB chunk 行（不切代码围栏/表格、稳定键 `<id>#c<idx>`、切片头缓存）；保留 `FollowEnd` 与上滚「回到最新」；外层 `Selectable().CopyData(...)` 按源文 rune 偏移跨块复制，回收的中间块不丢字 | ✅ `TestSplitMarkdownChunksBoundaries`、`TestTimelineStreamingUnchunkedThenChunkedOnSeal`、`TestTimelineCrossChunkCopyRecoversRecycledChunks`、`TestTimelineChunking25KBAnd100KBMetrics`：**25 KB** `Made 2485→930 / Heap +6.72→+2.22 MB`；**100 KB** `Made 9774→1101 / Heap +21.87→+2.63 MB`；`Untracked()=0` |
| **E. 退出保护** | `internal/app/exit.go` + `cmd/agentfusion/main.go`：存在运行中会话或待审批时，关窗（`w.OnClose`）或退出（`OnBeforeQuit`）先经原生确认弹层（`mygo.Dialog.Message`），确认才走优雅关闭（≤8 s、Job 回收），取消保留窗口；无运行任务直接退出 | ✅ `TestControllerDeleteRenameApprovalAuditAndExitGuard`、`TestDeleteRenameApprovalAndExitConfirmDialogs` |
| **M1 端到端集成** | `internal/app/m1_e2e_test.go`：启动真实 `src/desktop/entry.js` + 真实 Windows DPAPI 凭据桥 + 本地可控 mock OpenAI 网关，走通「保存 DPAPI 密钥（`os`）→ 刷新并选模型 → 带预设/资料新建任务 → 流式回复 → 验收 → 慢流中手动停止 → 重启服务后恢复 DPAPI 密钥与历史」 | ✅ `TestM1EndToEndRealNodeAndMockGateway` 通过（2.15 s） |
| **F. M0 剩余 5 项调研** | `native/spikes/m0verify/m0_test.go` + 5 份报告：`m0-fonts-stream.md`（子集字体 1.03 MB、100 增量/秒中文流 54.2 ms、`Untracked=0`）、`m0-ime.md`（`Tester.Compose` 组合期 Enter 屏蔽 + 真机清单）、`m0-dpi-zoom.md`（100/125/150/200% `SetZoom` + #4234 规避）、`m0-build-windows.md`（`mygo vet` 0 告警、`mygo build` 产出 18.47 MB、`signtool` 就绪）、`m0-syntax-coverage.md`（99 条规则比对：内置+4 别名覆盖 90.2%，暂不引 chroma） | ✅ `go test ./spikes/m0verify -v` 全绿 |

**W3 验收汇总（2026-12-29）**：
- Go：`cd native && go test ./... -count=1` **206 通过 / 0 失败（12 包）**；`go vet ./...` 与 `go tool mygo vet ./...` 均退出 0；`gofmt -l cmd internal` 为空；`native/go.mod`、`go.sum`、`package.json` 未改动。
- Node：`npm test` **622 通过 / 0 失败**；`node --test tests/desktop_protocol.test.mjs tests/desktop_credentials.test.mjs` **20 通过 / 0 失败**。
- 真机冒烟：`go build -o temp/agentfusion-w3.exe ./cmd/agentfusion` + `--data-root temp\w3-smoke` 启动，窗口标题 `AgentFusion`、`.agentfusion.lock` 落盘、Node 子进程正常拉起、stdout/stderr 无 MyGo 警告；强杀主进程后 **0 个 Node 孤儿进程**，temp 产物已清理。

## 4. 合并顺序与冲突规则

1. W1-A、W1-B、W1-C 无共享写域，可同时合并；`server.js` 改动先过现有 `tests/local_http_boundary.test.mjs` 与 `tests/api_integration_upgrades.test.mjs`。
2. W2 才允许 `cmd/agentfusion` 同时 import host/client/state/views；W1 任一 lane 不得提前越界。
3. 任何 lane 发现契约需要改：先改 `DESKTOP_PROTOCOL.md` 并在此记录，再改代码。
