# 下一阶段任务 · W3「M1 最短可用闭环」+ M2 起步

把 AgentFusion 的 Go + MyGo 原生桌面从「能看」推进到「能用」：在原生界面里完整走通 **配置模型 → 新任务 → 流式 → 停止/验收 → 重启回看**，并把 W2 遗留的体验缺口（设置页、新任务、长回复时间线、退出确认）补实。跨度可以大，但每一块都要有真实 API 支撑和可复现的测试证据，不做假界面。

## 0. 先读（不要跳）

- 规范：`docs/DEV_CONVENTIONS.md`（§2.1 基线 / §2.3 编码规则 / §2.6 资源登记）
- 设计：`docs/MYGO_DESKTOP.md`（§2–§4）、`docs/MYGO_SCREENS.md`（§1–§3 全部验收项）、`docs/MYGO_TASKS.md`（W1/W2 现状与已知缺口）
- 协议：`docs/DESKTOP_PROTOCOL.md`（§1–§8，含凭据桥）
- 调研：`docs/research/m0-long-markdown.md`（**时间线分块的唯一依据**）、`mygo-core.md` §7、`mygo-libs.md` §9
- API：`docs/API.md` + `src/api/server.js` 实际实现（字段/状态码以代码为准）
- 现有代码：`native/` 全部（尤其 `internal/{app,views,components,client,host,state}`、`cmd/agentfusion`）；Node 侧 `src/desktop/` 与 `tests/desktop_*.test.mjs`
- MyGo v1.0.0-beta.18 的文档与源码（`docs-zh/`、`ui/`）在 `D:\Dev\Cache\go\pkg\mod\github.com\egoist\mygo@v1.0.0-beta.18`

## 1. 现状与基线（2026-12-29）

- Go：`cd native && go test ./...` **181 通过 / 11 包**；`go vet ./...` 干净；`go build ./cmd/agentfusion` OK。
- Node：`npm test` **622 通过 / 0 失败**；`desktop_protocol` + `desktop_credentials` 22 项通过。
- 已有：启动页/错误页/工作台三栏（`views.Workbench`）、SSE 泵 + `state` 归并、提交/停止/验收/审批/刷新已接真实 API、DPAPI 凭据桥（`providerCrypto`）、数据根排他锁、`prefs`（主题/思考强度）、启动/退出优雅回收；`AGENTFUSION_INSTALL_DIR=D:\AgentFusion go run ./cmd/agentfusion` 可运行。
- **占位（本轮要补）**：设置页（现在只弹提示）、文件预览（只提示）、新任务输入（没有预设/项目/资料/标题）、消息时间线长回复未分块、退出时运行中任务的确认。
- 硬规则：不改 `native/go.mod` / `go.sum`；不引新第三方库（要引先按 `DEV_CONVENTIONS` §2.7 登记）；不把产品界面搬进 WebView；不改 Node 业务语义（确需扩展 API 时：先补 `tests/*.test.mjs` 再改 `src/api/server.js`，现有 622 测试必须全过）；不提交 git。

## 2. 本轮要做的六件事

### A. 设置页 v1（必做：模型连接 / 审批 / 关于）

把 `app.actionOpenSettings` 的占位替换成真实设置界面（原生视图，按 `MYGO_SCREENS.md` §2「设置的八个区」）。

- **模型连接**：`GET /api/settings` 读配置，`PUT /api/settings` 保存。
  - API Key **只写不读**：输入框永远空白，只显示 `api_key_configured` 与 `credential_persistence`（`os` = 已用 DPAPI 安全保存；`session` = 仅本次有效；`none` = 未配置）；保存 / 替换 / 清除（传空 `api_key`）三种操作分开且文案明确；成功/失败（400/500 的错误信息）就地呈现，失败不清输入；绝不把 key 回显、写日志、进错误串或 URL。
  - 服务商与网关地址可编辑（`provider`、`gateway_url`，校验以服务端为准）；「刷新模型」调 `POST /api/models/refresh` 并列出 `GET /api/models`；手动模型 ID 与「验证」`POST /api/models/verify`（先提示可能消耗额度）；保存后状态（`model` / `api_key_configured` / `credential_persistence`）来自服务端返回，不靠前端猜。
  - 模型未就绪时工作台 banner 的入口要能直接打开本区。
- **审批**：`GET/PUT /api/approval/mode`，`smart / ask / yolo` 三档，每档有通俗说明与生效确认；以服务端返回为准。
- **关于**：版本、内核、数据根、工作区、模块状态（`/api/health` 的 wiring/errors）、更新状态（`GET /api/update/status`，仅显式点击检查，不自动弹）；不要出现重复版本号。
- 其余五区（子代理 / 技能 / 记忆 / 扩展 / 桌面自动化）本轮保留入口并明确写「下一阶段」，不得做假开关。
- 测试：设置数据的加载/保存/错误在 controller 层用 httptest 假服务测；视图用 `ui.NewTester` 断言可访问名称、只写 key 输入为空、保存后的状态文案、审批三档切换、Esc 返回焦点。

### B. 新任务流程（必做）

在 `views` 补「新任务」的真实入口（选中为空 / 点「新任务」时进入新任务面板，`NewTaskKey` 草稿机制继续有效）：

- 大输入框（prompt 1–16000 字符，前端同限）、任务方式预设（`GET /api/presets`：`collaborate/document/review/research/operate`，显示名称 + 说明 + 默认项）、项目（`GET /api/projects`，可留空）、思考强度（沿用 `m.Effort`）、可选标题。
- 资料条：最多 **3 份**、每份 ≤ **100 KiB**、扩展名限 `txt/md/csv/json/yaml/yml/log`（与 `POST /api/sessions` 校验一致）；用 `mygo.Dialog.Open` 选文件、Go 读入并做同样校验；可移除；超限/格式错误就地报错，不静默丢。
- 提交：带 `request_id`（32 位小写 hex；同一次不可变请求重试复用同一 ID；201/200 都打开返回的会话并清空新任务草稿）；失败保留输入并报错；提交中/运行中防重复。
- 测试：controller 用假服务断言请求体（`prompt/preset/project_id/thinking_level/title/inputs/request_id` 格式与复用）；视图用 `ui.NewTester` 断言预设切换、资料条上限、提交禁用规则（空内容/超限/提交中）、可访问名称。

### C. 会话操作补齐（必做）

- **删除会话**：会话头/列表提供删除入口 → 原生确认弹层（说明会删消息、任务文件记录、子代理记录）→ `DELETE /api/sessions/:id` → 成功后再更新列表/切到空态；失败保留并提示。
- **重命名**（可选加分）：`PATCH /api/sessions/:id {title}`。
- **审批**：多条待办显示计数、逐项处理；409/网络失败刷新待办与审计、**不重放授权**（复核现有逻辑并补测试）。
- 复核 `stop`（无 active 回合先刷新、不空发）与 `accept`（以返回快照为准）的边界文案。

### D. 消息时间线分块（必做，按 M0 结论）

按 `docs/research/m0-long-markdown.md` 改 `views` 的消息渲染：

- 短消息仍「一行一条」；**长回复（约 > 4 KB）按顶层块边界切成 2–4 KB 的 chunk 行**（用 MyGo 的 markdown parser 顶层块切，绝不切在代码围栏/表格中间）；**流式中的最后一条不分块**，收尾（message / turn_completed 落定）后再按块替换。
- 块行用稳定 key（消息 ID + 块序号）做 `ui.For` 复用；保留「上滚不抢回、回到底部」和最后一条流式跟随；`tt.Untracked()` 为空、无异常 `Remakes`。
- 跨块选择/复制：按 M0 报告的提示处理（整段复制从源文按 rune 偏移取，不依赖只剩部分行时的选择）；有跨块选择的测试。
- 证据：用 25 KB / 100 KB 样本在 `ui.NewTester` 下记录节点数与常驻堆（对照报告数字），新增 `internal/views` 分块测试。

### E. 退出保护（必做）

- 有会话处于运行中（或等待审批）时关闭窗口/退出：原生确认弹层「还有任务在运行，退出会停止并保留草稿/已有内容」→ 确认才走现有优雅关闭（≤8 s、Job 回收）；取消则不动。
- 没有运行任务时保持现在的直接退出。测试：退出判定逻辑可无窗口测试，窗口确认走可注入回调（cmd 用 `mygo.Dialog`）。

### F. M0 剩余风险验证（并行小任务，不作为产品代码）

各写一份 `docs/research/m0-*.md`（可复现命令 + 数字 + 结论/待办）：

1. 字体子集：`Fusion Sans SC` 常规/半粗 + `IBM Plex Sans` 经 `ui.RegisterFont` 注册；中文长流 100 增量/秒下的 `Untracked / Remakes / Stats`；对照泛型 family 的坑。
2. IME：`Tester.Compose` 组合期 Enter 不发送；真机待办列清单。
3. 多屏/缩放：#4234 混合 DPI 注意点；100/125/150/200% 下 `Tester.SetZoom` 的布局与可读性检查。
4. 构建：`go tool mygo vet` 与 `go tool mygo build`（或 `mygo.json` 草案）在 Windows 上的可运行性 / 体积 / 签名首启风险（`mygo-core.md` §7）。
5. `ui/syntax` 对现有 99 条扩展名规则（`web/js/ui.js`）的覆盖缺口表，决定是否需要 chroma。
   （时间紧先做 1、4，其余列出待办。）

## 3. 建议并行划法（若用子 agent，写域互不重叠）

- **L1 设置页**：`native/internal/views/settings*.go`（新增）、`native/internal/app/*`（设置状态/动作 + API 方法）、`native/internal/client/settings*.go`（新增）+ 测试。先读 `src/api/server.js` 的 settings / models / approval / update 路由。
- **L2 新任务**：`native/internal/views/newtask*.go`（新增）、`native/internal/app/*`（新任务状态 + CreateSession 表单）、`native/internal/client`（如需）+ 测试。
- **L3 时间线分块**：`native/internal/views/model.go`、`workbench.go`（消息渲染相关）+ 新测试（**不碰 app/cmd**）。
- **L4 M0 调研**：只写 `native/spikes/**` 或测试辅助 + `docs/research/m0-*.md`（不改生产代码）。
- 应用层（`native/internal/app/*`、`cmd/agentfusion/*`）由 L1/L2 的接线人串起来；`views` 共享结构先对齐再写。合并后必须由一人跑全量回归。

## 4. 硬约束（踩了就算没完成）

- 遵守 `DEV_CONVENTIONS` §2.3：视图体只跑一次、**不在视图体/memo/effect 里写信号**（初值用构造函数，如 `views.NewModelWithEffort`；交互写只在事件处理器或 `Post`）、后台协程只经 `ui.Context.Post` 回主线程、字体用具体 family、markdown 不开 HTML/不自动加载远程图片、所有交互控件有 Label/Role、遵守 ReduceMotion。
- **不假装成功**：任何「已保存 / 已停止 / 已验收 / 已删除 / 已授权」都等服务端确认；409/网络不确定时刷新快照、保留草稿/输入；密钥从不回显、入日志、入错误串、入 URL。
- 不写死路径：数据根与安装目录仍走 `host.ResolveDataRoot` / flags / env；不触碰 C 盘回退；不改 `native/go.mod`、不改 `package.json`。
- 每个新行为配测试；测试用临时数据根、端口 0、fake 服务 + `ui.NewTester`，不用 sleep 断言 UI（虚拟时钟），截图类串行。
- 改动不提交 git；文档同步：`docs/MYGO_TASKS.md` 增加 W3 表与结果，必要时同步 `docs/DESKTOP_PROTOCOL.md`、`docs/API.md`。

## 5. 验收清单（全部有证据才算完成）

- [ ] `cd native && go test ./... && go vet ./...` 全绿（新增测试计入，数量只增不减）；`gofmt -l cmd internal` 为空。
- [ ] `npm test` 622+ 全绿；`node --test tests/desktop_protocol.test.mjs tests/desktop_credentials.test.mjs` 全绿。
- [ ] Go 集成测试（本地假网关或 httptest 假服务）：**设置模型（key 写入 → `os` 持久化）→ 新建任务（带预设/项目/资料）→ 流式回复 → 停止 → 验收 → 重启后回看历史** 走通；错误 / 409 / 断线路径有断言。
- [ ] `ui.NewTester` 证据：设置页只写 key、新任务表单、长消息分块（25 KB / 100 KB 节点数与堆对比）、退出确认、删除确认、可访问名称与焦点返回。
- [ ] `docs/research/m0-*.md` 至少完成 1、4 两项；`docs/MYGO_TASKS.md` 更新。
- [ ] 真机冒烟一次：`go build -o temp/agentfusion-w3.exe ./cmd/agentfusion` + `--data-root temp\w3-smoke` 启动，窗口标题正确、无 MyGo 警告、强杀后无 Node 孤儿，清理 temp 产物。
