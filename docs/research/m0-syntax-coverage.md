# M0 调研 · `ui/syntax` 对 99 条扩展名规则的覆盖缺口

**日期**：2026-12-29　**状态**：已实测（`native/spikes/m0verify/m0_test.go`）

## 1. 复现命令

```powershell
cd native
go test ./spikes/m0verify -v -run TestM0SyntaxCoverageVsWebUI -count=1
```

## 2. 对比口径

以 `web/js/ui.js` 中 `FILE_KINDS` 定义的全部 **99 条扩展名** 为基准，逐条调用 MyGo v1.0.0-beta.18 内置 `ui/syntax`（37 种内置语言）的 `syntax.LanguageFor("sample." + ext)` 与 `syntax.LanguageNamed(ext)`。

## 3. 覆盖统计

| 分类 | 数量 | 占比 | 详情 |
| --- | ---: | ---: | --- |
| `ui/syntax` 直接命中 | **42** | 42.4% | `md/markdown/mdx`→Markdown，`py/pyw`→Python，`json`→JSON，`yaml/yml`→YAML，`toml`→TOML，`sql`→SQL，`xml/svg`→XML，`html/htm/vue`→HTML，`css/scss/less`→CSS，`svelte`→Svelte，`js/mjs/cjs/jsx`→JavaScript，`ts/tsx`→TypeScript，`go`→Go，`rs`→Rust，`java`→Java，`kt`→Kotlin，`c/h`→C，`cpp/hpp`→C++，`cs`→C#，`rb`→Ruby，`php`→PHP，`swift`→Swift，`lua`→Lua，`r`→R，`sh/bash/zsh`→Shell |
| 二进制/媒体/办公文档（本不走语法高亮） | **43** | 43.4% | PDF、Word/PPT/Excel/ODF（15 项）、图片（9 项，不含 svg）、音频（6 项）、视频（6 项）、压缩包（7 项） |
| 代码/文本/配置未命中 | **14** | 14.1% | 见下表缺口分析 |
| **合计** | **99** | **100%** | — |

## 4. 14 项未命中明细与处理策略

| 扩展名 | 分类 | 是否真正需要高亮 | 建议方案 |
| --- | --- | --- | --- |
| `mdown` | note | 是 | 别名映射到内置 `Markdown`（1 行） |
| `ipynb` | code | 是 | 别名映射到内置 `JSON`（1 行） |
| `jsonl`, `ndjson` | data | 是 | 别名映射到内置 `JSON`（1 行） |
| `txt`, `text`, `log` | text | 否（纯文本） | 纯文本视图，无需词法高亮 |
| `csv`, `tsv` | data | 否（表格数据） | M3 原生表格视图（`ui.Table`），无需代码高亮 |
| `ps1` | code | **是（Windows 高频）** | **真实缺口**：MyGo 内置无 PowerShell lexer |
| `bat`, `cmd` | code | **是（Windows 脚本）** | **真实缺口**：MyGo 内置无 Batch lexer |
| `rst`, `tex` | text | 可选 | 低频文档源码，暂可按纯文本/降级呈现 |

## 5. 结论：暂不引入 `chroma/v3`

- **已核实**：在真正需要语法高亮的 **51 项**（42 命中 + 4 别名 + 5 缺口）中，MyGo 内置 `ui/syntax` + 4 条零依赖别名已覆盖 **46 / 51（90.2%）**，涵盖全部主流前后端与脚本语言。
- **决策**：**本阶段不引入 `alecthomas/chroma/v3`**，避免新增第三方依赖与体积膨胀（`chroma/v3` 会带入 `dlclark/regexp2/v2` 与数百个 XML 词法表）。
- **后续（M3 文件预览阶段）**：仅当真机预览 `.ps1` / `.bat` / `.cmd` 需要彩色高亮时，优先用 ~80 行自研 `syntax.Tokenizer` 补齐 PowerShell/Batch（遵循 `ui/syntax` 接口），若仍不够再按 `DEV_CONVENTIONS` §2.7 评审引入 `chroma/v3`。
