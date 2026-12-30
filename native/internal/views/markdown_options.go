// 对话正文与分块渲染共用的 Markdown 选项（安全默认：不开 HTML、不自动加载远程图片）。

package views

import (
	"github.com/egoist/mygo/ui/markdown"

	"agentfusion/native/internal/components"
)

// mdOptions 是流式消息正文的 Markdown 选项，所有会话与窗口共用一份。
//
// 安全默认（DEV_CONVENTIONS §2.3、MYGO_SCREENS §3）：
//   - 不设 HTML：原始 HTML 块只显示为文本，模型不能靠 HTML 伪造界面或藏内容；
//   - 不设 LoadImage：不自动加载远程图片，也不从磁盘读路径，图片只显示描述；
//   - 不设 OnLink：沿用 MyGo 默认——只把 http/https/mailto 交给系统浏览器，
//     相对路径与 javascript: 等链接不触发任何动作，也不把任何请求头带给外部程序。
var mdOptions = markdown.Options{
	PreserveLineBreaks: true,
	Theme: &markdown.Theme{
		Font:           components.FontUI,
		FontSize:       components.FontSizeReading,
		LineHeight:     components.LineHeightReading,
		Text:           components.TextColor,
		Muted:          components.MetaColor,
		Strong:         components.TextColor,
		Link:           components.AccentTextColor,
		LinkUnderline:  true,
		CodeFont:       components.FontMono,
		Code:           components.CodeTextColor,
		CodeBackground: components.InlineCodeBgColor,
		// 代码块与表格：浅底 + 发丝线，不画深色框（ui-polish-2）。表头只比正文底深半档，
		// 引用竖条与分隔线同一档发丝色。
		CodeBlockBackground: components.CodeBgColor,
		CodeBlockBorder:     components.HairlineColor,
		CodeBlockRadius:     components.RadiusCard - 2,
		TableBorder:         components.HairlineColor,
		TableHeader:         components.CodeBgColor,
		QuoteBar:            components.HairlineColor,
		Rule:                components.DividerColor,
	},
	// 按字揭示：中文按字推进，淡入 150 ms；减少动效时 MyGo 自动关掉淡入。
	Reveal: &markdown.Reveal{
		Unit:    markdown.ByCharacter,
		Fade:    components.DurationTextFade,
		CatchUp: components.DurationTextCatchUp,
	},
}

// mdChunkOptions 是完成态（含分块）正文的 Markdown 选项：启用 ShareSelection，
// 与时间线外层 Selectable().CopyData(...) 配合支持跨块选择与源文复制。
var mdChunkOptions = markdown.Options{
	PreserveLineBreaks: true,
	ShareSelection:     true,
	Theme:              mdOptions.Theme,
	Reveal:             mdOptions.Reveal,
}
