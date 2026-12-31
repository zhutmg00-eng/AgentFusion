# 随包字体

`components.RegisterFonts` 在启动时把本目录的 TTF 一次性注册到进程（go:embed，成品不读磁盘）。
字体栈、字阶与使用规则见 `docs/DESIGN_TOKENS.md` §13。

| 文件 | 族名 | 来源（SIL OFL 1.1） | 覆盖 |
| --- | --- | --- | --- |
| `Inter-Regular.ttf` / `-Medium` / `-SemiBold` | Inter | [rsms/inter v4.1](https://github.com/rsms/inter/releases/tag/v4.1) `extras/ttf` | 拉丁（含拼音声调）、希腊、西里尔、数字、西文标点、箭头、⌘⌥⏎ 等；保留 tnum / cv / ss 等全部特性 |
| `FusionSansSC-VF.ttf` | Fusion Sans SC | [Noto Sans SC 2.004](https://github.com/notofonts/noto-cjk) 可变字体 | 《通用规范汉字表》8105 字 ∪ GB 2312、中文标点与全角、注音、假名、常用符号；wght 400–600（常规 / 中粗 / 半粗） |
| `JetBrainsMonoNL-Regular.ttf` / `-Bold` | JetBrains Mono NL | [JetBrains Mono v2.304](https://github.com/JetBrains/JetBrainsMono/releases/tag/v2.304) 无连字版 | 拉丁、希腊、西里尔、制表符、箭头、Powerline；不做 <= → ≤ 之类连字，代码逐字可读 |

- 许可证：`OFL-Inter.txt`、`OFL-FusionSansSC.txt`、`OFL-JetBrainsMono.txt`。Noto Sans SC 带保留名 "Source"，
  子集是修改版，所以族名改成 Fusion Sans SC；Inter 与 JetBrains Mono 没有保留名，沿用原名。
- 中文语境的弯引号 ‘’“”、省略号 …、破折号 — 不放进 Inter，落到 Fusion Sans SC 的全角字形；间隔号 · 留在 Inter。
- 子集外的罕用字回退到系统 Microsoft YaHei UI（字体栈第三位）。
- 重新生成：`python3 subset_fonts.py --noto … --inter … --mono …`（fonttools 只装在本地环境，不进仓库依赖）。
  `charset-tongyong-8105.txt` 是《通用规范汉字表》（2013）一、二、三级字表，每行一字。
