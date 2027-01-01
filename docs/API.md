# 本机 HTTP 与事件接口

默认基址为 `http://127.0.0.1:8720`。端口以启动输出为准，浏览器 UI 从同一地址加载。原生客户端可直接对回环地址发送请求。JSON 写请求使用 `Content-Type: application/json`。0.4.0 起所有任务都是**单一 harness 会话**（`/api/sessions*`）；旧的群聊路由（`/api/rooms*`、`/api/dms*`、`/api/workbench/tasks*`、`/api/bots*`、`/api/avatars*`、`/api/task`）已移除并返回 404。

| 方法和路径 | 用途 |
| --- | --- |
| `GET /api/update/status`（可加 `?refresh=1`） | 读取 GitHub 公开正式发布的版本状态，返回官方发布页；不下载安装包 |
| `GET` / `PUT /api/update/preferences` | 查询或保存本机自动提醒和已关闭提醒的版本 |
| `GET /api/health` | 服务版本、网关、内核、模块就绪状态，以及 `sessions`、`agents`、`presets` 计数 |
| `GET /api/presets` | 任务方式列表（`collaborate` / `document` / `review` / `research` / `operate`）与 `default_preset` |
| `GET /api/agents` | 可用的子代理档案（`name`、`description`、`tools`、`read_only`、`model`、`thinking_level`、`source`） |
| `GET /api/sessions`（可加 `?project_id=`） | 会话摘要列表（按最近活动排序）与 `active_project_id` |
| `POST /api/sessions` | 创建并执行任务：`prompt`（1–16000 字符；`allow_empty:true` 或带 `inputs` 纯附件可省略 `prompt`）、`preset`（新客户端省略则走自然对话 promptless）、`title`、可选 `project_id`、`thinking_level`、`read_only`（省略保持默认 / `"turn"` 本轮只读 / `"session"` 会话只读 / `false` 或 `"off"` 关闭可关闭只读；未知值 400）、`task_file_write`（可选布尔值，`false` 表示同时禁止代理写任务文件）、`request_id`（32 位小写十六进制）、`session_id`、`inputs`（最多 3 份 `{name, content}`，100 KB 内的 txt/md/csv/json/yaml/yml/log）。同一 `request_id` 重试返回已有会话（200）；成功为 201 并返回会话快照 |
| `GET /api/sessions/:id` | 会话快照：摘要、`settings`、`messages`（含时间线元数据）、`subruns`、`files`、`subagents {enabled, allowed}` |
| `PATCH` / `PUT /api/sessions/:id` | 修改 `title`、`project_id`、`read_only`（`"session"` / `false` / `"off"`；不支持 `"turn"`，预设只读不可关闭，未知值 400）、`task_file_write`、`settings`（`allow_browser`、`allow_computer`、`thinking_level`、`subagents_enabled`、`task_file_write`、`read_only`、`disabled_toolsets`） |
| `DELETE /api/sessions/:id` | 删除会话及其消息、任务文件记录与子代理运行记录，并广播 `session.<id>.deleted` |
| `POST /api/sessions/:id/messages` | 发送后续消息 `{"content":"…","thinking_level":"low","read_only":"turn"|"session"|false|"off","task_file_write":true|false}`（省略 `read_only` 保持既有策略；`false`/`"off"` 关闭可关闭的会话只读，预设只读始终优先；未知值 400）；接受返回 202，执行中返回 409 |
| `POST /api/sessions/:id/abort` | 停止当前回合；可传 `turn_id` 以避免停止随后开始的回合，`aborted` 表示请求是否生效 |
| `POST /api/sessions/:id/accept` | 把 `ready` / `accepted` 的任务标记为已验收；未完成返回 409 |
| `GET /api/sessions/:id/context` | 该会话实测请求、缓存命中、主代理与子代理上下文、压缩次数与工具诊断；尚无数据时 `source` 为 `unavailable` |
| `GET /api/sessions/:id/files` | 任务文件列表（输入 `tags: ["input"]` 与交付物） |
| `GET` / `DELETE /api/sessions/:id/files/:fileId` | 预览或删除任务文件（删除后磁盘文件与记录一起移除） |
| `GET /api/sessions/:id/artifacts/:fileId/download` | 以下载附件形式返回任务文件原始内容（`Content-Disposition` 含 UTF-8 文件名） |
| `GET /api/sessions/:id/artifacts/:fileId/raw` | 以内联方式返回任务文件原始字节，按扩展名给出真实 MIME（pdf / docx / pptx / xlsx / 图片 / 音视频等），供应用内预览弹层读取 |
| `GET /api/approvals`、`GET /api/approval/mode`、`PUT /api/approval/mode`、`POST /api/approvals/:id`、`POST /api/approvals/clear` | 审批待办、模式与裁决；接受 `session_id`（兼容别名 `room_id`）与 `bot_id`（主代理 `main` 或子代理 `run_id`） |
| `GET` / `POST /api/memory`、`GET /api/memory/search`、`GET /api/memory/audit`、`DELETE /api/memory/:id` | 持久记忆；会话作用域用 `scope=room&session_id=<会话 id>` 读写 |
| `GET /api/projects` | 已绑定项目及活动项目 ID |
| `GET /api/events` | SSE，实时接收会话事件与临时 `turn_event`（流式增量、工具、子代理活动） |
| `GET /api/thread/:id/events?after_seq=0&limit=500` | 按线程读取已持久化事件，会话线程 ID 为 `session:<sessionId>`；临时事件不落库 |
| `GET /api/settings`、`PUT /api/settings` | 读取或修改设置；API 密钥仅可写，读取只返回状态 |
| `GET /api/models?refresh=1` | 重新探测当前模型端点并读取账户模型目录 |
| `POST /api/models/verify` | 用 `{"model":"模型 ID"}` 显式发起一次简短推理验证，可能消耗额度 |
| `GET /api/skills`、`GET /api/skills/usage`、`GET /api/skills/proposals`、`POST /api/skills/proposals/:id/review|adopt` | 技能列表、用量遥测与提案策展 |
| `GET /api/mcp/status`、`GET /api/plugins/status` | MCP 和插件状态 |
| `GET /api/system/cdrive-audit` | 路径和环境变量隔离审计结果 |
| `GET /api/perf`、`GET /api/stats` | 性能遥测与用量统计（按 `harness` / `subagent` 计入） |

## 会话输入限制

桌面 `GET /api/health` 的 `gateway.model_transport` 表示会话推理请求的实际执行方，取值为 `go` 或 `node`。旧服务可省略。此字段不代表会话存储归属，也不改变 HTTP 鉴权、SSE 或会话请求格式。

- 创建会话和发送追问时，`model` 可省略，`null` 或空白也按缺省处理。去除首尾空白后最多 256 个 UTF-16 码元，不能含 ASCII 空格、控制字符或 DEL。只接受当前目录中的模型或当前默认模型。无效值返回 400，目录外的非默认模型附带 `UNKNOWN_MODEL`。
- `POST /api/sessions/:id/asks/:askId/answer` 的 `text` 去除首尾空白后须有 1 至 16,000 个 Unicode 码点。超长返回 400 和 `ANSWER_TOO_LONG`，请求体超过 10 MiB 返回 413，均保留待答问题。重复回答或提问失效返回 409。
- 引用会话文本文件时最多读取 1,000,000 字节，超限返回 413 和 `REF_TOO_LARGE`。目标来源文件超过 8 MiB 时无法校验，不能用作通过依据。采集时因超限未计算摘要的证据需重新采集。

## 本机请求示例

```powershell
Invoke-RestMethod 'http://127.0.0.1:8720/api/health'
Invoke-RestMethod 'http://127.0.0.1:8720/api/sessions'
$body = @{ preset = 'document'; prompt = '撰写项目说明'; inputs = @(@{ name = 'notes.txt'; content = '…' }) } | ConvertTo-Json -Depth 4
Invoke-RestMethod 'http://127.0.0.1:8720/api/sessions' -Method Post -ContentType 'application/json' -Body $body
```

`/api/health` 返回 200 表示 HTTP 服务可达。客户端根据 `gateway.ok`、`wiring` 和 `errors` 判断具体模块状态。实时事件通过 SSE 的 `id` 字段携带序号，JSON 保留 `topic`、`sender` 和 `payload`；临时 `turn_event`（`seq: null`、`ephemeral: true`）不带 `id`，只用于实时刷新，重连补发与线程回放不包含它们。重连时服务器依据 `Last-Event-ID` 补发最近 2,000 个序号内的事件，较早记录通过线程接口读取。

会话事件主题为 `session.<sessionId>.<kind>`（`created`、`message`、`state_changed`、`updated`、`turn_started`、`turn_completed`、`approval_requested`、`approval_resolved`、`file_saved`、`file_moved`、`file_removed`、`deleted`），线程为 `session:<sessionId>`。主代理与子代理的实测事件主题为 `harness.<main|run_id>.<kind>`（`request_usage`、`tool_invoked`、`tool_result`、`tool_blocked` 等），供上下文面板与用量统计使用。

新建任务和追问都可传 `markdown_input`，内容为非空 UTF-8 文本，最多 2,000,000 字节。有此字段时可以省略 `prompt` 或 `content`。桌面端将超过 4,000 个 Unicode 字符的长文本放入该字段。服务端按轮次保存为独立的 `长文本.md` 输入文件，向代理提供文件 ID 和分页读取指令。长文本不占用 `inputs` 的三个名额。

会话状态机为 `idle → queued → running → ready / attention / interrupted → accepted`；服务重启时停留在 `queued` / `running` 的会话会恢复为 `interrupted` 并保留已有消息与子代理结果。任务方式只配置同一个主代理 harness；`research` 会用 `subagent` 委派只读 `researcher` 子代理，不会因选择任务方式而自动开启联网权限。可选资料使用 `{name, content}` 结构，最多三份 UTF-8 文本，每份 100 KB。

服务商设置支持 `provider`（见 [连接模型](OPERATIONS.md#连接模型)）、`gateway_url` 和仅可写的 `api_key`。省略 `api_key` 不会覆盖已存的密钥，传空字符串可清除当前连接的密钥。远端地址必须使用 HTTPS。设置返回 `api_key_configured` 与 `credential_persistence`，不返回密钥。如果目录没有目标模型，先运行显式验证，再写入 `model`。

主要路由定义见 [Node 服务源码](../src/api/server.js)，架构背景见 [单一 harness 架构](HARNESS_ARCH.md)。[旧版兼容契约](CONTRACT_API.md)记录 Python 上游与移植关系，包含历史端口和访问策略；其中群聊相关路由已随 0.4.0 移除。
