# 长 Markdown 回复的 M0 调研（W2-D / issue #1471）

**这是 M0 阶段的调研代码，不进发布产物。** 它没有生产代码，只包含：

| 文件 | 内容 |
| --- | --- |
| `sample.go` | 确定性中文长 Markdown 样本（25 KB / 100 KB 两档）与按顶层块切分的 `SplitChunks` |
| `strategies.go` | 三种摆放方式：a 普通 ScrollView + 整篇 `markdown.View`；b `ui.List` 一行 = 整篇；c `ui.List` 多行 = 分块，以及流式对应的摆放 |
| `measure.go` | 无窗口 `ui.Tester` 下的测量底座：首帧墙钟、`Stats()` 计数、GC 后堆增量、`TotalAlloc` 增量、滚动/流式测量 |
| `spike_test.go` | 主测量：`TestSpikeSample` / `TestSpikeStatic` / `TestSpikeChunkSweep` / `TestSpikeStream` |
| `probe_test.go` | 取证：`TestSpikeScroll`（行回收的代价）/ `TestSpikeSelection`（选区能否活过行回收） |

结论与数字见 [`docs/research/m0-long-markdown.md`](../../../docs/research/m0-long-markdown.md)。

## 怎么跑

```bash
cd native
go test ./spikes/longmarkdown -v -count=1
# 想看在机器上的波动，再跑几遍：
go test ./spikes/longmarkdown -v -run TestSpike -count=3
```

全部测试在 5 秒左右跑完（首次编译 MyGo 需要几分钟）。每个测试用 `t.Logf` 打表，
**没有写死的时间或内存阈值**：这里的墙钟受机器负载影响明显（本机时钟分辨率约
0.5 ms），只比相对大小，不划死线。测试里只留了宽松的 sanity（建出过东西、
分块不比整篇建得更多、切点不落在围栏代码块里）。

## 约定

- 只用 Go 标准库与 `github.com/egoist/mygo`（`ui`、`ui/markdown`、`ui/markdown/parser`、`style`），
  不引第三方库；不改 `native/go.mod` / `go.sum`。
- 无窗口 `ui.NewTester`，虚拟时钟，**不 sleep**：所有「等待」都是 `tt.Frame()` / `tt.Advance()`。
- 样本在测试里现生成（纯函数、确定性），不共享全局，免得样本本身的分配混进测量。
