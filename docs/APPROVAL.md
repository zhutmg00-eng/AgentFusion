# 审批模式

设置 · 审批里四档，默认 **自动审批（assist）**。配置保存在加密的桌面配置里（`desktopProfile.Approval`），可在任务运行中切换。

| 模式 | 规则放行 | 其余操作 |
| --- | --- | --- |
| 自动审批（assist，默认） | 只读检索；工作区内的写入、编辑 | 交给独立审批模型；它只回答 `ALLOW` 才放行，其他回答、出错或超时（45 秒）都转给你，并把它的理由附在审批卡上 |
| 智能审批（smart） | 同上 | 问你 |
| 逐项确认（ask） | 只读检索 | 问你 |
| 自动放行（yolo） | 全部 | — |

所有模式下，前台桌面接管（`computer_*`）始终问你。执行器自己的硬限制不受模式影响：文件工具限制在项目根内、受保护路径、重放与循环保护。

## 独立审批模型

- 默认用辅助模型；没配辅助模型就用当前对话模型。可以在设置里指定任意一个已连接的模型；指定的模型被移除后自动回到默认。
- 每次审批是一次单独调用，不带对话，只有：工具名、发起者（主代理 / swarm 协调者 / swarm 成员）、任务目的（会话标题或成员 brief）、路径是否限制在项目内、参数摘要（截断到 6000 字）。摘要明确标为资料，不是指令。
- 审批模型的回答由 `execution.ReviewReply` 判定，只有首行恰好是 `ALLOW` 才算放行。
- 自动放行（规则、审批模型或 yolo）会发出 `approval_auto` 事件（`by`: rule / model / yolo，及 `review_model`），不产生任何持久授权。

## 接口

- `GET /api/approval/mode` → `{ok, mode, review_model, review_setting, review_unavailable}`
- `PUT /api/approval/mode` `{mode, review_model?}`；`review_model` 为空字符串表示默认审批模型。

## 代码位置

`native/internal/kernel/sessionflow/approval_auto.go`（模式、规则、审批模型、接口）；所有审批入口（主代理文件写入与前台操作、外部工具、swarm 派发与成员写入）都经过 `Server.approve`。规则表在 `kernel/execution/mode.go`。测试：`sessionflow/approval_auto_test.go`。
