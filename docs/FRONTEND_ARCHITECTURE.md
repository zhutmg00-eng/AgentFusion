# AgentFusion 原生前端架构（Go + MyGo）

本文件说明 `native/` 桌面前端怎么分层、数据怎么流、有哪些可复用组件、令牌怎么用、新增一个界面按什么步骤写、截图测试怎么跑。规则的出处：[DEV_CONVENTIONS.md](DEV_CONVENTIONS.md)（依赖、MyGo 编码、测试）、[DESIGN_TOKENS.md](DESIGN_TOKENS.md)（令牌全表）、[UI_RESTRAINT.md](UI_RESTRAINT.md)（克制化规律与取舍）。本文写于 ui-polish-2 第 2 轮（2026-12-31），基于 MyGo v1.0.0-beta.18（`ui-polish-2-b19` 分支验证过 beta.19）。

## 1. 分层

```text
cmd/agentfusion/        入口：数据根、单实例、窗口（Mica + 自绘标题栏）、偏好持久化，装配 app.Root
internal/app/           控制器层：唯一能做 I/O 的前端层。Controller 持有 client、事件流、请求代次，
                        把服务端快照投影成 views 的纯数据，经主线程回投写进 views.Model
internal/client/        协议层：HTTP / SSE / DTO / 错误映射（对齐 DESKTOP_PROTOCOL.md），不认识视图
internal/state/         纯状态：快照归并、请求代次（Generation）、去重、回合增量；无 UI、无 I/O
internal/views/         视图层：views.Model（信号）+ 各界面视图函数 + Actions 回调表；不 import
                        host/client/state/protocol，不做网络、文件、进程 I/O
internal/components/    设计系统：主题与全部令牌（颜色、间距、字阶、圆角、阴影、动效）+ 可复用小件
internal/host|platform|prefs|protocol  宿主进程、Win32、偏好文件、控制帧（与前端渲染无关）
```

依赖方向只能向下：`cmd → app → {views, client, state}`，`views → components`，`components → mygo`。`views` 与 `client` 互不认识：控制器负责把 `client` 的 DTO 映射成 `views` 的类型（`app/mapping.go`、`app/settings_sections.go` 里的 `xxxOf` 函数）。

### 1.1 views 包内的文件职责

| 职责 | 文件 |
| --- | --- |
| 视图模型（纯数据 + 信号） | `model.go`（`Model` 结构与通用更新方法）、`model_task.go`（项目、任务状态、块、审批）、`model_files.go`（文件、上下文占用）、`model_session.go`（会话摘要 / 详情、连接状态）、`model_input.go`（思考强度、检查器标签、草稿）、`model_stream.go`（流式块追加 / 封口 / 发布）、`model_pages.go`（页面导航、回顾、复盘候选）、`artifacts_model.go`（产物页模型与纯函数）、`settings_state.go` / `settings_types.go`（设置快照） |
| 回调表 | `actions.go`：视图向外发出的全部动作（`On*`）与按需加载器（`Load*`），由 app 注入；缺省的动作不渲染入口 |
| 骨架 | `shell.go`（标题栏 + 拖动区）、`workbench.go`（左栏 + 内容 Layer + 中栏页面切换）、`sidebar.go`、`inspector.go` |
| 会话 | `session_header.go`、`chat_timeline.go`（自然对话行模型 + 行视图）、`timeline.go` / `phases.go` / `chunks.go` / `parallel.go`（阶段、分块、并行卡片的纯函数与小视图）、`approval.go`、`composer.go`、`longtext.go`、`recap.go`、`dialogs.go`、`markdown_options.go` |
| 页面 | `newtask.go`、`review.go`、`artifacts.go` / `artifacts_card.go` / `artifacts_project.go`、`preview.go` / `document.go` / `document_pdf.go` |
| 设置 | `settings.go`（弹窗骨架、导航、共用行件）+ 每个分区一个文件：`settings_model.go`、`settings_approval.go`、`settings_subagents.go`、`settings_skills.go`、`settings_memory.go`、`settings_extensions.go`、`settings_automation.go`、`settings_about.go` |
| 视图私有令牌 | `form_tokens.go`：只被单个视图用的尺寸与过渡（弹窗宽高、预览尺寸、左栏角标内缩…）；第二个使用方出现时上移 components |

## 2. 数据流与信号规则

```text
服务端 ──SSE/HTTP──▶ client ──DTO──▶ app.Controller（后台协程：解码、合批、代次判定）
                                          │  c.postToMain(func(){ … })   ← 唯一的写入口
                                          ▼
                                    views.Model（信号，主线程）
                                          │  属性里读信号 = 订阅
                                          ▼
                                    视图函数（只运行一次，结构变化用 Show / For / Dynamic）
                                          │  用户操作
                                          ▼
                                    Actions.On*（主线程）──▶ Controller.actionXxx ──▶ go func(){ client… }
```

规则（违反任何一条都会被测试或 `go tool mygo vet` 抓到）：

1. **信号属于主线程。** 后台协程里不 `Get`、不 `Set`、不调 `Model` 的写方法；读完数据后 `c.postToMain(func(){ … })`（视图里是 `a.post`）回投。协程里需要读当前值时用 `Peek`。守卫测试：`app/mainthread_guard_test.go` 与 `views/mainthread_guard_test.go`（AST 扫描 `go` 语句体）。
2. **控制器先判代次再回投。** 每类请求有一个 `state.Generation`（`gen`、`artifactsGen`、`recapGen`…）：发请求前 `Next()`，回来后 `Stale(gen)` 为真就丢弃，避免旧响应覆盖新页面。
3. **合批在控制器做。** 流式文本按 16–33 ms 合批后 `publish()`；审批、急停、终态优先；`Post` 只保证同帧合并，不负责业务节流。
4. **视图不做 I/O。** 视图需要外部数据时调 `Actions` 里的加载器（`LoadPreview`、`LoadArtifactThumb`…），在协程里等结果，再 `a.post` 回填。
5. **懒加载由视图发起、控制器去重。** 例：产物首页只在切到「类型」分组或开始搜索时调 `OnNeedAllArtifacts`，控制器按首页代次只读一次（首页分组还没到就先记账）。
6. **Model 的方法都在主线程调用**（事件回调、`Post` 回投、入口装配）。视图里事件回调读值用 `Peek`，属性绑定里用 `Get`。
7. **清理。** 订阅与定时用 `ui.OnCleanup` / `ui.NewAsync` / `c.After`；跨视图共享的状态放信号或 Model，不放组件级 memo。

## 3. 组件清单（`internal/components`）

| 类 | 组件 | 用在 |
| --- | --- | --- |
| 主题 | `ApplyFluent(c, follow) *Themer`、`FluentLight/Dark/Themes`、`TooltipLook` | 根视图装一次 |
| 字阶 | `Caption`、`CaptionStrong`、`BodyText`、`BodyStrong`、`BodyLarge`、`Subtitle`、`Title`、`Mono`、`MonoSmall`、`Muted`、`SectionLabel`；属性包 `TitleText`、`SubtitleText`、`BodyLargeText`、`BodyStrongText`、`BodyPlainText`、`MetaText` | 一切文字；页面标题 28（`Title`），弹窗 / 分区标题 20（`Subtitle`） |
| 按钮 | `ButtonOf(kind, label, icon, onClick)`：`ButtonStandard / ButtonAccent / ButtonSubtle / ButtonDanger / ButtonDangerStrong`；快捷 `Button`、`AccentButton`、`SubtleButton`、`DangerButton`、`DangerStrongButton`、`IconButton`、`RoundButton` | 一屏最多一个 Accent；`DangerStrong` 只给紧急停止 |
| 状态 | `StatusDot` / `DynamicStatusDot` / `QuietDot` / `DrawDot`、`QuietStatus` / `DynamicQuietStatus`（= `Status` / `StatusBadge`）、`Glyph` / `DynamicGlyph` / `DrawGlyph`、`Badge`、`Tag`、`MetaCount`、`CountBadge`、`ProgressBar` | 8 DIP 点 + 灰字；失败 / 异常字是 `FailedTextColor` |
| 反馈 | `InfoBar` / `DynamicInfoBar` / `InfoMessage`、`EmptyState`、**`EmptyStateCompact`**、`LoadingTiles` | 空 / 加载 / 错误态（§3.1） |
| 布局 | `Card`、`Panel`、`SettingsCard`、`Expander` / `InlineExpander` / `Chevron`、`Drawer`、`Rule` / `VRule`；属性包 `CardSurface`、`CardInteractive`、`WashSurface`、`ListRow`、`ListRowSelected` / `RowSelected`、`SelectedAccent`、`HRow`、`InputSurface` + `InputFocusRing` | 卡片、列表行、输入盒 |
| 选择 | `Segmented`、`SelectorBar`、`TextSegmented`、`SearchField` | 分段、思考强度、搜索 |
| 图库 | `GalleryGrid`、`GalleryCard`、`GalleryTile`、`GalleryPaper` + **`GalleryPaperText`**（底部渐隐的纸片文字列）、`GalleryName`、`GalleryMeta`、`GroupHeader` / `GroupTitle` | 产物页；任何「卡片网格」 |
| 时间轴 | `Stepper`、`RailRow`、`FoldRow`、`StepRow`、`StepDetailText`、`Lanes` / `SplitLanes`、`MotionApprovalPage`、**`DurationDivider`** | 会话时间轴与并行卡片、回合耗时 |
| 丰富化（ui-rich） | `PillTabs`、`OptionRow`、`PageDots`（`components/rich.go`，DESIGN_TOKENS §14） | 左栏分段、提问卡 |
| 图标 | `Icon(name, size, tint)`、`FileIcon(name)`、`NavigationIcon`、`AppMark`、`IconSVG` | 线框为主；用户图标 / logo 不改 |
| 光效 | `AmbientLight`、`NewEffects` / `EffectsLevels` | 新对话首屏，可降级 |

### 3.1 空 / 加载 / 错误态

- **页面级**（中栏整页、对话空、审阅队列空）：`EmptyState(icon, title, desc, actions)`——56 DIP 浅底圆 + 单色线框图标 + 半粗标题 + 灰字说明 + 至多两个标准按钮，居中。
- **窄处**（侧栏、设置分区里的列表、检查器、预览弹窗、对话加载中）：`EmptyStateCompact`——同一语言收小一档（36 DIP 圈、13 / 12 字），圈底用半透明 `SubtleColor`，在 Mica、Layer、卡片上都看得见。
- **图库加载**：`LoadingTiles(label, n)` 静止占位卡，不闪烁不循环。
- **错误**：写清原因并给「重试」，不误报为空（产物页 `EmptyState(IconWarn, "没能读取产物", …, 重试)`；就地错误用设置里的 `inlineMessage`）。
- 标题是短句、不带句号；说明一句话，可带句号以外的标点。卡片里一行的「暂无数据」（检查器、审阅卡）保留 `Muted`，那是值的占位而不是空状态。

## 4. 令牌使用规则

1. **视图里不写色值、不写魔法数。** 颜色只用 `components.*Color`；间距用 `Space*`（4 基准 + 半档 `Space2XS 2 / SpaceXSPlus 6 / SpaceSPlus 10`）；文字优先用字阶属性包（`BodyPlainText`、`CaptionText`/`MetaText`、`ReadingText`、`HeadingText`… 见 DESIGN_TOKENS §13），只调字号时用 `FontSize*`、行高用 `LineHeight*`，字重用 `WeightRegular/Medium/Strong`（不用 `s.Bold`），数字叠 `NumericText`；圆角用 `Radius*`；阴影用 `Shadow*`。0 与 1（发丝线宽、无边距）不算魔法数。`views/tokens_guard_test.go` 禁止视图里出现色值字面量（`TestViewsUseColorTokens`）、数字字面量的字号 / 行高 / 字距和 `s.Bold`（`TestViewsTypeTokens`）。
2. **单视图专用尺寸**放 `views/form_tokens.go` 并命名、写一行注释；出现第二个使用方就上移 components（例：`SettingsCardMinHeight` 本轮上移）。
3. **动效只用 motion 令牌与属性包**：`MotionAppear`、`MotionExpand`、`MotionDrawer`、`MotionFade`、`MotionStatus`、`MotionInteractive` / `MotionRow` / `ListRow` / `CardInteractive`（悬停 / 按下）、`TrInteractive`、`TrOption`、`TrFocusHalo`。不在视图里拼时长；新增过渡在 `components/motion.go` 定义。减少动效由引擎统一处理（Pose / Position / Size 立即到位，颜色与透明度仍过渡），不写分支；不使用 `OnFrame` / `Loop` / 无限动画。
4. **状态颜色只画状态**：点、单色警示图标、失败节点、失败 / 异常字（`FailedTextColor`）；按钮不用状态色实底。
5. **焦点**：鼠标聚焦只加深描边（`InputEdgeColor`），键盘焦点由 2 DIP 强调色环（`FocusRingWidth`）承担。
6. **字体**只用字体栈常量（`FontUI`、`FontLatin`、`FontMono`），禁用 `""` 与 `"monospace"`。见下面「字体注册」。

### 4.1 字体注册

- 三个族随包（`components/fonts/*.ttf`，go:embed）：Inter（拉丁、数字）、Fusion Sans SC（汉字与中文标点，Noto Sans SC 子集，可变字体 wght 400–600）、JetBrains Mono NL（代码）。文件清单、来源、许可证与子集脚本见该目录 `README.md`，字阶见 DESIGN_TOKENS §13。
- **注册只在一个地方、只做一次**：`cmd/agentfusion/main.go` 在建窗口前调 `components.RegisterFonts()`（内部 `sync.Once`；MyGo #4224 没有注销接口，不按文档 / 视图动态注册）。失败只记日志，字体栈尾部的 Microsoft YaHei UI / Consolas 兜底。
- 视图不认识族名，只用栈：`FontUI = "Inter, Fusion Sans SC, Microsoft YaHei UI"`（也是 `Theme.Font` 与 Markdown 字体）、`FontMono = "JetBrains Mono NL, Consolas, Fusion Sans SC, Microsoft YaHei UI"`。Windows 上 MyGo 把每个栈做成一个缓存的 DirectWrite 回退对象。
- 截图与视图测试调用同一个 `RegisterFonts()`（`views/shots_test.go` 的 `registerShotFonts`），不再从 `AF_FONT_DIR` / 系统目录借字体：**截图 = 真机**。`components/fonts_test.go` 守卫注册成功与栈里没有泛型族。

## 5. 新增一个界面的写法

1. **先定数据。** 在 `views` 里加纯数据类型（字段可比较），需要变化的放进 `Model` 的信号（或页面自己的 `XxxModel`）。比较函数写成纯函数（`xxxEqual`），给 `ui.NewMemoFunc` 用。
2. **定动作。** 在 `actions.go` 的 `Actions` 里加 `OnXxx func(...)` / `LoadXxx func(ctx, ...)`，写清何时调用与是否可缺省；视图对 nil 动作不渲染入口。
3. **写视图。** 新文件 `views/<界面>.go`，文件头一行说明职责。视图函数只运行一次：结构变化用 `ui.Show` / `ui.For`（必带 key）/ `ui.Dynamic`，属性里读信号。只用 components 的小件和令牌；空 / 加载 / 错误态用 §3.1 的组件。
4. **接控制器。** 在 `app/` 里写 `actionXxx`：主线程先取值（`Peek`）→ 加锁取 client 与代次 → `go func(){ 请求；Stale 判定；c.postToMain(写 Model) }()`。DTO → 视图类型的映射放 `mapping.go` 或对应的 `*_sections.go`。在 `Controller.Actions()` 里登记。
5. **测试。** 视图用 `ui.NewTester`（虚拟时钟，禁止 sleep），断言 `HasText` / `AccessNamed` / `Stats()`；控制器用 `httptest` 假服务端 + `waitFor`。动效类交互断言 600 ms 内静止、之后 0 帧。改了已有断言要在测试里写理由。
6. **截图。** 把新界面加进 `TestShotsPolish`（明暗各一张），亲自看图（对齐、溢出、截断、层级、暗色对比）。
7. **验证。** `native/` 下：`go test ./...`、`go vet ./...`、`go tool mygo vet`、`GOOS=windows GOARCH=amd64 go vet ./...`、`go build ./cmd/agentfusion`、`gofmt -l .` 为空。

## 6. 截图测试

```bash
cd native
export PATH=/workspace/tools/go/bin:$PATH GOFLAGS=-mod=mod GOPROXY=off
AF_SHOTS_DIR=/path/to/shots go test -count=1 -run TestShotsPolish ./internal/views/
```

- 只有设置 `AF_SHOTS_DIR` 时写文件，文件名 `pNN-<界面>-<light|dark>.png`（1320×860，窄窗 1040×700）；断言只检查主内容在场，不比像素。
- 字体样张：`go test -run TestShotsTypeSpecimen ./internal/views/`（同样受 `AF_SHOTS_DIR` 控制）出 `specimen-light/dark.png`，每级字阶一行中英混排。分数 DPI 用 `AF_SHOTS_SCALE=1.5`。
- 覆盖：对话阅读 / 聚焦 / 提示气泡、运行中会话与步骤详情、并行卡片、回顾卡、新任务（空 / 带待办）、审阅队列、设置八个分区、产物页（首页、项目页、空、全量、按类型、搜索无结果、搜索、窄窗、加载），以及 ui-rich 的 p29–p33（思考行与耗时分隔线、提问卡、左栏按项目、左栏搜索、新对话首屏标志，`views/shots_rich_test.go`）。
- 行为不变的重构用「逐像素对比前后两套截图」验收（Python + PIL `ImageChops.difference(...).getbbox()` 为空）；本轮的文件拆分与令牌收口就是这样验证的。
- 绘图测试串行跑（#4856）。旧的 `TestShots*` / `visual_shots_test.go` 是早期轮次的对照图，保留不删。

## 7. 原生文档预览

产物弹窗、文件检查器和审阅卡共用 `documentPane`。文本仍由 Markdown 和源文视图显示。二进制文件只传递标识、文件名、版本、大小和可用的内容哈希，视图不直接读取路径。

- **取数**　`client.PreviewStream` 通过带鉴权的回环 HTTP 读取产物的 `/api/artifacts/:id/raw?version=N`，或读取会话文件的 `/api/sessions/:sid/artifacts/:fid/raw`。产物使用实际返回的可用版本，文件名优先取该版本的路径。服务端提供哈希时，客户端在显示或写入前复核 SHA-256。会话文件只核对大小。
- **PDF**　Windows x64 下，`internal/pdf` 为每份打开的 PDF 在数据目录创建程序临时副本。用一次性 AppContainer 身份启动，零网络能力，只给程序副本及其目录读取和执行权限。Job Object 限制为单进程、512 MiB，关闭作业时终止进程。Windows 管理独立的应用容器配置目录，正常关闭时删除配置和副本。沙箱初始化失败直接显示原因。
- **进程通信**　仅继承管道句柄。辅助进程从管道读取文件字节，用 Windows.Data.Pdf 内存流渲染，只回传页数、尺寸和 RGBA 像素。每次读写限时 25 秒。主进程校验帧大小，单页至多 600 万像素、最长边 4096 像素。最多 10000 页。虚拟列表在可见范围上下各预取一页，单份文档的位图缓存按最近使用顺序淘汰，预算 96 MiB。缩略图只读 16 MiB 以内的文件，最多同时处理两份。
- **DOCX**　`internal/office` 按正文顺序处理段落、标题、常用编号、表格及 PNG、JPEG、GIF 内嵌图。预览不还原 Word 页眉页脚、分页、精确字体和复杂编号。
- **PPTX**　按演示文稿的关系顺序翻页，使用幻灯片尺寸、母版与版式占位框、组合坐标、文本和图片。图表、SmartArt、表格等显示占位。主题、动画、裁剪和复杂绘图效果不保证还原。
- **解析边界**　预览原文件上限 64 MiB。Office 包只在内存中读取，拒绝外部关系、XML 指令及不规范路径，不执行宏。限制为 4096 个归档项、单项 16 MiB、实际读取解压总量 64 MiB、20 万 XML 元素和 2000 万已解码图片像素。PPTX 最多 500 张。
- **用户操作**　解析失败、旧格式或未支持的格式显示原因、格式与大小。「另存为」在用户选择的目录中流式写临时文件，校验通过后重命名，不受预览大小限制。「用默认应用打开」仅在点击后创建副本，退出时尝试清理。常用文档、媒体和压缩包保留格式，其他扩展名使用 `.bin`，防止直接运行程序或脚本。外部应用的宏和网络策略由用户的系统管理。内置预览不启动 Office。

在 Windows 项目根目录运行以下命令，验证实际发布程序可在沙箱中收发页面。设置 `AF_SHOTS_DIR` 可额外保存四种弹窗测试图。

```powershell
npm run build:native
$env:AF_TEST_DESKTOP_EXE = (Resolve-Path .\AgentFusion.exe).Path
Set-Location native
go test -count=1 ./...
go vet ./...
go tool mygo vet
```
