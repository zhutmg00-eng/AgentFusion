# AgentFusion

![CI](https://github.com/zhutmg00-eng/agent_for_myself/actions/workflows/ci.yml/badge.svg)

AgentFusion 是面向本地项目的智能体桌面工作台：每个任务由一个主代理（单一 harness）直接理解目标、动手完成；需要并行或隔离上下文时，主代理用原生的 `subagent` 工具把子任务委派给子代理，再汇总结果并交付。完成后可以在原任务内预览文件、下载交付物并标记验收，也可以继续在同一个会话里补充要求。

![AgentFusion 任务工作台](docs/screenshots/workbench-v030.png)

## Windows 安装版

在 [GitHub Releases](https://github.com/zhutmg00-eng/agent_for_myself/releases) 的 Assets 下载 `AgentFusion-<版本>-win-x64-setup.exe` 后双击运行。安装包已包含桌面运行时，不必另装 Node.js。按引导选安装位置和**非 C 盘数据目录**，安装后从开始菜单打开 AgentFusion。已有便携版用户可选择原数据根来继续使用已有任务。安装前请先退出旧窗口；卸载不会删除数据目录。

在 **设置 → 关于 → 软件更新** 可以手动检查 GitHub 最新正式发布。自动检查可关闭；默认在工作台打开时以及运行期间定期检查。发现新版时只显示发布页入口，不会自动下载或安装。

只剩 C 盘的电脑需要先连接可写的本地非 C 盘（例如外接盘）。安装包不附带模型、API 密钥或第三方网关。公开试用版目前未作代码签名，可用同页的 `.sha256` 校验文件核对下载。

## 从源码运行

1. 安装 Node.js 22.19 或更新版本。Windows 上准备一个非 C 盘的数据目录，默认使用 `D:\AgentFusion`。
2. 在仓库目录运行 `npm ci` 和 `npm start`，打开终端打印的本机地址。默认是 [http://127.0.0.1:8720](http://127.0.0.1:8720)。
3. 工作台无需连接模型即可打开。要生成回复，请在**设置 → 模型连接**配置模型服务。
4. 在**新建任务**中选择任务方式（协作执行、文档交付、资料审阅、深度调研或桌面操作），可绑定项目、填写目标并添加最多三份文本资料（每份不超过 100 KB），然后点击开始。
5. 在任务页查看执行过程：文本回复、工具调用、子代理运行卡片（可展开查看子代理的活动与结果）、审批请求；在检查器里预览、下载交付物或删除临时文件。预览弹层可直接渲染 Markdown、PDF、Word（.docx）、PowerPoint（.pptx）、Excel（.xlsx / .xls）、图片与音视频；PDF 与 Office 文件的解析组件随应用本地打包，不联网。完成后可标记已验收，也可在原任务里继续补充要求。

| 入口 | 用途 |
| --- | --- |
| 工作台 | 新建任务；按项目筛选或搜索历史任务 |
| 任务（会话） | 单一 harness 的持久对话：执行进度、子代理、审批、停止当前回合、验收 |
| 检查器 | 任务文件（输入附件与交付物）的预览/下载；上下文用量（主代理与子代理） |
| 设置 | 模型连接、审批、子代理档案、技能、记忆、扩展（MCP/插件）、桌面自动化、关于 |

在 Windows 上可使用下列命令启动独立工作区。浏览器和桌面版可使用相同的数据结构，建议为并行试用分别指定目录。

```powershell
npm ci
npm start -- --data-root D:\AgentFusion-dev
```

## 单一 harness 与原生子代理

- **一个任务 = 一个主代理**：每个会话是一个持久的 **AgentFusion Kernel** 会话（自研内核 `src/kernel/`：会话存储、模型传输、内置工具、上下文压缩与审批闸门），保留上下文、任务文件与事件时间线。不再有群聊、群主分派、小群或私聊。
- **原生 `subagent` 工具**：主代理可以委派单个子任务（`{agent, task}`）、并行运行多个子任务（`tasks`，最多 8 个、最多 4 个并发），或按顺序链式执行（`chain`，后一步用 `{previous}` 引用前一步结果）。子代理在隔离的上下文窗口中运行，只能返回结果与用量，不能再委派。
- **内置子代理类型**：`worker`（继承主代理工具面的通用执行）、`explore`（只读侦察）、`reviewer`（只读审查）、`researcher`（只读 + 内置深度调研流程）。也可以把自定义档案放到 `<数据根>/.fusion/agents/*.md` 或 `<项目>/.fusion/agents/*.md`，用 frontmatter 指定 `name`、`description`、`tools`、`model`、`thinking_level`、`read_only`。
- **任务方式只配置这同一个 harness**：只读预设（资料审阅、深度调研）会移除写文件与终端工具，但仍允许主代理把交付物存入会话的任务文件空间；桌面操作预设启用浏览器/桌面工具且不挂载子代理。详见[架构说明](docs/HARNESS_ARCH.md)。

## 连接模型

在**设置 → 模型连接**选择模型服务：支持 OpenAI、DeepSeek、智谱 GLM、Google Gemini 等官方 API，也有 OpenCode Models／Go、OpenRouter 等聚合服务，以及 Ollama、LM Studio 本地接口。线上服务填写对应 API 密钥；本地服务需先启动。未列出的服务可填兼容 OpenAI Chat Completions 的自定义地址。AgentFusion 一次使用一个 API 端点。

能读取服务的模型目录时，从中选择模型；服务不提供列表或目标模型未列出时，可手动填模型 ID。能列出模型只说明目录可读，首次接入建议再验证实际调用。网页聊天账号或订阅不能代替 API 密钥。详见[模型连接与排错](docs/OPERATIONS.md#连接模型)。

## 验证与打包

| 命令 | 用途 |
| --- | --- |
| `npm test` | 运行离线回归测试 |
| `npm run test:live` | 维护者的可选在线验收（文档交付、深度调研），需相应测试环境，可能产生费用 |
| `npm run desktop -- --data-root D:\AgentFusion-dev` | 启动 Electron 开发版 |
| `npm run build` | 构建 Windows x64 便携版，入口为 `dist\AgentFusion-win64\AgentFusion.exe` |
| `npm run build:installer` | 使用 NSIS 3.11 构建自包含安装程序（通过 `AF_MAKENSIS` 指向编译器） |
| `npm run smoke -- --isolated` | 用独立数据目录验证已打包应用的启动、退出和 C 盘隔离 |

桌面命令需要可用的 Electron 运行目录。可通过 `FUSION_ELECTRON_DIST` 指定包含 `electron.exe` 和 `resources` 的目录。完整步骤、环境变量、备份及故障排查见[操作与部署手册](docs/OPERATIONS.md)。

## 深度调研

在**新建任务 → 深度调研**输入目标、时间范围和证据要求，也可附上资料。主代理会按内置的 deep-research 流程（改编自 [Google Gemini Deep Research](https://github.com/google-gemini/demolab/tree/main/skills/deep-research)）分线，并用 `subagent` 把调研线并行委派给只读的 `researcher` 子代理取证、复核，最后由主代理用 `task_file_save` 保存带来源和「未解决问题」的报告。没有可用的只读搜索工具时，只依据现有附件和获准文件，不假称已经联网。需要外部检索时，需另行配置并授权相应的只读工具。该技能不是 Google 的托管调研服务，不需要 Google 账号。

## 数据与审批

任务历史、会话消息、子代理运行记录与任务文件保存在本机数据根目录（`harness/` 子目录与 SQLite）。智能审批会在需要确认的工具调用前暂停等待；任务文件保存、记忆与会话内子代理委派在智能模式下自动放行，写项目外路径、终端命令、桌面操控等仍按审批模式处理。任务上下文会发送到设置中选定的模型服务。[安全说明](SECURITY.md)

## 项目文档

- [架构说明：单一 harness 与原生子代理](docs/HARNESS_ARCH.md)
- [操作与部署手册](docs/OPERATIONS.md)
- [HTTP 与事件接口](docs/API.md)
- [架构、开发和历史设计索引](docs/INDEX.md)
- [测试说明](tests/README.md)与 [0.3.4 试用版验证范围](docs/verification/WORKBENCH_034.md)
- [MIT 许可证](LICENSE)
