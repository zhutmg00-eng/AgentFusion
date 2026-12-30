# AgentFusion 文档

当前版本的启动和部署见[操作手册](OPERATIONS.md)，本机接口见 [API 指南](API.md)，访问边界见[安全说明](../SECURITY.md)。以下规格、交接和验收文件记录各阶段的设计背景。

## 当前架构

- `native/` 是新的 **Go + MyGo 全原生 Windows 桌面**（W1–W3 已完成 M1 闭环：受控启动、DPAPI 凭据桥、三栏工作台、设置页 v1、新任务、长回复分块时间线、会话管理与退出保护）。
- `src/desktop/` 是 Node 侧受控桌面启动入口（NDJSON 控制帧协议、回环鉴权门与 DPAPI 凭据适配）。
- `desktop/` 与 `web/` 为过渡期 Electron / 浏览器工作台（行为对照与回退）。
- `src/api/` 串接会话、项目、审批、工具集和模型目录。状态进入 `src/store.js` 管理的 SQLite，事件经 `src/events.js` 广播。
- `src/harness/` 是 0.4.0 的单一 harness 核心：主代理会话（`runner.js`）、内核后端适配（`kernel_backend.js`）、会话状态机（`session.js`）、原生 `subagent` 工具（`subagent.js`）、子代理档案（`agents.js`）、任务方式预设（`presets.js`）、任务文件空间（`files.js`）与上下文监控（`context_monitor.js`）。
- `src/kernel/` 是自研的 **AgentFusion Kernel**（P6 起为唯一内核）：会话树与 sqlite 存储、模型网关与协议适配器（OpenAI Chat 兼容 / Responses / Anthropic / 自定义回环）、内置工具（`read/write/edit/bash/powershell/grep/find/ls`）、回合与重试、上下文预算与压缩、守护（循环守卫/输出截断/审批闸门）、任务运行时（`kernel_tasks`）、mission 台账与 Sprint Harness。`src/engine/` 只负责模型目录发现与 provider 设置，不再依赖 pi；`FUSION_KERNEL` 开关已废弃（恒为开启）。旧的 `src/rooms/`、`src/dm/`、`src/engine/bot.js`、`chief.js`、`archetypes.js`、`src/skills/learn.js`、`judge.js` 以及旧前端模块与 CSS 已删除。
- `scripts/` 提供桌面启动、Windows 打包、冒烟和路径审计。源码的本地验证和 GitHub Actions 统一用 `npm test`。

## 1. 项目规格与契约（先读）

| 文档 | 内容 |
|---|---|
| [MyGo 全原生桌面设计](MYGO_DESKTOP.md) · [界面清单](MYGO_SCREENS.md) | 设计提案与可运行原型。覆盖 Electron 退役、Go 原生 UI、服务复用、凭据迁移和发布验收 |
| [前端架构](FRONTEND_ARCHITECTURE.md) · [设计令牌](DESIGN_TOKENS.md) · [界面克制化](UI_RESTRAINT.md) | 原生前端分层（client / app / views / components）、数据流与信号主线程规则、组件清单、令牌使用规则、新增界面步骤与截图测试 |
| [开发规范](DEV_CONVENTIONS.md) | **新增依赖 / MyGo 编码 / 社区资源登记表的唯一入口**（2026-12-29 调研后更新） |
| [桌面启动协议](DESKTOP_PROTOCOL.md) · [任务拆解](MYGO_TASKS.md) | Go 宿主 ↔ Node 服务协议 v1（含 DPAPI 凭据桥），以及 W1–W3 交付与验收记录 |
| [MyGo 调研](research/) | [核心能力](research/mygo-core.md) · [社区生态](research/mygo-ecosystem.md) · [配套 Go 库](research/mygo-libs.md) · M0 实测（[长 Markdown](research/m0-long-markdown.md) / [字体与长流](research/m0-fonts-stream.md) / [IME](research/m0-ime.md) / [缩放与 DPI](research/m0-dpi-zoom.md) / [Windows 构建](research/m0-build-windows.md) / [语法覆盖](research/m0-syntax-coverage.md)） |
| [`HARNESS_ARCH.md`](HARNESS_ARCH.md) | **0.4.0 架构**：单一 harness + 原生 `subagent`、子代理档案、任务方式预设、事件模型、保留与移除清单 |
| [`FUSION_SPEC.md`](FUSION_SPEC.md) | 产品规格（历史）：群主分派/权限/群文件/小群/标识的原始构想与实现映射、里程碑 |
| [`CONTRACT_ROOM.md`](CONTRACT_ROOM.md) | 房间/回合/消息/事件的旧接口契约（历史，0.4.0 已移除群聊形态） |
| [`CONTRACT_API.md`](CONTRACT_API.md) | HTTP API 历史契约（路由、请求/响应、错误码）；当前接口见 [API.md](API.md) |
| [`BORROWED.md`](BORROWED.md) | 全量借鉴清单：pi / omp / Hermes 的机制、来源、落地与差异（七节） |

## 2. Hermes 吸收（设计与证据）

| 文档 | 内容 |
|---|---|
| [`hermes/ADOPTION_MATRIX.md`](hermes/ADOPTION_MATRIX.md) | **总表**：18 项采纳/改写/部分 + 4 项不采纳 + 1 项未做，逐项带证据与验证 |
| [`hermes/HERMES_ARCH.md`](hermes/HERMES_ARCH.md) | Hermes 架构解剖：工具/审批/技能/记忆/压缩/委派；我们抄什么、不抄什么 |
| [`hermes/OMH_AND_CONTEXT.md`](hermes/OMH_AND_CONTEXT.md) | oh-my-hermes 契约层（fanout/证据阶梯/记忆审查/hook 分类）与 Hermes 压缩、委派 |
| [`hermes/CONTRACT.md`](hermes/CONTRACT.md) | 六轮吸收的**代码契约**（§3/§7/§8/§9/§10）：模块签名与语义 |
| [`hermes/APPROVAL.md`](hermes/APPROVAL.md) | 审批：8 条地板、三态缓存、熔断、审计、等待与失败语义 |
| [`hermes/TOOLSETS.md`](hermes/TOOLSETS.md) | 命名工具集、includes、末端减除、角色裁剪、姿态 |
| [`hermes/SKILLS.md`](hermes/SKILLS.md) | 技能守卫 21 条规则、用量遥测、策展流转 |
| [`hermes/LEARN.md`](hermes/LEARN.md) | 学习闭环：质量闸门 → 五段 playbook → signature 去重 → 提案 |
| [`hermes/JUDGE.md`](hermes/JUDGE.md) | reviewer 三态裁决解析：未表态 ≠ 通过、否定语境、中英混合、多 reviewer |
| [`hermes/MEMORY.md`](hermes/MEMORY.md) | 记忆：三级 scope、FTS5、去重、审计、注入方式 |
| [`hermes/CONTEXT.md`](hermes/CONTEXT.md) | 上下文：水位/增量/确定性摘要/预算裁剪（−62.6% 实测） |
| [`hermes/EVIDENCE.md`](hermes/EVIDENCE.md) | 证据阶梯 observed/prepared/mismatch 判定表、工具化与级联 |
| [`hermes/FANOUT.md`](hermes/FANOUT.md) | 任务单元契约：写域冲突、依赖拓扑序、错误码 |
| [`hermes/EXECUTOR.md`](hermes/EXECUTOR.md) | 执行短路：6 状态机、失败传播、终态先到先得 |
| [`hermes/APPROVALS_UI.md`](hermes/APPROVALS_UI.md) | 审批面板：模式/待裁决/审计/徽标（前端） |
| [`hermes/EVIDENCE_UI.md`](hermes/EVIDENCE_UI.md) | 证据徽标：消息三态、群头汇总、检查器面板（前端） |
| [`hermes/SKILL_PROPOSALS_UI.md`](hermes/SKILL_PROPOSALS_UI.md) | 技能提案面板：筛选/卡片/两段式采纳/拒绝延后（前端） |
| [`hermes/README.md`](hermes/README.md) | 上述文档的目录与阅读顺序（写作时索引） |

## 3. 验收记录（时间序，含失败与修复）

| 记录 | 内容 |
|---|---|
| [`verification/WORKBENCH_033.md`](verification/WORKBENCH_033.md) | 0.3.3 深度调研与 Windows 安装验收 |
| [`verification/WORKBENCH_032.md`](verification/WORKBENCH_032.md) | 0.3.2 Chief 首屏、统一模型路由选择、主题与桌面验收 |
| [`verification/WORKBENCH_031.md`](verification/WORKBENCH_031.md) | 0.3.1 工具选择、任务上下文、Flash 4.1 实测与响应式界面 |
| [`verification/WORKBENCH_030.md`](verification/WORKBENCH_030.md) | 0.3.0 任务发起、附件、真实交付、验收恢复和桌面冒烟 |
| [`verification/WORKBENCH_020.md`](verification/WORKBENCH_020.md) | 0.2.0 工作台、访问边界、真实模型和 Windows 便携版 |
| [`verification/HERMES_ROUND2.md`](verification/HERMES_ROUND2.md) | 审批/工具集/技能/记忆落地验收 |
| [`verification/HERMES_ROUND3.md`](verification/HERMES_ROUND3.md) | 上下文水位/证据阶梯/压缩策略验收 |
| [`verification/HERMES_ROUND4.md`](verification/HERMES_ROUND4.md) | 小群回收/fanout 契约/证据工具/徽标 |
| [`verification/HERMES_ROUND5.md`](verification/HERMES_ROUND5.md) | 执行短路/学习闭环/手动 learn |
| [`verification/HERMES_ROUND6.md`](verification/HERMES_ROUND6.md) | judge 三态/提案面板 |
| [`verification/HERMES_FINAL.md`](verification/HERMES_FINAL.md) | **最终总记录**：294 测试 / 源码 e2e / 打包 e2e / 冒烟 / C 盘 |

## 4. 面向用户

| 文档 | 内容 |
|---|---|
| [`OPERATIONS.md`](OPERATIONS.md) | 软件使用、部署、备份和故障排查 |
| [`../README.md`](../README.md) | 功能概览和快速开始 |

## 5. 建议阅读顺序（新同事）

1. [README](../README.md) 和[操作手册](OPERATIONS.md)。
2. [单一 harness 架构](HARNESS_ARCH.md)、[本机 API 指南](API.md)与 `src/harness/` 源代码。
3. [历史交接](archive/HANDOVER.md)、[原始规格](FUSION_SPEC.md)、[房间契约（历史）](CONTRACT_ROOM.md)和 [Hermes 机制说明](hermes/README.md)。
4. [历史验证记录](verification/HERMES_FINAL.md)和[借鉴机制](BORROWED.md)。
