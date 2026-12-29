# M0 调研 · 中文 IME 组合期 Enter 语义

**日期**：2026-12-29　**状态**：无窗口验证通过，真机待办已列清单（`native/spikes/m0verify/m0_test.go`）

## 1. 复现命令

```powershell
cd native
go test ./spikes/m0verify -v -run TestM0IMECompositionEnterDoesNotSend -count=1
```

## 2. 验证内容与结果

针对 `native/internal/views/workbench.go` 的会话输入区 `composer`（`ui.TextArea` + `OnTextKey` 拦截纯 Enter 发送、Shift+Enter 换行、组合期屏蔽发送）：

| 步骤 | 动作 | 期望 | 实测结果 |
| --- | --- | --- | --- |
| 1 | `tt.Focus("补充要求")` → `tt.Type("请检查")` | 草稿进入输入框 | 通过 |
| 2 | `tt.Compose("shurufa", 7)` → `tt.Key(0, ui.KeyEnter)` | `ta.Composing() == true`，Enter 交还 IME，**不触发 `OnSubmit`** | **通过**（`submitted = 0`） |
| 3 | `tt.Compose("", 0)` → `tt.Type("输入法")` → `tt.Key(0, ui.KeyEnter)` | 组合结束后 Enter 正常触发 `OnSubmit` | **通过**（`submitted = ["请检查输入法"]`） |
| 4 | 检查 `tt.Untracked()` | 为空 | **通过（0）** |

- **已核实**：MyGo v1.0.0-beta.18 的 `TextAreaElement.Composing()` 在 `Tester.Compose` 预编辑状态下正确返回 `true`，`OnTextKey` 放行 Enter 不误发；组合结束后立即恢复 Enter 发送。
- **已核实**：新任务面板（`views/newtask.go`）遵循 `MYGO_SCREENS.md` §1，使用 `Ctrl+Enter`（`TextArea.OnSubmit` 默认）提交，天然不受中文 IME 选词按 Enter 影响。

## 3. 真机验证待办清单（M4 切换前必测）

无窗口 `Tester.Compose` 只能验证 MyGo 事件分发与状态机，以下真机 TSF/IMM32 行为需在 Windows 11 真机人工复测并留档：

1. **微软拼音（TSF）**：输入拼音按 Enter 上屏英文串时，确认会话框不误发；按空格/数字选词后继续按 Enter 正常发送。
2. **搜狗拼音 / 小狼毫（Rime）**：候选框定位紧跟光标下方（验证 `TextArea` 滚屏后候选框不飞到窗口左上角）。
3. **Esc 取消组合**：组合期间按 Esc 只取消候选词，不关闭外层弹层（如重命名会话弹窗、设置页手动模型 ID 输入框）。
4. **切窗与失焦**：组合未完成时点击其他应用或切换左侧会话，确认不崩溃、不遗留脏预编辑串、不污染目标会话草稿。
5. **高分屏（125%/150%/200%）**：高 DPI 下候选窗锚点坐标无偏移。
