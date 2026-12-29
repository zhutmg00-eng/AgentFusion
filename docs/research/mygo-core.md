# MyGo v1.0.0-beta.18 核心能力调研

面向 `docs/MYGO_DESKTOP.md` / `docs/MYGO_REUSE.md` 的选型验证。基线：`github.com/egoist/mygo` tag `v1.0.0-beta.18`（commit `3770faa`，2026-12-28，MIT，9043 stars）。

**证据与口径**

- 已核实：完整 clone 该 tag 的源码树（4901 个文件，含 `docs/`、`docs/ui/`、`ui/`、`apptest/` 等），下文路径均可按
  `https://github.com/egoist/mygo/blob/v1.0.0-beta.18/<path>` 打开；行号/标题来自实际读到的文件。本机实测 `go version go1.27.5 windows/amd64`。
- 已核实：`main` 相对 beta.18 仅领先 9 个提交（无 beta.19；最新 release 就是 beta.18），见 §6。
- 已核实：GitHub 上 110 个 open issue，§6 引用的 issue 号为实际标题/正文。
- 推测：标注“推测”的条目是基于源码/文档结构做的工程判断，未经运行验证。

---

## 1. 版本与平台基线

| 项 | 结论 | 依据 |
|---|---|---|
| Go | `go.mod` 要求 **go 1.27.3**；docs 写“Go 1.27 or later” | `go.mod`、`docs/getting-started.md`（已核实，本机 1.27.5 满足） |
| cgo | **不需要**。直接依赖全是纯 Go：`purego`、`go-text/typesetting`、`x/image`、`x/net`、`x/sys`、`x/text`、音频解码器、`zstd`、`circl`、`rpm`。CLI 默认 `CGO_ENABLED=0` | `go.mod`、`README.md`、`docs/distribution.md#platforms`（已核实） |
| OS/架构 | `darwin/universal|arm64|amd64`、`windows/amd64|arm64`、`linux/amd64|arm64`，另有 iOS/Android | `docs/distribution.md#platforms`（已核实） |
| 系统组件 | **原生 UI 不依赖任何系统运行库**：Windows 不需要 WebView2（README 与 `docs/getting-started.md` 明确“Native UI needs nothing more”）。WebView2 只在窗口显示网页时才加载 | `docs/ui/windows.md#no-webview`、`docs/getting-started.md`（已核实） |
| Windows 渲染 | **Direct3D 11**，无可用 GPU 驱动时退到 **WARP**（软件）；界面经 DirectComposition 上屏；文本用 **DirectWrite**；GPU shader 编译产物在仓库内（`internal/gpu/d3d11`） | `docs/ui/rendering.md`、`docs/architecture.md`（已核实） |
| 其他平台渲染 | macOS/iOS Metal、Linux Vulkan（无 GPU 设备时用自研 CPU 光栅 `internal/raster`，不用 lavapipe）、Android OpenGL、浏览器 WebGL2 | `docs/ui/rendering.md`（已核实）。注意 `docs/ui/README.md` 写“Linux 用 OpenGL”，与 `rendering.md` 冲突，以 `rendering.md` 为准 |
| 渲染开关 | `MYGO_GPU=0` 强制 CPU；`MYGO_FRAME_STATS=1|N` 打印慢帧；`MYGO_UNCAPPED=1` 关闭帧同步（Windows 走 tearing swapchain） | `docs/ui/rendering.md`（已核实） |
| 最低系统 | 文本/窗口代码路径大量出现 Windows 10 / 11 分支；Windows 11 22H2 才有 Vibrancy、Win11 才有 snap layouts | `docs/architecture.md`、`docs/ui/windows.md`（已核实）；Windows 8/7 未承诺（推测：不支持） |
| 打包 | `mygo build` 产出 `App.exe` + 文件目录 + NSIS 安装包 `*-setup-*.exe`；`resources` 随包；`mygo doctor` 检查环境 | `docs/distribution.md`（已核实） |

---

## 2. 应用模型

**启动/退出（已核实 `docs/app.md`）**

- `mygo.App.Run()` 必须在主 goroutine；Windows 存在之前（`WhenReady` / `OnReady`）不能建窗口。`App.SetName/SetVersion/SetMenu/Theme.SetSource` 等必须在 `Run` 之前；剪贴板、对话框、通知、托盘、`Theme.IsDark/Preferences` 等在 `Run` 之前调用会 **panic 并指明调用名**。
- 事件：`OnReady`、`OnActivate(bool)`、`OnDidBecomeActive/OnDidResignActive`、`OnWindowCreated`、`OnWindowAllClosed`、`OnBeforeQuit(e)/OnWillQuit(e)`（`e.PreventDefault()` 可取消，`e.SessionEnding` 时不可取消——**此时不能用对话框或 goroutine，需同步落盘**）、`OnQuitCanceled`、`OnQuit`。
- `App.Quit()`、`App.Exit(code)`、`App.Relaunch(args...)`（换参数重启，Windows 也生效）。SIGINT/SIGTERM 与 `Quit` 同路径，第二次信号立刻退出。
- 所有 MyGo API 任意 goroutine 可调（内部转到主线程并等待）；事件回调在主线程、**必须短**；绑定方法每次调用独占 goroutine，可以阻塞。

**单实例（已核实）**：`App.RequestSingleInstanceLock()` 为 false 表示已有实例（其命令行已转发），`App.OnSecondInstance(func(args []string, workingDir string))` 收到；锁持续到进程结束（含 `Run` 返回后的清理），崩溃/被杀由系统释放。**已知弱点**：锁与 socket 放在“仅当前用户可达”的目录，取不到时 **记日志并返回 true（退化为不多实例）**。

**窗口（已核实 `docs/windows.md#options`、`docs/ui/windows.md`）**

- 零值 `WindowOptions` = 可见可缩放 800×600 居中；尺寸单位 DIP。常用：`Title/Width/Height/X/Y/Position/Min|MaxWidth/Min|MaxHeight/Hidden/StateKey/Frameless/TitleBarStyle/HideWindowButtons/Transparent/Vibrancy/CornerRadius/BackgroundColor/Opacity/AlwaysOnTop/SkipTaskbar/AutoHideMenuBar/Parent/Modal/Panel/Content/CapturePage 支持` 等约 40 项。
- 原生 UI：`Content: ui.View(fn)`，视图在 `NewWindow` 返回之后运行一次（可安全引用窗口变量）；**首帧即显示**（Windows 上首帧前不进可视树）；`win.CapturePage()` 返回 PNG。
- 自绘标题栏：`TitleBarHidden` + `c.TitleBar()`（`Height/Left/Right/Bottom/ControlsLeft/ControlsRight`）+ `Element.DragWindow()`；自定义最大化按钮加 `Element.MaximizeButton()` 才有 Win11 snap 布局。**默认建议用系统标题栏**（与 MYGO_SCREENS 一致，原生支持）。
- 状态持久化：`StateKey` → 用户数据目录 `window-state.json`（位置/尺寸/最大化/全屏，Windows 额外记像素值），**这是框架唯一内置的持久化**。
- 多窗口天然支持（每个窗口可各自原生 UI 或网页）；`mygo.CurrentWindow()`、`App.OnWindowCreated`。

**资源 / 字体 / 偏好（已核实）**

- 目录：`App.Path(PathUserData|PathCache|PathLogs|PathResources|PathTemp|PathExe|... )`，`App.SetPath` 可覆盖（测试隔离用）。Windows 下 user data 是 `%AppData%\<Name>`。
- 字体：`ui.RegisterFont(ttfOrOtfBytes, "Inter")`（`go:embed`）、`ui.FontFamilies()`；**无注销 API**（issue #4224）。文本由系统引擎排版（Windows=DirectWrite），默认字体是系统 UI 字体，其他文种回退系统字体。
- **没有通用偏好/KV 存储**：主题与窗口布局需自研，写进 `App.Path(PathUserData)` 下自己的版本化文件。`appfile.go` 只是 Windows 上“文件被占用时重试 renames/reads”的内部助手，不是偏好 API。
- 密钥：`mygo.Secrets`（Windows=**Credential Manager**）：`Set(key, []byte)`；单条 ≤ `MaxSecretSize`(2560) 字节、key ≤256 字节；以 app `identifier` 作 service，`Secrets.Service("MyApp")` 可与另一个程序（如用 keytar 的 Electron）共享；**Windows 上同用户的其他程序可读**（已核实 `docs/native.md#secrets`）。

**托盘/菜单/对话框/通知（已核实）**：`mygo.NewTray`（Windows 读 tooltip 作可访问名）、`mygo.NewMenu` + `App.SetMenu`（Windows 有菜单栏、role 项、加速键、图标）、每个元素的 `ContextMenu`、`mygo.Dialog.Open/Save/Message/Error`（`Parent`、`Filters`（扩展名/MIME/`image/*`）、`DestructiveButtons`、`CheckboxLabel`）、`mygo.NewNotification(...).Show()`（Windows 为气泡；`NotificationsSupported()` 判断）、`mygo.GlobalShortcut`、`App.SetBadgeCount`、Windows JumpList、`App.OnOpenURL/OnOpenFile` 深链与文件关联。

---

## 3. UI 能力清单（`ui` 及子包，全部已核实于 `docs/ui/` 与源码）

**核心（`ui`，约 254 个非测试源文件）**
- 布局：`Column/Row/Box`（Flexbox）+ `Grid`（`s.Columns(s.Tracks(s.Fr(1),...))`）、`Split`、`ScrollView`、`Toolbar`、`Sidebar`、`Tabs`、`Breadcrumbs`、`Collapsible/Accordion`、`Form`、`Inspector`。样式属性在 `style` 包（`import s "github.com/egoist/mygo/style"`），`s.Of(...)` 复用，状态 `s.Hover/Pressed/Focused/Disabled/Checked` 均为属性。
- 文本：`Text/Textf`（绑定）、富文本 `Span`（含 `InlineObject` 内联对象，可用于行内公式/图标）、`Link`、`EditableText`、选择与复制（跨 block 的 `Selectable` 容器）。
- 输入：`TextInput`（单行）、`TextArea`（多行，**默认 Ctrl+Enter 提交**——与 `MYGO_SCREENS` 记录的“会话需单独实现 Enter 发送”一致）、`NumberInput/DecimalInput/SearchField/ComboBox/Autocomplete/TokenField/ShortcutRecorder/Checkbox/Switch/Radio/Select/Slider/RangeSlider/Stepper/Rating`。
- 集合：`List`（虚拟化，`key`/`row`、`Select/SelectMany`、`FollowEnd/FollowAnimation/HoldPlace/AtEnd/ScrollToEnd`、`Header`、`MoveAnimation`、`RowLabel/OnActivate`、行内 `r.Index/Selected/Focused/Element`）、`Table`（虚拟化 + 列宽拖拽/排序/冻结/行头/单元格选择与编辑）、`Tree`、`Outline`、`GridView`。
- 浮层与反馈：`Dialog/DialogFor`、`AlertDialog`、`Popover`、`Tooltip`（`TooltipDelay` 默认 0.6s）、`PreviewCard`、`Toast`（`c.Toast/c.AddToast/c.ToastAction`）、`Progress/Spinner/Meter/Badge`、`Menu`（系统菜单或自绘）、`Command`（见下）。
- 图片与绘图：`Image`（位图/SVG）、`Icon`（着色 SVG）、`Avatar`、`Video`、`Element.Draw`（`ui.Painter`，路径/渐变/图像/文本）、`ui.Shader`、变换与过渡（`transforms.md`、`transitions.md`、`motion.md`，跟随 Reduce Motion）。
- 其它：`Calendar/DateInput/DateRange/TimeInput/ColorPicker/FindBar`。

**`ui/markdown`（`docs/ui/markdown.md`）**：`markdown.View(src, *Options)`（完成态）/ `markdown.Stream(src, done, *Options)`（流式）。
- 解析器是独立包 `ui/markdown/parser`（零依赖）：CommonMark 0.31.2 全部 652 例 + GFM 表格/任务列表/删除线/自动链接/alert/脚注/**数学**；对 CJK 放宽 `*`/`~~` 判定（`**结论。**后文` 正常加粗）。`Parse/Append/Edit`、`SetStreaming`、扩展 `ExtDollarMath/ExtFrontmatter/ExtTagFilter`。
- 流式增量：按块开头位置做 key，**追加只重解析末尾未闭合块**；未闭合语法按“最可能的完成态”显示（`**bol`、未闭合 code span、`$$x_i`、pending link）；`Reveal` 控制节奏（`ByWord` 默认，另有 `ByCharacter/BySentence/ByLine/ByParagraph/AtOnce`，`CatchUp` 默认 250ms，`Fade` 300ms，Reduce Motion 或负 `Fade` 关闭）；`ViewElement.Revealed()` 供“回答完成后再显示时间/操作”。
- 代码块：`ui/syntax` 做逐行高亮（**37 种语言**，含 Go/JS/TS/JSON/YAML/Shell/Python/Rust/C/C++/Java/Kotlin/Swift/Ruby/PHP/SQL/HTML/CSS/Markdown/Diff/Dockerfile/Makefile/TOML/XML…），按 32 行分块增量；自带语言标签与 Copy 按钮；`Options.Code/CodeBlock` 可替换（示例用 mermaid 渲染）。
- **数学**：默认只把 TeX 当代码显示；`Options.Math` 渲染**块级**公式、`Options.InlineMath` 返回 `InlineObject`——**排版引擎要自研或接外部库**（与 `MYGO_REUSE.md` 的判断一致，已核实）。
- HTML/图片安全：裸 HTML 默认按文本显示（明确为“回答不能藏内容”），`Options.HTML` 才渲染；**图片必须提供 `Options.LoadImage func(url string) (ui.ImageSource, error)`，否则不加载远程图片**（`FileImages` 提供本地文件加载器）——正好满足“禁用远程图片自动加载”。`OnLink` 可完全接管外链策略（默认只开 http/https/mailto，其余忽略）。
- 其它 API：`OnTask`（任务勾选回调，自带行号）、`Resolve`（@提及/#引用）、`CodeLink`（行内代码变链接）、`Anchor`+`Slug`（标题锚点）、`PreserveLineBreaks`（聊天式换行）、`ShareSelection`（配合外层 `Selectable` 做跨消息选择）、`Menu/LinkMenu/Preview/LinkIcon/LinkColor`、`Theme`（可覆盖字体/颜色/行高/表格/代码块配色）。无障碍：list/table/checkbox/image/代码块角色齐全。

**`ui/editor`（`docs/ui/code-editor.md`、`diff-viewer.md`）**：Zed 风格代码编辑器：`editor.NewBuffer(src)`、`State`、`editor.View(st)`，多光标、折叠、软换行、查找替换、补全、hover、诊断、inlay hints、行间 block、补丁解析、`LanguageFor("main.go")` 自动选语言（`ui/syntax`，37 种，可自定义）、只绘制视口行（百万行可编辑）。**只读差异**用 `editor.DiffState{Old, New, Editable:false}` + `editor.DiffView(diff)`（`DiffSplit`/`DiffUnified`、词级内联 diff、折叠未变行）；`>10,000 行或 >1MB` 自动移出主线程（`Comparing()` 可观察）。**满足 `MYGO_REUSE.md` 的“只读统一对比”需求**。

**`ui/chart`**：`chart.NewLinear/NewBand` 等标度、`Nice/Ticks`、`chart.Plot(chart.Axes{...}, fn)`、marks（元素，可挂 Tooltip）、线/面积/饼/环、堆叠、降采样、指针+键盘选择、大范围/带符号数据、阈值着色。**没有内置配色与主题**（BYO 样式），有 a11y 角色。

**`ui/command`**：`command.NewState()` + `command.Palette(state, items, cb)`；子序列匹配（大小写不敏感、多词、前缀/连续加分），**CJK 直接可用无需音译**；↑↓/PgUp/PgDn/Enter/Esc/点击；结果用虚拟 `List` 渲染；`State.Width/Height/Label/Placeholder/EmptyText`；模态对话框的无障碍结构完整。

**`ui/video` + `ui/video` 播放器**：`ui.Video(*ui.VideoPlayer)` 返回 `*ui.ImageElement`。`ui/video` 包用系统媒体系（Windows = **Media Foundation `IMFMediaEngine`** + DXVA，纹理转到自己的 D3D 设备），支持 MP4/MOV H.264+AAC 全平台、HLS、WMV/AVI 视系统而定（文档有完整矩阵）；另有纯 Go `ui.NewGIFDecoder/NewAPNGDecoder` 和可插拔 `ui.VideoEngine`。画中画、系统播放器、逐帧读取（`Reading frames`）均有。

**`audio`（根包）**：纯 Go 混音 + 各平台输出，`audio.DecodeSound/OpenStream`，Ogg Vorbis/MP3/AAC/FLAC 解码子包。仅在做提示音/语音时才需要。

**拖放/剪贴板**（`ui/drag-and-drop.md`、`input.md`）：窗口内值拖拽（排序）、**文件从资源管理器拖入**（`tt.DragFiles/DropFiles` 可测）、向外拖出、`c.WriteClipboard/WriteClipboardThen`、`c.Clipboard()` 支持多格式（`Formats/Data/SetData`）；根包 `mygo.Clipboard` 支持文件列表、格式协商、剪贴板变更监听（`clipboard_watch_test.go`）。

**主题与深色模式**：默认每个窗口用 `ui.LightTheme()/DarkTheme()` 跟随系统；`c.SetTheme/SetThemes/Theme()`；`mygo.Theme.IsDark/SetSource(ThemeLight|Dark|System)/OnUpdated`；`Theme.Preferences()` → `Accent/ReduceMotion/ReduceTransparency/HighContrast/TextScale/Pointer/AnyPointer`，窗口自动跟随（强调色、高对比边框、文本放大）；`Animate` 自动尊重 Reduce Motion。**“可完全自定义 Paper 双主题”已核实可行，但 20 个调色板 token + 圆角/间距/字体是一个整体 Theme 结构，需对齐现有 41 组明暗色值。**

**缩放/DPI**：`c.SetZoom(z)`（0.25–5，内容按 1/z 布局再放大绘制，字形保持锐利，指针/文本输入/无障碍/右键菜单全部跟随）、`c.Zoom()`、`c.Scale() Reader[float32]`（每 DIP 的设备像素，跨屏移动即更新）、`Theme.Preferences().TextScale`。测试可 `tt.SetScale/SetZoom`。

**IME**：`TextInput`/`TextArea` 自动接入系统输入法；自绘编辑器用 `Element.TextClient/TextInputClient`；`ui.Tester.Compose(s, caret)` 可测预编辑。Windows 相关历史问题（#1030 Esc 提交未转换文本、#1896 退出崩、#2910 想默认半角）均已 closed（已核实 issue 状态）。

**可访问性**：`Label`（也是 Tester 的查找键）、`Key`（自动化插件跨进程键）、约 40 个 `Role*`、状态与属性、`c.Announce`；无障碍树**只辅助技术请求时才构建**，平时零成本。

---

## 4. 线程 / 状态模型（已核实 `docs/ui/views.md`、`data.md`、`rendering.md`）

- **视图只运行一次**（1.0 起 retained + signal；`docs/ui/migration.md` 记录从“每帧重建”的整体迁移）。属性既接受值，也接受信号/memo/函数，每个动态属性 1 个 binding，只订阅上次读到的信号。
- 结构变化必须显式：`ui.Show/For/Dynamic/DynamicOn`；`For` 按 key 复用行，`ForStore` 保留行内状态（焦点/光标/滚动）。
- **信号属于主线程**。事件处理器在主线程运行，其写入**成批**：处理器返回后统一生效，下一帧前跑完一次；`ui.Flush()` 强制提前。`Post` 的回调同理——**一帧内的多次 Post 只绘制一次**，这是“增量合并”的天然手段（文档原话：“a burst of them paints once”）。
- 后台协程：`c := ui.Current()` 先取上下文 → `go func(){ ... c.Post(func(){ sig.Set(v) }) }()`。**在协程里 `Get` 也是不安全的**（会让主线程同时运行的代码订阅到该信号，稍后 panic）；`docs/ui/views.md` 明确要求开工前取值或放进 `Post`。开发构建会打印出错行、inspector 的 Issues 列出、`mygo vet` 能静态查一部分。
- 取值语义：`Get` 只在 binding/memo/effect/Watch.compute 里建立订阅，其他位置（处理器、`Post`、测试）等于读一次；`Peek` 显式只读一次。误在视图体里 `Get` 会被报告（`tt.Untracked()` 可断言）。
- 取消/去抖：`ui.NewAsync(source→key, fetch(ctx,key))`——key 变化或组件卸载即 `cancel` 并丢弃迟到结果；配 `ui.Loading/Errored/ui.IsPending/Refresh`。定时用 `c.After(d, fn)`（返回 cancel，tester 用虚拟时钟推进）。
- 副作用与清理：首推 `ui.Watch(compute, apply)`（compute 跟踪、apply 不跟踪且可写信号），`ui.Effect`（只读），`ui.OnCleanup` 停订阅。**memo 属组件**，组件消失后 memo 停更（开发构建报 `DisposedMemos`，tester 可断言）——跨视图共享必须放信号/store。
- 性能约定：视口外不挂载（`List/Table/Tree/GridView/editor`）；`Dynamic` 越小越好，否则任何被读信号都重建内部全部节点（`tt.Remakes()` 可断言）；`NewSelector/NewSet` 让选择态只唤醒 2 行。
- **推测**：`Post` 队列无文档化的容量/背压上限，也没有“合并相邻同源文本”的内建器；AgentFusion 需要在客户端层自己做 16–33ms 合批 + 队列满则标脏刷新，并在 M0 用 100 增量/秒压测确认队列行为。

---

## 5. 测试

**`ui.NewTester(view, w, h)`（`docs/ui/testing.md`，已核实）**——无窗口、单测速度。
- 输入：`Click/ClickAt/ClickCount/RightClick/Hover/MoveTo/Press/Release/Drag/Scroll/Wheel/Pinch`、`FingerDown/Move/Up`、`DragFiles/DropFiles/DragData/DropData`、`Key/KeyPress/KeyRepeat`、`Type`、**`Compose`（IME 预编辑）**、`Command("copy"|"bold")`、`Menu/ChooseMenuItem`、`SetSystemMenus`。
- 窗口状态：`Resize/SetScale/SetZoom/SetDark/SetPreferences/SetReduceMotion/SetLocale/SetWindowActive/SetWindowHidden/SetTitleBar/SetVibrancy/SetRegion`。
- 断言：`Texts/HasText/HasExactText/Find/Checked/Focused/Cursor/OpenedURLs/Clipboard/WebViewAt`；**`AccessByRole(role,name)/AccessNamed/AccessAll/Announcements/Alerts`（可访问名称、角色、状态、Bounds）**；`Stats()`：`Frames/Made/Measured/Arranged/Shaped/Painted/Reused/Moved/Bindings/Restyled`（**可精确断言“某操作不新建节点、只重排 1 段文本”**）；`Untracked/OwnedWrites/StaticEffects/StoreWrites/DisposedMemos/Remakes`（开发期错误可断言）。**没有直接的“节点总数”断言，用 `Stats().Made` 计数**。
- 时间：虚拟时钟（默认 `Unix(1_000_000,0)`，`TesterOptions.Now` 可改），`Frame()/Advance(d)/Now()/Animating()/FrameRequested()/Timers()/NextTimer()`；**禁止 sleep**。
- 并行：共享信号图，`t.Parallel` 时先 `ui.TakeTurn(t)`。
- 起始设置：`ui.NewTesterWith(view,w,h, ui.TesterOptions{Dark, ReduceMotion, Preferences, FontRendering, Now})`。

**渲染截图（已核实）**：`tt.Image()` 返回 `*image.RGBA`（CPU 渲染最后一帧）；`ui.Render(view, w, h, scale)` 单帧 CPU 位图；`ui.RenderDraw(w,h,scale,fn)` 可任意 goroutine 并发；`ui.NewRecorder(view, opts)` 逐帧离屏（GPU 或 CPU）编码视频（`plugins/render` 即用它）；真实窗口用 `win.CapturePage() []byte`(PNG)。`ui/golden` 包用于图像基线。**推测**：`RenderDraw/Render` 在并发时与 `ui.ShapeText` 的 DirectWrite 路径存在竞态（#4856），截图类测试建议串行或单协程。

**`apptest`（`apptest/apptest.go`、`docs/native.md#testing`，已核实）**——测“应用与系统的接线”，不是视图：
- `TestMain` 里 `os.Exit(apptest.Run(m))`（把 `App.Run` 跑在主 goroutine，用 fake backend）。
- `AnswerOpen/AnswerSave/AnswerMessage` 应答对话框；读 `Dialogs()`；`Notifications()/ClickNotification(id)/ClickNotificationAction/FailNotifications`；`Badge()`；`OpenedURLs()/Revealed()/Trashed()/Launches()/NewProcess()/Windows()`；`Reset()` 清状态。
- **无显示环境的真二进制**：`apptest.Install()` 放在 build-tag 的 `init()` 里（配 `plugins/automation`），App.Run 照常跑、按 60Hz 请求帧、**不需要显示服务器**；`plugins/automation` 通过 socket 用 `Label`/`Key` 跨进程驱动真实窗口（`secrets/左键` 等）。`apptest` 不得进发布构建。

---

## 6. 已知坑与硬限制

以下均**已核实**（issue 号可在 github.com/egoist/mygo/issues/<n> 打开）：

**对我们影响最大**

1. **长 Markdown 回复放进虚拟列表**（issue **#1471**，open）：(a) 一条回复=一行，`markdown.View/Stream` 未进视口即构建**全部** block——25KB 文档（149 个 block）常驻堆 **+10.5 MB**，而只渲染首屏是 +1.0 MB；(b) 共享选择在行被回收后丢失（拖动/Shift 点击/复制的两端若不在场即清空，`ui/textselection.go` 查不到就丢），`docs/ui/text.md` 自己建议“整篇选择请用普通滚动容器”，与 `markdown.md` 推荐的“聊天用 List”互相矛盾。**beta.18 未提供议题中提议的 `markdown.Parts` 分段 API**（源码无此符号）。
2. **`ui.RegisterFont` 无法注销**（#4224，open）→ 只能启动时注册固定字体，不能按文档/内容动态加载字体。
3. **Windows DirectWrite 并发整形竞态**（#4856，open）：多协程 `ui.RenderDraw`/`ui.ShapeText` 与整数的 PPEM 相关竞态。
4. **Windows 多窗口不共享 D3D11 纹理/字形上传**（#4857，open）→ 多窗口各自上传，内存/时间放大。
5. **跨不同缩放比的显示器时无法把屏幕 DIP 映射到窗口内容**（#4234，open）：多屏混合 DPI 下的定位/悬停换算要自己绕。
6. **Windows 无障碍角色的词是英文**（#4580，open）：`toggle switch`/`heading` 等角色词在中文界面里仍为英文。
7. **Windows 触控板滚动在待机后卡死**（#4386，open，DirectManipulation tick 用了 `time.NewTicker`）。
8. **markdown 表格宽度固定**（#4675，open）：既不撑满也不适配宽视图。
9. **Flexbox 布局性能**（#615，open）：13 个基准里 mygo 比 Taffy/Yoga 快，但比最快的 Rust 引擎慢 1.5–5×；超大节点树（数千非虚拟化元素）仍要按 §3 的 count budget 约束。相关 open：#1599（每帧代价）、#2950/#3445（绘制/多核）。
10. **Windows Vibrancy 窗口首帧更慢**（#3162，open，约 200ms，阻塞在 GPU/DirectComposition 设备）；不打算用 Vibrancy 即可规避。
11. **文档内部不一致**：Linux 图形后端（`ui/README.md` 说 OpenGL，`rendering.md` 说 Vulkan）。我们只交付 Windows，影响是文档可信度。
12. **1.0 仍是 Beta 且 API 变动频繁**：beta.18 一个版本含约 60 个 PR；`main` 上已有返回类型变更（`FindBar` → `*FindBarElement`、`TimeInput` → `*TimeInputElement`）、`Enter/Space` 与浮层快捷键、UIA 表格单元格、`keepstate` 指针 等 9 个提交。**固定 tag + 升级必须跑完输入/列表/预览/打包测试**这一条已在设计中，调研确认有必要。
13. **纯美学/工程约束**：Windows 未做 Direct3D 12（#4248 仍 open）；`SetActiveAppearance` 用私有 API（仅 macOS 风险）；`glass/lottie/terminal/updater` 都是插件而非核心。
14. **历史已修复但需回归的项**（closed）：中文/日文 IME 在 Windows 的行为（#1030、#1896、#2910）、Windows 中文字重不一致（#1454、#1479）、DirectWrite 假粗体失真（#4599）、跨字体组合符号虚线圆圈（#4671）、`ui/editor` 软换行中文行溢出（#1576）、CJK 词导航/`Reveal.ByWord` 把无空格中文当整词（#668）、Markdown 静态视图每块分配信号导致堆放大（#4083）。**中文排版“默认可用”有据可查，但必须用我们自己的 1,730 字子集字体与真实样本重测。**

**推测/需注意**：`ui.List` 的 `FollowEnd` 与“用户上滚时不抢回位置”语义已在文档中明确（`AtEnd/HoldPlace`），但 1,000 条历史 + 并发子代理 + 100 增量/秒的组合仍需 M0 压测；`c.Post` 的队列上限与背压无文档（见 §4）。

---

## 7. 与 `docs/MYGO_DESKTOP.md` 的匹配度

**A. MyGo 原生直接覆盖（无需自研）**

| 设计需求 | MyGo 能力 |
|---|---|
| 单实例 + 第二实例聚焦、退出时清理 | `RequestSingleInstanceLock` + `OnSecondInstance`（注意 §2 的退化分支，需自备数据根锁兜底） |
| 系统标题栏、1320×860、最小 1040×700、窗口位置记忆 | `WindowOptions{Title,Width,Height,MinWidth,MinHeight,StateKey}`、`window-state.json` |
| 菜单、上下文菜单、托盘、文件对话框、通知、全局快捷键 | `mygo.NewMenu/App.SetMenu`、`ContextMenu`、`NewTray`、`Dialog`、`NewNotification`、`GlobalShortcut` |
| 深色/浅色跟随系统 + 自定义双主题 + 高对比/减少动效/文本缩放 | `c.SetThemes(light,dark)`、`ui.Theme`、`c.Preferences()`、`Animate` |
| 缩放 100/125/150/200% 与 DPI | `c.SetZoom/Scale()`（`TextScale` 另算） |
| 中文 IME（含组合期屏蔽发送） | `TextInput/TextArea` 自动 IME；组合期需自己在 `OnKey/OnSubmit` 判 `c.TextInputState()`/自建 TextClient |
| 读屏/可访问名称 | `Label/Role/Announce` + UIA（注意 #4580） |
| Markdown 完成态/流式、代码高亮+复制、表格、任务列表、外链策略、禁远程图片、禁裸 HTML | `markdown.View/Stream` + `ui/syntax`（37 语言）+ `Options.LoadImage/OnLink/HTML` |
| 只读差异（审批前展开变更） | `editor.DiffView` + `DiffState{Editable:false}`，大文件自动下后台 |
| 长会话/消息列表（1,000 条） | `ui.List`（虚拟化 + `FollowEnd/AtEnd/HoldPlace`） |
| 命令面板、用量图表、数据表 | `ui/command`、`ui/chart`、`ui.Table` |
| 轻提示/确认/弹出层/Esc 逐级返回/焦点回收 | `Toast`、`AlertDialog`、`Dialog`、`Popover`、`overlays.md` 的焦点与 Esc 规则 |
| 剪贴板（含复制反馈、多格式）、文件拖入 | `c.Clipboard/WriteClipboardThen`、`mygo.Clipboard`、文件拖放 |
| 视频/动图预览、媒体停止与释放 | `ui/video`（Windows Media Foundation）+ `ui.Video` + GIF/APNG 解码器 |
| 无窗口回归测试 + 真机截图 | `ui.NewTester`（含 `AccessAll/Stats/Untracked`）、`tt.Image()`、`win.CapturePage()`、`apptest` |

**B. 必须自研或引入外部库**

1. **TeX 数学排版**（`Options.Math`/`InlineMath` 只是回调；默认显示 TeX 源码）。候选：Go 的 KaTeX 布局移植或预渲染，M0 定案。
2. **应用偏好持久化**（主题、布局、检查器开合、导航、待审批计数快照）——自己写版本化 JSON 到 `App.Path(PathUserData)`；MyGo 只有 `window-state.json`。
3. **凭据端口**：`mygo.Secrets`（Windows Credential Manager）单条 ≤2560 字节，**不足以直接承载 Electron `safeStorage` 密文**（格式不同、尺寸不可控）。需按设计做 DPAPI 适配器 + 版本化键 + 显式清除标记；`Secrets.Service()` 是兼容旧 keytar 值的唯一可能通道，`safeStorage` 值需实测（推测：多数情况要求重新输入）。**这也说明 `MYGO_DESKTOP.md` §3 的凭据方案无需修改。**
4. **HTTP/SSE 客户端、进程管理（Job Object）、管道协议、单实例+数据根锁**：MyGo 不含，全部自研 Go 代码。
5. **文件格式解析**：PDF/Office/图片/音频解码器（Excelize、PDFium 等），与 MyGo 无关，走独立受限进程。
6. **增量的客户端合批策略**（16–33ms 合并同源文本、队列满则标脏刷新）——`Post` 只提供“同帧合并”，合并窗口与优先级要自己做（推测：这是 §4 需要压测的部分）。
7. **`Reduce Motion`/高对比下输入光晕动画**：`motion.md` 有基础设施，但“1 DIP 窄边、5.6s 一周、隐藏即停帧”这类具体动效要自己实现并靠 `Stats().Frames` 断言。

**C. 风险与 M0 必验清单（按优先级）**

1. **长 Markdown 回复的内存与选择**（#1471）：决定“一条回复是否会吃 10MB”——M0 用 25–100KB 真实回复样本测常驻堆、增量帧耗时、跨消息选择；若不可接受，需自研分段方案（按 block 分组 + 保留 `ShareSelection` 语义）或改用普通 `ScrollView` + 分页加载。
2. **中文输入 + 长流**：用我们的 Fusion Sans SC 子集字体，在 100/125/150/200% 缩放下测长流增量（`Reveal` 默认 `ByWord` 对流式中文的分词效果、CatchUp/Fade）、`Untracked()` 必须为空、`Remakes()` 不增长。
3. **IME 组合期与 Enter 语义**：`TextArea` 默认 Ctrl+Enter 提交，会话要 Enter 发送，需验证组合期不误发（`Tester.Compose` 可回归）。
4. **多屏混合 DPI（#4234）与多窗口 GPU 开销（#4857）**：若产品要同时开主窗+预览窗，测两窗口的显存/上传开销。
5. **字体注册**：一次性注册 3 个字重（常规/半粗/等宽），确认 `FontFamilies()` 首次调用开销与回退表现（#4224 不可卸载 → 不要按文档加载字体）。
6. **Windows 无障碍**：#4580 角色词英文——读屏验收清单需临时接受或自研覆盖；测 UIA 树（`AccessAll` 只能测 MyGo 侧，真机需 Narrator/NVDA）。
7. **截图/基线**：#4856 竞态 → 截图测试串行化。
8. **升级演练**：beta.18 → 下一个 tag 跑全量 `go test ./...`、`go vet ./...`、`mygo vet`，并核对 §6-12 列出的 API 变动。
9. **打包**：`mygo build -platform windows/amd64` 产物 + NSIS 安装包，与 `scripts/build_portable.mjs` 的白名单/校验/卸载留数据保持一致；确认未引入 WebView2（`-tags mygo_nowebview` 还能再省约 500KB），并用进程/文件审计确认没有创建 WebView 或加载 HTML。
10. **`mygo build` 与 go.mod 固定**：`go.mod` 必须钉住 `v1.0.0-beta.18`，并保留 `go.sum`；本机 `proxy.golang.org` 不通需 `GOPROXY=https://goproxy.cn,direct`（构建环境要求，非 MyGo 限制）。

**结论**：beta.18 的能力面足以覆盖 `MYGO_SCREENS.md` 的绝大部分界面需求（原生控件、Markdown 流式与高亮、虚拟列表、表格、图表、命令面板、差异视图、视频、IME、可访问性与无窗口测试都已到位），主要缺口集中在**数学排版、长回复在虚拟列表中的内存与选择（#1471）、凭据适配、偏好持久化**四处，其中 #1471 是唯一可能改变 `MYGO_SCREENS.md` “消息时间线用 `ui.List`”这一实现选择的框架级风险，应在 M0 优先量化。
