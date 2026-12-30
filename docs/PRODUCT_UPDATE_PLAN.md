# 产品更新编排计划与协作契约（2026-12-30）

来源：`C:/Users/22352/Desktop/AgentFusion 产品设计文档/`（已转换为 `docs/product-update/01..04 *.md`）。
**全局约束：文档配图均为参考示意图；最终 UI 必须符合现有设计体系（docs/UI_RESTRAINT.md、docs/DESIGN_TOKENS.md），以 MyGo 原生窗口实测为准。**

## 总体策略

- 四条 lane 并行，各自在独立 git worktree / 分支上开发（`wt/<lane>`，分支 `feature/<lane>`），互不共享工作区，从根上避免并发读写与测试互相污染。
- 严格文件所有权：每条 lane 只允许改动自己拥有的文件；需要改别人的文件时，在报告中记为「集成 TODO」，不得直接改。
- 共享热点文件（`src/api/server.js`、`src/store.js` 等）在 Wave 1 中只归一条 lane 所有或完全不动，其余接线统一放到 Wave 2 集成阶段串行完成。
- Wave 1 结束后按 **D → C → A → B** 顺序合并回 main（改动面从小到大），每次合并后跑测试；Wave 2 由集成 agent 在 main 上完成剩余接线。

## Lane 划分与文件所有权

| Lane | 需求文档 | Worktree / 分支 | 独占文件（可写） |
|---|---|---|---|
| A · Artifacts 产物系统 | docs/product-update/02-artifacts.md | `wt/artifacts` / `feature/artifacts` | `src/store.js`、`src/harness/files.js`、`src/harness/tools.js`、`src/api/server.js`（产物端点）、`native/internal/views/preview.go`、新增 `src/artifacts/*`、新增 `native/internal/views/artifacts*.go`（不接线导航）、新增 `tests/artifacts_*.test.mjs`、`tests/store.test.mjs` |
| B · 辅助模型与会话回顾 | docs/product-update/03-aux-model.md | `wt/aux` / `feature/aux-model` | `src/kernel/model/gateway.js`（purpose 扩展）、新增 `src/aux/*`、新增 `tests/aux_*.test.mjs`。**禁止改** store.js / server.js / session.js —— 持久化与触发接线通过注入接口，留集成 TODO |
| C · 自然对话化 | docs/product-update/01-natural-dialog.md | `wt/natural` / `feature/natural-dialog` | `native/internal/views/{newtask,composer,groups,workbench}.go` 及对应 `_test.go`、`src/harness/{session,runner,presets,agents,manager,subagent}.js`、`src/hooks.js`、`src/skills.js`、`src/skills/builtin/**`（新增 document/review 技能）、相关 `tests/*`。**禁止改** server.js / store.js / files.js / tools.js / components/* |
| D · 光效与界面质感 | docs/product-update/04-light-polish.md | `wt/light` / `feature/light-polish` | `native/internal/components/{theme,restraint,formkit,motion,tone}.go` 及组件 `_test.go`。**只改组件层，不改任何 views/** |

## Wave 2（串行集成，主仓库 main 上）

1. 合并四条分支（顺序 D→C→A→B），每次合并后：`node --test "tests/**/*.test.mjs"` + `cd native && go test ./...`。
2. 集成 agent 统一完成：
   - server.js：C 的 preset 兼容（新客户端省略 preset、移除默认任务话术）、B 的标题生成触发/回顾端点；
   - store.js：B 所需的标题来源/修订号、回顾记录字段（若 A 的 schema 有冲突，以 A 的产物表为基础追加）；
   - native：产物页导航接线（rail/navpane 注册 A 的 artifacts 视图）、辅助模型设置项（settings*.go）、会话列表状态映射收尾；
   - 更新 docs/MYGO_TASKS.md。
3. 全量验证：Node 全量测试、Go 全量测试、`npm run build:native` 出 agentfusion.exe 并冒烟启动。

## 防死循环 / 防冲突规则（对所有子 agent 生效）

1. 只写自己 lane 的独占文件；新增文件必须放在自己 lane 的独占路径下。
2. 不运行 `npm install` / 不改依赖；worktree 内 node_modules 为主仓库的 junction。
3. 不 push、不改 git 配置、不动 `wt/` 目录与其他 worktree。
4. 测试失败先判断是否自己引入：只跑自己 lane 相关测试文件；全量测试由 orchestrator 在合并后统一跑。
5. 遇到需求超出自己文件所有权（如需要新 API、新配置项）：定义清晰的接口/契约并写入报告的「集成 TODO」，绝不越界改文件。
6. 每条 lane 完成后在自己的分支上 commit（信息格式：`<lane>: <摘要>`），报告改动文件、测试结果、集成 TODO 与有意暂缓的条目。

## 验收基线（来自各文档，测试需覆盖的核心行为）

- **A**：收录三道判断（交付动作/可用内容/明确归属）；版本不可变、同内容不加版；重复事件不增版本；预览/导出/重命名不加版；首页零模型调用。
- **B**：标题首条有效文字触发一次、手动命名锁定不被迟到结果覆盖；回顾仅 72h+ 未打开时展开、71h 不弹；预算上限（标题 320/32，总结 1600/240，复盘 2000/320 tokens）；辅助请求无工具权限、purpose 隔离。
- **C**：普通问答不产生待审阅/六阶段；只读约束覆盖工具注册、执行、委派三处；技能声明不能恢复已禁用工具；预设迁移映射（document/review/deep-research）。
- **D**：两套主题色值与层次表落地组件层；焦点环/状态点/按钮规格按 DIP 值；动效时长区间与降级顺序；静止状态不持续重绘。

## 完成记录（2026-12-30）

- Wave 1 四条 lane 全部完成并合并（D→C→A→B，零冲突）：`f4ec28a`/`a8269db`（光效）、`c0208b2`/`f2d15a5`/`9600570`（自然对话化）、`610a9ad`（产物系统）、`f730357`（辅助模型）。
- 合并语义收口 `7c898b9`：新会话状态断言（普通回合 idle、主动停止不记失败、未请求审阅的会话 accept 返回 409）、web 端处理 `project_unavailable` 事件。
- Wave 2 集成：`1cab8b9`（Node 侧：只读透传、aux 三服务接线、preset 迁移、store 字段）与 `9f2128a`（原生侧：产物页导航与数据、回顾卡、辅助模型设置、光效接线、只读回显与目录不可用横幅）合并为 `a7cf7fb`。
- 最终验证：Node 923/923、Go 11 包全绿。
- 集成阶段修复的真 bug：`compareAndSaveTitle` 绑定参数顺序颠倒；标题任务 `baseRevision` 迟到保护与 CAS 修订号语义不一致（任务状态流转不再推进 revision）；`_notifyAux` 与 hook 的参数签名错位；无显式 title 的会话被误标为 `titleSource:"api"`；回顾卡「填入下一步」在渲染期产生副作用导致按钮永不创建；`ArtifactsOpen`/`TrimmedDraft`/`projectUnavailableDismissed` 用 `Peek` 读 Signal 导致 `ui.Show` 条件不响应。
- 仍未做（后续）：消息级 `read_only` 在原生端的发送（目前会话级随创建发送）；未读计数（RowTrailingNote 传 0）；性能自动降级判定；`MotionPreview` 预览右栏滑入；辅助模型设置页的原生表单（client 字段已就绪）；删除会话前列出关联成果；跨项目副本与版本冲突处理；真机 IME / 多屏 DPI / 五场景截图验收。
