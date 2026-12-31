# AgentFusion 移植时要保留什么，哪些能力可以复用

[整体设计](MYGO_DESKTOP.md) · [界面验收清单](MYGO_SCREENS.md) · [原型](mygo-prototype/main.go) · [测试](mygo-prototype/main_test.go)

保留用户已经学会的操作、信息顺序和反馈节奏。优先使用仓库中已有的图标、字体、数据和行为测试。通用控件优先从锁定版本的 MyGo 选取，第三方库只补具体缺口。每次接入都用同一批会话、文件和交互样本验证效果。

![原生深色工作台正在流式输出](mygo-prototype/stream-dark.png)

## 1. 体验对应表

下表中的“已验证”限于模拟数据与 MyGo 无窗口测试，不能代表真实 SSE、输入法和显卡表现。

| 现有成果与依据 | 原生做法 | 当前证据或仍需验收的部分 |
| --- | --- | --- |
| [Paper 双主题](../web/refine.css) | 从 41 组明暗色值生成自适应颜色，左栏 236、检查器 296 DIP。正文使用留白，状态用文字和小圆点，工具行用细线穿起，操作按钮只在需要时强调 | 原型可切换主题。1040、1160、1320 三种宽度通过操作测试。窄屏抽屉、缩放和高对比需另测 |
| [字体](../web/app.css) | ui-typography（2026-12-31）起改为随包 Inter 4.1 + Fusion Sans SC（Noto Sans SC 2.004 子集，通用规范汉字表 8105 字 ∪ GB 2312，可变 wght 400–600）+ JetBrains Mono NL，`components.RegisterFonts` 启动时注册；原型的 1,730 字 Fusion Sans SC 与 IBM Plex 不再使用 | 子集脚本 `native/internal/components/fonts/subset_fonts.py`，许可证同目录。合计约 6.0 MB；罕用字回退 Microsoft YaHei UI。详见 DESIGN_TOKENS §13 |
| [Daydream 图标](../web/js/icons.js) 与 [文件映射](../web/js/ui.js) | 保留 30 个线性、30 个实心和 20 个文件 SVG，按需解析一次。沿用 99 条扩展名规则及 10 类着色，另测 README、Dockerfile、OpenAPI、无扩展名和大小写 | 80 个 SVG 可解析，99 条映射有图形和颜色。实际显示 Markdown、Python、CSV、JSON。图标始终伴随文字或可访问名称 |
| [输入框光晕](../web/refine.css) | 仅执行中绘制 1 DIP 窄边。5.6 秒转一周、3.6 秒呼吸，跟随主题。隐藏时停止请求重绘，减少动效时静止。只在绘制阶段读取时钟 | 单测中 1 秒 30 帧、0 新节点、0 次重新排列。各自稳定后观察隐藏、减少动效、等待审批三个状态，每种 5 秒无新增帧。未模拟原 CSS 的入场延迟和模糊滤镜 |
| [文字增量与滚动](../web/js/app.js) | `markdown.Stream` 原生按字揭示，仅新内容淡入 260 ms，示例每 90 ms 送一段，真实请求应根据积压合并。保留底部约 140 DIP 的跟随阈值，上滚后不得抢回滚动位置 | 已测部分正文、完成态、停止与重播。1,000 条记录的独立列表用例累计构建 26 行。原型短对话用滚动容器，长列表接入、视口恢复、历史消息不重复淡入仍待真实回放 |
| [工具与子代理时间线](../web/js/app.js) | 原顺序显示正文、工具、子代理，各行左侧状态与动作，右侧耗时，详情按需展开。工具使用 toolCallId，子代理使用 run_id，保持用户折叠选择 | 原型有可展开的模拟工具记录和子代理。接入后需测并发、异常色、人工折叠不被刷新覆盖、统计行中模型和缓存用量一致 |
| [思考与富文本](../web/js/thinking.js) | 仅对服务明确提供的可展示字段分区，输出中可收起，结束后自动折叠并可重开。代码块保留语言、复制、高亮与横向滚动 | 待实现。现有 [数学公式](../web/js/math.js) 可排版分式、根号和上下标。MyGo 此版本默认显示 TeX 源码，块级可接 `Options.Math`，行内公式需独立验证。不能据“支持 Markdown”宣称等价 |
| [审批与草稿](../src/approval.js) | 批准、拒绝和审批来源持续可见。原生差异视图按需打开，停止保留草稿。禁止从普通模型文本生成授权按钮 | 用例已覆盖展开差异、拒绝、一次允许、预览、验收、重置和停止。真实多作用域审批、过期、前台一次授权与组合输入待联调 |
| [任务文件](../web/js/preview.js) | 预览器复用同一套图标和交付物身份，预览与下载同源；Markdown 打开原文，PDF 缩放、表格限制、媒体停止等沿用[格式验收表](MYGO_SCREENS.md) | 原型可看示例 Markdown。其他格式仍为选型阶段，不能把仅下载算作等价 |

### 查看改动的边界

![审批前按需展开原生只读差异](mygo-prototype/changes.png)

复用 MyGo `editor.DiffView` 做只读统一对比。原型的拟写入文本与预览共用同一常量。真实接入时由服务提供受权限约束的变更摘要及旧版本标识，审批绑定请求 ID、目标、版本和拟写入内容。文件变化后服务应使旧审批失效并重新请求。若缺少可靠的前后内容，显示实际参数和“无法生成差异”。对大文件、二进制、敏感内容先做权限与体积限制，不把完整内容塞进 SSE 或日志。

## 2. 社区资源选择

> 2026-12-29 复核：[DEV_CONVENTIONS.md](DEV_CONVENTIONS.md) §2.6 的资源登记表与 [research/](research/) 为准。MyGo beta.18 已内置单实例、托盘、通知、自更新、Windows 打包、音频/视频、语法词法与文件监听，下表中已被内置覆盖的候选不再引入；lobe-mygo / onevra 停留在 v0.10.0（0.x 立即模式），只能参考交互。

对照 [MyGo v1.0.0-beta.18](https://github.com/egoist/mygo/tree/v1.0.0-beta.18) 评估。未实际接入的候选仅做了上游文档或源码核对，尚无构建兼容承诺。

| 需求 | 资源及许可 | 选择与验证方式 |
| --- | --- | --- |
| 消息、文字、列表、绘制、差异 | MyGo MIT · [Markdown](https://github.com/egoist/mygo/blob/v1.0.0-beta.18/docs/ui/markdown.md) / [列表](https://github.com/egoist/mygo/blob/v1.0.0-beta.18/docs/ui/list.md) / [差异](https://github.com/egoist/mygo/blob/v1.0.0-beta.18/docs/ui/diff-viewer.md) | 已接入原型或验证用例。采用内置增量渲染、可视行、只读对比和测试器，避免再维护一套排版、对比和虚拟化算法 |
| 字体工具链 | [FontTools](https://github.com/fonttools/fonttools/tree/4.60.1) MIT / [Brotli](https://github.com/google/brotli/tree/v1.1.0) MIT | 已用作构建工具，成品无需 Python。保留两份 SIL OFL 和原字体名，未引入第三方在线字体服务 |
| 用量、导航、文件 | MyGo MIT · [ui/chart](https://github.com/egoist/mygo/blob/v1.0.0-beta.18/docs/ui/chart.md)、[ui/command](https://github.com/egoist/mygo/blob/v1.0.0-beta.18/docs/ui/command-palette.md)、[表格](https://github.com/egoist/mygo/blob/v1.0.0-beta.18/docs/ui/table.md) | 优先试用图表降采样、键盘查找、表格选取。保留现有配色和快捷键，只有真实数据确有需求时才增加入口 |
| 复杂 UI | [Lobe MyGo](https://github.com/lobehub/lobe-mygo/blob/main/go.mod)、[Onevra](https://github.com/oneo-dev/onevra/blob/source/v0.2026.19/source/go.mod)，项目代码 MIT | 查阅时前者主分支与后者 0.2026.19 均依赖 MyGo v0.10.0。可参考模型选择、复制反馈、快捷键、键盘焦点。先用独立模块编译单控件并测试当前 Beta，避免整包替换主题。Onevra 模块路径和仓库组织名不同 |
| 缺失图标 | [Lucide](https://github.com/lucide-icons/lucide/blob/main/LICENSE) ISC，含 Feather MIT 声明 | 仅缺少对应 Daydream 图形时补单个 SVG，统一视觉重量和网格，保留两类声明。当前示例全部用原有图形。对外分发前核实 Daydream 原始授权或自有来源 |
| 工作簿 | [Excelize v2.11.1](https://github.com/xuri/excelize/tree/v2.11.1) BSD-3-Clause | 优先验证 XLSX / XLSM 行迭代、中文工作表、日期和公式缓存。读取时限制解压、临时目录、行列和内存，XLS / ODS 需另选。仅在独立预览进程引入 |
| PDF | Windows.Data.Pdf 优先，[go-pdfium v1.22.0](https://github.com/klippa-app/go-pdfium/tree/v1.22.0) 封装 MIT | 比较页渲染、中文字体、启动开销和体积。上游提示 WASM 方案默认挂载磁盘，不能直接用于不受信任的输入。验证禁挂载、禁网和内存上限，另核实 PDFium 及传递依赖许可 |
| SSE 传输 | [go-sse v0.12.0](https://github.com/tmaxmax/go-sse/blob/v0.12.0/event.go) MIT | 暂不直接采用高层 `Read`。它的 LastEventID 会沿用上一帧的值，本项目的临时增量没有 ID。候选适配必须通过仅 ID 帧、持久事件紧接无 ID 临时事件、心跳、重连、UTF-8 分块和超长帧测试，防止丢字 |
| 应用参考 | [mygo-music](https://github.com/egoist/mygo-music) AGPL-3.0 | 观察长列表、媒体控制和插件交互。原型未复制代码或资源，避免引入无关的媒体与插件依赖 |

## 3. 如何持续保持一致

1. **移植期以现有设计为源。** 在仓库根运行 `node docs/mygo-prototype/sync-design.mjs` 刷新 [paper.json](mygo-prototype/paper.json)，加 `--check` 可检测漂移。它仅在开发时读取 CSS 色值、文件分类和固定 SVG。可执行文件内嵌静态数据，运行时不解析 CSS 或运行 JS。文件名特例由 Go 实现和测试守护。旧网页退役前，把这份清单确立为独立资产源并移除旧端生成依赖。
2. **字体只在源文件改变时转换。** 原生应用的随包字体用 `native/internal/components/fonts/subset_fonts.py` 生成（本地安装 fonttools，参数见同目录 README）；`docs/mygo-prototype/convert_fonts.py` 只服务旧原型。对照 [OFL](mygo-prototype/fonts/Fusion-Sans-SC-OFL.txt) 和 [IBM Plex OFL](mygo-prototype/fonts/IBM-Plex-OFL.txt)。常规 Go 构建使用已生成字体。
3. **每个页面先列可观察行为。** 旧端先跑 `node --test tests/ui_interaction.test.mjs tests/ui_streaming_polish.test.mjs tests/ui_visual_polish.test.mjs tests/no_emoji_ui.test.mjs`。原生目录跑 `go test -count=1 -v ./...` 与 `go vet ./...`。旧端有静态源码断言，原生侧要改为操作、可见结果和运行开销断言。不能用旧端测试通过代替原生验收。
4. **每项新依赖只做一个代表性样本。** 对应同一场景记录已有实现、候选版本、许可证、依赖增量、整包体积、冷启动、内存、故障降级和维护成本。涉及数据的库另测路径、权限和异常输入。只在能保留既有体验且减少实现或维护成本时采用。锁定具体版本，不额外引入 WebView、在线 CDN 或后台常驻服务。
5. **切换前复核真实工作负载。** 录制脱敏的空闲、长对话、并行子代理、待审批和大文件样本，逐一对比同机 Electron 与 MyGo 版本的输入延迟、历史滚动、内存峰值和退出回收。无窗口的节点计数只是回归指标，不能推算整机节省比例。
