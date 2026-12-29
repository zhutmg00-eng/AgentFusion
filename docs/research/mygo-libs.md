# MyGo 桌面配套 Go 库选型复核（2026-12）

[整体设计](../MYGO_DESKTOP.md) · [复用清单](../MYGO_REUSE.md) · [界面验收](../MYGO_SCREENS.md)

本轮把 [MYGO_REUSE.md](../MYGO_REUSE.md) 里 beta 时期的候选逐条重新核对，并补齐 Windows 适配、日志、更新、打包等此前没有覆盖的缺口。**最重要的结论：`egoist/mygo v1.0.0-beta.18` 已经内置单实例、托盘、通知、自更新、Windows 打包、音频播放、视频播放、语法词法、Markdown（含块级公式）、文件监听、对话框、密钥存储，多数“配套库”不需要再找第三方（§1）。**真正需要自研或选型的只剩：Job Object 进程树、DPAPI 兼容旧密文、HTTP/SSE 客户端、PDF 页渲染、OOXML/ODF 解析、行内公式排版、日志落盘、可选的原生 toast。

**取证方式。** 2026-12-29 用 `gh api`（已登录）+ 带 token 的 `curl https://api.github.com` 读取仓库元数据、`releases/latest`、`tags`、`contents/<go.mod>`、`git/trees?recursive=1`（判断有无 `.c/.m/.dll` 等本地代码文件）；pre-release 版本以 `releases/latest` + `tags` 排序为准。`proxy.golang.org` 与 `goproxy.cn` 均不可用（goproxy.cn 返回 `403 denied by IP ACL` / 404），故版本一律以 GitHub tag/release 与 `go.mod` 为准，未做 `go get` 编译验证——**所有条目均标注“待 M0 实测”**。star/活跃度数字为上述日期快照。

## 1. MyGo beta.18 已覆盖的缺口（优先用内置，不再引库）

| 需求 | MyGo 入口 | 证据文件 | 结论 |
| --- | --- | --- | --- |
| 单实例 + 二次启动聚焦 | `mygo.App.RequestSingleInstanceLock()`、`OnSecondInstance(args, wd)` | `single_instance.go`、`single_instance_windows.go` | 自带，Windows 已有测试；**不必引 go-singleinstance / 自写 CreateMutex**（待 M0 实测聚焦行为） |
| 托盘与托盘弹层 | `mygo.NewTray`、`mygo.NewFlyout(Tray:…)` | `tray_other.go`、`tray_test.go` | 自带；**getlantern/energye/fyne systray 全部不必引** |
| 系统通知 | `mygo.NewNotification({Title,Body}).Show()` | `notification_sender_other.go` | Windows 走托盘气泡（非 WinRT toast）；如需 WinRT toast 见 §4（待 M0 实测气泡是否够用） |
| 自更新（签名校验、增量） | `mygo.Updater`、`mygo keygen`、`mygo-update.pub/pdf/key` | `updater.go`、`updater_version.go`、`updater_rollback.go`、`docs/updates.md` | 自带签名更新 + 回滚 + 增量；**go-selfupdate / minio/selfupdate 仅在“必须走 GitHub Releases 既有产物”时作为备选** |
| Windows 打包/图标/manifest/安装器 | `mygo build`：exe 内嵌图标+版本信息+manifest（per-monitor DPI、modern controls）、NSIS 安装器、文件关联、URL scheme | `docs/distribution.md` §Windows | 自带；`.syso` 可覆盖；**rsrc / go-winres / goversioninfo 仅在需要自建 build 链时使用** |
| 音频播放与解码 | `audio` 包（纯 Go 混音+系统输出，无 cgo） | `audio/`、`docs/audio.md` | 自带 mp3/aac/flac/ogg（依赖 `tphakala/go-mp3`、`go-aac`、`oggvorbis`、`mewkiz/flac`）；**不必引 oto / go-mp3** |
| 视频播放 | `ui/video` + `video.Open`（系统媒体框架，Windows 上硬件解码） | `ui/video/`、`docs/ui/video.md` | 自带 MP4/MOV(H.264+AAC)；**不必自己接 Media Foundation** |
| 语法高亮词法 | `ui/syntax`（go/py/js/ts/rust/java/c/cpp/cs/kt/rb/sh/yaml/json/toml/sql/css/html/md/diff/dockerfile/make…） | `ui/syntax/{languages,lexers}.go` | 自带；**chroma 仅在某语言缺失或需要 Exact 级 CSS/终端主题时作为补丁**（待 M0 清单比对） |
| Markdown（流式、块级公式） | `ui/markdown`、`Stream`、`Options.Math`（渲染 `$$…$$`）、`Options.HTML` | `docs/ui/markdown.md` | 自带；**行内公式需应用侧提供 `InlineMath` 回调 → 唯一仍需自研的排版缺口** |
| 文件监听 | `mygo.WatchFiles(ctx, dir, {Recursive, Ignore})` | `watch.go`、`docs/native.md` | 自带；**fsnotify 不必引** |
| 文件对话框 / 外链 / 剪贴板 / 深链 / 跳转列表 | `mygo.Dialog`、`Shell`、`Clipboard`、`Deeplink`、`JumpList` | `dialog.go`、`file_chooser.go`、`deeplink.go`、`jumplist.go` | 自带；**sqweek/dialog、zenity 仅在需要额外输入框/彩色选择器时考虑** |
| 密钥存储 | `mygo.Secrets`（Windows 凭据管理器，单项 ≤2560 字节） | `secrets.go` | 可存令牌，但**格式与 Electron safeStorage 不同，不能替代 DPAPI 兼容层**（见 §2） |
| 应用内提示 | `ui/toast` | `docs/ui/toast.md` | 使用前先核对与既有反馈节奏是否一致 |

> MyGo `pdf.go` / `pdf_text.go` 只做 `PrintToPDF`（页面导出 PDF），**不提供 PDF 读取与渲染**，PDF 预览仍需 §3 的方案。

## 2. Windows 系统适配

| 能力 | 方案/库 | 最新版本（2026-12） | License | 成熟度 / 活跃度 | 纯 Go | 建议 | 引入位置 |
| --- | --- | --- | --- | --- | --- | --- | --- |
| Win32 基础调用（Job Object、`CreateMutex`、`LockFileEx`、`CreateNamedPipe`、`CryptProtectData`） | [golang.org/x/sys](https://github.com/golang/sys) | **v0.51.0**（2026-12-22 推送；1365★） | BSD-3-Clause | Go 官方维护；已核对 `windows/syscall_windows.go` 含 `CreateJobObject`、`LockFileEx`、`CryptProtectData` | 是（cgo 免费） | **必引**，作为唯一 Win32 依赖面 | 主进程 + 预览进程（待 M0 实测 Job 关闭即杀树、`CRYPTPROTECT_LOCAL_MACHINE` 越权拒绝） |
| Job Object 进程树 | 自写约 80 行（`CreateJobObject` + `SetInformationJobObject(JobObjectExtendedLimitInformation)` + `AssignProcessToJobObject`；`KILL_ON_JOB_CLOSE` 兜底） | 跟 x/sys | 自有 | 需自测嵌套 Job、子进程已脱离、双击启动与调试器下继承 | 是 | **自研**；配 `os/exec` 与 stdin 控制帧（设计 §3.3） | 主进程 `internal/host`（待 M0 实测 10 次启停无孤儿，含子工具不继承控制句柄） |
| DPAPI 加解密（兼容 Electron safeStorage 旧密文） | 自写 ~120 行（`CryptProtectData/CryptUnprotectData` + `DATA_BLOB`）；参考 [billgraziano/dpapi](https://github.com/billgraziano/dpapi) | dpapi **v0.5.0**（tag 2023-10-27，末次推送 2025-01-31；**35★**） | MIT | 小而稳定但几近停更、无维护承诺；能力本身由系统 API 决定 | 是（仓库无本地代码文件） | **自研薄封装**（便于包一层版本键/清除标记）；dpapi 库仅作对照读码 | 主进程凭据适配层 + Node `providerCrypto` 端口（待 M0 实测同用户可解、换用户/换端点失败、损坏密文报错、Electron v10 前缀处理） |
| 单实例 | MyGo `RequestSingleInstanceLock`；备选自写 `CreateMutexW`+`FindWindow` | — ；[allan-simon/go-singleinstance](https://github.com/allan-simon/go-singleinstance) 1.0.0（2021-01-20；51★；MIT） | MyGo MIT / 备选 MIT | 备选库 5 年未动；`marcsauter/single` 已归档 | 是 | **用 MyGo 内置**，不引库 | 主进程（待 M0 实测）
| 数据根排他锁 | 自写 `LockFileEx`/`CreateFile` + PID 与创建时间校验（对齐设计 §3.2）；参考 [gofrs/flock](https://github.com/gofrs/flock) | flock **v0.13.2**（2026-12-16；777★） | BSD-3-Clause | 活跃、跨平台、仅 4 个未决 issue | 是 | 自写 20 行更贴合“规范化数据根为键”的语义；flock 可作备选 | 主进程 `internal/host`
| 命名管道 / 子进程 IPC | 设计采用**继承 stdin/stdout 管道 + 逐行 JSON 控制帧**，不需要命名管道；若未来需要，[Microsoft/go-winio](https://github.com/Microsoft/go-winio) | go-winio **v0.6.4**（2026-12-28；1093★） | MIT | 微软官方式维护、活跃（101 未决） | 是（Windows 纯 Go） | **暂不引**，保留候选 | 主进程（如 M1 发现 stdio 帧不够再评估）
| 原生 toast（可选） | [gen2brain/beeep](https://github.com/gen2brain/beeep)（封装 `go-toast`）/ [go-toast/toast](https://github.com/go-toast/toast) | beeep **v0.12.0**（2026-11-13；1782★）/ toast 无 tag（末次推送 2023-08-21；487★） | BSD-2-Clause / MIT | beeep 活跃、Windows 侧纯 Go（purego），但会带 dbus/systray 等跨平台依赖 | 是 | **先试 MyGo 通知气泡**；确实需要 WinRT toast 再引 beeep | 主进程（待 M0 实测通知是否需要点击聚焦、静默时段）
| 额外原生对话框（输入框、颜色、日历） | [ncruces/zenity](https://github.com/ncruces/zenity) | **v0.10.15**（2026-10-29；937★） | MIT | 活跃、纯 Go（purego 调 Win32） | 是 | 仅在 MyGo 对话框不足时引 | 主进程（待 M0）
| 进程/内存诊断 | [shirou/gopsutil](https://github.com/shirou/gopsutil) | **v4.26.11**（2026-12-28；11948★） | 见仓库（多许可，API 报 NOASSERTION） | 成熟活跃 | 是 | 可选，仅 M4 性能基线统计用 | 仅诊断构建（待 M0）
| WMI 查询 | `yusufpapurcu/wmi`（2024-01；170★）、`StackExchange/wmi`（2021，已归档） | — | MIT | 均已停更 | 是 | **不引**，无当前需求 | —

## 3. 文档预览解析

| 格式 | 方案 | 最新版本（2026-12） | License | 成熟度 / 活跃度 | 纯 Go | 建议 | 引入位置 |
| --- | --- | --- | --- | --- | --- | --- | --- |
| PDF 页渲染（首选） | Windows.Data.Pdf（WinRT）经 [saltosystems/winrt-go](https://github.com/saltosystems/winrt-go) 或 [go-ole/go-ole](https://github.com/go-ole/go-ole) 调用 | winrt-go 无 tag（2026-10-16；51★）；go-ole **v1.3.0**（2026-10-12；1333★；MIT） | 均 MIT | winrt-go 小而慢热（依赖 2022 年的 x/sys 伪版本，需评估与 v0.51 共存）；go-ole 成熟稳定 | 是（purego/COM） | **首选验证**：复用系统组件，零体积、支持中文字体；风险在 WinRT 绑定成熟度 | 独立预览进程（待 M0 实测多页/横竖混排/加密/缩放/启动开销）
| PDF 页渲染（备选） | [klippa-app/go-pdfium](https://github.com/klippa-app/go-pdfium) | **v1.22.0**（2026-12-16；396★） | MIT（PDFium 及传递依赖许可需另核） | 活跃（8 未决）；`go.mod` 要求 go 1.26.7，依赖 `wazero v1.12.0` + `hashicorp/go-plugin v1.8.0` + `samyfodil/wazy`，仓库无本地 C 文件 → WASM 路径纯 Go | 是（WASM），但**默认挂载宿主磁盘** | **仅在首选失败时启用**；必须验证禁挂载、禁网、内存上限（沿用既有结论） | 独立预览进程（待 M0）
| PDF 结构/文本（不渲染） | [pdfcpu](https://github.com/pdfcpu/pdfcpu) / [ledongthuc/pdf](https://github.com/ledongthuc/pdf) | pdfcpu **v0.16.4**（2026-11-02；8959★）；ledongthuc/pdf 无 tag（2026-12-09；635★） | Apache-2.0 / BSD-3-Clause | 均活跃；两者都不能把页渲染成位图 | 是 | 仅用于页数/元数据（pdfcpu）或文本抽取兜底，**不替代渲染** | 独立预览进程（待 M0）
| XLSX / XLSM | [xuri/excelize](https://github.com/xuri/excelize) | **v2.11.1**（2026-11-02 发布；21199★，末次推送 2026-12-29） | BSD-3-Clause | 最活跃的 Go 表格库；`go.mod` 要求 go 1.26.0，依赖 `x/crypto`、`x/image`、`x/net`、`x/text`、`richardlehane/mscfb`（OLE/CFB） | 是 | **采用**；仅用行迭代器，配解压/行列/内存上限 | 独立预览进程（待 M0 实测中文表名、日期、公式缓存、200×30 截断）
| XLS（BIFF8） | [extrame/xls](https://github.com/extrame/xls) | **v0.10.0**（2026-12-21；357★） | Apache-2.0 | 老库但 2026-12 仍有提交；仅 2 个未决 issue | 是 | **采用并加隔离**（API 旧、无上下文取消） | 独立预览进程（待 M0 实测中文与日期格式）
| XLS（备选） | [shakinm/xlsReader](https://github.com/shakinm/xlsReader) | v0.9.12（2024-04；119★） | **GPL-3.0** | 尚可 | 是 | **排除**（GPL 传染性） | —
| ODS | [AlexJarrah/go-ods](https://github.com/AlexJarrah/go-ods) 或自写 `zip`+`content.xml` 解析 | go-ods **v2.1.1**（2026-12-16；**13★**） | MIT | 新库、星数低、无长期证据 | 是 | **自写 ODS 读取器**（只读表/单元格，约 200 行），go-ods 作参考 | 独立预览进程（待 M0 实测 date-value/公式缓存/多表）
| DOCX / DOCM | 自写 OOXML 解析（`archive/zip`+`encoding/xml`：`w:p`/`w:r`/`w:tbl`/`w:drawing`）；参考 [gomutex/godocx](https://github.com/gomutex/godocx) | godocx **v0.1.5**（2025-08-11；277★；go 1.18、仅依赖 testify） | MIT | 写文档为主，读取能力有限；[nguyenthenguyen/docx](https://github.com/nguyenthenguyen/docx) v1.0（2024-07；619★，MIT）只做占位替换 | 是 | **自写解析**（设计 §3 已要求“转成 MyGo 文档块”）；godocx 仅作结构参考 | 独立预览进程（待 M0 实测标题/列表/表格/内嵌图/禁宏、禁远程资源）
| PPTX / PPTM | 自写解析（`p:sldSz`、`p:sp`、`a:t` run、`a:blip`）→ 生成 MyGo 绘制指令 | 无合适 Go 库 | — | — | — | **自研**，M0 先出 16:9/4:3 + 中文 + 图片三样例 | 独立预览进程（待 M0）
| 图片 | 标准库 `image/png|jpeg|gif` + [golang.org/x/image](https://github.com/golang/image)（webp/bmp/tiff 解码） | x/image **v0.49.0**（2026-12-09；556★） | BSD-3-Clause | 官方维护 | 是 | **采用**；HEIC/AVIF 无纯 Go 方案 → 走系统 WIC（COM）或标“不支持” | 主进程（MyGo 画）/ 预览进程（解码）（待 M0 实测透明图、大图、动图）
| 音频 | MyGo `audio` 包 | 随 MyGo v1.0.0-beta.18 | MIT | 见 §1 | 是 | **不引第三方**（`hajimehoshi/oto` v 无 tag、2026-11-14；`go-mp3` 已于 2023 归档） | 主进程
| 视频 | MyGo `ui/video`（系统媒体框架） | 随 MyGo | MIT | 见 §1 | 是（用系统解码器） | **不引第三方**；仅实测缺少编解码器时的错误页 | 主进程（待 M0 实测暂停/拖动/释放）
| 语法高亮 | MyGo `ui/syntax`；缺口补 [alecthomas/chroma](https://github.com/alecthomas/chroma) | chroma **v3.1.1**（2026-12-12；5111★）；模块路径 `github.com/alecthomas/chroma/v3`，go 1.25，仅依赖 `dlclark/regexp2/v2` | MIT（仓库 `COPYING` 为 MIT 式条款，GitHub API 报 NOASSERTION） | 非常活跃、事实标准 | 是 | **先用内置**；chroma 只在多语言覆盖不足时引，并固定版本 | 主进程（待 M0 语言覆盖比对）
| Markdown（备选） | [yuin/goldmark](https://github.com/yuin/goldmark) | **v2.2.1**（2026-12-28；5155★）；注意模块路径已变为 `github.com/yuin/goldmark/v2` | MIT | 活跃 | 是 | **不引**（MyGo 自带流式 Markdown）；仅在 docx→Markdown 转换等工具场景使用 | 构建期/工具（待 M0）
| 行内公式排版 | 自研 `InlineMath` 回调：TeX tokenizer + MyGo 文本度量/绘制（块级公式用 MyGo `Options.Math`） | 无可信库：[Luo-Studio/go-tex](https://github.com/Luo-Studio/go-tex)（2026-05；**2★**，许可 NOASSERTION）、[go-tex/tex](https://github.com/go-tex/tex)（**0★**，BSD-3） | — | 均不足以依赖 | 是 | **自研**，覆盖分式/根号/上下标（对齐现有 `web/js/math.js`） | 主进程（待 M0 实测与块级公式一致性）

## 4. HTTP / SSE 客户端

| 方案 | 最新版本（2026-12） | License | 成熟度 / 活跃度 | 纯 Go | 建议 | 引入位置 |
| --- | --- | --- | --- | --- | --- | --- |
| 标准库 `net/http` | 随 Go 1.27.5 | BSD-3-Clause | 官方 | 是 | **采用**：`Transport` 关代理、禁重定向、超时+`ctx` 取消、固定 `127.0.0.1:port` | 主进程 `internal/client` |
| 自写 SSE 读取器（约 150 行：只认 `data:`/`event:`/`id:`、多行 data 拼接、`\r\n\r\n` 分帧、8KB 帧上限、UTF-8 分块） | — | 自有 | 需自测 | 是 | **首选**：设计 §4 要求“只按本帧显式 ID 判定持久事件”，高层库的 LastEventID 语义与临时增量不兼容 | 主进程 |
| [tmaxmax/go-sse](https://github.com/tmaxmax/go-sse) | **v0.12.0**（2026-11-06 推送；534★） | MIT | 活跃（13 未决）；纯标准库实现 | 是 | **仍不直接采用高层 `Read`**（沿用既有结论），可作为分帧参考或仅用其 `sse.Decoder` 底层 | 主进程（待 M0 实测仅 ID 帧 / 持久帧紧接无 ID 临时帧 / 心跳 / 重连 / 超长帧） |
| [r3labs/sse](https://github.com/r3labs/sse) | **v2.10.0**（末次推送 2024-06-26；1052★） | **MPL-2.0** | 近两年半无提交、47 未决 issue | 是 | **排除**（停更 + MPL 文件级义务） | — |

## 5. 日志

| 方案 | 最新版本（2026-12） | License | 成熟度 / 活跃度 | 建议 | 引入位置 |
| --- | --- | --- | --- | --- | --- |
| 标准库 `log/slog` + `JSONHandler`/文本 handler | 随 Go 1.27.5 | BSD-3-Clause | 官方 | **采用**：stderr 走控制帧诊断、文件日志带版本与脱敏字段（设计 §3.3/§5） | 主进程 + 预览进程 |
| [lmittmann/tint](https://github.com/lmittmann/tint) | **v1.2.1**（2026-12-27；1383★） | MIT | 活跃、仅 1 未决 issue | 仅开发态人读输出使用（终端彩色 slog handler） | 开发构建（待 M0） |
| [natefinch/lumberjack](https://github.com/natefinch/lumberjack) | 稳定线 v2.2.1（末次推送 2024-08-05；5487★，102 未决）；v3.0.0-alpha | MIT | 稳定但维护放缓 | **暂不引**：会话/日期分文件 + 自写 20 行轮转与总额上限更贴合“日志走独立目录、默认脱敏” | 主进程（待 M0 需要按大小切割时再引） |
| [rs/zerolog](https://github.com/rs/zerolog) / [uber-go/zap](https://github.com/uber-go/zap) | v1.35.1（2026-12-14；12552★）/ v1.28.0（2026-09-16；24739★） | MIT | 成熟活跃 | **不引**：slog 已够，避免第二套日志接口 | — |

## 6. 更新检查

| 方案 | 最新版本（2026-12） | License | 活跃度 | 建议 | 引入位置 |
| --- | --- | --- | --- | --- | --- |
| MyGo `mygo.Updater`（签名发布、增量、回滚） | 随 v1.0.0-beta.18 | MIT | 与 MyGo 同步 | **首选**：与 `mygo build` 产物、NSIS 安装目录约定一致 | 主进程 |
| 自写 GitHub Releases 检查（`/releases/latest` + `Masterminds/semver/v3` 比较 + SHA-256 校验 + NSIS `/S` 静默安装） | semver **v3.5.0**（2026-12-29；1450★；MIT） | 自有 + MIT | semver 活跃 | 仅当必须复用现有 `scripts/build_portable.mjs` 产物与既有发布资产命名时使用 | 主进程（待 M0 实测离线/限流/校验失败降级） |
| [creativeprojects/go-selfupdate](https://github.com/creativeprojects/go-selfupdate) | **v1.7.2**（2026-12-17；161★） | MIT | 活跃（1 未决），但依赖重：go-github v93、gitea SDK、gitlab API、go-crypto、yaml、xz | 备选，非必要不引（会显著增大 go.sum 与体积） | 主进程（待 M0 体积对比） |
| [minio/selfupdate](https://github.com/minio/selfupdate) | v0.6.0（2025-10-21；938★） | Apache-2.0 | 稳定维护 | 只在需要“原子替换自身 exe + 哈希校验”时引；MyGo updater 已覆盖时不引 | 主进程（待 M0） |
| [rhysd/go-github-selfupdate](https://github.com/rhysd/go-github-selfupdate) / [inconshreveable/go-update](https://github.com/inconshreveable/go-update) | v1.2.3（2023-09；645★）/ 无 tag（2022-06；2268★） | MIT / NOASSERTION | 均已数年停滞 | **排除** | — |

## 7. 打包与资源嵌入

| 项 | 方案 | 版本/活跃度 | 建议 | 引入位置 |
| --- | --- | --- | --- | --- |
| 静态资源（图标 SVG、色值、字体、词法表） | 标准库 `//go:embed` | 官方 | **采用**；沿用 `docs/mygo-prototype/sync-design.mjs` 生成，不运行时解析 CSS/JS | 构建期 + 主进程 |
| 图标 / 版本信息 / manifest（.syso） | MyGo `mygo build` 自带；自建链可用 [josephspurrier/goversioninfo](https://github.com/josephspurrier/goversioninfo)（**v1.7.0**，2026-08-11，934★，MIT，0 未决）或 [akavel/rsrc](https://github.com/akavel/rsrc)（v0.10.2，2023-05-12，1376★，MIT）或 [tc-hib/go-winres](https://github.com/tc-hib/go-winres)（v0.3.3，2024-04-11，415★，0BSD） | 三库均可用，goversioninfo 最活跃 | **默认用 MyGo 内置**，三者在自建 build 链时按活跃度取 goversioninfo | 仅构建期 |
| 安装器（per-user、无需管理员、文件关联、URL scheme、卸载项） | MyGo `mygo build`（NSIS） | 随 MyGo | **采用**；保留现有便携包/发布资产命名要求时与旧脚本并行核对 | 仅构建期（待 M0 实测无 Node 环境真机安装与升级/回滚） |
| 便携包（exe + 私有 Node 运行时 + 技能 + 许可） | 自写打包脚本（对齐 `scripts/build_portable.mjs` 白名单） | — | **自研**：禁止打入数据根、密钥、Electron dist、`web/vendor` | 仅构建期 |

## 8. 明确排除的候选

| 库 | 原因 |
| --- | --- |
| [unidoc/unioffice](https://github.com/unidoc/unioffice) v2.17.0（4951★，API 报 NOASSERTION） | AGPL-3.0 / 商业双许可，闭源分发需购买授权 |
| [fumiama/go-docx](https://github.com/fumiama/go-docx)（2025-05；307★） | **AGPL-3.0** |
| [shakinm/xlsReader](https://github.com/shakinm/xlsReader) | **GPL-3.0** |
| [mattn/docx2md](https://github.com/mattn/docx2md) v0.0.13（2026-07；770★） | **仓库无许可证文件**，不可分发 |
| [r3labs/sse](https://github.com/r3labs/sse) | MPL-2.0 且 2024-06 起停更 |
| [gen2brain/webp](https://github.com/gen2brain/webp) v0.6.4 | 已归档；`x/image/webp` 已覆盖解码 |
| [hajimehoshi/go-mp3](https://github.com/hajimehoshi/go-mp3)、[StackExchange/wmi](https://github.com/StackExchange/wmi)、[marcsauter/single](https://github.com/marcsauter/single) | 已归档 / 停更，且分别被 MyGo `audio`、x/sys+自研、MyGo 单实例覆盖 |
| [getlantern/systray](https://github.com/getlantern/systray) v1.2.2（2024-07-03；3733★；114 未决）、[energye/systray](https://github.com/energye/systray) v1.0.3（2026-01-31；187★）、[fyne.io/systray](https://github.com/fyne-io/systray) v1.12.2（2026-12-06；373★） | 三者 Windows 侧均为纯 Go（本地 `.c/.m` 只在 Linux/macOS），但 MyGo 自带托盘 → **均不引**；若将来确需，选最活跃的 fyne.io/systray |

## 9. 待 M0 实测清单

1. **x/sys v0.51.0 + 自研 Job Object**：10 次启停无孤儿；子工具（Playwright/MCP）不继承控制句柄；杀树后端口释放。
2. **DPAPI 自研封装**：同用户解密、换用户/换端点失败、损坏密文报错、清除标记使旧值不可复活；与 Electron safeStorage 密文（`v10` 前缀）互通性结论。
3. **MyGo 单实例聚焦**：第二实例参数转发、最小化恢复、托盘驻留时的聚焦行为。
4. **SSE 自写读取器**：仅 ID 帧、持久帧后紧跟无 ID 临时帧、心跳、重连 `Last-Event-ID`、UTF-8 跨块、8KB 以上帧、2,000 条回放。
5. **PDF**：Windows.Data.Pdf（winrt-go/go-ole）与 go-pdfium v1.22.0 的页渲染质量、中文、启动开销、内存、整包体积对比；go-pdfium 的禁挂载/禁网验证。
6. **OOXML/ODF 自研解析器**：DOCX（标题/列表/表格/内嵌图，禁宏）、PPTX（4:3/16:9、中文、图片、跨页顺序）、ODS（date-value、公式缓存）；损坏与超大文件上限。
7. **excelize v2.11.1 + extrame/xls v0.10.0**：中文表名、日期、公式缓存、200×30 截断、解压炸弹与临时目录限制。
8. **公式**：MyGo `Options.Math` 块级渲染与自研 `InlineMath` 的行高、基线、混排断行；对照现有 `web/js/math.js`。
9. **MyGo `ui/syntax` 覆盖度**：把 99 条扩展名规则映射到内置 lexer，列出缺口后再决定是否引 chroma v3.1.1。
10. **通知与音频/视频**：托盘气泡是否满足“任务完成/待审批”提示；MP3/AAC/FLAC 与 MP4/H.264 播放、缺少编解码器的错误页、暂停/拖动后的资源释放。
11. **打包与更新**：`mygo build` NSIS 安装器与现有便携包白名单/资产命名的差异；`mygo.Updater` 与 GitHub Releases 自写检查二选一后的升级/回滚演练。
12. **体积与依赖预算**：逐个记录 `go list -m all` 增量与整包体积（excelize、xls、go-pdfium、winrt-go、chroma 各自单独开关），未达标先按组件归因。
