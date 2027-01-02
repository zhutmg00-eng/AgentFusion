# Swarm（`/swarm`）

在输入框里以 `/swarm 任务` 开头发消息，本回合就由协调者带着几名成员一起完成：协调者拆分任务、分派、裁决并向用户汇报，成员各自干活，所有交流写在一块只追加的共享看板上。桌面端在输入框上方显示概览条，右栏是看板面板（看板 / 成员 / 关系图，可回放）。

`/swarm` 只在桌面端可用；无桌面的会话宿主会回答「/swarm 只在桌面端可用」。不能与 `/plan` 同用，需要会话允许子代理且不是只读。

## 角色

| 角色 | 做什么 | 能否写文件 |
| --- | --- | --- |
| coordinator | 当前回合的主代理：`swarm_add_worker` 分工、`board_post` 备注、`swarm_finish` 收尾；自己不改项目文件 | 否 |
| worker（执行者） | 按 brief 干活，交回结果 | 是（在隔离里，见下） |
| scout（侦察员） | 调查、读资料 | 否 |
| verifier（验证者） | 独立复核最新结果，严格回答 `{"verdict":"pass|fail","reason":...}` | 否 |

收尾闸门：至少一条成员结果，且验证者对**最新**结果给出 pass，没有成员仍在执行，`swarm_finish` 才会通过。回合结束时看板若还在进行，记为失败（或用户停止），并停止所有成员。

护栏由 `kernel/orchestration/swarm_plan.go`（纯函数）裁决：最多 8 名成员、128 条帖子、正文 4000 字、brief 1500 字、乒乓次数上限。每次派发与收尾都要用户批准。

## 文件隔离（`native/internal/kernel/swarmfs`）

模式由系统按项目文件夹自动选择，用户不需要做任何选择。看板读模型里 `isolation` 为 `worktree` 或 `drafts`（首个成员派发前为 `pending`）。

### 工作副本（git 项目）

- 开始时给用户当前工作区拍快照（临时索引 + `commit-tree`，包含未提交和未跟踪但未忽略的文件），不动用户的索引、分支和 stash，不建分支。
- 集成副本 `<数据根>/workspace/swarm/<id>/_integration`；每名执行者一个独立 worktree，从集成副本当前状态分出。`node_modules`、`.venv` 等被 git 忽略的依赖目录以链接共享（Windows 用目录联接）。
- 执行者交回结果时，把它自上次合入以来的改动 3-way 合入集成副本；冲突时集成副本保持原样，看板写明冲突文件。
- 验证者在集成副本上只读复核。
- `swarm_finish` 通过后一次性把集成结果应用到项目目录；项目在期间被改过、补丁应用不上时不覆盖任何东西，补丁保存为 `<数据根>/workspace/swarm/<id>.patch`。
- 停止或失败时项目目录不被改动，已合入的工作保存为同名补丁。结束后 worktree 全部删除并 prune。

### 分稿模式（普通文件夹 / 办公文档）

Word、Excel、PPT 是二进制文件，git 无法合并，也不适合 worktree。非 git 文件夹使用分稿模式：

- **草稿区**：每名执行者一个 `项目/.swarm-drafts/<id>/<成员名>/`（文件工具被限制在项目根内，所以放在项目里）；其他成员只能读。结束时整个草稿目录移出项目，保存到 `<数据根>/workspace/swarm/<id>/drafts/`。
- **按负责范围写入**（`Drafts.Check`，在审批之前执行，越界直接拦下并把原因告诉模型）：
  - 自己的草稿区：放行；别人的草稿区：拦下。
  - `avoid` 里的路径：拦下。
  - 别的在场成员 `owns` 的文件：拦下，提示写成草稿再点名负责人（已停止成员的范围释放）。
  - 自己有 `owns` 时只能写 `owns` 里的文件（文件、目录、`*`、`**`、`?`）；没写 `owns` 的执行者可以写没人认领的文件。
  - 侦察员与验证者只读。
- **备份**：项目文件第一次被写之前复制到 `<数据根>/workspace/swarm/<id>/backup/`，清单 `manifest.json`（路径 → 原来是否存在），每次写入后立即落盘。
- **结束**：看板写明改动了哪些文件、原文件已备份；`landing = {mode:"drafts", files, restorable}`。
- **一键还原**：`POST /api/sessions/:id/swarm/restore`（最近一次 swarm，必须已结束）恢复备份、删除新建文件，看板追加还原结果；重复调用返回 `already: true`。桌面端在看板标题下显示「已写入项目 · N 个文件，原文件已备份」与「还原改动」，点击后先确认。
- **协调者提示**：文档类任务按章节或文件分工，每人 `owns` 自己的章节或草稿，再指定一名执行者 `owns` 最终成品文件负责合稿；同一份 Word / Excel / PPT 同一时间只交给一名成员。

### 写入权限如何放行

子代理默认只读（`children.go` 的所有通道都是 `ReadOnly`，模型请求在子代理可写时被拒绝）。唯一例外是 swarm 执行者：`sessionflow/swarm_fs.go` 的 `runMember` 在该成员子任务的 context 里放入 `childEffects`（授权、效果预约、逐次审批、范围检查、写前备份），并使用 `swarm-writer` 通道（read / ls / write / edit）。没有这个 context 的子任务即使指定 `swarm-writer` 也拿不到写工具，模型请求会被拒绝。成员写入同样经过审批模式（见 APPROVAL.md）：默认自动审批下，项目内的写入按规则放行。

## 看板读模型

会话快照的 `swarm` 字段：`id`、`title`、`objective`、`status`（running / done / stopped / failed）、`isolation`、`summary`、`stop_reason`、`post_count`、`members`（`name`、`role`、`state`、`brief`、`owns`、`avoid`、`turns`、`merges`、`workdir`、`drafts`）、`posts`（`seq`、`from`、`kind`、`body`、`mentions`、`verdict`、`reply_to`）、`landing`（`mode`、`ok`、`stopped`、`files`、`added`、`removed`、`patch_path`、`restorable`、`restored`）。另有 `worktree` / `drafts_state` 两个持久化字段，仅供宿主重启后恢复与清理。

## 代码位置

| 内容 | 位置 |
| --- | --- |
| 看板、工具、收尾闸门 | `native/internal/kernel/sessionflow/native_board.go` |
| 隔离的接线、成员效果、还原接口 | `native/internal/kernel/sessionflow/swarm_fs.go`；路由在 `http.go` |
| worktree 与分稿 | `native/internal/kernel/swarmfs/` |
| 可写子代理的钩子 | `kernel/orchestration/manager.go`（`NativeWorker.Approve/Guard/BeforeWrite`）、`kernel/execution`（`Config.Guard`、`Refusal`） |
| 护栏裁决 | `kernel/orchestration/swarm_plan.go` |
| 桌面端 | `internal/views/swarm.go`、`model_swarm.go`；`internal/app/swarm.go`；`internal/client/swarm.go` |
| 测试 | `swarmfs/swarmfs_test.go`、`sessionflow/swarm_fs_test.go`（含经真实子代理工作器的写入拦截）、`views/swarm_test.go` |

## 已知限制

- 成员是一次性子任务：交回结果即结束，不能在看板上被再次 @ 唤醒；需要返工时协调者重新派发。
- 成员只有 read / ls / write / edit，没有 shell 或插件工具，所以分稿模式的范围检查没有绕过途径；将来给成员加 shell 时需要同样纳入范围检查或审批。
- Windows 上的目录联接与 worktree 删除未经实机验证。
