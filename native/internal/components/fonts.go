package components

// 字体族常量：只用具体 family 名。DEV_CONVENTIONS §2.3 禁止 "" 与 "monospace"
// 这类泛型族——中文每段都要重做字体匹配，长流会明显变慢。
//
// 本轮用 Windows 自带字体，先保证排版与可读性（Segoe UI / Microsoft YaHei UI /
// Consolas 在受支持的 Windows 版本里都有）。正式版换成启动时一次性
// ui.RegisterFont 注册的子集字体：Fusion Sans SC 常规与半粗 + IBM Plex Sans Latin
// （TTF 与转换脚本见 docs/mygo-prototype/fonts/、convert_fonts.py）。
// 换的时候只改这三个常量；注意 MyGo #4224：RegisterFont 没有注销接口，
// 字体只在应用启动时注册一次，不按文档或视图动态注册。
const (
	// FontUI 是界面正文的字体族，也是 ui.Theme.Font（中文为主）。
	FontUI = "Microsoft YaHei UI"
	// FontLatin 用于拉丁字母标记与数字（应用标记、耗时、计数）。
	FontLatin = "Segoe UI"
	// FontMono 是等宽族：代码、模型 ID、耗时的等宽数字。
	FontMono = "Consolas"
)
