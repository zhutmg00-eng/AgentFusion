# MyGo 开源生态调研

**基线版本** [egoist/mygo v1.0.0-beta.18](https://github.com/egoist/mygo/tree/v1.0.0-beta.18) · **调研日期** 2026-12-29 · 所有星标/许可证均为当日 GitHub API 读数

**范围。** 本文只讲开源社区生态（谁在用、能抄什么、社区踩过的坑）。MyGo 自身 API/平台能力见 [mygo-core.md](mygo-core.md)，第三方 Go 库选型见 [mygo-libs.md](mygo-libs.md)。

**核实方式。** 下表中「已核实」= 直接调 GitHub API 读到 `go.mod`、`mygo.json`、文档或源码文件；「推测」= 仅依据仓库描述、awesome 目录摘要或作者自述，未读实现。本次未克隆任何仓库、未做构建。
（环境注记：本机 `gh` CLI 对 api.github.com 的 TLS 握手会超时，调研改用 `gh auth token` + `curl` 走同一 API，数据等价；`raw.githubusercontent.com` 不稳定时改走 contents API。）

---

## 0. 生态盘面（先看这一节）

| 事实 | 数据 | 来源 |
| --- | --- | --- |
| 主仓库 | `egoist/mygo` ★9043 · 680 forks · MIT · 创建 2026-09-26 · 未归档 | [repo](https://github.com/egoist/mygo) |
| 发布节奏 | 2026-09-27 起的 100 次 release 里 1.0.0-beta 线占 17 个 tag，最新 beta.18 = 2026-12-28。**约每天一版，无 LTS** | releases/tags API |
| 问题压力 | open issues 200；最近 9 天新建 186 条（含已关闭） | search API |
| 依赖面 | 代码搜索 `"egoist/mygo" filename:go.mod` = 1448 个文件 → 去重 289 个仓库 | code search |
| 版本分布 | 可读到根 `go.mod` 的 192 个仓库：**v0.x 104 个 / 1.0.0-beta.x 63 个 / 伪版本(commit pin) 25 个** | 逐个读 `go.mod` |
| 恰好锁定 beta.18 | 仅 2 个：`Bronya0/ally-agent`、`YumeYucca/YumeBox` | 同上 |
| Discussions | **已关闭**（`hasDiscussionsEnabled=false`）→ 一切讨论都在 Issues | GraphQL |
| 社区索引 | [yldm-ai/awesome-mygo](https://github.com/yldm-ai/awesome-mygo) ★236 MIT，站点 awesomemygo.dev，5 语言，分类 apps/plugins/ui/state/templates/ai | README |

> ⚠️ **最要紧的一条（已核实）**：MyGo 1.0 把 `ui` 从「立即模式、每帧重建」换成「保留式 + 信号」（[docs/ui/migration.md](https://github.com/egoist/mygo/blob/v1.0.0-beta.18/docs/ui/migration.md)）。社区约 54% 的项目仍停在 0.x 立即模式——包括本仓 `MYGO_REUSE.md` 提到的 lobe-mygo（v0.10.0）、onevra（`source/go.mod` v0.10.0）、markstream-go（v0.8.4 伪版本）。**这些项目的 UI 代码不能直接照抄到 beta.18，只能读交互与结构思路**；能直接对照的实现是官方 `docs/`（含全量中文 `docs-zh/`）与 47 个 `examples/`。

---

## 1. 可直接借鉴的项目

| 仓库 | ★ | 许可 | mygo 版本 | 可学什么（已核实） | 注意 |
| --- | --- | --- | --- | --- | --- |
| [Bronya0/ally-agent](https://github.com/Bronya0/ally-agent) | 163 | GPL-3.0 | **v1.0.0-beta.18** | 与本项目版本完全一致的桌面 AI 助手：`desktop/` + `desktop/uikit/` + `internal/` + `locales/` + `resources/` + `tests/`；**`LESSONS.md` 是社区最高价值的踩坑实录**（见 §3）；CI 见 §2 | GPL-3.0：只看思路，不抄代码；LESSONS 里的结论可自行复验 |
| [Ciao1019/ArcMD](https://github.com/Ciao1019/ArcMD) | 2259 | MIT | v1.0.0-beta.14 | 原生 Markdown/富文本编辑器；`mygo.json` 是最完整的打包样例（fileAssociations、macOS 公证、Linux 依赖）；`.githooks/`、`changelog.go`、`resources/`、`third_party/` 分法 | beta.14，API 与 .18 有差；编辑器场景（IME/光标）经验可迁移 |
| [henryyu333/rakko](https://github.com/henryyu333/rakko) | 268 | Apache-2.0 | v1.0.0-beta.15 | **托盘常驻 + 自更新 + Windows 安装器的完整配置样本**：`updates.publicKey/github`、`windows.installerInclude`、`i18n{dir,source}`、`installer/`、`native-glass/`、`tools/` | 许可友好，`mygo.json` 可当模板改 |
| [godwit-email/godwit](https://github.com/godwit-email/godwit) | 256 | Apache-2.0 | v1.0.0-beta.13 | 多平台桌面客户端的重分层：`app/ backend/ core/ contract/ rpc/ rpcbind/ sdk/ uiclient/ mcpserver/`，自带 MCP server；release-please 发版 | 规模比我们大，主要学「Go UI ↔ Go 内核」的契约分层 |
| [Licoy/sshyard](https://github.com/Licoy/sshyard) | 470 | AGPL-3.0 | v1.0.0-beta.16 | **窗口状态持久化** `windowstate.go` / `windowframe_windows.go`、多语言 README、`docs/`+`website/` | AGPL：只看做法 |
| [murongg/cove](https://github.com/murongg/cove) | 124 | MIT | v1.0.0-beta.2 | 与本项目定位最像：**多 AI coding agent 并行工作区**，`main.go`+`internal/`+`mobile/`+`DESIGN.md`+`SECURITY.md` | 版本较早；MIT，可读实现 |
| [margbug01/MyDouyin](https://github.com/margbug01/MyDouyin) | 7031 | Apache-2.0 | v0.11.1 + **`replace` 到作者自己的 mygo fork** | 社区最大的 MyGo 桌面应用；`deploy/`、`scripts/`、`testdata/`、多端（`ios/ tv/`）目录；证明 Windows 上可发十年级星标产品 | 0.x；`replace` 到 fork 是「被上游 bug 卡住」的典型解法，我们只应在确有必要时用 |
| [arixbit/xiaomu-desktop](https://github.com/arixbit/xiaomu-desktop) | 226 | MIT | v0.11.1 | 中文桌面应用：`mygo.json` 的 `urlSchemes`/大段 `fileAssociations`、`cmd/`+`internal/`+`resources/`+`tools/` | 0.x |
| [sorrycc/Mayoi](https://github.com/sorrycc/Mayoi) | 781 | MIT | v0.7.1 | 原生代码编辑器：`plugins/`、`Casks/`、`website/`、`locales/` | 0.x，仅结构参考 |
| [Bush2021/pitstop](https://github.com/Bush2021/pitstop) | 107 | GPL-3.0 | beta.16 + 伪版本 | **Windows 便携软件安装/更新**（Chrome）——「Windows 上怎么安全地替换正在运行的自己」 | GPL，只看思路 |
| [OUBIGFA/WinTray](https://github.com/OUBIGFA/WinTray) | 107 | MIT | v0.8.3 | Windows 托盘/开机启动/把窗口收进托盘；中文 README | 0.x UI，Win32 用法可借鉴 |
| [e1roy/stage-manager-for-windows](https://github.com/e1roy/stage-manager-for-windows) | 48 | MIT | 未核实到根 go.mod | Windows 10/11 窗口分组侧栏：窗口枚举、事件钩子 | 规模小，看 Win32 手法 |
| [Kutius/koma](https://github.com/Kutius/koma) | 83 | MIT | v0.11.1 | Windows 原生截屏标注，纯 Go + Direct3D 11 | 0.x |
| [UniClipboard/UniClipboard](https://github.com/UniClipboard/UniClipboard) | 2304 | GPL-3.0 | v1.0.0-beta.11 | 大型 1.0-beta 项目布局：`app/ engine/ plugins/ plugins/ packaging/ e2e/ release/` | GPL，只看结构 |
| [21stware/bowel](https://github.com/21stware/bowel) | 1763 | NOASSERTION | v1.0.0-beta.11 | 代理客户端（mihomo）四端同码，README 明确「no Electron / no WebView」 | **许可不明**，只看思路 |

更多同批项目（已核实协议与版本，未细读）：`ACAne0320/Tomoru` ★731 GPL-3.0（实时双语字幕，Windows/macOS）、`hehehai/VoxtMini` ★971 Apache-2.0（beta.9，语音输入）、`bent2685/transok` ★650 MIT（内网传文件）、`creamlike1024/EasyLPAC` ★858 MIT（beta.18 前版本）、`web-casa/divemakeup` ★1564 Apache-2.0（beta.14）、`elianiva/meiro` ★395 GPL-3.0、`WhiteBr1ck/MyPlayerGO` ★375 GPL-3.0、`djyde/dalibre` ★483 GPL-3.0、`deepfry666/jvideo` ★87 Apache-2.0。

---

## 2. 可复用的组件或工具

### 2.1 官方工具链（直接进 M0）

- **CLI 作为 Go tool 依赖固定**（已核实，`ally-agent` CI、`MyDouyin`、`onevra` 都这么做）：`native/go.mod` 里 `require github.com/egoist/mygo v1.0.0-beta.18` + `tool github.com/egoist/mygo/cmd/mygo`，之后统一用 `go tool mygo dev / build / vet / doctor / migrate-ui / keygen`。
- **官方模板**：`go run github.com/egoist/mygo/cmd/mygo@v1.0.0-beta.18 init -template native my-app`；仓库内 `cmd/mygo/template/{native,web,shared}`（含 `.agents/skills/mygo-skills`）。
- **打包与更新（`mygo.json`，已核实字段）**：`name/slug/identifier/version/icon/main/out/resources/resourcesExclude/urlSchemes/fileAssociations/i18n{dir,source}`、`windows{displayName,installDirName,icon,certificate,signCommand,timestampUrl,installerInclude,packageIdentity}`、`updates{publicKey,github|url,s3,tagPrefix,privateKey,publicKeys(ml-dsa-65 等),changelog,deltas}`。→ 见 [docs/configuration.md](https://github.com/egoist/mygo/blob/v1.0.0-beta.18/docs/configuration.md)。
- **Windows 安装器事实**（[docs/distribution.md](https://github.com/egoist/mygo/blob/v1.0.0-beta.18/docs/distribution.md) 已核实）：NSIS，按用户安装到 `%LOCALAPPDATA%\Programs\<installDirName>`，免管理员；首次 `mygo build` 会自动下载并校验 NSIS 到 `%LOCALAPPDATA%\mygo`；钩子宏 `customInit / customInstall / customUnInstallBefore / customUnInstall / customUnPage / customUnConfirmShow+Leave`；`-skip-installer` 跳过。**注意官方实测：未签名 + Smart App Control 的新机器首启窗口约 1.6 s，签名后 0.2–0.3 s。**
- **单实例与深链**：`App.RequestSingleInstanceLock()` + `OnOpenURL/OnOpenFile`（[docs/app.md#a-single-instance](https://github.com/egoist/mygo/blob/v1.0.0-beta.18/docs/app.md#a-single-instance)）——与我们的「按数据根加锁」是两件事，两者都要留。
- **官方插件**（`docs/plugins/`，已核实目录）：`updater`（Sparkle 风格更新窗）、`permissionflow`、`sqlite`、`terminal`、`watch`、`websocket`、`screencapture`、`lottie`、`render`、`fetch`、`automation`、`audiocapture`、`glass`、`sfsymbols`。
- **官方 examples**（47 个，已核实清单）：与本项目直接相关的是 `markdown-chat`、`chat-glow`、`effort-slider`（思考强度）、`text-input`、`tabs`、`timeline`、`documents`、`code-editor`、`permissionflow`、`drag-drop`、`file-upload`、`vibrancy`、`frameless`。
- **文档**：`docs-zh/` 是完整中文译文（app/configuration/distribution/updates/windows/i18n/plugins/ui…），与 `docs/` 同名文件一一对应 —— 团队读文档可直接用中文版。

### 2.2 社区模板与索引

| 项目 | 说明（已核实摘要） |
| --- | --- |
| [baoziv587/mygo-template](https://github.com/baoziv587/mygo-template) | 纯 Go 原生模板：live reload、git hooks、lint、测试、.app/.dmg 打包；无需 Node |
| [ydongy/template-mygo-app](https://github.com/ydongy/template-mygo-app) | GitHub 模板：i18n、测试、交叉编译与打包脚本 |
| [yldm-ai/awesome-mygo](https://github.com/yldm-ai/awesome-mygo) | 目录即 JSON（`packages/catalog/data/{apps,ui,state,templates,ai,plugins}/*.json`），可脚本化查询；每周自动校验仓库存活 |
| [transmit-bug/mygo-skills](https://github.com/transmit-bug/mygo-skills) 等 `ai/` 条目 | 给 coding agent 的 MyGo 技能包（与官方 `cmd/mygo/skills` 互补） |

### 2.3 社区组件库（**关键在于是否已跟上 1.0 保留式引擎**）

| 库 | ★/许可 | mygo 版本（已核实） | 备注 |
| --- | --- | --- | --- |
| [ELY-Open-Source/CrychicUI](https://github.com/ELY-Open-Source/CrychicUI) | 92 / MIT | **v1.0.0-beta.15** | 号称 1500 组件的原生 UI 库（含动效/音效）；同门 `MujicaUI`、`8bitMyGoUI` 也是 beta.15 |
| [mingslife/shadcn-mygo](https://github.com/mingslife/shadcn-mygo) | — / MIT | **v1.0.0-beta.17** | shadcn/ui new-york-v4 移植，65 组件，明暗 token |
| [Pylogmon/shadcn-ui-mygo](https://github.com/Pylogmon/shadcn-ui-mygo) | — / MIT | **v1.0.0-beta.17** | 另一套 shadcn 移植 |
| [josexy/nuxt-ui-go](https://github.com/josexy/nuxt-ui-go) | 8 / MIT | **v1.0.0-beta.17** | Nuxt UI v4 风格 |
| [frostyard/frostui](https://github.com/frostyard/frostui) | — / MIT | **v1.0.0-beta.15** | 命令中心窗口 + 调色板 + 控制台 + 任务队列 + 图表 + Lucide |
| [Cyenoch/mygoui](https://github.com/Cyenoch/mygoui) | 21 / MIT | v1.0.0-beta.14 | shadcn 风格原生组件 |
| [lobehub/lobe-mygo](https://github.com/lobehub/lobe-mygo) | 342 / MIT | v0.10.0 | **0.x，需 `migrate-ui`**；可学模型选择/复制反馈等交互 |
| [oneo-me/onevra](https://github.com/oneo-me/onevra)（`source/` 子模块） | 360 / MIT | v0.10.0 | 同上；0.x |
| [zerob13/markstream-go](https://github.com/zerob13/markstream-go) | 3 / MIT | v0.8.4 伪版本 | 流式 Markdown 组件 —— 概念最贴近我们的 `markdown.Stream`，但版本旧 |
| 其余 | — | 多数 0.x 或 `replace` 本地路径 | `fluentui2-mygo`（3726 个 Fluent 图标）、`MintUI`（22 个包）、`mygo-md3e`、`mayu`（MD3）、`mygo-kit`、`mygo-ink-ui`、`mygoflow`、`kumo-mygo`、`mygox-ui`、`uix`★32(v0.6.4)、`mygo-platinum`、`mygo-native-ui` |

**专用能力**：[caelyreth/untie](https://github.com/caelyreth/untie) ★75 Apache-2.0（纯 Go 的 TeX/Typst 排版渲染器，可嵌进 `ui`/Markdown，同时是官方插件 `untie`）——对应我们「行内公式需独立验证」的缺口；官方 `mygo-pdf`（只读 PDF 查看器，含书签/搜索）；`mygo-screenshot`（零 cgo 截屏，Windows 走 GDI）；`mygo-layout-audit`（布局边界/栅格调试浮层）；[mygo-mcp](https://github.com/auron-labs/mygo-mcp)（把无窗口视图喂给 MCP 客户端，供 agent 点击/输入/截图）；状态库 `yldm-tech/nodra`（Zustand 风格）、`Cyenoch/mygostack`。

---

## 3. 社区常见坑

### 3.1 引擎换代本身

- 0.x → 1.0 是重写：视图函数只跑一次、`ui.Show/For/Dynamic`、样式走 `s.*` 属性、`ui.NewSignal/NewMemo/Effect`。官方给了 `mygo migrate-ui` 与 `mygo vet` 两个迁移工具，并记录 `migrate-ui` 曾把非 Element 的 nil 判断错误改写（#994）。
- **保留式 UI 的思维差异**（ally-agent `LESSONS.md` 实测）：视图体里改状态/读信号不会每帧重跑；拖动与落点必须在指针回调里计算并提交，否则永不生效；`Draw` 不追踪信号，要用 `Peek` + `Effect` 里 `el.Repaint()`。
- 版本节奏快（日均一版）。社区止损手段是 **伪版本 commit pin**（25/192 仓库）或 **`replace` 到自己的 fork**（如 MyDouyin）。

### 3.2 性能（对我们「长流 + 千条历史」最相关）

| 现象 | 来源 |
| --- | --- |
| 流式文本下 `ui.List` 出现 O(N²) DirectWrite shaping、每次更新 3 次布局 | [#3159](https://github.com/egoist/mygo/issues/3159)（已修） |
| Windows UIA 无障碍树一帧新建约 160 KB 节点数组，占当日分配 45%；「main 仍未修」 | ally-agent `LESSONS.md` `access-tree-frames` / `access-tree-upstream` |
| 字体用泛型 `""` 或 `"monospace"` → 中文每段重做字体匹配，79 KB Markdown 首屏 720 ms；须统一具体 family | 同上 `mono-generic-font` |
| 渲染期重复 `json.Marshal/Unmarshal`、`fmt.Sprint(map)`、每帧 `Sprintf` 拼 key → GC 压力；派生值要挂 memo | 同上多条 |
| 折叠态仍分配行结构与缓存，长对话常驻 | 同上 `collapse-alloc` |
| flexbox 布局性能长贴（31 条评论，仍开） | [#615](https://github.com/egoist/mygo/issues/615) |
| 只重绘的帧也重建无障碍树（配合上面的 UIA 分配） | ally-agent |
| 自绘持续动画（光晕）在挂载时缓存 `ReduceMotion` 会漏掉运行期偏好切换 | ally-agent `paint-motion-preference` |

### 3.3 字体与文本

`#4599` Windows DirectWrite 模拟粗体会畸变单字重字体（已修）· `#4671` 跨字体的组合标记在 Windows 出虚线圈 · `#4600` OpenType `.notdef` 出豆腐块而不回退 · `#4224` `RegisterFont` 没有移除接口，按文档加载字体的应用会泄漏（**仍开**，与我们的「预览进程按需加载」相关）· `#1304` 中文按列排版被逐字构词（仍开）· `#1902` 每个 `Tester` 的文本系统从 v0.9.1 起不释放（已修，但提醒我们测试内堆增长要单独测）· `#3226` 单行省略号保留原宽影响兄弟布局。

### 3.4 输入法 / IME

- `#3303` Windows 每帧都调 `SetTextInput`/IMM32 `placeIME`，即使光标未变（已修，beta.18 之前）。
- `#3278` 缩放后的富文本编辑器把链接命中与 IME 光标框放错位（已修）。
- `#4217` Android 微信输入法上划清空未生效（已修）。
- **beta.18 时点没有 open 的 Windows IME issue**（已核实搜索），但 IME 只在真实输入法下复现，仍需实机验：微软拼音 + Rime/小狼毫、组合期间收到流式增量、`125%/150%/200%` 缩放。

### 3.5 Windows 窗口、托盘与渲染

`#3162` 带 vibrancy 的窗口比普通窗口晚 ~200 ms 显示（`NewWindow` 阻塞在 GPU）· `#2870`/`#3397` vibrancy 透底闪烁 · `#3528` Win10 无边框窗口左/右/下 1px 主题色描边 · `#1169` Win11 托盘右键菜单样式（9 条讨论，已关闭）· `#4886` 托盘图标与菜单间距不可配（新开）· `#3521` 隐藏/最小化窗口内存（已修）· `#1712` 触摸单指拖动滚动 · `#4229` 「不隐藏窗口而让出前台」缺能力。

### 3.6 安装器与自更新

`#4469` 用户拒绝「关闭应用」提示后 NSIS 取消流程卡住（已修）· `#1950` 更新后 Windows「应用和功能」里的版本号不刷新（已修）· `#4284` 新版本在 `App.Run` 之前结束就不会被放回（已修）· `#3866` 后台安装失败会推迟 24 h 重试、关窗丢弃 AutomaticDownload · `#2461` **未配置 updater 时 `App.Run` 也会删掉无关的 `.*.old-*` 目录**（已修，但我们仍应验证清理范围）· `#175` 安装目录名与向导语言可配置（现由 `windows.installDirName` 提供）· `#2632` 更新错误详情带 `mygo:` 前缀不可定制。

### 3.7 工程与平台

- `log.Printf` 在 GUI 无 stderr，不进错误日志 → 诊断必须走自己的日志文件（ally-agent）。
- 脚本写 Go 文件默认 CRLF，`gofmt` 报未格式化；死代码扫描必须在 `GOOS=windows/darwin/linux` 三平台各跑一遍。
- 非 Windows 平台：`#2463` Linux/X11 软件渲染内容陈旧（仍开）· `#4257` Wayland 触控板滚动异常 · `#3056` macOS 打包仅支持 13+ · `#1352` macOS 26.7.1 上 DMG 生成失败。
- **Discussions 已关闭 + 近 9 天 186 条新 issue** → 遇到问题先按标签/关键字搜 issue，并附上精确版本号。

### 3.8 许可雷区（别把代码抄进来）

AGPL-3.0：`egoist/mygo-music`、`Licoy/sshyard`、`Licoy/Quosparr`、`Licoy/huncrow`、`AstraFoundry/Arion`、`cfour-hi/mygo-cloudmusic`、`Saramanda9988/LunaBox`。
GPL-3.0：`Bronya0/ally-agent`、`UniClipboard/UniClipboard`、`Bush2021/pitstop`、`ACAne0320/Tomoru`、`elianiva/meiro`、`djyde/dalibre`、`WhiteBr1ck/MyPlayerGO`。
许可不明：`21stware/bowel`(NOASSERTION)、`TooonyChen/finallyshell`(NOASSERTION)。
可放心参照：`Ciao1019/ArcMD`、`henryyu333/rakko`、`godwit-email/godwit`、`murongg/cove`、`margbug01/MyDouyin`（均 MIT/Apache-2.0），组件库普遍 MIT，`caelyreth/untie` Apache-2.0。

---

## 4. 对我们 M0 的建议清单

1. **先把 CLI 钉进 `native/go.mod`**：`require github.com/egoist/mygo v1.0.0-beta.18` + `tool github.com/egoist/mygo/cmd/mygo`，统一 `go tool mygo vet/doctor/dev/build`。这与 `MYGO_DESKTOP.md` 的「独立 Go module，固定 go.mod 与 go.sum」一致，也是社区唯一通行做法。
2. **参考实现只取官方**：把 `examples/` 里的 `markdown-chat`、`chat-glow`、`effort-slider`、`text-input`、`tabs`、`timeline`、`documents`、`permissionflow` 当行为基准；社区 0.x 项目只用来对照交互与信息顺序，不抄代码。
3. **现在就把 `mygo.json` 的骨架定下来**（照 `rakko` + `sshyard` 改）：`name/slug/identifier/version/icon/main/out/resources`、`windows{displayName,installDirName,installerInclude}`、`i18n{dir,source}`、预留 `updates{publicKey,github|url,tagPrefix,changelog,deltas}`。Windows 侧 `displayName` 存中文名、`installDirName` 存 ASCII 目录，与我们的「非 C 盘 / 路径别名」约束天然契合。
4. **M0 第一件事：字体策略定死**。只用具体 family（`appFontFamily` 式常量），禁用 `""`/`"monospace"`/`sans-serif` 泛型族；用我们的中文子集做 79 KB 级 Markdown 首屏基准；同时验 DirectWrite 合成粗体与生僻字回退（`#4599/#4671/#4600`）。
5. **IME 实机清单一并纳入 M0**：微软拼音 + Rime，在 TextInput/TextArea 组合期注入流式增量，覆盖 100/125/150/200% 缩放与富文本（`#3303/#3278` 是真修过的伤口）。
6. **把 ai/LESSONS 类经验转成我们自己的回归项**：渲染期不做 JSON 解析、派生值挂 memo、折叠即释放、`Draw` 不读信号、动画用 `HoverFade`、`Painter.ReduceMotion()`。这几条恰好对应 `MYGO_REUSE.md` 里「光晕动画 0 新节点 / 0 重新排列」的验收。
7. **无障碍与 UIA 单独计量**：Windows UIA 一旦触碰窗口就会每帧分配 ~160 KB 且上游仍未修（`access-tree-frames`）。若读屏是验收项，测「分配/帧」而不是只测帧时间。
8. **流式列表先做压力原型再定型**：参照 `#3159` 与 `#615`，用 1,000 条历史 + 每秒 100 增量跑 5 分钟，记录 DirectWrite shape 次数与布局次数；不行就用 `ui.List` 的热字段单独绑定（`MYGO_DESKTOP.md` §4 已这么写）。
9. **单实例双轨**：`App.RequestSingleInstanceLock()` 管体验（第二次启动聚焦）+ 按规范化数据根的 OS 排他锁管数据安全（现有设计）。两者互不替代。
10. **更新不要自研**：吃官方签名更新（Ed25519，可选 `ml-dsa-65`），`changelog` 用 `CHANGELOG.md` 的 `## <version>`，`deltas` 默认 3；发布走 `updates.github` 或自有 `url`+S3。上架前必须验 `#2461`（`.*.old-*` 清理范围）与 `#4284`，并给我们的数据根备份流程留出「更新失败回滚」分支。
11. **签名是最便宜的首启优化**：官方实测未签名 + Smart App Control 首启 1.6 s、签名后 0.2–0.3 s。M0 就把签名证书/自签名流程在 CI 里跑通（`windows.certificate` 或 `signCommand`）。
12. **CI 照 ally-agent 改**：`windows-2025`（+`macos-15`）矩阵、`CGO_ENABLED=0`、`GOMAXPROCS=2`、`go test -p 2 -count=1 -timeout=120s ./...`、`go tool mygo vet`，产物用 `mygo build -platform windows/amd64` 并上传安装器。
13. **组件先自研，按缺口再引第三方**：如需提速，优先评估已跟上 1.0 的 `shadcn-mygo`（beta.17，MIT，65 组件）与 `CrychicUI`（beta.15，MIT），在独立模块里单控件验证再合；`lobe-mygo`/`onevra`/`markstream-go` 停在 0.x，只作交互参考。
14. **公式与 PDF 缺口各留一个候选**：块级/行内公式优先试 `untie`（Apache-2.0，官方插件形态）；PDF 优先试官方 `mygo-pdf`，与 `Windows.Data.Pdf` 做页渲染/中文/启动开销对比。
15. **升级视为独立变更**：社区事实是日均一版、beta 线 17 个 tag、1.0 换过引擎；每次升 MyGo 都重跑输入、列表、预览、打包四类测试，并把 `LESSONS` 类清单复核一遍。**不要跟随社区用伪版本 pin 主线**——我们的基线必须是有 tag 的版本。

---

## 5. 本次未核实 / 需要 M0 补测的部分

- 所有社区项目的**运行期表现**（内存、启动、IME 行为）均未实测，只读了元数据与文档。
- `UniClipboard`、`e1roy/stage-manager-for-windows` 未找到根 `go.mod`（可能有子模块），其 mygo 版本未核实。
- 官方 `docs/` 中的 Windows 性能数字（1.6 s 首启、~200 ms vibrancy 延迟）为上游自述与本机 issue 记录，不是我们在目标机器上的测量。
- 「`mygo-pdf` 是否能满足我们的 PDF 验收表」「`untie` 与现有 `web/js/math.js` 是否等价」都还是候选，未做样本对比。
- 组件库（shadcn-mygo / CrychicUI 等）与 beta.18 的实际编译兼容性未验证（它们分别在 beta.17 / beta.15 上）。
