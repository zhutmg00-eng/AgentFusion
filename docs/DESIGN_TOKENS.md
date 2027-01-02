# AgentFusion 设计令牌（Fluent · mission-fluent）

原生界面（`native/internal/components`）的唯一令牌来源。视图代码只引用这里列出的导出名，**不写 hex、不写散落的魔法数**；要新的值先在 `components` 里加令牌并更新本文件。

- 设计来源：mission-fluent（任务指挥中心的结构 × Windows 11 Fluent 的外观），在其基础上整体圆角放大一档、加入统一动效。**ui-restraint（2026-12）起改为克制版**：冷中性灰阶、Alma 柔和蓝主色（2026-12-30 起，此前为近黑）、静止卡片不投影、分组靠浅底，规律与取舍见 [UI_RESTRAINT.md](UI_RESTRAINT.md)，新令牌见 §10。
- 主题装配：`components.ApplyFluent(c, follow)` 在视图里调用一次，用 `c.SetThemes(FluentLight(), FluentDark())` 整包覆盖；`follow=true`（正式入口）时两套主题都经 `Theme.WithPreferences(c.Preferences())`，保留系统高对比和文字缩放，清除系统强调色覆盖，让主色固定为 Alma 蓝（不随系统强调色漂移）。截图传 `false` 固定测试环境。返回的 `*Themer` 用 `SetDark/SetMode` 手动锁定明暗。
- 内置令牌走 `s.Palette`（随 `SetThemes` 切换明暗），扩展令牌走 `s.LightDark`（绘制阶段解析，无绑定）。

## 1. 颜色

真机窗口底是系统 Mica（`VibrancyMica`），下表是 Mica 上的不透明近似；Win10、Linux、测试与截图都用这些不透明色。

| 令牌（Go 名） | 浅色 | 深色 | 用途 |
| --- | --- | --- | --- |
| `MicaColor`（Theme.Background） | #F4F4F6 | #1C1C1F | 窗口底、标题栏、左栏（真机为系统 Mica） |
| `LayerColor` | #FFFFFF | #242427 | 内容层（四角圆角 12）、次级面 |
| `LayerAltColor` | #FFFFFF | #242427 | 检查器、抽屉、收件箱 |
| `CardColor`（Theme.Surface） | #FFFFFF | #2A2A2E | 卡片、Expander、输入卡、对话框 |
| `CardHoverColor` / `CardPressedColor` | #F6F6F8 / #EFEFF1 | #303034 / #27272A | 可点卡片的悬停 / 按下 |
| `StrokeColor`（Theme.Border） | #E7E7EA | #3A3A3F | 控件描边（输入框、标准按钮） |
| `StrokeStrongColor` | #CDCDD2 | #4A4A50 | 时间轴轨道、虚线、强描边 |
| `CardStrokeColor` | #1C1C2812 | #FFFFFF14 | 卡片发丝描边（与柔和阴影配合，不再用实色描边） |
| `DividerColor` | #ECECEF | #323236 | 分隔线 |
| `SubtleColor` / `SubtlePressedColor` | #1C1C320A / #1C1C3210 | #FFFFFF0D / #FFFFFF08 | Subtle 按钮、列表行、导航的悬停/选中与按下 |
| `ControlFillColor` | #FFFFFF | #FFFFFF0F | 标准按钮填充 |
| `SmokeColor` | #0000004D | #0000004D | 抽屉、对话框遮罩 |
| `TextColor` / `Text2Color` / `Text3Color`（= `MetaColor`） | #1F1F22 / #545458 / #68686D | #EDEDF0 / #B4B4BA / #9A9AA0 | 正文 / 次要 / 弱 |
| `CodeBgColor` / `CodeTextColor` / `InlineCodeBgColor` | #F7F7F9 / #2B2B30 / #EBEBED | #2A2A2E / #DDDDE2 / #FFFFFF14 | 代码块、步骤详情、表头 / 行内代码（ui-polish-2：暗色底比内容层略亮，不再是黑块） |
| `HairlineColor` | #E6E6E9 | #333337 | 对话里的发丝线：代码块、表格、引用竖条、输入盒静止描边、提示气泡（ui-polish-2） |
| `AccentColor`（Theme.Accent，= Theme.Focus） | #3478B8 | #6AAEEA | **主按钮 + 焦点环 + 选中下划线 + 运行中形状**；参照 Alma 柔和蓝 #559CDC，浅色加深到白字 4.6:1（用户决定 2026-12-30） |
| `AccentHoverColor` / `AccentPressedColor` | #2D6FAD / #2A67A2 | #7DB8EE / #5CA3E3 | 主按钮悬停 / 按下（浅色逐档加深，暗色悬停提亮、按下压暗） |
| `OnAccentColor`（Theme.AccentText） | #FFFFFF | #0E1A26 | 强调色上的文字 |
| `AccentSoftColor` | Accent × 9% | Accent × 9% | 运行中浅底 |
| `AccentTextColor` | #2A67A2 | #7DB8EE | 链接、运行中状态文字、分段 / 思考强度选中字（在 Wash、Mica、Accent×9% 浅底上都 ≥ 4.5:1） |
| `AmberColor` / `AmberSoftColor` / `AmberStrokeColor` | #856344 / #FAF6EF / #E8DFCF | #D9BE98 / #3A3733 / #5A5145 | **需要我**（唯一暖色） |
| `TealColor` / `TealSoftColor` / `TealStrokeColor` | #496E75 / #EEF4F6 / #D3E1E5 | #A5C9CF / #2B383E / #43585E | **待验收** / 交付物 |
| `GreenColor` / `GreenSoftColor` / `GreenStrokeColor` | #52715C / #EFF5F1 / #D5E3D9 | #AFCBB7 / #2F3A37 / #485C51 | **完成** |
| `RedColor` / `RedSoftColor` / `RedStrokeColor` | #985963 / #FAF0F1 / #EAD6D9 | #E4ADB6 / #3F3238 / #644B54 | **失败** / 危险确认 |
| `NeutralColor` / `NeutralSoftColor` | #8E8E93 / #F1F1F3 | #8E8E93 / #323236 | **未开始** / 中性信息 |

灰阶偏冷中性（2026-12-30，参照 Alma 截图取样：侧栏 #F4F4F6、内容 #FFFFFF、选中行 #E6E6E8、气泡 #F1F1F3、思考条 #FAFAFC、行内代码 #EBEBEB、输入描边 #E7E7E7）。侧栏 = Mica、内容 = Layer，两者靠这一档冷灰区分。元信息灰在截图里约 #8E8E93，但它过不了 4.5:1，`Text3` 取 #68686D。

**对比度**（`components/theme_test.go` 自动校验）：状态文字在各自浅底上、Text/Text2/Text3 在 Mica/Layer/Card 上、主按钮文字在强调色及悬停 / 按下色上，都 ≥ 4.5:1；Text3 与 AccentText 在 Wash/Mica/Layer 上、Text3 在选中行上也 ≥ 4.5:1；状态小圆点在 Layer/Mica/选中行上 ≥ 3:1。

| 组合 | 浅色 | 暗色 |
| --- | --- | --- |
| OnAccent 在 Accent / Hover / Pressed 上 | 4.64 / 5.26 / 5.90 | 7.41 / 8.34 / 6.53 |
| AccentText 在 Layer / Wash / Mica | 5.90 / 5.23 / 5.37 | 7.34 / 6.60 / 8.07 |
| Text3（元信息）在 Layer / Mica / Wash / 选中行 | 5.54 / 5.04 / 4.91 / 4.53 | 5.53 / 6.07 / 4.97 / 4.56 |
| Accent（焦点环、下划线）在 Layer | 4.64 | 6.53 |

## 2. 状态语义（六态 Tone）

`components.Tone`，每个状态同时给出 **颜色 + 形状 + 文字**，颜色从来不是唯一线索。形状由 `DrawGlyph`（自绘件直接调用）/ `Glyph` / `DynamicGlyph` 统一画，左栏、时间轴、车道、步进条、徽标、检查器同色同形。

| Tone | 默认文字 `Name()` | 色 | 形状 | 用在 |
| --- | --- | --- | --- | --- |
| `TonePending` | 未开始 | 灰 Neutral（文字 Text2） | 虚线环 | 未开始的块、已停止的任务、中性提示 |
| `ToneRunning` | 运行中 | Alma 蓝 Accent（文字 AccentText） | 淡环 + 1/4 弧 + 圆心 | 执行中、流式中、连接中/重连中 |
| `ToneNeedsMe` | 需要我 | 琥珀 Amber | 菱形 + 「!」 | 等待审批（会话头「等待审批」、审批 InfoBar、待办计数浅底） |
| `ToneReview` | 待验收 | 青 Teal | 环 + 圆点 | 待验收任务、交付物、审阅队列 |
| `ToneDone` | 完成 | 绿 Green | 实心圆 + 勾 | 已完成的块、已验收、已连接、验证通过 |
| `ToneFailed` | 失败 | 红 Red | 圆角方块 + × | 失败、需要处理、断线、模块错误 |

规则：

1. **状态色只画状态，不画按钮。** 主按钮统一使用强调蓝 Accent（允许一次、开始任务、发送、验收、保存连接）。危险确认用 `ButtonDanger`（标准按钮外观 + 红字红描边），不用红实底。
2. **琥珀全屏唯一**：只给需要用户动手的地方，不用于「执行中」、文件类型或写入动词。
3. 「等待审批」不是服务端状态：`SessionDetail.StatusTone()` 在 `StateRunning && len(Approvals)>0` 时叠加为 `ToneNeedsMe`，与 `StatusLabel()` 的文字同步。
4. 视图模型的映射：`TaskState` 执行中→Running、待验收→Review、已验收→Done、需要处理→Failed、已停止→Pending；`BlockStatus` 等待→Pending、进行中→Running、已完成→Done、失败→Failed、已停止→Pending；`ConnectionState` 已连接→Done、连接中/重连中→Running、断开→Failed。
5. 取色函数：`ToneColor`（形状）、`ToneSoft`（浅底）、`ToneText`（状态文字）、`ToneStroke`（浅底容器描边）。形状边长 `GlyphSm 10 / GlyphMd 14 / GlyphLg 18`。

### 图标

Daydream 标志保留在程序图标和“关于”页，窗口边框不显示应用标志或软件名。Windows 构建通过 `native/mygo.json` 使用 `desktop/assets/icon.ico` 的十档尺寸。原生组件把 `icons/` 下的 SVG 编入程序，普通操作使用线框，发送、停止和有对应实心版本的设置选中项用实心图形。方向箭头沿用现有细线图标。文件类型按文件名及后缀映射到 20 种图形，未知类型显示通用文件，图标继承所在区域的文字或状态色。

## 3. 字阶

**已由 §13（ui-typography，2026-12-31）取代。** 字体改为随包的 Inter + Fusion Sans SC + JetBrains Mono NL，字阶、字重、灰阶层级与 Markdown 节奏全部见 §13；`FontSizeBodyLarge` / `LineHeightBodyLarge` 保留为 `Heading` 的旧名。

## 4. 间距、圆角、尺寸

| 类 | 令牌 |
| --- | --- |
| 间距（4 基准） | `SpaceXS 4 · SpaceS 8 · SpaceM 12 · SpaceL 16 · SpaceXL 20 · Space2XL 24 · Space3XL 32 · Space4XL 40` |
| 内边距 | 卡片 `PadCardY 16 × PadCardX 20`；面板 `PadPanelY 16 × PadPanelX 16`；页面 `PadPageY 20 × PadPageX 28`（比 Win11 默认略松，中文正文更有呼吸感） |
| 圆角 | `RadiusXs 4`（指示条、细进度条）· `RadiusSm 6`（列表行、工具行、标签）· `RadiusControl 8`（按钮、输入框、InfoBar；= `Theme.Radius`，内置控件随之）· `RadiusCard 12`（卡片、Expander、输入卡、内容 Layer 左上角）· `RadiusOverlay 16`（弹层、对话框、抽屉）· `RadiusPill 999`（徽标、计数、分段控件、状态胶囊） |
| 尺寸 | 工具栏 `TitleBarHeight 42` · 控件高 `ControlHeight 32` · 导航项 `NavItemHeight 36` · 左栏 `NavPaneWidth 264`（展开）/ `NavCompactWidth 56`（图标栏，见 §9.1；旧 `SidebarWidth 232` 只剩 `DrawerThreshold` 的算式在用）· 检查器 `InspectorWidth 300` · 中栏最小 `MinCenterWidth 600` · 抽屉阈值 `DrawerThreshold` · 系统标题按钮兜底宽 `CaptionButtonsWidth 138` |

## 5. 阴影与分层

对象卡片用 **发丝描边（`CardStrokeColor`，约 7% 不透明）**，ui-restraint 起**静止卡片不再投影**（`ShadowCard` 退为透明一层，保留令牌名）；分组改用 `WashColor` 浅底。浮层仍按下表分层：

| 令牌 | 近层 | 远层 | 用途 |
| --- | --- | --- | --- |
| `ShadowCard` | — | — | 静止卡片：ui-restraint 起无投影（`CardSurface` 属性包已含） |
| `ShadowCardHover` | y2 blur4 | y6 blur18 | 可点卡片悬停 |
| `ShadowFlyout` | y2 blur6 | y8 blur24 | 浮层、弹出菜单、「回到最新」浮钮 |
| `ShadowDrawer` | x-2 blur6 | x-10 blur32 | 右侧抽屉 |
| `ShadowDialog` | y4 blur12 | y24 blur56 | 模态对话框 |

阴影颜色随明暗自适应（浅色 3.5–4.7% 蓝灰，深色 20–32% 黑），深色下卡片主要靠面色分层。

## 6. 动效

目标是**「用户无感知地更顺」**：短（120–250 ms）、无回弹或极轻回弹、只动必要的属性，不做花哨的弹跳与旋转。

全部用 MyGo 的 `ui.Animate(*ui.Transition)`：引擎在绘制帧里推进保留的轨道，不重跑绑定或组件，**只在轨道移动时请求帧**；窗口不可见（最小化、被遮挡、另一桌面）时不画帧（`widgets_test.go` 实测：抽屉动画可见 38 帧 / 隐藏 2 帧），回来后按挂钟时间续上。本包**不使用** `OnFrame`、`Loop`、无限 `Keyframes` 或 `ProgressBar(-1)` 这类持续请求帧的动画，因此没有需要自己停帧的东西；新增这类动画必须同时读 `c.WindowHidden()` 与 `ReduceMotion`。

### 6.1 时长与曲线（`components/motion.go`）

弹簧的 `Duration` 是**周期**（SwiftUI 语义）：无回弹弹簧约在 0.75×周期走完 95%。下表的「感知时长」是走完 95% 的时间。

| 令牌 | 定义 | 感知时长 | 用在 |
| --- | --- | --- | --- |
| `SpringFast` | 弹簧 周期 160 ms，回弹 0 | ≈120 ms | 悬停颜色、按压缩放 |
| `SpringBase` | 弹簧 周期 240 ms，回弹 0 | ≈180 ms | 出现、徽标、选中块滑动、箭头旋转、数字滚动 |
| `SpringSlow` | 弹簧 周期 330 ms，回弹 0.05 | ≈250 ms | 展开折叠、抽屉滑入、进度推进 |
| `DurationBase` + `EaseOut` | 曲线 180 ms | 180 ms | 状态切换的颜色过渡（`TrStatus`）、淡入淡出（`TrFade`） |
| `DurationExit` | 曲线 140 ms（`EaseIn`/`EaseInOut`） | 140 ms | 所有离场：离场比入场短，避免拖尾 |

### 6.2 过渡与属性包（视图直接叠加，不各自拼 Transition）

| 属性包 | 过渡 | 做什么 | 何时用 |
| --- | --- | --- | --- |
| `MotionInteractive` / 按钮内置 | `TrInteractive`：Colors + Shadow + Pose，`SpringFast` | 悬停/按下的颜色与阴影过渡；按下缩到 `PressScale 0.97` | 按钮、徽标、图标按钮 |
| `MotionRow`、`ListRow`、`CardInteractive` | 同上 | 按下缩到 `PressScaleRow 0.98`（大面积缩得更少）；可点卡片悬停加深阴影 | 列表行、导航项、可点卡片、方式卡片 |
| `MotionStatus` | `TrStatus`：Colors 180 ms | 状态切换时底色/文字/描边平滑换色（形状原地重绘） | 状态胶囊、状态文字、InfoBar、输入卡焦点描边 |
| `MotionAppear` | `TrAppear`：Opacity + Pose + Colors，`SpringBase`，离场 140 ms | 出现：从透明 + 下方 4 DIP 淡入上移；消失：原地淡出 | `ui.Show/For` 里出现的 InfoBar、提示条、徽标、浮钮、附件行、按钮 |
| `MotionExpand` | `TrExpand`：Size（`Collapse`）+ Opacity，`SpringSlow`，离场 140 ms | 高度收放并推动下方内容，同时淡入淡出 | Expander / InlineExpander 内容面板 |
| `MotionDrawer` | `TrDrawer`：Pose + Opacity，`SpringSlow`，离场 160 ms | 自右 24 DIP 滑入并淡入；反向离场 | 右侧抽屉 |
| `MotionFade` | `TrFade`：Opacity | 纯淡入淡出 | Smoke 遮罩 |
| （组件内）`TrRotate` | Pose，`SpringBase` | 箭头 0°→90° | Expander 箭头 |
| （组件内）Match 共享元素 | Pose + Position（+Size），`SpringBase` | 选中块/指示条从旧项滑到新项 | 分段控件、SelectorBar、NavigationView 选中竖条 |
| （组件内）`ContentTransition{Numeric}` | `SpringBase` | 只滚动变化的数字位 | 计数徽标、上下文占用百分比 |

### 6.2a 阶段 2 新增的动效（PR4–PR10）

都按 §6.2 的方式叠加，不在视图里临时拼 Transition；减少动效下只剩淡入淡出与换色（§6.3）。

| 属性包 / 过渡 | 定义位置 | 做什么 | 用在 |
| --- | --- | --- | --- |
| `MotionApprovalPage`（`trApprovalPage`：Opacity + Pose + Size，`SpringBase`，离场 140 ms） | `components/railkit.go` | 新请求自右 8 DIP 淡入，旧请求淡出并收起高度 | 审批 InfoBar 的 1/N 翻页（按请求 ID 定键） |
| `MotionLaneAppear`（= `MotionAppear`） | `components/railkit.go` | 淡入 + 上移 4 DIP，离场只淡出 | 新出现的子代理车道卡 |
| `TrFocusHalo` + `FocusHalo` | `components/formkit.go` | 聚焦时描边从 `StrokeColor` 加深到 `StrokeStrongColor`，180 ms 曲线过渡（ui-restraint：不再有强调色光环） | 会话输入盒、新任务大输入盒（`InputSurface` 已含） |
| `TrOption` | `components/formkit.go` | 可选卡片颜色、阴影、缩放走 `SpringBase`（比按压慢一档，读作「选中」） | 任务方式卡、审批模式单选卡 |
| `motionCrossFade`（`trCrossFade`：Opacity，入 180 / 出 140 ms） | `views/form_tokens.go`（私有） | 同位两件交叉淡化 | 会话输入区「发送 ↔ 停止本轮」、提示文字 |
| `motionDialog`（`trDialog`：Opacity + Pose，`SpringBase`；起始缩放 `dialogEnterScale 0.96`） | `views/form_tokens.go`（私有） | 弹窗从 0.96 缩放并淡入，离场原地淡出 | 设置弹窗 |
| ~~NavigationView 选中竖条~~ | — | ui-restraint 起左栏与设置导航不再画竖条，选中是灰色圆角底（`RowSelected`）；`SelectionIndicator` 已于 ui-polish-2 第 2 轮删除 | — |

验收：`TestFormsMotionSettles`（方式切换、设置开合 600 ms 内静止，之后 0 帧；减少动效同样）、timeline 的车道/审批翻页静止测试、`TestWorkbenchReduceMotion`。

### 6.3 减少动效与不可见窗口

- `c.Preferences().ReduceMotion`（测试 `tt.SetReduceMotion(true)`）下，MyGo 让 Pose / Position / Size（含 `Collapse`）**立即到位**，Colors / Opacity / Shadow 仍平滑过渡——按压不再缩放、展开不再长高、抽屉不再滑动，只有原地淡入淡出与换色；数字滚动退化为交叉淡化。我们不需要额外分支。
- 验收：`TestWorkbenchReduceMotion`（静止后 0 帧）、`components` 的 `settle()`（每个交互 600 ms 内静止、之后 0 帧）、`TestDrawerAndHiddenWindow`（隐藏窗口不逐帧推进）。

### 6.4 何时不要加动效

- 窗口缩放、恢复窗口状态、切换会话首屏：不加（MyGo 对窗口尺寸变化本就不做 Size 动画；首屏挂载不触发 `Enter`）。需要时用 `c.DisableAnimations()`。
- 流式正文：只用 Markdown 自带的逐字淡入（150 ms），不给行加 `Enter`。
- 长列表行：不加 `Position` 过渡（虚拟列表回收行时会误动）。

## 7. 小件 API（`internal/components`）

| 类 | API |
| --- | --- |
| 主题 | `ApplyFluent(c, follow) *Themer`，`(*Themer).SetDark/SetMode/Mode`，`FluentLight/FluentDark/FluentThemes` |
| 字阶 | `Caption`、`CaptionStrong`、`BodyText`、`BodyStrong`、`BodyLarge`、`Subtitle`、`Title`、`Mono`、`MonoSmall`（泛型，接受 string / func() string / 信号）；`SectionLabel`、`Body`（可选取）、`Muted`、`Rule`、`VRule` |
| 按钮 | `ButtonOf(kind, label, icon, onClick)`，kind = `ButtonStandard / ButtonAccent / ButtonSubtle / ButtonDanger / ButtonDangerStrong`；快捷 `Button`、`AccentButton`、`SubtleButton`、`DangerButton`、`DangerStrongButton`、`IconButton(label, icon, onClick)` |
| 状态 | `Tone`（6 态）+ `ToneColor/ToneSoft/ToneText/ToneStroke`、`DrawGlyph`、`Glyph`、`DynamicGlyph`、`Status`、`StatusBadge`、`DynamicStatusBadge`、`Badge`、`Tag`、`CountBadge(count, tone, strong)`（克制版小件见 §10） |
| 反馈 | `InfoBar(tone, title, InfoBarParts{Message, Trailing, Actions, Inline, Label})`、`DynamicInfoBar(toneFn, …)`、`InfoMessage`、`ProgressBar(value, tone, label)` |
| 折叠 | `Expander(open, label, header, body)`（卡片）、`InlineExpander(…)`（时间轴轻量行）、`Chevron(open)` |
| 布局件 | `Card(children)`、`Panel`、属性包 `CardSurface`、`CardInteractive`、`ListRow`、`ListRowSelected`、`SelectedAccent`、`HRow`；`SettingsCard(icon, header, desc, trailing)` |
| 选择 | `Segmented(sel, label, options…)`、`SelectorBar(sel, label, options…)`（均为单选组，键盘来自 `ui.SegmentedBase`） |
| 浮层 | `Drawer(open, DrawerOptions{Width, Top, Smoke, OnDismiss, Label}, content)` |
| 图标 | `Icon(name, size, tint)`、`IconSVG(name)`、`IconNames()`、`FileIcon(name)`、`NavigationIcon`、`AppMark`、尺寸 `IconSm 12 / IconMd 16 / IconLg 20` |
| 时间轴（PR6–PR7） | `Stepper(n, label, phase)` + `StepperPhase`；`RailRow(RailOpts, content)`、`FoldRow(open, label, summary, onExpand)`、`StepRow(open, StepProps, detail)`、`StepDetailText`（`PhaseHead`、`ConclusionCard`、`ConclusionHeader` 随旧时间轴于第 2 轮删除） |
| 并行车道（PR7） | `Lanes(subs, LanesOpts)` + `LaneSub`；纯函数 `SplitLanes`（超过 `LaneMax` 时前 `LaneMax-1` 条成车道、其余进「+N」卡） |
| 动效 | 见 §6、§6.2a |

注意：`.Selected(v)` 自带强调色实底的选择外观；Fluent 列表与卡片的选中要叠 `ListRowSelected` 或 `SelectedAccent`（内含 `s.Checked` 覆盖）。

## 8. 窗口骨架（Mica + 自绘标题栏）

- 入口 `cmd/agentfusion`：`WindowOptions{Vibrancy: VibrancyMica, TitleBarStyle: TitleBarHidden, TitleBarHeight: components.TitleBarHeight}`。
- `views.Shell(toolbar, content)` 提供 42 DIP 的可拖动顶栏，高度至少容纳系统按钮。工作台左侧开关切换任务列表与图标栏，中间显示当前任务标题和状态，右侧开关控制检查器。启动和错误阶段只保留拖动区。两端依照 `c.TitleBar().Left` 和 `.Right` 给系统窗口控件留出空间。
- 材质：`c.Vibrancy()` 为真时根与外壳透明露出系统 Mica；为假（Win10、Linux、测试、截图）时画不透明 `MicaColor`。
- 工作台：左栏直接画在 Mica 上；中栏 + 检查器装在**内容 Layer**（`LayerColor`、四角 `RadiusCard`、`CardStrokeColor` 发丝描边、右侧和底部预留 `SpaceS`）。窄窗检查器是 `Drawer`（自右滑入，左侧圆角 16，`ShadowDrawer`，右上角「关闭检查器」）。
- 启动页、错误页、工作台都在 Shell 里，任何阶段都能拖动窗口。
- 验收：`views/shell_test.go`（拖动区、系统按钮让位、内容在标题栏下方、材质/回退色），真机另需验证 Win11 贴靠布局悬停、Win10 回退、150%/混合 DPI。

## 9. 阶段 2 新增令牌（PR4–PR11）

`theme.go / tone.go / motion.go` 在并行开发期间冻结，新增令牌按领域放在独立文件里；视图不写魔法数。

### 9.1 导航窗格（`components/navpane.go`，PR4）

| 令牌 | 值 | 说明 |
| --- | --- | --- |
| `NavPaneWidth` | 264 | 展开态左栏（NavigationView Left） |
| `NavCompactWidth` | 56 | 紧凑态图标栏（LeftCompact） |
| `NavCompactThreshold` | 1180 | 窗口窄于它时左栏收成图标栏；≈ `NavPaneWidth + MinCenterWidth + InspectorWidth` + 余量，保证展开态中栏 ≥ 600 |
| `NavCompactItemSize` | 40 | 图标栏按钮边长 |

### 9.2 时间轴、步进条、车道（`components/railkit.go`，PR5–PR8）

| 类 | 令牌 |
| --- | --- |
| 时间轴 | `RailRowGap = SpaceSPlus`（其余网格令牌 `RailTimeW / RailGutterW / RailLine / RailNode* / RailPhaseSquare / RailContentPad / RailStepH / RailBarW` 已删除） |
| 步进条 | `StepperHeight 40` · `StepperConnectorMin = SpaceS` |
| 并行车道 | `LaneGap = SpaceSPlus` · `LaneMax 3` · `LaneCardMinW 172`（分叉 / 汇合曲线令牌 `LaneForkH / LaneLine* / LaneBundleStep / LaneDash* / LaneJoinDot` 已删除） |
| 动效 | `MotionApprovalPage`、`MotionLaneAppear`（§6.2a） |

### 9.3 表单共享令牌（`components/formkit.go`，PR10 → PR11 上移）

会话输入区、设置弹窗、新任务页三处共用，PR11 从 `views/form_tokens.go` 上移到 components：

| 令牌 | 值 | 说明 |
| --- | --- | --- |
| `PadRowY` / `PadRowX` | 4 / 10 | 紧凑行（资料胶囊、模型行） |
| `PadOptionY` / `PadOptionX` | 12 / 14 | 可选卡片（任务方式、审批模式） |
| `GapTight` | 2 | 标题与说明之间 |
| `TrFocusHalo` | — | 输入卡聚焦过渡（§6.2a；`FocusHalo` 属性包已删除，外观在 `InputSurface` 里） |
| `TrOption` | — | 可选卡片过渡（§6.2a） |

### 9.4 视图私有令牌（`views/form_tokens.go`）

只被单个视图使用、不属于全局设计系统的尺寸，留在 views 包内：设置弹窗 `settingsDialogWidth 920 / MaxWidth 960 / Height 640 / MaxHeight 720`、`settingsNavWidth 204`、`settingsLabelWidth 110`、`settingsModuleNameWidth 140`、`settingsControlWidth 300`；新任务 `newTaskMaxWidth 860`、`newTaskMainMinWidth 520`（「等你处理」并排成右栏时主列下限）、`inboxWidth = InspectorWidth`、`inboxCardMinWidth 220`、`presetCardMinWidth 120`、`promptMinHeight 110`、`formFieldMinWidth 180`、`chipHeight = ControlHeight`、`accentEdge 3`、`checkMarkSize 16`；会话输入 `composerInputMinHeight = ControlHeight+2`；动效 `motionCrossFade`、`motionDialog`、`optionSelectedScale`。再出现第二个使用方时上移到 components。

## 10. 克制版令牌（ui-restraint，`components/restraint.go`）

依据与取舍见 [UI_RESTRAINT.md](UI_RESTRAINT.md)。调色板在 `theme.go` 里整体换成冷中性灰阶 + Alma 蓝主色（§1 表已更新），新加的令牌与小件集中在 `restraint.go`。

| 令牌 / 小件 | 值 | 用在 |
| --- | --- | --- |
| `WashColor` / `WashSurface` | 浅色 #F1F1F3、深色 #2C2C30；圆角 12，无描边无阴影 | 子代理卡、审批卡、检查器分组、我的要求、收件箱卡、执行回顾、验收卡 |
| `NavSelectedColor` / `RowSelected`（= `ListRowSelected`） | 浅色 #E8E8EB、深色 #323237（实色） | 左栏入口与任务行、设置导航、图标栏 |
| `MetaColor` / `MetaText` | = `Text3Color`；12 / 16 常规 | 一切元信息：时间、耗时、计数、状态说明、分组标题、状态栏 |
| `InputSurface` / `InputEdgeColor` | `LayerColor`、1 DIP `HairlineColor`、圆角 16。鼠标聚焦描边 `InputEdgeColor`（浅 #C3D3E4、深 #3D5168，ui-polish-2 起），键盘另加 2 DIP 强调色实线环 | 首轮与追问共用 |
| `TrFocusHalo` / `AmbientLight` | 近光模糊 8、外扩 1，浅 10% 深 13%。远光模糊 28、外扩 2，浅 5% 深 7%。环境光 900 × 400，浅 #82B8E8 5%、深 #568FCA 6% | 聚焦过渡 180 ms。只有新对话在盒顶后方叠环境光，高对比关闭装饰光 |
| `QuietDot` | 与状态点使用相同形状和色值，省去光晕 | 导航、普通步骤 |
| `LaneCardMinW` | 172 DIP，含两道 10 DIP 间距时三列共需 536 DIP | 由并行调用与运行标识确定成员，最多三列，空间不足时换行 |
| `StatusDot` / `DynamicStatusDot` / `DrawDot` | `DotSize 8`：未开始灰虚环、运行中蓝环 + 圆心，需要我 / 待验收 / 完成 / 失败为各自低饱和点色实心点（见下表 `Dot*Color`） | 左栏任务行、车道、审批、阶段头、步骤状态 |
| `QuietStatus` / `DynamicQuietStatus` | 小圆点 + `QuietGap 6` + 灰字 | 替代彩色 `StatusBadge`：顶栏状态、车道状态、连接状态、收件箱类别 |
| `MetaCount` | 灰字数字，逐位滚动 | 替代彩色 `CountBadge`：分组计数、审阅队列、检查器计数 |
| `SectionHeading` | 灰色小字 + 细分隔线 | 分段标题 |
| `TextSegmented` | 无底色文字分段，选中强调蓝（AccentText）半粗 + 2 DIP 强调蓝下划线滑动 | 思考强度（会话输入、新对话） |
| `RoundButton` / `IconArrowUp` | 32 DIP 圆形。浅色 #387FBE → #2D6CA8 配白箭头，深色 #84BFF1 → #5CA3E3 配 #0E1A26。禁用 28% 不透明，去掉高光和投影 | 发送，运行时原位切换为停止 |
| `newTaskMaxWidth` / `composerCompactWidth`（视图私有） | 首轮上限 760 DIP，工具行可用宽度不足 600 DIP 时将强度分段收成菜单 | 以实际容器为准，项目与模型单行缩略，权限和发送保留 |
| `DotRunningColor` / `DotNeedsMeColor` / `DotReviewColor` / `DotDoneColor` / `DotFailedColor` | 浅色 #4587C8 / #A27F48 / #6B7F96 / #618F70 / #BC6B6B；深色 #6AAEEA / #C9A774 / #9DB0C6 / #8DB89A / #D68E8E | 状态小圆点：与 Alma 蓝同明度的低饱和一组；待验收用石板蓝（不与完成绿撞色）。浅色在 Layer 上 3.6–4.1、在选中行上 ≥ 3.0；深色 ≥ 4.9 |
| 尺寸 | `RadiusRow 8` · `NavRowHeight 32` · `NavRowPadX 10` · `WashPadY 12 × WashPadX 14` · `StepperDot 14` | 左栏行、步骤行、浅底块、步进条 |
| 图标 | `IconTrash`、`IconRename`、`IconWrench`（与现有线框同 20 网格、1.5 线宽） | 会话头图标按钮、折叠行 |

规则：

1. 一屏最多一个实底主按钮（允许一次 / 发送 / 开始任务 / 验收 / 标记已验收），其余是文字按钮或标准按钮。
2. 状态色只出现在 ≤ 8 DIP 的点、单色线框警示图标与失败节点上；不做整块着色的横幅、色条、胶囊。
3. 元信息只用 `MetaColor` 一档灰；层级靠字重（正文常规 / 名字半粗）与灰阶，而不是色块。
4. 时间轴不再有「耗时列 | 轨道列」网格，步骤耗时画在行尾；车道不再画分叉 / 汇合曲线。对应的遗留令牌（`RailTimeW` 等、`LaneForkH`、`LaneDash*`、`LaneJoinDot`）已于 ui-polish-2 第 2 轮删除。

## 11. ui-polish-2 令牌（2026-12-31）

规律见 [UI_RESTRAINT.md](UI_RESTRAINT.md) §7。

| 令牌 / 小件 | 值 | 用在 |
| --- | --- | --- |
| `HairlineColor` | 浅 #E6E6E9 / 深 #333337（对内容层 ≤ 1.6:1） | Markdown 代码块与表格线、引用竖条、输入盒静止描边、`TooltipLook` |
| `InputEdgeColor`（移入调色板） | 浅 #C3D3E4 / 深 #3D5168（介于发丝线与 3:1 之间） | 鼠标聚焦输入盒、搜索框聚焦、`SelectedAccent` 选中描边 |
| `TooltipLook` | 圆角 6、`CardColor` 底、`TextColor` 字、1 DIP 发丝线、`ShadowFlyout` | `ApplyFluent` 用 `SetTooltipStyle` 装到窗口，替代引擎默认的近黑反色气泡 |
| `TitleText` / `SubtitleText` / `BodyLargeText` / `BodyStrongText` / `BodyPlainText` | 与同名字阶函数一致 | 给信号文字或需要再叠属性的 `ui.Text` 直接叠加 |
| `SearchField(query, label, placeholder)` | 宽 280、高 32、浅底圆角 8；聚焦换内容层底 + `InputEdgeColor`；有内容时出现「清除搜索」，Esc 清空 | 产物首页、项目页筛选 |
| `GroupHeader(title, meta, trailing)` / `GroupTitle` | Heading 16/24 半粗（§13 起）+ 灰字计数 + 右侧操作 | 图库与列表页的分组标题 |
| `GalleryGrid` / `GalleryCard` / `GalleryTile` / `GalleryPaper` / `GalleryName` / `GalleryMeta` | 列最小宽 `GalleryCardMinW 196`、列距 16、行距 20；卡片内边距 8、圆角 12，悬停 `SubtleColor`；预览区 4:3、圆角 `RadiusTile 10`、`WashColor` 底 | 产物页卡片 |
| `EmptyState(icon, title, desc, actions)` / `LoadingTiles(label, n)` | 图标圈 `EmptyIconBox 56`；占位卡静止无动画 | 所有页面的空 / 加载 / 错误态 |
| `PageMaxWidth` | 1120 | 列表 / 图库页正文最大宽度 |
| 行为变更 | `Status`、`StatusBadge` 及 Dynamic 版 = `QuietStatus`；`Badge` 中性浅灰；`InfoBar` 浅灰底无描边；`ButtonDanger` 红字无框 | 全局 |

## 12. ui-polish-2 第 2 轮（2026-12-31）

规律与拍板默认见 [UI_RESTRAINT.md](UI_RESTRAINT.md) §8；分层与写法见 [FRONTEND_ARCHITECTURE.md](FRONTEND_ARCHITECTURE.md)。

| 令牌 / 小件 | 值 | 用在 |
| --- | --- | --- |
| `Space2XS` / `SpaceXSPlus` / `SpaceSPlus` | 2 / 6 / 10 | 半档间距：标题与说明、图标与字、紧凑行内边距（取代视图里的 `SpaceS+2`、`SpaceXS+2`、`Gap(2)` 等） |
| `FontSizeSmall` | 13 | 工具条、纸片正文、紧凑空状态标题（取代 `FontSizeBody-1`、`FontSizeCaption+1`） |
| `LineHeightCompact` / `LineHeightSnug` / `LineHeightPaper` | 1.3 / 1.4 / 1.5 | 多行说明、等宽小字、纸片预览 |
| `MaskOpaqueColor` | #000000（只读 alpha） | 遮罩渐变的可见端（环境光、纸片渐隐）；取代 `restraint.go` 的私有 `maskBlack` |
| `FailedTextColor` | 浅 #A14949 / 深 #D68E8E | 列表与状态件里「异常 / 失败」的柔和红字：#BC6B6B 同色相加深，在 Layer / Mica / Wash / 选中行上 ≥ 4.5:1（`TestFailedTextContrast`）；其余状态字仍是 `MetaColor` 灰 |
| `DangerEdgeColor` / `ButtonDangerStrong` / `DangerStrongButton` | 浅 #C98A8A / 深 #8A5459；红字 + 1 DIP 红描边，悬停浅红底、描边加深 | 只给「紧急停止全部自动化」与其二次确认（醒目但不是红实底） |
| `EmptyStateCompact(icon, title, desc, actions)` / `EmptyIconBoxCompact` | 圈 36（半透明 `SubtleColor` 底）、图标 16、标题 13 半粗、说明 12 灰 | 侧栏、设置分区列表、检查器、预览弹窗、对话加载中 |
| `EmptyTextMaxWidth` / `SettingsCardMinHeight` | 420 / 64 | 空状态行宽；设置卡片行最小高（从视图上移） |
| `GalleryPaperText(children)` | 占满纸片剩余高度、溢出裁切，遮罩上 72% 可见、向下淡出 | 产物卡文字预览；纸片四边与预览区留 `SpaceM`，代码 / 表格逐行 `SingleLine` 右侧省略 |
| `DurationTextFade` / `DurationTextCatchUp` | 150 / 90 ms | 流式正文逐字淡入与追赶（Markdown 选项） |
| 视图私有（`views/form_tokens.go`） | `compactControlSize`、`iconCompact`、`dotRingSize`、`glyphBaselineNudge`、`badgeInset*`、`dialogWidth 420`、`previewDialog*`、`confirmTextMinWidth`、`navSubRowHeight`、`projectFilterMaxWidth`、`settingsShortFieldWidth / PriceFieldWidth`、`reviewMaxWidth`、`compactSelectMaxWidth`、`recap*`、`chipTextMaxWidth`、`paperMaxLines`、`ambientWidth`、`chipIconBox`、`radioDotEnterScale` | 各自注释里写了用在哪 |
| 已删除（无调用方） | `RailTimeW` 等时间轴网格令牌、`StepperNode` / `StepperGlyph`、`Lane*` 曲线令牌、`MotionHalo` / `MotionFill`、`SelectionIndicator`、`Dot` / `DynamicDot` / `DynamicStatus`、`ToneLine`、`SectionHeading`、`FocusHalo`、`NavTaskRowHeight`、`PhaseHead` / `ConclusionCard` / `ConclusionHeader` | AST 引用扫描 + `go vet` 确认 |

## 13. 排版系统（ui-typography，2026-12-31）

定义在 `components/fonts.go`（字体）与 `components/typography.go`（字阶）。原则见 [UI_RESTRAINT.md](UI_RESTRAINT.md) §9；字体样张由 `TestShotsTypeSpecimen` 出图。

### 13.1 字体

| 族（注册名） | 文件（`components/fonts/`，go:embed） | 来源与许可 | 管什么 |
| --- | --- | --- | --- |
| `Inter` | `Inter-Regular/Medium/SemiBold.ttf`（各约 290 KB） | rsms/inter 4.1，OFL | 拉丁、数字、西文标点、箭头与 ⌘⌥⏎；`tnum` 等宽数字 |
| `Fusion Sans SC` | `FusionSansSC-VF.ttf`（5.2 MB，wght 400–600） | Noto Sans SC 2.004 子集，OFL（保留名 "Source"，修改版改名） | 《通用规范汉字表》8105 字 ∪ GB 2312（共 8,912 个汉字与符号）、中文标点、全角、注音、假名；中文弯引号 ‘’“”、省略号 …、破折号 — |
| `JetBrains Mono NL` | `JetBrainsMonoNL-Regular/Bold.ttf`（各约 125 KB） | JetBrains Mono 2.304 无连字版，OFL | 代码、路径、模型 ID；不做 `<=`→`≤` 连字 |

字体栈（视图只用这三个常量，`TestFontStacksConcrete` 守卫没有泛型族）：

| 常量 | 值 | 说明 |
| --- | --- | --- |
| `FontUI` | `Inter, Fusion Sans SC, Microsoft YaHei UI` | 也是 `ui.Theme.Font` 与 Markdown 正文字体。拉丁走 Inter，汉字与全角标点落到 Fusion Sans SC，子集外罕用字落到系统雅黑 |
| `FontLatin` | 同 `FontUI` | 语义名：数字与拉丁标记；配 `NumericText`（tnum） |
| `FontMono` | `JetBrains Mono NL, Consolas, Fusion Sans SC, Microsoft YaHei UI` | Consolas 在中文字体前：随包等宽字注册失败时首选仍是等宽 |

- 注册：`components.RegisterFonts()` 在 `main` 里建窗口前调用一次（`sync.Once`；MyGo #4224 没有注销接口）。失败只记日志，界面靠栈尾的系统字体照常可用。截图测试走同一个函数，**截图 = 真机**。
- 性能：MyGo 在 Windows 把一个族列表做成一个 DirectWrite `IDWriteFontFallback`，按列表字符串缓存（`dwrite.fallback`），不是每段重新匹配；与 §2.3 禁泛型族的出发点一致。列表只有 3–4 个具体族。
- 体积：随包合计约 6.0 MB（目标 ≤ 8 MB）。三档静态中文需要 9.5 MB，所以中文用一枚可变字体覆盖常规 / 中粗 / 半粗三个命名实例（Windows 10 1709+ 的 DirectWrite 支持；MyGo 注册要求 1703+）。
- 重新生成：`components/fonts/subset_fonts.py`（fonttools，只装在本地），说明见同目录 `README.md`。

### 13.2 字阶

行高写成「行高 DIP / 字号」。只用 Regular 400 / Medium 500 / Semibold 600 三档，**不用 Bold**（`TestViewsTypeTokens` 守卫）。

| 级 | 属性包 | 字号 / 行高 | 字重 | 字距 | 用在 |
| --- | --- | --- | --- | --- | --- |
| Display | `DisplayText` | 28 / 36 | 600 | −0.4 | 空状态主句（今天想做点什么？）、启动页品牌字 |
| Title | `TitleText` | 22 / 30 | 600 | −0.2 | 页面标题（产物） |
| Subtitle | `SubtitleText` | 18 / 26 | 600 | 0 | 设置分区标题、对话框标题、错误页标题、项目页标题 |
| Heading | `HeadingText`（旧名 `BodyLargeText`） | 16 / 24 | 600 | 0 | 卡片标题、回顾卡标题、分组标题 |
| Reading | `ReadingText` | 15 / 26 | 400 | 0 | Markdown 长文、用户消息、回顾正文 |
| Input | `FontSizeReading` + `LineHeightInput` | 15 / 24 | 400 | 0 | 会话输入、新对话输入 |
| Body | `BodyPlainText` / `BodyMediumText` / `BodyStrongText` / `BodySecondaryText` | 14 / 22 | 400 / 500 / 600 / 400·Text2 | 0 | 界面正文、按钮、列表；选中项与页头标题用 Medium；名字用 Semibold |
| Small | `SmallText` / `SmallStrongText` | 13 / 20 | 400·Text2 / 600 | 0 | 折叠行摘要、步骤标签、空状态说明 |
| Caption | `CaptionText`（= `MetaText`）/ `CaptionStrongText` | 12 / 18 | 400 / 600，Text2 | 0 | 元信息、提示、小节标题 |
| Micro | `MicroText` | 11 / 14 | 500，Text2 | 0 | 计数徽标数字、「下阶段」小标签 |
| Mono | `MonoText` / `MonoSmallText` | 12 / 18、11 / 16 | 400，Text2 | 0 | 路径、模型 ID、日志 |

定稿理由：

- **中文正文要松**：拉丁 UI 常用 14/20，中文笔画密、没有升降部留白，同样 1.43 倍会挤；界面 Body 改 14/22（1.57），长文 Reading 15/26（1.73，≈ 每行之间留出半个字高），Caption 12/18 让两行说明不粘连。
- **标题克制**：最高半粗；台阶比 Win11 默认收一档（卡片标题 18→16、分区标题 20→18、页标题 28→22），桌面窗口里 28 号只留给空状态。字号差 + 半粗已足够分层，不再靠 Bold 或大字号喊。
- **大字收字距**：Inter 的推荐动态字距在 22 号约 −0.2、28 号约 −0.4；汉字收这一点几乎看不出，不会挤。正文与中文不调字距。
- **选中 = 中粗**：导航、设置分区、分段控件、步进条当前项从半粗改为 Medium，选中不再「跳一下」。

### 13.3 中西文混排

- 混排靠字体回退：Inter 的拉丁比中文字面略小一档、x 高较大，与 Fusion Sans SC 的视觉大小匹配，同一字号下不需要缩放或基线修正（样张与 150% 截图逐张核对）。
- 中文语境的标点（弯引号、省略号、破折号、全角逗号句号括号）都来自 Fusion Sans SC 的全角字形；间隔号 `·` 留在 Inter，界面的 ` · ` 分隔不会变宽。
- 行内代码与汉字之间留 `MarkdownCodeMargin` 0.2em（3 DIP，相当于中西文自动间距）；普通拉丁词与汉字之间不额外加 `LetterSpacing`——Inter 的侧边距已经够，强加会让英文词内部也松掉。
- 数字：计数、时间、耗时、百分比、文件大小一律 `NumericText`（Inter `tnum`），或直接用 `components.Numeric(text)`；不再用等宽字体显示数字。

### 13.4 灰阶层级（不同时降两级）

- 层级只拉开一个维度：**同字号**的次要信息只降颜色（`BodySecondaryText` = Text2；更弱的路径前缀、占位可到 Text3）。**降到 Caption 的元信息颜色只到 Text2**（`MetaText` / `CaptionText`），不再「12 号 + 最浅灰」双降。`MetaColor`（Text3）只留给与正文同字号的元信息（面包屑项目名）和图标。
- `SectionLabel`、`Muted`、`MetaCount`、耗时、文件大小都按此规则改为 Text2。

### 13.5 长文节奏（Markdown，em 以 Reading 15 号为 1）

| 令牌 | 值 | 说明 |
| --- | --- | --- |
| `ReadingMaxWidth` / `ConversationMaxWidth` | 700 / 716 DIP | 正文列 ≈ 46 个汉字；会话列（页头、时间线、审批条、输入区）同宽、左右对齐，宽窗口两侧留白 |
| `MarkdownH1Size`…`H6Size` | 20 / 18 / 16 / 15 / 14 / 13 DIP | 全部半粗（`WeightStrong`），H6 用 Text2 |
| `MarkdownHeadingTop` / `Bottom` | 1.3 / 0.45 em | 标题离上文远、离下文近，读作「属于下文」 |
| `MarkdownBlockSpacing` / `ItemSpacing` / `ListIndent` | 0.8 / 0.3 / 1.5 em | 段距 12 DIP；列表缩进 22 DIP |
| `MarkdownCodeSize` / `CodeLineHeight` | 13 DIP / 1.6 | 代码块与行内代码 |
| `MarkdownCodeMargin` / `CodePadding` | 0.2 / 0.3 em | 行内代码与汉字的间距、底色内边距 |
| `MarkdownQuoteBarWidth` / `QuoteText` | 2 DIP / Text2 | 引用竖条更细、引文降一级颜色 |
| `MarkdownCellPadding` | 0.75 × 0.45 em | 表格单元格 |
| `AlignNumericTables(src)`（views） | — | 完成态正文渲染前，把没写对齐、非空单元格全是数字（含 %、ms、KB、千分位）的表格列改成右对齐 |

### 13.6 光学居中

| 令牌 | 用法 |
| --- | --- |
| `LabelTrim` + `LabelPadY 4` | `s.TextBoxTrim(TrimBoth)` + `s.TextBoxEdge(EdgeIdeographic)`：把行框裁到汉字的表意字框，上下内边距即可见留白。`Tag`、`Badge` 使用（`Badge` 不再用 `ui.Badge`：它把字号压到 10 DIP 且裁切到不了内层文字） |
| `DigitTrim` + `countBadgePadY 5` | 裁到大写字高到基线：`CountBadge` 的数字在 18 DIP 圆胶囊里光学居中 |
| `LineLabel 16` | 需要固定单行高的标签（`s.FixedLineHeight`），不随 Caption 行高变化 |
| `FontSizeStepNumeral 9` | 步进条节点圆里由 Painter 直接排的序号 |


## 14. 丰富化小件（ui-rich，2027-01-02）

定义在 `components/rich.go`；规则与取舍见 [UI_RESTRAINT.md](UI_RESTRAINT.md) §10。全部由现有颜色 / 字阶 / 圆角令牌组成，静止不请求帧。

| 令牌 / 小件 | 值 | 用在 |
| --- | --- | --- |
| `PillTabs(sel, label, options…)` / `PillTabHeight` | 26 高、横向内边距 10、圆角 `RadiusSm`；选中 `NavSelectedColor` 底 + 正文色中粗，未选中 Text2；单选组 | 左栏分段「状态 / 项目」 |
| `DurationDivider(label)` | 两段 `HairlineColor` 1 DIP 线夹一行 `MetaText` 等宽数字 | 回合「耗时 5 分 49 秒」 |
| `OptionRow(index, text, accessName, onClick)` / `OptionIndexBox` / `OptionRowMinHeight` | 数字方块 20（`RadiusXs`、发丝线）；行高 ≥ 40、`LayerColor` 底、发丝线框、圆角 8；悬停 / 焦点描边换 `TextColor` | 提问卡候选项 |
| `PageDots(n, cur)` / `PageDotSize` / `PageDotActiveWidth` | 点 6，当前页 16 宽胶囊（Text2），其余 `StrokeStrongColor` | 提问卡分页 |
| `SidebarRowLimit` | 5 | 左栏每组默认显示行数 |
| `StepRow` 行为 | 只有标题的行宽度随内容（`stepTriggerBare`），箭头紧跟文字 | 「已思考 N 秒」 |
| `IconBulb` | 20 网格、1.5 线宽 | 输入盒思考强度 |
| 视图私有（`views/form_tokens.go`） | `userBubbleMaxPercent 82`、`brandTileSize 56` | 用户气泡最大宽、新对话首屏标志 |

## 成员头像（swarm，2027-01-02）

`components/avatar.go`：swarm 看板、成员名册与关系图节点共用的圆形头像，是 ui-restraint 允许的彩色之一（同 Alma 侧栏头像）。六档低饱和色按名字哈希稳定取色（蓝灰、灰绿、沙、薰衣草、灰粉、青灰），浅色是极浅底 + 深一档字、深色是暗底 + 浅一档字；协调者固定强调色实底 + `OnAccentColor` 字「协」。尺寸：看板 24、名册 28、筛选 16、关系图节点 36（画在 Painter 上，外圈 1.5 DIP 状态色细环）。用法见 [SWARM.md](SWARM.md)。
