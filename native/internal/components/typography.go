package components

import (
	s "github.com/egoist/mygo/style"
)

// ---------- 排版系统（DESIGN_TOKENS §13，ui-typography 2026-12-31） ----------
//
// 一条字阶、三档字重、两种灰。全部数值以 DIP 计，行高写成「行高 DIP / 字号」，
// 读的时候就是设计稿上的 14/22、15/26。
//
// 定稿理由（详见 DESIGN_TOKENS §13.2）：
//   - 中文正文比拉丁需要更松的行距：界面 Body 14/22（1.57），长文 Reading 15/26（1.73）；
//     小字 Caption 12/18（1.5）保证两行说明不挤。
//   - 标题克制：最高 Semibold（600），不用 Bold；字号台阶比 Win11 默认收一档
//     （卡片标题 18→16、分区标题 20→18、页标题 28→22），桌面窗口里 28 号只留给空状态 Display。
//   - 大字略收字距：Title −0.2、Display −0.4（Inter 的推荐动态字距；汉字收得极少，不会挤）。
//   - 层级只拉开一个维度：同字号的次要信息用 Text2；降到 Caption 的元信息也只用 Text2，
//     不再叠加最浅的 Text3（不同时降两级）。Text3 只用于 Body 以上字号的占位、路径前缀。
//   - 计数、时间、耗时、百分比用 Inter 的等宽数字 tnum（NumericText），数字跳动时不抖。

// 字号（DIP）。
const (
	// FontSizeMicro 是计数徽标里的数字、步进条序号、「下阶段」这类极小标签。
	FontSizeMicro = 11
	// FontSizeCaption 是元信息、提示、徽标、小节标题。
	FontSizeCaption = 12
	// FontSizeSmall 是工具条分段、纸面正文、紧凑空状态标题。
	FontSizeSmall = 13
	// FontSizeBody 是界面正文、按钮、列表行、输入框里的单行字。
	FontSizeBody = 14
	// FontSizeReading 是 Markdown 长文、会话输入、用户消息。
	FontSizeReading = 15
	// FontSizeHeading 是卡片标题、回顾卡标题、分组标题。
	FontSizeHeading = 16
	// FontSizeSubtitle 是设置分区标题、错误页标题。
	FontSizeSubtitle = 18
	// FontSizeTitle 是页面标题。
	FontSizeTitle = 22
	// FontSizeDisplay 是空状态主句、启动页品牌字。
	FontSizeDisplay = 28
	// FontSizeStepNumeral 是步进条 14 DIP 节点圆里画的序号（Painter 直接排，不进字阶）。
	FontSizeStepNumeral = 9
	// FontSizeMono / FontSizeMonoSmall 是等宽字（路径、模型 ID、代码片段）。
	FontSizeMono      = 12
	FontSizeMonoSmall = 11

	// FontSizeBodyLarge 是旧名，等于 FontSizeHeading（16）。
	FontSizeBodyLarge = FontSizeHeading
)

// 行高（倍数 = 行高 DIP / 字号）。
const (
	LineHeightMicro     = 14.0 / FontSizeMicro
	LineHeightCaption   = 18.0 / FontSizeCaption
	LineHeightSmall     = 20.0 / FontSizeSmall
	LineHeightBody      = 22.0 / FontSizeBody
	LineHeightReading   = 26.0 / FontSizeReading
	LineHeightHeading   = 24.0 / FontSizeHeading
	LineHeightSubtitle  = 26.0 / FontSizeSubtitle
	LineHeightTitle     = 30.0 / FontSizeTitle
	LineHeightDisplay   = 36.0 / FontSizeDisplay
	LineHeightMono      = 18.0 / FontSizeMono
	LineHeightMonoSmall = 16.0 / FontSizeMonoSmall

	// LineHeightInput 是多行输入框（会话输入、新对话输入）：15 号字 24 DIP 行，比阅读行高收一点，
	// 输入时光标与占位字更紧凑。
	LineHeightInput = 24.0 / FontSizeReading

	// LineHeightBodyLarge 是旧名，等于 LineHeightHeading。
	LineHeightBodyLarge = LineHeightHeading
	// LineHeightCompact / LineHeightSnug / LineHeightPaper 是纸面预览、代码片段等密排场景的行高。
	LineHeightCompact = 1.3
	LineHeightSnug    = 1.4
	LineHeightPaper   = 1.5
)

// 单行文字的固定行高（DIP，配合 s.FixedLineHeight）：徽标、胶囊、计数这类内边距决定高度的件，
// 不随字阶行高变化，Caption 改成 12/18 后标签不会变胖。
const (
	LineLabel = 16
)

// 字距（DIP，负 = 收紧）：只给大字。正文与中文不调字距。
const (
	TrackingTitle   = -0.2
	TrackingDisplay = -0.4
)

// 字重：三档。视图不用 s.Bold（守卫测试 TestViewsTypeTokens）。
const (
	WeightRegular = s.Regular
	WeightMedium  = s.Medium
	WeightStrong  = s.Semibold
)

// NumericFeatures 打开 Inter 的等宽数字：计数、时间、耗时、百分比、版本号。
const NumericFeatures = "tnum"

// ReadingMaxWidth 是长文（Markdown 正文、回顾卡正文、用户消息）的阅读宽度上限（DIP）：
// 15 号中文约 46 字一行，落在 35–50 字的舒适区间；更宽的窗口两侧留白，不把行拉长。
const ReadingMaxWidth = 700

// ConversationMaxWidth 是会话列（页头、时间线、审批条、输入区）的最大宽度：阅读宽度 + 时间线行
// 左右内边距（SpaceS），正文列正好是 ReadingMaxWidth。
const ConversationMaxWidth = ReadingMaxWidth + 2*SpaceS

// Markdown 长文的节奏（以正文 Reading 15 号为 1em）：标题落在字阶上（20 / 18 / 16 / 15），
// 全部半粗；标题上方空 1.2–1.4em、下方 0.4–0.5em，读起来「属于下文」。段距 0.8em（12 DIP），
// 列表项 0.3em；行内代码与汉字之间留 0.2em（3 DIP，等同中西文混排的自动间距）。
const (
	MarkdownH1Size = 20.0 / FontSizeReading
	MarkdownH2Size = float32(FontSizeSubtitle) / FontSizeReading
	MarkdownH3Size = float32(FontSizeHeading) / FontSizeReading
	MarkdownH4Size = 1.0
	MarkdownH5Size = float32(FontSizeBody) / FontSizeReading
	MarkdownH6Size = float32(FontSizeSmall) / FontSizeReading

	MarkdownHeadingTop    = 1.3
	MarkdownHeadingBottom = 0.45
	MarkdownBlockSpacing  = 0.8
	MarkdownItemSpacing   = 0.3
	MarkdownListIndent    = 1.5
	// MarkdownCodeSize 是代码块与行内代码的字号（em）：13 DIP。
	MarkdownCodeSize       = float32(FontSizeSmall) / FontSizeReading
	MarkdownCodeLineHeight = 1.6
	MarkdownCodeMargin     = 0.2
	MarkdownCodePadding    = 0.3
	MarkdownQuoteBarWidth  = 2
)

// MarkdownCellPadding 是表格单元格的内边距（em，横、竖）。
var MarkdownCellPadding = [2]float32{0.75, 0.45}

func typeStyle(size, lh float32, tint s.Color, w s.Weight) s.Attr {
	return s.Of(s.FontSize(size), s.LineHeight(lh), s.TextColor(tint), s.FontWeight(w))
}

// 字阶属性包：给 ui.Text 直接叠加。名字即用途；颜色只有 Text（主）与 Text2（次）两档。
var (
	// DisplayText 28/36 半粗、字距 −0.4：空状态主句、启动页品牌字。
	DisplayText = s.Of(typeStyle(FontSizeDisplay, LineHeightDisplay, TextColor, WeightStrong), s.LetterSpacing(TrackingDisplay))
	// TitleText 22/30 半粗、字距 −0.2：页面标题。
	TitleText = s.Of(typeStyle(FontSizeTitle, LineHeightTitle, TextColor, WeightStrong), s.LetterSpacing(TrackingTitle))
	// SubtitleText 18/26 半粗：设置分区标题、错误页标题。
	SubtitleText = typeStyle(FontSizeSubtitle, LineHeightSubtitle, TextColor, WeightStrong)
	// HeadingText 16/24 半粗：卡片标题、回顾卡标题。
	HeadingText = typeStyle(FontSizeHeading, LineHeightHeading, TextColor, WeightStrong)
	// BodyLargeText 是 HeadingText 的旧名。
	BodyLargeText = HeadingText
	// ReadingText 15/26 常规：长文、用户消息、回顾正文。
	ReadingText = typeStyle(FontSizeReading, LineHeightReading, TextColor, WeightRegular)
	// BodyStrongText 14/22 半粗：名字、强调正文、小卡标题。
	BodyStrongText = typeStyle(FontSizeBody, LineHeightBody, TextColor, WeightStrong)
	// BodyMediumText 14/22 中粗：选中的导航项、页头当前标题、可点的行标题。
	BodyMediumText = typeStyle(FontSizeBody, LineHeightBody, TextColor, WeightMedium)
	// BodyPlainText 14/22 常规：正文、列表、按钮。
	BodyPlainText = typeStyle(FontSizeBody, LineHeightBody, TextColor, WeightRegular)
	// BodySecondaryText 14/22 常规、Text2：同字号的次要信息（只降颜色一级）。
	BodySecondaryText = typeStyle(FontSizeBody, LineHeightBody, Text2Color, WeightRegular)
	// SmallText 13/20 常规、Text2：工具条、纸面正文、空状态说明。
	SmallText = typeStyle(FontSizeSmall, LineHeightSmall, Text2Color, WeightRegular)
	// SmallStrongText 13/20 半粗、主色：紧凑空状态标题、纸面标题。
	SmallStrongText = typeStyle(FontSizeSmall, LineHeightSmall, TextColor, WeightStrong)
	// CaptionText 12/18 常规、Text2：说明、提示（降字号一级，颜色只到 Text2）。
	CaptionText = typeStyle(FontSizeCaption, LineHeightCaption, Text2Color, WeightRegular)
	// CaptionStrongText 12/18 半粗、Text2：小节标题。
	CaptionStrongText = typeStyle(FontSizeCaption, LineHeightCaption, Text2Color, WeightStrong)
	// MicroText 11/14 中粗、Text2：极小标签、计数。
	MicroText = typeStyle(FontSizeMicro, LineHeightMicro, Text2Color, WeightMedium)
	// MonoText 12/18 等宽、Text2：路径、模型 ID、代码片段。
	MonoText = s.Of(s.Font(FontMono), s.FontSize(FontSizeMono), s.LineHeight(LineHeightMono), s.TextColor(Text2Color))
	// MonoSmallText 11/16 等宽、Text2、不换行：时间戳、短 ID。
	MonoSmallText = s.Of(s.Font(FontMono), s.FontSize(FontSizeMonoSmall), s.LineHeight(LineHeightMonoSmall), s.TextColor(Text2Color), s.NoWrap(true))

	// NumericText 叠在任何字阶上：拉丁栈 + 等宽数字。
	NumericText = s.Of(s.Font(FontLatin), s.FontFeatures(NumericFeatures))

	// LabelTrim 让徽标、胶囊里的单行字光学居中：行框裁到汉字的表意字框（汉字落在 em 框里，
	// 拉丁跟着 Inter 的基线走），上下内边距就是看到的留白。配合 LabelPadY 使用。
	LabelTrim = s.Of(s.TextBoxTrim(s.TrimBoth), s.TextBoxEdge(s.EdgeIdeographic))
	// DigitTrim 让纯数字（计数徽标）按大写字高到基线居中。
	DigitTrim = s.Of(s.TextBoxTrim(s.TrimBoth), s.TextBoxEdge(s.EdgeCap, s.EdgeAlphabetic))
)

// LabelPadY 是 LabelTrim 之后胶囊的上下内边距：12 号字裁到 12 DIP 的表意字框，加上下各 4
// 正好是原来 20 DIP 的胶囊高。
const LabelPadY = 4
