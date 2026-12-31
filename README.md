# AgentFusion

![CI](https://github.com/zhutmg00-eng/AgentFusion/actions/workflows/ci.yml/badge.svg)

AgentFusion 是面向本地项目的智能体桌面工作台，采用 **Go + MyGo 全原生 Windows 桌面壳（`native/`）+ 自研 AgentFusion Kernel（`src/kernel/`）+ 单一 Harness（`src/harness/`）** 架构。每个任务由一个主代理直接理解目标、动手执行；需要并行检索、审查或深度调研时，主代理通过原生 `subagent` 工具委派子代理，汇总核对后交付文件并验收。

![AgentFusion Fluent 工作台的并行任务与内联审批](docs/mygo-fluent-workbench.png)

## 核心特性

- **Go + MyGo 全原生桌面（`native/`，无 Electron / 无 WebView2）** 基于 `github.com/egoist/mygo v1.0.0-beta.19` 构建，采用 Windows 11 Fluent 明暗主题、Mica 窗口背景、自绘标题栏和自适应检查器。
- **[原生文档预览](docs/FRONTEND_ARCHITECTURE.md#7-原生文档预览)** 支持 PDF 连续滚动与缩放、DOCX 语义阅读和 PPTX 翻页。可以另存原文件，或点击后交给默认应用打开。
- **单一 Harness + 自研内核**：每个任务是一个持久的 **AgentFusion Kernel** 会话（SQLite 会话树、多协议模型网关、内置工具、上下文预算与压缩、审批闸门），配合五种任务方式预设（协作执行 / 文档交付 / 资料审阅 / 深度调研 / 桌面操作）与原生 `subagent` 并行/链式委派。
- **安全与隔离设计**：
  - 受控子进程协议（`src/desktop/entry.js`）：回环 `127.0.0.1:0` + 每实例 32 字节随机 Bearer 令牌 + 关闭静态根/CORS + Windows Job Object 进程树回收。
  - **Windows DPAPI 凭据桥**：API Key 只写不读，通过宿主 DPAPI 加密持久化，绝不回显、落明文或进日志。
  - **非 C 盘数据根隔离 + 单实例双锁**：OS 排他锁（`.agentfusion.lock`）+ MyGo 单实例聚焦，支持独立数据目录运行。
- **长回复分块时间线与完整闭环**：
  - M1 闭环已打通：**设置模型（DPAPI 持久化）→ 新建任务（预设/项目/资料条/幂等 `request_id`）→ 流式回复 → 停止/审批/验收 → 删除/重命名 → 退出保护 → 重启回看历史**。
  - 长 Markdown 回复按 CommonMark/GFM 顶层块边界切为 2–4 KB 虚拟列表块行（100 KB 样本节点数 9,774 → 1,101、常驻堆 +21.87 MB → +2.63 MB），并支持源文 rune 偏移跨块复制。

## 快速开始（从源码运行）

### 1. 运行 Go + MyGo 原生桌面（推荐，Windows x64）

环境要求为 **Go ≥ 1.27.3**、**Node.js ≥ 22.19**，以及一个非 C 盘的数据目录。

源码目录只保留一份可双击的 `AgentFusion.exe`。运行数据与编译输出建议放在同级目录。例如源码放在 `D:\AgentFusion`，数据放在 `D:\AgentFusionData`，构建缓存和产物放在 `D:\AgentFusionBuild`。

Windows 上可以在项目根目录的 `agentfusion-data-root.txt` 中写入一行数据目录绝对路径。该文件只在本机使用，优先级低于 `--data-root` 和 `FUSION_DATA_ROOT`。没有配置时保留历史默认值 `D:\AgentFusion`。更改路径前请先备份并迁移已有数据，修改配置本身不会移动文件。可在「设置 → 关于」核对当前目录。

```powershell
# 安装 Node 侧依赖
npm ci

# 启动原生桌面（隔离数据目录示例）
cd native
$env:AGENTFUSION_INSTALL_DIR = (Resolve-Path ..).Path
go run ./cmd/agentfusion --data-root D:\AgentFusion-dev
```

修改 Go 界面后，请退出旧实例并在**项目根目录**构建。脚本将产物写入同级的 `<项目目录名>Build\release`，再替换根目录的程序。可用 `FUSION_BUILD_ROOT` 指定其他构建目录。保留根目录中的 `src` 和 `node_modules` 供本机服务使用。

```powershell
npm run build:native
.\AgentFusion.exe
```

`npm run desktop` 和 `npm run build` 仍供旧 Electron 工具链使用。原生桌面构建请使用上面的 `build:native`。

### 2. 运行本机服务 / 浏览器工作台（对照与无界面模式）

```powershell
npm ci
npm start -- --data-root D:\AgentFusion-dev
```

默认监听 [http://127.0.0.1:8720](http://127.0.0.1:8720)。工作台无需连接模型即可启动与阅读历史；需要发起任务时，在 **设置 → 模型连接** 配置服务商、网关地址与 API Key。

### 3. Windows 安装版（Releases）

前往 [GitHub Releases](https://github.com/zhutmg00-eng/AgentFusion/releases) 下载对应版本的 `AgentFusion-<版本>-win-x64-setup.exe` 与 `.sha256` 校验文件。安装时请指定**非 C 盘数据目录**，卸载不会删除任务数据。可在 **设置 → 关于** 手动点击「检查更新」，不会自动下载或弹窗打扰。

## 工作台功能一览

| 区域 | 能力 |
| --- | --- |
| 新建任务 | 超过 4,000 字的长文本自动转为 Markdown（最多 2 MB）、5 种任务方式预设、项目绑定、可选标题、思考强度（默认/低/中/高）、最多 3 份参考资料（每份 ≤100 KB，支持 `txt/md/csv/json/yaml/yml/log`） |
| 任务会话 | 流式 Markdown 正文与长回复分块虚拟列表、思考/工具/子代理折叠卡片、内联审批（含多条计数、前台接管单次限制与永久授权二次确认）、停止当前回合、验收、重命名、删除确认 |
| 审阅队列 | 逐项查看待验收任务的交付结论、交付物和执行回顾，可退回修改或标记已验收 |
| 右侧检查器 | 分组列出输入资料与交付物，支持文本预览和 Markdown 渲染，可查看上下文水位、主/子代理 token 用量与压缩状态 |
| 设置 | 模型连接、审批模式、子代理、技能、记忆、扩展、桌面自动化、关于 |

## 连接模型

支持 OpenAI、DeepSeek、智谱 GLM、Google Gemini、OpenCode Models / Go、OpenRouter、Groq、Mistral、Kimi、Qwen、SiliconFlow、xAI、Z.AI，以及 Ollama、LM Studio 本地接口与任意兼容 OpenAI Chat Completions 的自定义端点。详见[模型连接与排错](docs/OPERATIONS.md#连接模型)。

## 测试与验证

```powershell
# Go 原生桌面测试与静态检查
cd native
go test ./... -count=1
go vet ./...
go tool mygo vet ./...

# Node 内核、API 与桌面协议离线回归（当前 622 通过）
cd ..
npm test
node --test tests/desktop_protocol.test.mjs tests/desktop_credentials.test.mjs
```

其他打包与过渡期 Electron 命令见[操作与部署手册](docs/OPERATIONS.md)。

## 目录结构

```text
native/                Go + MyGo 原生桌面（独立 Go module，固定 mygo v1.0.0-beta.19）
  cmd/agentfusion/     应用入口、单实例双锁、DPAPI 注入、偏好持久化、退出保护
  internal/host/       数据根解析、Node 受控子进程、Windows Job Object、凭据桥
  internal/client/     回环 HTTP + 自研 SSE 读取器、类型化错误映射与脱敏
  internal/state/      纯不可变状态归并、请求代次与持久事件去重
  internal/views/      工作台三栏、设置页 v1、新任务表单、长回复分块时间线
  internal/components/ Fluent 明暗双主题与基础组件
  internal/platform/   Windows DPAPI 与数据根排他锁
  internal/prefs/      版本化原子偏好存储
src/desktop/           Node 桌面受控启动入口、NDJSON 控制帧协议与凭据桥适配
src/kernel/            自研 AgentFusion Kernel（存储、网关、工具、压缩、守卫、Mission）
src/harness/           单一 harness 会话状态机、原生 subagent、预设与任务文件空间
src/api/               本机 HTTP + SSE 接口与桌面鉴权门
docs/                  架构设计、桌面协议、开发规范、M0 风险调研与里程碑进度
```

## 项目文档

- [全原生桌面架构设计](docs/MYGO_DESKTOP.md) · [原生界面与验收清单](docs/MYGO_SCREENS.md)
- [桌面受控启动协议 v1（含 DPAPI 凭据桥）](docs/DESKTOP_PROTOCOL.md)
- [MyGo 重写任务进度（W1–W3）](docs/MYGO_TASKS.md) · [开发规范与资源登记](docs/DEV_CONVENTIONS.md)
- [M0 风险验证调研报告集](docs/research/)（长 Markdown、字体长流、IME、多屏缩放、Windows 构建、`ui/syntax` 覆盖）
- [单一 Harness 架构说明](docs/HARNESS_ARCH.md) · [本机 HTTP 与事件接口](docs/API.md)
- [操作与部署手册](docs/OPERATIONS.md) · [安全说明](SECURITY.md) · [文档总索引](docs/INDEX.md)
- [MIT 许可证](LICENSE)
