# AgentFusion 开发规范

桌面重写（Go + MyGo）与内核/前端的开发约定。**新增依赖、接入社区资源、写原生界面、提交 PR 前先读本文件。**
调研证据见 [docs/research/](research/)（[核心](research/mygo-core.md) · [生态](research/mygo-ecosystem.md) · [配套库](research/mygo-libs.md)）；设计见 [MYGO_DESKTOP.md](MYGO_DESKTOP.md)、[MYGO_SCREENS.md](MYGO_SCREENS.md)、[MYGO_REUSE.md](MYGO_REUSE.md)。

## 1. 通用规范

- Node ≥ 22.19，ESM；离线测试 `npm test`（`node --test tests/**/*.test.mjs`）。每个行为改动配离线测试；测试用临时数据根，不碰真实数据根，不依赖网络与 Electron。
- 接口/协议/行为变更先改契约文档（`docs/API.md`、`docs/DESKTOP_PROTOCOL.md` 等）再写代码；文档用中文，结论区分「已核实」与「推测」。
- 不提交密钥、令牌、数据根、真实会话样本；日志默认脱敏（见 `SECURITY.md`）。
- 新依赖必须登记到本文件 §2.6，写清版本、许可证、引入位置；未登记的依赖不评审。

## 2. MyGo 桌面开发规范

### 2.1 基线与工具链（钉死）

| 项 | 规定 |
| --- | --- |
| MyGo | `github.com/egoist/mygo` **固定 `v1.0.0-beta.19`**，`go.mod` 与 `go.sum` 一起提交。禁止伪版本、禁止 `replace` 到 fork 或本地路径（确有必要单独立项并在本表登记） |
| Go | ≥ 1.27.3（本机 1.27.5），`CGO_ENABLED=0` |
| CLI | 作为工具依赖固定在 `native/go.mod`：`tool github.com/egoist/mygo/cmd/mygo`，统一用 `go tool mygo vet / doctor / build` |
| 模块下载 | 本机默认 `proxy.golang.org` 不通时用 `GOPROXY=https://goproxy.cn,direct`（只改环境，不写进仓库） |
| 运行约束 | 产品界面全部 MyGo 原生视图；禁止 WebView2 承载产品页面；禁止在线 CDN、运行时解析 CSS/JS |
| 升级 | 升级 MyGo 是独立变更：先读 release notes 与 `docs/ui/migration.md`，跑完输入/列表/预览/打包四类测试 + `go test ./...` + `go vet ./...` + `go tool mygo vet`，并复核 §2.5 |

### 2.2 目录与依赖方向（`native/`，独立 Go module）

```text
native/
  cmd/agentfusion/     启动、依赖装配、退出
  internal/host/       数据根、单实例、Node 子进程、Job Object、健康与诊断
  internal/client/     DTO、HTTP、SSE、错误映射、取消（对齐 DESKTOP_PROTOCOL.md）
  internal/state/      纯状态归并、缓存、请求代次、回合增量
  internal/views/      shell、workbench、session、inspector、settings
  internal/components/ 主题、输入、Markdown、折叠、列表、审批卡片
  internal/preview/    文件分型、页缓存、解析进程协议
  internal/platform/   Win32 文件对话框、外链、路径与进程限制
```

- 依赖方向：视图 → 用例与状态 → 协议类型；外部实现从入口注入。不新增服务框架或第二套事件总线。
- Node 独占业务库、文件记录、模型连接与审批策略：Go 不打开 SQLite，不按后端路径直接读写任务文件。Go 只持有导航、草稿、焦点、待处理请求和可丢弃的快照投影。
- 唯一 Win32 依赖面是 `golang.org/x/sys/windows`；不引 systray、rsrc、fsnotify 等 MyGo 已内置的替代品（见 §2.6 A）。

### 2.3 MyGo 编码规则（retained + signal 模型）

- **视图体只运行一次**。结构变化用 `ui.Show / ui.For / ui.Dynamic`；`For` 必带 key，行内状态用 `ForStore`。属性里读信号才会订阅，误读会被 `tt.Untracked()` / `mygo vet` 抓。
- **信号属于主线程**。后台协程先 `c := ui.Current()` 再 `c.Post(func(){ sig.Set(v) })`；协程里禁止 `Get`（用主线程先取值或 `Peek`）；事件回调用 `Peek`。
- **合批与优先级在客户端层做**：网络协程合批 16–33 ms 的同源文本，审批、急停、终态优先，队列满就停止展示增量并标脏刷新。`Post` 只保证同帧合并，不负责业务节流。
- **清理**：订阅/定时用 `ui.OnCleanup`、`ui.NewAsync`、`c.After`；`memo` 属于组件，跨视图共享放 signal/store（`DisposedMemos` 必须为空）。
- **字体**：只用 `components` 的字体栈常量（`FontUI` = `Inter, Fusion Sans SC, Microsoft YaHei UI`、`FontMono` = `JetBrains Mono NL, Consolas, Fusion Sans SC, Microsoft YaHei UI`），栈里只写具体族名，禁用 `""` / `"monospace"` 泛型族（中文每段重做字体匹配会拖慢排版；具体族列表在 Windows 上是一个缓存的 DirectWrite 回退对象）。三个族随包 go:embed（OFL，`components/fonts/`），`components.RegisterFonts()` 在 `main` 建窗口前一次性注册，框架没有注销接口（#4224），不按文档动态注册。字阶见 DESIGN_TOKENS §13。
- **Markdown 安全默认**：不开 `Options.HTML`；不自动加载远程图片，图片必须显式提供 `Options.LoadImage`；`OnLink` 只放行明确的 HTTP(S)/mailto，不把请求头带给外部程序。
- **主题**：Fluent 双主题由 `components.ApplyFluent(c, follow)` 通过 `c.SetThemes(light, dark)` 整包覆盖（`follow` 时 `Theme.WithPreferences` 跟随系统强调色/高对比/文字缩放）；色值、间距、圆角、阴影、动效全部是 `internal/components` 的编译期令牌，说明见 [DESIGN_TOKENS.md](DESIGN_TOKENS.md)，视图里不写 hex 与魔法数，不运行时读 CSS。
- **可访问性**：交互控件必须有 `Label`/可访问名与 `Role`；状态用文字 + 形状，不只靠颜色；Esc 逐层退出，关闭后焦点回到发起元素；`c.Announce` 只报关键状态。
- **动效**：遵守 `ReduceMotion`；不可见/隐藏时停止请求重绘；绘制阶段读时钟，不在视图里存状态。
- **日志**：`log/slog` 落文件；Windows GUI 没有 stderr，诊断不能只靠 `log.Printf`。stdout 只允许控制帧（见 `DESKTOP_PROTOCOL.md`）。

### 2.4 测试与验收

- 原生目录：`go test ./...`、`go vet ./...`、`go tool mygo vet ./...`。视图用 `ui.NewTester`（无窗口、虚拟时钟，**禁止 sleep**）；与系统接线用 `apptest`。
- 断言可观察行为：`HasText/HasExactText`、`AccessByRole/AccessNamed`、`Stats()`（Made/Arranged/Shaped/…）、`Untracked()`、`Remakes()`；不断言私有实现。
- 绘图/截图类测试串行跑（#4856 DirectWrite 并发竞态）；截图注册与真机相同的随包字体（`components.RegisterFonts`，Fusion Sans SC 覆盖通用规范汉字表 8105 字 ∪ GB 2312）。
- 架构守卫（ui-polish-2 第 2 轮）：`app/` 与 `views/` 的 `TestSignalsStayOnMainThread` 扫描 `go` 语句体内未经回投的模型信号读写；`views/TestViewsUseColorTokens` 禁止视图里写色值字面量；`views/TestViewsTypeTokens`（ui-typography）禁止字号 / 行高 / 字距数字字面量与 `s.Bold`；`components/TestFontStacksConcrete` 禁止字体栈里的泛型族。前端分层与写法见 [FRONTEND_ARCHITECTURE.md](FRONTEND_ARCHITECTURE.md)。
- 每个界面行为对照 `MYGO_SCREENS.md` 的验收条目和旧网页行为测试改写；**不能用旧网页测试通过代替原生验收**，也不能删测试变绿。
- Node 侧新增协议测试放 `tests/desktop_*.test.mjs`：临时数据根、不占固定端口、不依赖 Electron。

### 2.5 已知坑（写代码前先扫一眼）

| 坑 | 约束 |
| --- | --- |
| [#1471](https://github.com/egoist/mygo/issues/1471) 长 Markdown 回复在虚拟列表整篇构建（25 KB ≈ +10.5 MB）且行回收时选择丢失 | 消息时间线先做分块/分段策略的压测原型，不直接假设 `ui.List` 一行一条回复；M0 先量化 |
| [#4224](https://github.com/egoist/mygo/issues/4224) `RegisterFont` 无法注销 | 字体只在启动注册一次 |
| [#4856](https://github.com/egoist/mygo/issues/4856) DirectWrite 并发整形竞态 | 截图/渲染测试串行 |
| [#4234](https://github.com/egoist/mygo/issues/4234) 混合 DPI 多屏坐标换算 | 定位/悬停自己绕，真机多屏验收 |
| [#4857](https://github.com/egoist/mygo/issues/4857) Windows 多窗口不共享 GPU 纹理上传 | 能单窗就不开第二窗口；多窗需测显存/上传 |
| [#4580](https://github.com/egoist/mygo/issues/4580) Windows 无障碍角色词是英文 | 读屏验收接受或自研覆盖 |
| [#615](https://github.com/egoist/mygo/issues/615) Flexbox 大节点树慢 | 非虚拟化节点设预算，`Stats()` 回归 |
| Windows UIA 每帧约 160 KB 分配（ally-agent LESSONS） | 读屏是验收项时测「分配/帧」，不只测帧时间 |
| 未签名 exe + Smart App Control 首启约 1.6 s，签名后 0.2–0.3 s | M0 把签名/自签名流程跑通 |
| 单实例锁在取不到锁目录时退化为“不锁” | 体验用 `RequestSingleInstanceLock`，数据安全用规范化数据根 OS 排他锁，两者都要有 |
| MyGo 约每天一版、无 LTS | 只跟 tag 升级，不跟 main；§2.1 升级流程 |

### 2.6 资源登记表（唯一入口）

#### A. MyGo 内置优先（已覆盖，禁止重复引库）

| 需求 | MyGo 入口 | 备注 |
| --- | --- | --- |
| 单实例 / 二次启动聚焦 | `App.RequestSingleInstanceLock()`、`OnSecondInstance` | 与数据根 OS 锁并用 |
| 托盘、托盘弹层 | `mygo.NewTray`、`NewFlyout` | 不引 systray 三件套 |
| 系统通知 | `mygo.NewNotification` | Windows 为托盘气泡；要 WinRT toast 再评估 `beeep` |
| 自更新（签名、增量、回滚） | `mygo.Updater`、`mygo keygen` | 不再自研更新器 |
| 打包 / 图标 / manifest / NSIS | `mygo build`、`mygo.json` | 文件关联、URL scheme、安装目录可配 |
| 音频 / 视频 | `audio`、`ui/video` | 不引 oto/go-mp3 |
| 语法词法 | `ui/syntax`（37 种语言） | 只在缺口处考虑 chroma |
| Markdown（流式、块级公式） | `ui/markdown` `View/Stream`、`Options.Math/InlineMath` | 行内公式需自研 `InlineMath` |
| 代码/差异视图 | `ui/editor`、`editor.DiffView` | 审批只读差异直接用 |
| 虚拟列表、表格、图表、命令面板 | `ui.List`、`ui.Table`、`ui/chart`、`ui/command` | |
| 文件监听 | `mygo.WatchFiles` | 不引 fsnotify |
| 文件对话框、剪贴板、深链 | `Dialog`、`Clipboard`、`Deeplink/JumpList` | |
| 密钥 | `mygo.Secrets`（Windows 凭据管理器，单项 ≤2560 B） | 只用于令牌级；**不能**替代 Electron safeStorage 密文兼容层（DPAPI 自研） |
| 测试 | `ui.NewTester`、`apptest`、`ui.Render`、`win.CapturePage` | `apptest` 不进发布构建 |

#### B. 官方资料（首选参考，跟 tag 链接）

- 中文文档 `docs-zh/`、英文 `docs/`；重点：`ui/views.md`（信号/线程）、`ui/testing.md`、`ui/markdown.md`、`ui/list.md`、`ui/migration.md`、`ui/rendering.md`、`app.md`、`configuration.md`、`distribution.md`、`updates.md`。
- 47 个官方示例：`markdown-chat`、`chat-glow`、`effort-slider`、`text-input`、`tabs`、`timeline`、`documents`、`code-editor`、`permissionflow`、`drag-drop`、`file-upload`。
- 模板：`go run github.com/egoist/mygo/cmd/mygo@v1.0.0-beta.19 init -template native`；`cmd/mygo/skills` 内置 agent 技能。
 链接前缀：`https://github.com/egoist/mygo/tree/v1.0.0-beta.19/`

#### C. 社区参考项目（**只参考做法，不拷贝代码**）

| 项目 | 许可 | MyGo 版本 | 参考点 |
| --- | --- | --- | --- |
| [Ciao1019/ArcMD](https://github.com/Ciao1019/ArcMD) | MIT | beta.14 | 最完整 `mygo.json`、`resources/` 组织 |
| [henryyu333/rakko](https://github.com/henryyu333/rakko) | Apache-2.0 | beta.15 | `mygo.json` 的 `updates/windows.installerInclude/i18n` 样本 |
| [godwit-email/godwit](https://github.com/godwit-email/godwit) | Apache-2.0 | beta.13 | Go UI ↔ 进程契约分层、MCP server |
| [murongg/cove](https://github.com/murongg/cove) | MIT | beta.2 | 多 AI agent 工作区定位相近，`DESIGN.md/SECURITY.md` |
| [Bronya0/ally-agent](https://github.com/Bronya0/ally-agent) | **GPL-3.0** | **beta.18** | 同版本桌面 AI 助手；`LESSONS.md`（字体、UIA、流式、Draw 等实测踩坑）只读 |
| [Licoy/sshyard](https://github.com/Licoy/sshyard) | AGPL-3.0 | beta.16 | 窗口状态持久化做法（看思路） |
| [egoist/mygo-music](https://github.com/egoist/mygo-music) | AGPL-3.0 | — | 长列表/媒体控制（看思路） |
| [lobehub/lobe-mygo](https://github.com/lobehub/lobe-mygo) / [oneo-me/onevra](https://github.com/oneo-me/onevra) | MIT | v0.10.0（0.x） | **0.x 立即模式代码不可照抄**，只对照交互 |
| [yldm-ai/awesome-mygo](https://github.com/yldm-ai/awesome-mygo) | MIT | — | 社区目录（JSON 可查） |

#### D. 社区组件（先独立 module spike，通过才进登记）

| 组件 | 许可 | 版本 | 状态 |
| --- | --- | --- | --- |
| [mingslife/shadcn-mygo](https://github.com/mingslife/shadcn-mygo) | MIT | beta.17 | 候选：65 组件；未在 beta.18 编译验证 |
| [ELY-Open-Source/CrychicUI](https://github.com/ELY-Open-Source/CrychicUI) | MIT | beta.15 | 候选 |
| [frostyard/frostui](https://github.com/frostyard/frostui) | MIT | beta.15 | 候选：命令中心/图表 |
| [caelyreth/untie](https://github.com/caelyreth/untie) | Apache-2.0 | — | 候选：TeX/Typst 排版，补行内公式缺口 |
| [mygo-pdf](https://github.com/egoist/mygo/tree/v1.0.0-beta.18/plugins) | MIT | 随 tag | 候选：只读 PDF 查看器，与 Windows.Data.Pdf 对比 |

#### E. 已登记第三方 Go 库

| 库 | 版本 | 许可 | 引入位置 | 状态 / 条件 |
| --- | --- | --- | --- | --- |
| `golang.org/x/sys` | v0.51.0 | BSD-3 | 主进程 + 预览进程 | **必引**：Job Object、LockFileEx、CryptProtectData（DPAPI 自写薄封装 ~120 行；不引 billgraziano/dpapi） |
| `xuri/excelize` | v2.11.1 | BSD-3 | 独立预览进程 | 允许：仅行迭代器，配解压/行列/内存上限；200 行 × 30 列截断 |
| `extrame/xls` | v0.10.0 | Apache-2.0 | 独立预览进程 | 允许：XLS（BIFF8），加隔离与超时 |
| `golang.org/x/image` | v0.49.0 | BSD-3 | 主进程 / 预览进程 | 允许：webp/bmp/tiff 解码；HEIC/AVIF 走 WIC 或标不支持 |
| `tmaxmax/go-sse` | v0.12.0 | MIT | 主进程 | 仅作分帧参考/底层 decoder；**不直接用高层 `Read`**（LastEventID 沿用上一帧，与无 ID 临时增量冲突）；首选自写 ~150 行 SSE 读取器 |
| `Masterminds/semver/v3` | v3.5.0 | MIT | 主进程 | 仅在需要 GitHub Releases 版本比较时引入（官方 updater 不覆盖时） |
| `alecthomas/chroma/v3` | v3.1.1 | MIT | 主进程 | 仅当 `ui/syntax` 语言覆盖比对后有缺口 |
| `go-ole/go-ole` | v1.3.0 | MIT | 独立预览进程 | 候选：Windows.Data.Pdf 绑定通道之一（待 M0 对比 winrt-go） |
| `klippa-app/go-pdfium` | v1.22.0 | MIT | 独立预览进程 | 备选：仅首选失败时；必须验证禁挂载宿主磁盘、禁网、内存上限 |
| `josephspurrier/goversioninfo` | v1.7.0 | MIT | 仅构建期 | 仅自建 build 链时（默认用 `mygo build`） |

**待定（未固定版本前不许进 `go.mod`）**：`saltosystems/winrt-go`（无 tag，依赖旧 x/sys；需先验证与 v0.51 共存并 pin commit）。  
**自研（无合适库）**：SSE 读取器、Job Object、DPAPI 封装、数据根排他锁、DOCX/PPTX/ODS 解析、行内公式排版、日志轮转。

#### F. 禁用 / 避免

| 资源 | 原因 |
| --- | --- |
| `unidoc/unioffice`、`fumiama/go-docx` | AGPL / 商业双许可 |
| `shakinm/xlsReader` | GPL-3.0 |
| `mattn/docx2md` | 仓库无许可证 |
| `r3labs/sse` | MPL-2.0 且 2024-06 起停更 |
| `getlantern/systray`、`energye/systray`、`fyne.io/systray` | MyGo 自带托盘 |
| `fsnotify/fsnotify`、`rsrc`、`go-winres` | MyGo 自带文件监听 / 打包内嵌图标 |
| `lumberjack`、`zerolog`、`zap` | 用标准库 `log/slog` + 自写轮转 |
| `hajimehoshi/oto`、`go-mp3` | MyGo `audio` 已覆盖 |
| `go-selfupdate`、`go-github-selfupdate`、`go-update`、`minio/selfupdate` | 用 `mygo.Updater`；仅当必须兼容既有便携包资产时评估 semver+自写检查 |
| 任何 AGPL / GPL / NOASSERTION 代码的复制粘贴 | 许可传染 |

### 2.7 引入新资源的流程

1. 查 §2.6 A：MyGo 或现有实现是否已覆盖。
2. 查 §2.6 登记表：已有登记直接按条件用；没有才继续。
3. 许可白名单：MIT / BSD / Apache-2.0 / ISC / OFL（字体）；AGPL、GPL、MPL、无许可、NOASSERTION 一律不引（只读思路）。
4. 做一个代表性 spike：同一样本对比版本、许可、依赖增量、整包体积、冷启动、内存、异常降级、维护活跃度（纯 Go、无 cgo、Windows x64）。涉及数据的库另测路径、权限、异常输入。
5. 通过后：登记 §2.6（版本、许可、引入位置、条件），`go.mod` + `go.sum` 固定版本并提交。
6. 社区组件与 0.x 项目：先建独立 module 编译单控件验证 beta.18 兼容，不整包替换主题。

### 2.8 许可与合规清单

- MyGo：MIT；Go 标准库与 x/*：BSD-3；Chroma/shadcn-mygo/CrychicUI：MIT；untie：Apache-2.0。
- 字体：Fusion Sans SC、IBM Plex Sans（SIL OFL，保留 OFL 文本与原字体名）；Lucide：ISC（含 Feather MIT）；Daydream 图标集对外分发前必须核实原始授权。
- 发布包只收白名单文件，禁止打入数据根、密钥、开发缓存、Electron dist、`web/vendor`、原型目录。
