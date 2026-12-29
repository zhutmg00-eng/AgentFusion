# M0 调研 · 字体子集与中文长流（100 增量/秒）

**日期**：2026-12-29　**状态**：已实测（`native/spikes/m0verify/m0_test.go`）

## 1. 复现命令

```powershell
cd native
go test ./spikes/m0verify -v -run TestM0FontsAndChineseLongStream -count=1
```

## 2. 样本与注册

将 `docs/mygo-prototype/fonts/` 中的三份子集 TTF 在启动阶段通过 `ui.RegisterFont` 一次性注册：

| 文件 | 注册 Family | 大小 |
| --- | --- | ---: |
| `fusion-sans-sc-regular.ttf` | `Fusion Sans SC` | 491,304 B (479.8 KB) |
| `fusion-sans-sc-semibold.ttf` | `Fusion Sans SC` | 490,888 B (479.4 KB) |
| `ibm-plex-sans-latin.ttf` | `IBM Plex Sans` | 98,264 B (96.0 KB) |
| **合计** | 2 个应用字体族 | **1,055.1 KB (~1.03 MB)** |

- **已核实**：`ui.FontFamilies()` 注册后可查到 `Fusion Sans SC`（`Registered: true`）与 `IBM Plex Sans`（`Registered: true`）。
- **硬约束（#4224）**：MyGo 无注销字体 API，三份子集必须在应用启动时一次性 `go:embed` + `ui.RegisterFont`，绝不按会话/文档动态注册。

## 3. 中文长流 100 增量/秒实测

场景：在 `ui.NewTester`（900×760，虚拟时钟，`Reveal.Unit = ByCharacter`、关闭淡入以测纯塑形/布局开销）中以 10 ms 步长连续推入 200 次中文+代码块 Markdown 增量（等效 **100 增量/秒**，总文本 10,969 字节）。

| 字体配置 | 墙钟耗时 | `Untracked` | `Frames` | `Made` | `Measured` | `Arranged` | `Shaped` | `Painted` | `Remakes` |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| 具体字体族（`Fusion Sans SC` + `Consolas`） | **54.18 ms** | **0** | 205 | 1,464 | 2,045 | 539 | 441 | 1,355 | 167 |
| 泛型字体族（`""` + `"monospace"`） | **55.94 ms** | **0** | 205 | 1,464 | 2,045 | 539 | 441 | 1,355 | 167 |

## 4. 结论与待办

- **已核实**：
  1. `ui.RegisterFont` 注册 `Fusion Sans SC`（常规/半粗）与 `IBM Plex Sans` 在 Windows 11 + MyGo v1.0.0-beta.18 上完全可用，三份嵌入体积约 1.03 MB。
  2. 100 增量/秒的中文+代码混合长流下 `tt.Untracked()` 为 **0**，200 次增量总耗时约 54 ms（单增量均值 < 0.3 ms），无节点泄漏。
  3. 本次软件 Tester 下具体族略快于泛型族（54.2 vs 55.9 ms）；在真实 GPU/DirectWrite 窗口里，泛型族会触发系统每段字体回退枚举（且随已安装字体数放大，见 `DEV_CONVENTIONS` §2.3 与 `ally-agent LESSONS`），必须继续坚持具体 family 常量，禁止 `""` / `"monospace"`。
  4. `Remakes=167` 来自 `markdown.Stream` 内部末尾块每次更新时的行内重建（单块量级小，未触发外层列表整树重建）。
- **待办（M3/真机）**：
  - 将三份子集 TTF 从 `docs/mygo-prototype/fonts/` 正式移入 `native/internal/components/fonts/`（连同 SIL OFL 许可文件）并在 `cmd/agentfusion` 启动时调用 `ui.RegisterFont`，替换当前临时 Windows 系统字体常量（`Microsoft YaHei UI`）。
  - 真机 DirectWrite 下验证 1,730 字子集遇到生僻汉字时回退到系统字体（Microsoft YaHei UI）的基线与字重一致性。
