# 桌面受控启动协议 v1（Go 宿主 ↔ Node 服务）

状态：**拟定，待首批实现**（对应 [MYGO_DESKTOP.md](MYGO_DESKTOP.md) §3）。本文件是 Node 与 Go 两侧并行开发的唯一契约；改动先改这里。

```text
Go 宿主 (AgentFusion.exe)                           随包 Node 服务
  │  spawn: node.exe <installDir>/src/desktop/entry.js --data-root <abs>  │
  │ ── stdin  {"type":"init","protocol":1,"token":"<64hex>"} ──────────▶ │  先 init，再起服务
  │ ◀─ stdout {"type":"ready","protocol":1,"port":…,"instanceId":…} ─── │  绑定 127.0.0.1:0 + 鉴权门
  │ ── HTTP + SSE  http://127.0.0.1:<port>  Authorization: Bearer … ───▶ │
  │ ── stdin  {"type":"shutdown"}  （或 stdin EOF） ───────────────────▶ │
  │ ◀─ stdout {"type":"stopped"}  → exit 0                              │
```

## 1. 进程与管道

Go 宿主在申请单实例锁和打开数据目录前检查启动参数。未知选项、缺少参数值、非法布尔值或多余位置参数都会终止启动。试用参数不完整时也会终止，避免意外启动正式服务。错误日志不回显解析失败的参数值。

- 启动命令：`<node.exe> <installDir>/src/desktop/entry.js --data-root <绝对路径>`，工作目录为安装目录（只读）。**桌面模式固定 `host=127.0.0.1`、`port=0`**，不接受环境变量或参数覆盖端口/主机；`--data-root` 必填且必须是绝对路径。
- `stdin`（宿主 → Node）：NDJSON，每行一个 UTF-8 JSON 帧，`\n` 结尾；单帧上限 **64 KiB**，超限按协议错误处理。
- `stdout`（Node → 宿主）：**只允许** NDJSON 控制帧，单帧上限 **1 MiB**。桌面模式不打印 banner、帮助、banner 式日志（现有 `src/main.js` 的 banner 不能出现）。人类可读日志与诊断日志全部走 `stderr`。
- 令牌：宿主用 CSPRNG 生成 32 字节随机数，hex 小写 64 字符。只出现在 `init` 帧与 HTTP `Authorization` 头。**禁止**写入 URL、argv、环境变量、日志、磁盘、遥测。
- 宿主负责排空 stdout/stderr 管道，防止子进程阻塞。

### 桌面模型执行方（M02–M06、M15a）

普通桌面默认由 Go 宿主调用 Chat Completions、Responses 和 Messages。启动时可指定 `--model-backend=node`，重启后整个进程使用旧适配器。独立 API 和未协商能力的旧宿主沿用 Node。Go 隔离试用入口保持独立。以上选择不改变会话、工具授权或数据库写入方。

- 宿主在 `init` 中声明 `modelTransport:"go-v1"`，服务在 `ready` 回显。协商不一致时拒绝启动。复用现有双向管道，沿用原帧大小上限，不开放新端口。
- Node 在模型调用开始时固定模型与凭据。把 `{model,apiKey,request}` 编成 UTF-8 JSON，去掉进程内的 `signal`，用 `model_request` 发送。每帧含递增正整数请求 `id`、从零开始的分片号 `part`、布尔 `more` 和标准 Base64 `data`。请求最多 64 MiB，同时最多 16 个。宿主完成组装和校验后才允许发出一次 POST。
- Go 返回同样结构的 `model_event`，每个完整事件重新从分片 0 开始，最大 32 MiB。事件形状遵循内核模型事件契约。Node 消费完一个非终态事件后发送 `model_pull` 和该请求 ID。取消、提前结束消费时发送 `model_cancel`，关闭服务时取消所有在途请求。终态为一次 `finish` 或 `error`，随后丢弃迟到帧。
- 请求与事件数据禁止写日志、诊断历史和磁盘。模型传输失败后不切换执行方，不自动重放。用量仍由原会话账本记录一次。模型目录、显式验证与凭据存储仍由原模块负责。

## 2. 帧定义

宿主 → Node：

| type | 载荷 | 规则 |
| --- | --- | --- |
| `init` | `{"type":"init","protocol":1,"token":"<64 hex>"}` | 必须是首行，spawn 后 10 s 内到达；仅接受一次 |
| `shutdown` | `{"type":"shutdown"}` | 幂等；`ready` 之前也接受 |

`stdin` 关闭（EOF）等价于 `shutdown`（父进程消失的兜底）。

Node → 宿主：

| type | 载荷 | 规则 |
| --- | --- | --- |
| `ready` | `{"type":"ready","protocol":1,"port":<1-65535>,"instanceId":"<uuid v4>","version":"<package version>","pid":<int>}` | 监听成功且鉴权门已挂载后发送，**不等模型就绪** |
| `stopped` | `{"type":"stopped","code":0}` | 干净关闭完成后发送，随后 exit 0 |
| `fatal` | `{"type":"fatal","code":"<机器码>","message":"<人读>"}` | 启动失败；发送后以非零退出（参数/初始化错误用 2，其余 1） |

终态帧（`stopped` / `fatal`）每个进程最多一个。`fatal.code` 取值：`bad_args`、`bad_init`、`protocol_error`、`bootstrap_failed`、`listen_failed`、`internal_error`。未知 `type` 的帧忽略（向前兼容），重复 `init` 视为 `protocol_error`。

## 3. 启动顺序（Node）

1. 解析参数：缺 `--data-root` 或非绝对路径 → stderr 说明 + `fatal{code:"bad_args"}` + exit 2。此步不触碰数据目录。
2. 读取 `init` 帧（按行读取，处理跨 chunk 拆行与 64 KiB 上限），校验 `protocol===1` 与 `^[0-9a-f]{64}$` 的 token；`init` 之前的任何帧（包括 `shutdown`）、无效 init、stdin 先关闭 → `fatal{code:"bad_init"}` + exit 2。**在收到合法 `init` 前不创建数据目录、不监听端口。**
3. 设 `FUSION_DATA_ROOT`，动态 `import("./config.js")` 并 `bootstrapEnv()`，之后才允许触碰任何数据目录。失败 → `fatal{code:"bootstrap_failed"}`。
4. 以 `startServer({ host: "127.0.0.1", port: 0, desktop: { token } })` 启动服务（`createApp` 接收 `options.desktop`）。失败 → `fatal{code:"listen_failed" | "internal_error"}`。
5. 写 `ready` 帧并 flush，继续读 `shutdown` 帧与 EOF。
6. 未捕获异常/拒绝：写 `fatal{code:"internal_error"}`（若尚未发终态帧），exit 1；日志入 stderr。
7. 桌面模式把 `console.log/info/debug` 等输出全部重定向到 stderr，stdout 只写控制帧（通过覆盖 console 写方法实现，保证第三方模块也不会污染 stdout）。

## 4. HTTP 桌面访问门（`options.desktop`）

仅当 `desktop` 选项存在时生效（CLI / 测试路径不受影响）：

1. **所有路由**都要求 `Authorization: Bearer <token>`，包含 `/api/health`、`/api/events`（SSE）、原始字节、下载。缺失或不等 → `401 {"error":"unauthorized"}`，无其它信息。比较用 `crypto.timingSafeEqual`（等长 buffer）。不接受 query/cookie 里的 token。
2. 保留现有回环校验：`Host` 必须是 `127.0.0.1|localhost|[::1]:<实际端口>`，否则 403；URL origin 与 Host 不一致 → 400。
3. 桌面模式下**任何带 `Origin` 头的请求 → 403**（Go 客户端不发送 Origin）；`Sec-Fetch-Site` 为 `cross-site|same-site` → 403。
4. **关闭静态根**：非 `/api/` 路径一律 404（鉴权通过后也一样）；`web/` 静态文件、首页重定向都不再提供。不发 `Access-Control-Allow-*` 头；`OPTIONS` 无令牌 401、有令牌 204 但不带 CORS 头。
5. `/api/*` 的路由、状态码、响应体与 CLI 模式保持一致（除上面的鉴权/静态差异）。部署/启动失败时的 `app.errors` 仍按现有 `/api/health` 结构返回。

## 5. 关闭语义（Node）

收到 `shutdown` 帧、stdin EOF、或 SIGINT/SIGTERM/SIGHUP：

1. 幂等；先停止接受新连接，结束存活的 SSE 响应，再 `await serverInfo.close()`，并像 CLI 的 `stop()` 一样释放插件与 MCP 管理器。
2. 清理在 6 s 内完成：写 `stopped` 帧、flush、exit 0。
3. 超时或清理抛错：stderr 记录，exit 1（不写 `stopped`）。
4. 宿主 8 s 未看到退出即清理自有进程树（见设计 §3.6）。

## 6. 归属与文件边界

| 归属 | 文件 | 约束 |
| --- | --- | --- |
| Node | `src/desktop/entry.js`（新增） | 只做协议壳：参数、init、startServer、帧、关闭。可抽 `src/desktop/protocol.js` 供单测；不改 `src/main.js` |
| Node | `src/api/server.js`（小改） | `createApp/startServer` 接收 `desktop`；HTTP 门在 `createHandler` 入口、路由分发前 |
| Node 测试 | `tests/desktop_protocol.test.mjs`（新增） | spawn 真实入口 + 临时数据根 + 端口 0；不依赖 Electron |
| Go 宿主/客户端 | `native/internal/host/`、`native/internal/client/`、`native/internal/protocol/` | 不依赖 MyGo UI 包；用 `node` 运行测试 fixture 或 `native/internal/host/testdata/*.js` |
| Go 视图 | `native/internal/views/` | 不 import `internal/host/client`，用纯数据 + 回调（并行期解耦） |

## 7. 验收清单（首批）

- [ ] 不带 token 访问 `/api/health`、`/api/events`、`/api/sessions`、`/` 全部 401；带正确 token 的 `/api/health` 200。
- [ ] 带 token 访问 `/` 或 `/static/...` → 404；响应无 `Access-Control-Allow-Origin`。
- [ ] 带 `Origin: https://evil.example` 的请求 403；`Host: evil.example` 403。
- [ ] `init` 前发任何东西或 stdin 直接关闭 → 无 `ready`、`fatal`/非零退出。
- [ ] 正常流程：`init` → `ready`（protocol=1、port 正确、version 与 package.json 一致）→ `shutdown` → `stopped` → exit 0；stdin EOF 同效。
- [ ] 启动 10 s 内无 `init`，Node 不创建数据目录、不监听端口。
- [ ] CLI 模式（`node src/main.js`）行为与现有测试不变。
- [ ] Go 侧：HTTP 客户端禁代理、禁重定向、固定回环地址；`Authorization` 由客户端注入；`/api/events` 读取器通过仅 ID 帧、持久帧后紧跟无 ID 临时帧、心跳、UTF-8 跨块、>8 KiB 帧、重连用例。

## 8. 凭据桥（DPAPI，Node → Host 请求/响应）

桌面模式下 Node 不再有 Electron `safeStorage`。为了让 `startServer({ providerCrypto })` 继续工作（`src/provider_credentials.js` 的 `encrypt(text)` / `decrypt(text)`），Node 把加解密请求经 stdout 发给宿主，宿主用**当前用户 DPAPI**（`CryptProtectData` / `CryptUnprotectData`）处理后经 stdin 返回。能力可选：宿主不提供 `Crypto` 时 Node 按“加密不可用 → 仅本次有效”降级，**禁止明文落盘**。

| 方向 | 帧 |
| --- | --- |
| Node → Host | `{"type":"crypto_request","id":<正整数>,"op":"encrypt"|"decrypt","data":"<base64>"}` |
| Host → Node | `{"type":"crypto_response","id":<同一 id>,"ok":true,"data":"<base64>"}` |
| Host → Node | `{"type":"crypto_response","id":<同一 id>,"ok":false,"error":"unavailable"|"invalid"|"failed"}` |

规则：

1. `id` 从 1 起进程内递增、唯一；允许同时多个在途请求，按 `id` 配对，响应顺序不限。Node 端 5 s 未收到响应按失败处理（抛错 → vault 降级为会话级，无明文落盘）。
2. `data` 为标准 base64（带 `=` 填充），解码后 ≤ 64 KiB；非法 base64 / 超限 → `ok:false, error:"invalid"`。
3. `encrypt`：`data` = base64(UTF-8 明文) → 宿主 DPAPI 加密 → 响应 `data` = base64(密文字节)。`decrypt` 反之；DPAPI 解密失败（换用户、损坏、非 DPAPI 数据）→ `ok:false, error:"failed"`。
4. Node 适配器（`providerCrypto`）：`encrypt(text)` 返回响应中的 `data` 字符串（base64 密文，原样存 KV）；`decrypt(stored)` 把已存字符串直接作为 `data` 发送，响应 `data` base64 解码为 UTF-8 文本返回。vault 只要求 `encrypt` 返回非空字符串、`decrypt` 还原原文。
5. 宿主接口 `host.Options.Crypto`：`Protect([]byte) ([]byte, error)`、`Unprotect([]byte) ([]byte, error)`；为 nil 时对所有 `crypto_request` 回 `unavailable`。`platform.Protect/Unprotect` 直接满足该签名。
6. 这两个帧只在 `init` 之后出现；`init` 之前的任何非 `init` 帧仍按 §3 处理。明文/密文只走私有无缓冲 stdio 管道，禁止进日志、错误串、遥测。
7. 兼容：无 `Crypto` 的宿主不处理该帧或回 `unavailable`，Node 端超时/失败后按“加密不可用”处理，不得静默改写或删除旧密文（`provider_credentials.js` 既有语义）。
