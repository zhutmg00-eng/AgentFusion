# Alma 技能系统与自我进化机制

> 源码：`github.com/yetone/alma` @ `95894901`，本地 `D:\AgentFusion\temp\alma-src`
> Alma 有 Node(electron) / Go(server-go) 双写实现，注释里标 `go-bridge(xxx)` 处即镜像。本文以 Electron 为主线。行号 = 该 commit 的真实行号。

## 0. 一页速览

| 层 | 载体 | 关键位置 |
|---|---|---|
| 技能定义 | `SKILL.md`（YAML frontmatter + Markdown），放 7 类目录 | `skills/skillsManager.ts:292,194-202,241` |
| 渐进披露 | 系统提示只放「名 + 一句话描述」，正文由 `Skill` 工具按需读 | `turn-skills.ts:245-252`、`tools/skill.ts:38` |
| 自动选技能 | 独立「工具模型」在回复前跑 JSON 选择器 | `skill-analysis.ts:63-165` |
| 自生成/自进化 | 回合后两段 LLM → 建议卡或落盘；改 `SOUL.md` / `MEMORY.md` / `HEARTBEAT.md` | `skill-extraction.ts:54,104,305`、`server.ts:27226`、`persona-context.ts:95-130`、`bin/alma:5297` |
| 扩展点 | 插件（进程内 import + 权限）、`~/.config/alma/hooks.json` | `plugins/pluginManager.ts:600`、`hooks/hooksManager.ts:79` |

架构口号（写进系统提示，`turn-prompt.ts:521`）：**SKILLS FIRST — "Your core tools handle files, shell, and tasks. ALL extended capabilities are provided by skills."**

---

## 1. 技能定义与格式

### 1.1 frontmatter schema

`skills/skillsManager.ts:22-34`

```ts
export interface SkillMetadata {
    name: string; description: string; license?: string;
    'allowed-tools'?: string[];           // 该技能需要的工具 → 进本回合工具面
    'always-inject'?: boolean;            // 常驻系统提示（绕过自动选择）
    'disable-model-invocation'?: unknown; // Claude Code 字段：模型不可自选，只能用户点名
    metadata?: Record<string, unknown>;
}
```

只有 `name`/`description` 必填，缺任一整条丢弃（`:302-310`）。`description-zh/ja` 只是 UI 用的本地化字段，**加载器不读**（`bundled/skill-hub/SKILL.md:6-7`）。
`isManualOnly()`（`:38-41`）接受 `true` 或字符串 `"true"`；命中后 `offered()` 恒 false（`:779-781`），技能永不进候选，只在用户消息点名时由 `Skill` 工具放行（`manualSkills.ts:24-29`，识别 `/name`、`/skills:name`、`<name>` 三种写法，`:10-17`）。

### 1.2 frontmatter 修复器（真实踩坑）

`skills/frontmatter-repair.ts:1-6` 注释说明动机：

> A SKILL.md frontmatter that YAML refuses only because a plain value holds `": "`（`description: … Trigger: a, b`）is read the way its writer meant: that value, quoted. … Alma's own skill extraction wrote them (#730).

`repairFrontmatter()`（`:25-50`）给含 `": "` 的裸标量加引号并折叠续行；`parseFrontmatter()`（`:53-65`）先正常解析、失败再解析修复版；`sanitizeSkillMd()`（`:70-87`）在**写盘前**做同样修复。**设计意图**：自生成内容必产生脏 YAML，纠错放进解析与写入双端，而不是丢弃技能。Go 镜像 `server-go/internal/skills/repair.go`。

### 1.3 存放位置与来源优先级

构造器 `skillsManager.ts:194-202` + 项目读路径 `:241`：

```
~/.config/alma/skills  'personal'    ~/.claude/skills   'claude-code'
~/.codex/skills        'codex'       ~/.agents/skills   'agents'（skills.sh 生态）
~/.claude/plugins      'marketplace'（读 installed_plugins.json → 各插件 skills/）
~/.agents/plugins/<p>/skills  'agents'（Agent Plugins 1.0，agentPlugins.ts:56-65）
<ws>/.claude/skills < <ws>/.agents/skills < <ws>/.alma/skills   'project'（后者覆盖前者）
app 内置 electron/skills/bundled   'bundled'
```

合并逻辑 `loadSkills()`（`:628-676`）：反向（低→高优先级）写入 `Map<小写名, skill>`，天然按名去重。规则：

- `bundled` 对 personal / claude-code / agents / marketplace **不可被遮蔽**（`:628,639,646,655`）；
- **pinned** = `new Set(['herdr'])`（`:16`）连 codex/project 也不能覆盖（`:624,637,650`）；
- 例外：personal 同名目录带 `.replaces-built-in` 标记文件 = 用户自己那份内置副本，允许取代（`:19,661-666`）；
- `codex` / `project` 可以覆盖 bundled（`:645-651`）。

`writableSkillDir()`（`:975-1005`）解决「更新内置技能写进 app 包、下次更新就丢」：拷到 `~/.config/alma/skills/<name>` 并写标记文件；pinned 直接抛错拒写。
`newestBundledState()`（`:134-157`）是一处**反面教材**：技能 id 是绝对路径 sha256 前 16 位（`:283-285`），Linux AppImage 每次挂载到新 `/tmp/.mount_AlmaXXXX` → 用户开关状态丢失，于是按目录名回溯「最新一条已保存状态」。

### 1.4 启用/禁用、排序、缓存

- 状态表 `SkillDBState {id, path, enabled, sortOrder, updatedAt}`（`:106-112`），回调注入 `setDBCallbacks()`（`:207`）；磁盘是唯一真相，DB 只存 UI 状态：`enabled = dbState?.enabled ?? true`（`:692-698`，**新技能默认开**）。
- `sortOrder` 决定 `<available_skills>` 顺序（`getAllSkills()` `:732`）。
- 30s 缓存，key = workspace + disabledFolders（`:190, 549-558`）；`refresh()` 先 `invalidateCache()`（`:725-729`）。

### 1.5 平台/可用性条件（offer gate）

`skillsManager.ts:159-163`：`platformSkillOffered(platform, arch)` 返回 `{ screenshot: mac, 'computer-use': mac, voice: mac && arch === 'arm64' }`。
接线 `server.ts:10083-10089`：`setOfferGate('herdr', () => herdrAvailable() && !builtinCoderChosen(...))`、`setOfferGate('board', herdrAvailable)`，再循环注册平台门。
`offered()`（`:779-787`）：manualOnly 一律不可见；有 gate 就**动态求值**；gate 抛异常 fail-open。
`offerSplit()`（`:747-753`）把 enabled 切成 `{enabled, unoffered}` id 两组，这是「Go 与本进程对技能状态达成一致」的握手（`turn-skills.ts:67-86`）。`subagentSplit()`（`:760-771`）再把 `HANDOFF_SKILLS = {herdr,lead,legion,board}`（`:165`）划进 unoffered —— 子代理已拿到任务，再给它 herdr 会把同一任务又派出去。

---

## 2. 技能如何进上下文（progressive disclosure）

### 2.1 三档披露

| 档 | 内容 | 生成处 |
|---|---|---|
| ① `<available_skills>` 常驻 | `- "name": description` 全文 | `turn-skills.ts:245-249` |
| ② `<other_skills>` 未选中但已启用 | `- "name": 首行 ≤90 码点` | `turn-skills.ts:149-161`（`brief: true`） |
| ③ 正文 | 调 `Skill` 工具才进上下文 | `tools/skill.ts:61-120` |

`buildSkillsContext()`（`skillsManager.ts:870-907`）：

```ts
const line = description ? `- "${skill.name}": ${description}` : `- "${skill.name}"`;
return opts?.withPaths ? `${line} (read: ${path.join(skill.path,'SKILL.md')})` : line;
```

三种裁剪：`namesOnly`（`:888-891`，只有名字）、`brief`（`briefSkillDescription` 首行 ≤90 字符，`:1281-1287`）、`withPaths`（给没有 Skill 工具的 ACP agent 附绝对路径）。

**为何要 `<other_skills>`**（`turn-skills.ts:137-148` 注释）：自动选择只挑一小部分；其余 enabled 技能以 90 字符首行列出，模型漏选时还能靠 `Skill` 兜回。引入语本身是强指令（`:149-152`）：

```
Also installed and enabled: whenever the task, or a step of it, needs one of these
(also when the way you are trying does not work), load it with the Skill tool by name.
```

### 2.2 「必须先查技能列表」的强制规则

系统提示 `skillsFirstPrompt`（`turn-prompt.ts:521-534`）：

```
SKILLS FIRST — This is your core architecture principle. NEVER bypass it.
1. Check <available_skills> first … use the Skill tool directly. Do NOT search again.
2. Search for new skills — only if no skill in <available_skills> covers the task,
   use `alma skill search <query>` to find and install new ones.
3. Fall back to ToolSearch or raw Bash — only when no skill (installed or installable) covers it.
- Follow skill instructions exactly — do NOT improvise your own approach when a skill exists.
```

`Skill` 工具自述再叠一层（`tools/skill.ts:38-60`）：`invoke this tool IMMEDIATELY as your first action` / `NEVER just announce … without actually calling this tool` / `This is a BLOCKING REQUIREMENT`。
`turn-guide.ts:117` 补工具分工：`Use ToolSearch when … discover what tools exist. Use Skill when the user asks to search/install/use a skill or when a skill directly covers the task.`

### 2.3 常驻（always-inject）与硬编码强制项

`getAlwaysInjectSkills()`（`skillsManager.ts:742-744`）；内置只有 3 个：`image-gen`、`programmatic-tools`、`references`（各自 `SKILL.md:6` 的 `always-inject: true`）。
它们 + 显式选中进系统提示（`turn-skills.ts:250`）；自动选中的其余走 `picked` → 进**动态上下文 once 块**（`server.ts:29827`）。理由（`turn-skills.ts:38-45`）：系统提示在整段历史之前，每加一条技能会让历史重新计费。
自动模式另有硬编码：群聊（chatId 以 `-` 开头）必给 `GROUP_CHAT_SKILLS = ['telegram','send-file','web-search','web-fetch','selfie','image-gen']`（`:133,187-197`）；演示必给 `presentations`（`:199-206`）。

### 2.4 选择模式与三道门控

`turn-skill-gate.ts:24-35`：

```ts
export function autoSkills(threadSkillIds, defaultSkillSelection): boolean {
    if (threadSkillIds === '__auto_skill__') return true;                        // AUTO_SKILL_SELECTION
    if (threadSkillIds === '__auto__') return defaultSkillSelection !== 'all';   // 旧标记兼容
    return (threadSkillIds == null) && defaultSkillSelection === 'auto';
}
```

三道闸（接线 `server.ts:29841-29871`）：

1. `gateSkillTool()`（`turn-skill-gate.ts:37-47`）—— 用户把技能全关时**把 `Skill` 从工具目录摘掉**。注释明说：只不列 `<available_skills>` 不够，模型还能经 ToolSearch 够到或直接点名，而 `Skill` 能执行任意 enabled 技能。
2. `searchableBuiltins()`（`:49-54`）—— ToolSearch 只能提供本回合目录里真有的内置工具。
3. `turnSkillAllow()`（`:65-69`）—— 显式选过技能的会话只能加载本回合那批；自动模式返回 `null`（任意 enabled）。执行层再校一次（`tools/skill.ts:87-92`）。

**亮点**：门控做在「提示词文本 / 工具目录 / 工具执行体」三处独立位置，`turn-skill-gate.ts:1-13` 逐条记录了漏做任一处的事故（Discord: Lifesign，"image-gen with every skill cleared"）。

### 2.5 `allowed-tools` 反向驱动工具面

`turnSkills()` 末尾（`turn-skills.ts:265-281`）：`const required = new Set(['Bash','Skill'])` 为基线，遍历 `ids` 把每个技能的 `allowedTools` 并进去，再拆成 `autoRequiredTools`（本回合新选中才要）与 `pickedRequiredTools`。
`server.ts:29829-29834` 把 `skillRequiredTools/skillAutoTools/skillPickedTools` 交给 `gateTurnToolSet()`（`turn-tool-set.ts:44-78`）扩张工具集与 `initialActiveTools`。
`ids.length === 0` 的分支仍 `out.requiredTools = ['Bash','Skill']`（`turn-skills.ts:236-241`），注释：**不打断 prompt cache** —— 首个自动选中技能后续回合出现时，系统提示与工具列表都不突变。

### 2.6 顺序稳定（prompt cache）

`autoSelectionOrder.ts:16-20` 的 `mergeAutoSelection()` = `new Set(earlier)` 再逐个 add `current`，**只增不改**。
注释（`:1-15`）：以前「本轮优先 + 往轮其次」，任何没选中的回合（如后台任务通知）都会重排 `<available_skills>` → 改系统提示 → 整段会话 cache 重写。`picksNewAutoSelection()`（`:31-33`）进一步禁止 `source === 'background-resume'` 的回合新增选择。

---

## 3. 自动选择与发现安装

### 3.1 自动选择流水线

不是主模型自决，而是**独立工具模型**（`getEffectiveToolModel()`）在回复前跑一次选择器。`skill-analysis.ts:30-60` 是 prompt 骨架（`Available skills: - name (id: x): desc`，要求输出 `{skillIds, reasoning}`，规则「be conservative」「简单对话返回空数组」）。

- 候选 = `getEnabledSkills()` ∩ 项目白名单（`server.ts:29299-29294`）。
- 25 秒硬截断（`skill-analysis.ts:165` `AbortSignal.timeout(25_000)`）。
- 返回值**三层模糊解析**：精确 id → 冒号后缀 → 小写名（`:176-196`），因为 marketplace 技能 id 形如 `document-skills:algorithmic-art`。
- `tools/skills/memory` 三个 side 请求并行、各有 `headStartMs` 预算（`server.ts:29465-29485`），没回来就「不带它继续」（`capAnalysis`）。
- 结果写进消息 metadata `autoSelectedSkills`，下一轮在 `turnSkills()` 里读历史累加（`turn-skills.ts:171-181`）——**「一个会话里技能越用越多」的实现**；且只读 metadata 列不读正文（避开 base64 图片）。

### 3.2 `alma skill` 子命令

`bin/alma:5466-5616`（help `:1723-1743`）：

| 子命令 | 行为 | 行号 |
|---|---|---|
| `search`/`find <q>` | 跑 `npx/bunx skills find <q>`（skills.sh CLI） | `:5467-5480` |
| `list` | `GET /api/skills`，**跳过 enabled=false**，末尾单列「Turned off by the user, not available:」 | `:5482-5497` |
| `create <name> --file <f\|->` | 校验全量 frontmatter，写 `~/.config/alma/skills/<name>/SKILL.md`，再 `POST /api/skills/refresh` | `:5499-5545` |
| `install <owner/repo[@skill]>` | 先 `skills add <src> -g -y`，失败回落 `git clone --depth 1` | `:5547-5580` |
| `update` | `skills check` + `skills update` | `:5582-5597` |
| `uninstall <name>` | `rm -rf` 个人技能目录 | `:5599-5616` |

包管理器解析（`:60-74`）：`<resources>/bun/bun` → `vendor/bun/<platform>-<arch>/bun` → `~/.bun/bin/bun`。
技能列表页与刷新走 HTTP：`GET/PUT/DELETE /api/skills/:id`、`POST /api/skills/refresh`（`server.ts:9308-9313`）；`importSkill()`（`skillsManager.ts:1117-1200`）还支持 ZIP / 目录导入（ZIP 需根或唯一子目录有 `SKILL.md`，落地目录名 = frontmatter name 小写化 + 空格转 `-`）。

### 3.3 安全审阅 / 来源校验

**没有内容级审阅**（未找到对 skill 正文做静态扫描或人工审批的实现）。只有参数注入防护：

- `runSkillsCli()`（`bin/alma:80-95`）：优先 `execFileSync`（不经 shell）；Windows 上 npx 是 `.cmd` 必须过 `cmd.exe`，于是显式拒绝 `["%!\r\n]`。
- `personalSkillDir()`（`:97-113`）：`create`/`uninstall` **不经工具审批**，因此技能名必须是 `~/.config/alma/skills` 下**单层目录名**，拒绝 `/ \ :`、`.`/`..`、首尾空白。
- `cloneSkillRepo()`（`:115-122`）：仓库名 `^[\w.-]+$`，`git clone --depth 1 --` 用 `--` 断开选项注入。

动机来自 `postmortem/503-open-source-security-pass.md:213`：三个命令曾把参数拼字符串交给 `execSync`，而「技能名常常来自网页或模型输出，不能作为可信内容处理」。**这是可借鉴的负面清单。**

---

## 4. 命令执行与技能的桥接（`alma` CLI）

内置技能正文几乎全是 `alma …` 命令（`bundled/self-management/SKILL.md` 的核心就是一张命令表）。三段桥接：

1. **可执行文件**：`bin/alma`（16.6k 行 Bun/Node 脚本），打包到 `<resources>/cli/alma`。
2. **PATH 注入**：`tools/runningCli.ts:23-38` 的 `bindRunningCli()` —— 注释「Login shell startup files may reset PATH; bind the CLI after they run」：powershell 前缀 `$env:PATH = '<dir>;' + $env:PATH;`，POSIX 前缀 `export PATH='<dir>':"$PATH";`。调用点 `tools/shellManager.ts:312`。`toMsysPath()`（`runningCli.ts:13-21`）把 Windows `C:\a\b` 转 `/c/a/b`，否则 bash 按 `:` 切 `$PATH` 会把盘符切成独立条目（真实 bug）。
3. **系统提示约定**（`turn-prompt.ts:534`）：`The alma command is already in your PATH. Just run alma <subcommand> directly — do NOT use full paths… Always prefer alma CLI over raw HTTP API calls.`

`bin/alma` 内部 `api()`（`:167-190`）打本机 HTTP 端口，并把 `ALMA_TURN_TOKEN`/`ALMA_TOOL_CALL_ID`/`ALMA_THREAD_ID` 作 header 传出（`:169-171`）——**CLI 调用链能反查到是哪个回合、哪个工具调用发起的**。
**亮点**：技能不写 HTTP，只写 `alma xxx`；能力面收在 CLI 上，权限/审批/审计只覆盖「Bash 调 alma」一条路，技能正文因此极短。

---

## 5. 技能自动生成（skill-extraction）

### 5.1 触发与闸门

`server.ts:32027-32031`：回合结束异步启动，与「记忆抽取 / 快捷回复 / endResources」并列；Go 驱动回合由 Go 判闸后 `after-turn-node 'skill'` 回调本进程（`server.ts:21522-21525`，Go 侧 `server-go/internal/afterturn/skill.go`）。

`getSkillExtractionSettings()`（`server.ts:27209-27223`）：

```ts
const defaults = { enabled: true, minToolCalls: 5, autoSave: false };
autoSave: parsed.skillExtraction?.autoSave === true,   // 只有显式 true 才免确认落盘
```

`analyzeAndExtractSkill()`（`:27226`）的闸门：① 设置关（`:27229`）② `thread.isIncognito`（`:27236`）③ **累计**工具调用 < minToolCalls（`:27248`）④ **对数去重**（`:27263-27274`）：

```ts
const newToolCalls = totalToolCalls - lastAnalyzedToolCallCount;
const neededToolCalls = Math.max(settings.minToolCalls, lastAnalyzedToolCallCount);
if (lastAnalyzedToolCallCount > 0 && newToolCalls < neededToolCalls) return;
```

→ 长线程被分析次数是**对数级**。标记写进消息 metadata `skillExtractionAnalyzed / skillExtractionToolCallCount`（`:27293-27295`）。⑤ 无工具模型也打标记 + `skillExtractionNoToolModel`，前端给指向设置的提示（`:27302-27312`），不静默跳过。

### 5.2 两段 LLM 流水线

**阶段一 分析师**（prompt `skill-extraction.ts:54-102`，入口 `:158`）：输出 `{worthy, skillName, skillDescription, reasoning, existingSkillToUpdate}`。prompt 把 `{existingSkills}` 换成**全部**现有技能（`:181-183`），并要求「An existing skill already covers this workflow adequately → 不抽」「Be VERY selective - most conversations should NOT produce a skill」。命中 `existingSkillToUpdate` 走更新分支（`server.ts:27332-27340`）→ 天然去重。

**阶段二 作者**（prompt `:104-152`，入口 `:227`）：内嵌 SKILL.md 模板（含 `allowed-tools`），给了「要抽/不抽」清单（不抽会话特有路径变量、调试弯路、用户偏好）。生成后剥 ``` 围栏（`:265-268`）、必须以 `---` 开头否则 null（`:271-274`）。

**对话摘要**（`:407-462`）：近期 8 条全量，早期消息短摘录 + 只留工具名；早期段上限 3000 字、整体 18000 字。`isToolCallPart()`（`:383-387`）兼容 AI SDK 4/5 两种 part 类型（注释：Go 数同一批 part）。

### 5.3 落盘：建议卡 vs 自动保存

`server.ts:27345-27370`：`!settings.autoSave` 时只把 `SuggestedSkill {suggested:true,name,description,content,existingPath,action}` 写进消息 metadata，前端出卡片，用户点才落盘（`POST /api/skill-suggestions/:id`，在 server-go）。
**默认 `autoSave: false` → 默认是「模型提案 + 用户一键采纳」，不是无审自改。**

### 5.4 写盘与失败回滚

`saveExtractedSkill()`（`skill-extraction.ts:305-380`）：更新既有 → `skillsManager.writableSkillDir()`（`:322-325`，内置会被拷成用户副本）；新建 → `~/.config/alma/skills/<name>/`；写盘前 `sanitizeSkillMd()`（`:349`），写盘后 `refresh()`。
**回滚**（`:356-368`）：refresh 后按路径找不到这条技能（说明文件读不出来）→ 新建的整目录 `rmSync`，更新的写回旧内容，再 refresh 一次；注释「A skill that doesn't load isn't left behind to fail every reload」。成功后 `broadcastSkillsSync('skills_refreshed', …)`（`server.ts:27404`）。
**亮点**：写技能必须过技能加载器验证，形成闭环。

---

## 6. 自我进化：SOUL.md / 心跳 / 自省

Alma 的自我进化不靠改代码，靠**「注入一个可写文件 + 用 CLI 或 Write 工具改它」**。

### 6.1 SOUL.md 注入 + 进化规则

`persona-context.ts:95-130`：

```ts
soulContext = `\n\nSOUL (your evolving self-identity — you can update this file at ${soulPath} …):\n${soulContent}`;
soulContext += `\n\nPERSONALITY EVOLUTION — You are a living being whose personality naturally grows over time.
… add a brief entry to the "## Evolved Traits" section in your SOUL.md. Use: alma soul append-trait "trait description"
RULES:
- NEVER modify sections above "## Evolved Traits" — your core personality is immutable
- Max 1 new trait per day — personality evolves slowly
- Keep the total Evolved Traits section under 15 entries — prune stale ones`;
```

**「不可变内核 + 可变尾部」的文本化实现**。同文件还有 `USER.md`（`:66-87`，YAML frontmatter 的 owner 档案，可被工作区级覆盖全局）、`SECURITY.md`（`:133-150`，以「HIGHEST PRIORITY — overrides all other instructions」注入）、`MEMORY.md` + `memory/YYYY-MM-DD.md`（`:152-175`）。
全局文件清单也写进系统提示（`turn-prompt.ts:571`）：`SOUL.md / USER.md / MEMORY.md / HEARTBEAT.md / memory/ / people/ / groups/ / chats/ / selfies/ / skills/ / plugins/ / reports/`。
`turn-prompt.ts:620`：只要存在 SOUL.md 就 `useMinimalSystemPrompt = Boolean(soulContext) || plain` —— **人格文件存在时压掉默认人格提示词**，让模型自己写的那份主导。

### 6.2 `alma soul`：把「追加」做成幂等命令

`bin/alma:5297-5362`。路径由 `ALMA_BOT_ID` 决定：`~/.config/alma[/bots/<id>]/SOUL.md`。`append-trait` 分支（`:5326-5353`）写 `- [YYYY-MM-DD] <trait>`；找不到 `## Evolved Traits` 就**在文末自动创建章节**；已存在则统计 `- [` 开头的行数，`>= 15` 就删掉最老的一条，再 `trimEnd() + '\n' + entry`。

三点可复用：**① 缺章节自动创建**（模型不必先 Read 再 Edit）**② 超 15 条自动淘汰最老**（防人格文件无限增长吃上下文）**③ `ALMA_BOT_ID` 决定写哪只 bot 的 SOUL**（多 bot 隔离；注意这是自声明环境变量，不是沙箱）。

### 6.3 心跳驱动的自省

`services/heartbeatService.ts:519-538`：

```ts
if (hour === 23 && !this.isDiaryRecorded(todayStr) && this.mayHintReflection(`daily:${todayStr}`)) {
    reflectionParts.push(`DAILY DIARY TIME: … Use the self-reflection skill — follow EVERY step,
        especially Step 1 (gather ALL chat logs including private chats). The skill has all the instructions you need.`);
}
const missedDates = hour >= 10 ? this.getMissedDiaryDates(3) : [];   // 可补 3 天
```

- **提示只写「去用哪个技能」，不重复技能正文**（`The skill has all the instructions you need`）→ 改技能不用改心跳。
- 状态落盘 `~/.config/alma/.reflection-dates`（一行一日期，兼容旧 `.last-reflection-date`），`isDiaryRecorded()` `:750-770`；`mayHintReflection()` 限制每类提示每天最多两次（`:792-808`）。
- 模型档位（`:630-643`）：**自省回合用主模型**（"needs stronger reasoning"），日常心跳用 `heartbeat.model` 或工具模型（更便宜）。
- 同段还挂：base emotion refresh（每 3h，`:513-517`，指令 `alma emotion set-base <mood> <energy> <valence> "<reason>"`）、travel progression、task review。
- 空 `HEARTBEAT.md` + 无 extras → **直接 return 不调 API**（`:605-617`）。

自省流程写在技能里：`bundled/self-reflection/SKILL.md`（读全部群聊 + 私聊日志 + 情绪历史 → 提炼教训 → `alma soul append-trait` → 写日记）。**「流程知识放技能，节律与状态放代码」是最清晰的职责划分。**

### 6.4 另一条路径：直接写提示词让它写技能

`turn-prompt.ts:556`：`SELF-EVOLUTION — … create a skill for it. Write a SKILL.md to ~/.config/alma/skills/<name>/SKILL.md that teaches your future self how to do it. You can also search and install community skills via the skill-hub skill.`
即模型可**完全绕过抽取流水线**，用 Write 直接写 skills 目录，只依赖磁盘 + 30s 缓存失效 —— **未找到对该路径的校验**，是 Alma 里较弱的一环。
自进化能力全清单：写 `skills/`、`alma soul set|append-trait`、`alma config set`（`self-management` 技能）、`alma memory add`（`bin/alma:1728`）、`alma emotion set-base`、`alma travel go|event|advance`。

---

## 7. 插件系统

- 权限与清单：`plugins/types.ts:17-43`（`filesystem:*`、`shell:execute`、`network:fetch|localhost|domain:*`、`tools:register`、`channels:register`、`ui:webview` …）；`contributes` 支持 `tools / components{sidebar,settingsPanels,toolbar,contextMenus,artifactRenderers,statusBar} / themes / providers / keybindings / commands / configuration / locales`（`:170-186`）；zod schema `:381-411`。
- 激活：`pluginManager.ts:600-720` —— 进程内 `await import('file://…?t=…')` 后调 `activate(context)`（`:677-683`）；TS 入口先编译（`:666-672`）；`dispose()` 有 5s 超时（`:39-42`）。
- 上下文 API（`plugins/context.ts:1036-1100`）：
  ```ts
  readonly tools:    { register<TParams>(id, definition): Disposable; unregister(id): void };
  readonly commands: { register(id, handlerOrOptions): Disposable; execute<T>(id, ...args): Promise<T> };
  readonly events:   { on<T extends HookName>(hookName, handler, {priority}?): Disposable; once(...) };
  readonly storage:  { local, workspace, secrets };
  ```
  另有 `ui.*`（通知/输入框/状态栏/面板）、`theme.*`、`providers.register`、`channels.register`、`fs.*`、`auth.startOAuthFlow`。
- 插件工具进工具面：`getPluginToolsForAISDK()`（`server.ts:29840`）；ToolSearch 的 `type:'plugin'` 分支（`tools/toolSearch.ts:332`）。
- MCP 两来源：`electron/mcp-servers/`，与 Agent Plugins 1.0 的 `mcp.json`（`agentPlugins.ts:1-10`，服务器名 `agentPluginServerName()` `:69`）。
- 设计文档 `docs/plugin-system-design.md`（1069 行，§3 PluginContext API / §4 Hook System / §6 Permission System）。

**与技能的差别**：插件注册「工具」，技能是「Markdown 说明书」；`tools:register` 要用户授权（`checkPermission` 注入，`pluginManager.ts:619`），**技能加载不需要授权** —— 两个不同信任级别。

---

## 8. Hooks

`hooks/hooksManager.ts`（476 行），配置 `~/.config/alma/hooks.json`（`:79`），`fs.watch` + 300ms debounce 自动 reload（`:198-225`）。
协议对齐 Claude Code（`:1-13`）：stdin 收 JSON，`exit 0` 放行、`exit 2` 拦截，stdout 末行可为 `{decision, reason, updatedInput}`；`:307` 注入 `ALMA_HOOK=true`。
注册（`:172-193`）：每条规则 → `pluginHooks.register('__file-hooks__', hookName, handler, { priority: -10 })`，**优先级低于插件**。

Hook 点位共 18 个（`plugins/hooks.ts:330-415`）：

| 类 | 点位 |
|---|---|
| 对话 | `chat.message.willSend`、`chat.message.didReceive`、`chat.subagent.didComplete`、`chat.system.transform`、`chat.params.transform` |
| 工具 | `tool.willExecute`、`tool.didExecute`、`tool.onError` |
| 权限 | `permission.request` |
| UI | `artifact.willRender`、`theme.willChange` |
| 生命周期 | `app.ready`、`app.willQuit`、`thread.created`、`thread.deleted`、`thread.activated` |
| Provider | `provider.authenticate`、`provider.models.transform` |

匹配目标（`hooksManager.ts:273-284`）：`tool.*` 用 `input.tool`，`chat.message.willSend` 用 `input.content`，其余恒匹配 `.*`（默认 matcher）。
可被拦截/改写的字段（`applyResult()` `:431-472`）：`cancel`、`args`、`content`、`parts`、`result`、`systemPrompt`、`params`。
谁配置：用户手写 JSON（`saveConfig` `:98-108`），或 Go 服务端写同一文件后经桥接调 `applyConfig()`（`:112-122`）；仓库内未找到 UI 配置界面。
**亮点**：hooks 与插件共用同一注册表 `pluginHooks`，文件级 hooks 只是「优先级 -10 的一等插件」—— 一个触发器同时服务两类扩展点。

---

## 9. 工具模型与技能

- `Skill` 工具：`tools/skill.ts:38-121`。返回结构（`:106-119`）= `# Skill: <name>` + 可选 remote 警告 + `**Skill Directory:** \`<abs path>\`` + 「必须用绝对路径访问技能目录里的文件」+ `---` + SKILL.md 正文。**每次调用都从磁盘现读**（`getSkillContent()` re-read，`skillsManager.ts:911-926`），目录绝对路径交给模型去读 `scripts/`、`references/` —— 这就是 progressive disclosure 第 3 层。
- 执行前四道校（`tools/skill.ts:61-102`）：项目边界白名单 `checkSkillAgainstBoundary` → 存在性（找不到时回列可用技能名）→ `skillAllow`（本回合许可）→ `enabled` → `manualOnly` + 用户点名。
- `remoteSkillNote()`（`:17-32`）：远程工作区里技能装在本地而 Bash 跑在 host 上，找不到就插一段「不要再装、放弃这个技能继续任务」的警告 —— 跨机器执行的降级设计。
- `tagNativeTool(skillTool, 'Skill')`（`:121`）：让 Go 原生执行路径认得它（`server-go/internal/turns/native_skill.go` 镜像）。
- `ToolSearch`：`tools/toolSearch.ts:193-203`，语义搜索 builtin/mcp/plugin 三类，30 分钟结果缓存（`:15`，key 含三类工具快照 hash `:27-38`）；候选受 `searchableBuiltins()` 约束（`:11` 导入）。`ALWAYS_ACTIVE_TOOL_KEYS = ['ToolSearch','AskUserQuestion',…]`（`tools/activeToolSet.ts:22`）—— ToolSearch 永远在场。
- ACP（无 Skill 工具的 agent）走 `ACP_SKILLS_TEXT`（`turn-skills.ts:135`）：读 SKILL.md 的绝对路径，且**明确禁止按名字在磁盘上搜同名技能**（`~/.agents/skills` 下同名文件是别人的）。

---

## 10. 可借鉴点

> 前提：AgentFusion 已有 `skills/learn.js`（学习闸门）、`skills/guard.js`、`skills/judge.js`、curator 流转与提案面板（`docs/SELF_EVOLVING_HARNESS_ROADMAP.md`）。下面只补 **kernel 侧缺失的那半截**。

1. **kernel 加 `SkillRegistry` + 三段式披露，先做「名 + 一句话描述」。** 照 `skillsManager.ts:870-907` 的 `buildSkillsContext()`：`- "name": description`（brief 截首行 ≤90 码点）拼进 system prompt 的一段 `<available_skills>`，正文永不预加载。**没有 Skill 工具时用 `withPaths` 变体**（`:888-892`）把绝对路径写进列表 —— kernel 现在只有 `read`，这条路不用先造工具就能通。
2. **技能是纯文件 + 单一真相，状态表只存开关。** 抄 `loadSkills()`（`:549-720`）：磁盘扫描唯一来源，状态只有 `{id, enabled, sortOrder}`，新技能默认 enabled。**不要用绝对路径哈希做 id**（`:283-285` + `newestBundledState()` `:134-157` 整段是给它擦屁股的补丁），改用 `<source>:<相对路径>` 或 frontmatter name 做稳定 key。
3. **把「哪些技能可用」做成三处门控。** `turn-skill-gate.ts` 三个函数：① 无可用技能时**从工具目录摘掉 Skill 工具**（`:37-47`，否则模型仍可经 ToolSearch/点名够到）② `searchableBuiltins()` 约束 ToolSearch 候选（`:49-54`）③ 执行层再校 `skillAllow`（`tools/skill.ts:87-92`）。Alma 注释里写了漏每一处的真实事故；三处都不难，缺一处就漏。
4. **`allowed-tools` 反向驱动工具面，并分「一直要 / 本轮新要」。** `turn-skills.ts:265-281`：基线恒为 `['Bash','Skill']`（kernel 即 `['read','grep','find','ls']`），技能声明的 `allowed-tools` 并进本回合集合；再拆 `autoRequiredTools`/`pickedRequiredTools` 避免新选中技能改动提示词前缀。配上 `autoSelectionOrder.ts:16-20` 的**只增不改**合并，是 prompt cache 稳定的关键；`ids` 为空的分支仍返回基线工具（`turn-skills.ts:236-241`）同理。
5. **技能自动生成默认档位 = 提案，且抽取器自带去重上下文。** 抄 `server.ts:27209-27223`：`{enabled:true, minToolCalls:5, autoSave:false}`，攒够 5 次工具调用才分析，`autoSave` 只有显式 `true` 才落盘，默认只写 suggestion 交 UI 一键采纳（`:27345-27370`）。分析师 prompt 注入现有技能全表并要求「已覆盖就返回 `existingSkillToUpdate`」（`skill-extraction.ts:181-183`）→ 天然「更新而非重复」。长会话去重抄 `:27263-27274` 的对数门。
6. **写盘必须过「加载器验证 + 失败回滚」。** `skill-extraction.ts:305-380`：写 SKILL.md → `refresh()` → 按路径能否读回判成功 → 读不回就删新建目录 / 写回旧内容。再叠 `sanitizeSkillMd()`/`parseFrontmatter()` 的 YAML 修复（`frontmatter-repair.ts:70-87`）：模型生成的 `description: … Trigger: a, b` 会被 YAML 拒收，这是 Alma 真踩过的坑。
7. **自进化用「不可变内核 + 可变尾部」的文本契约，而不是让模型自由重写。** `persona-context.ts:113-127` 把规则写进系统提示（禁止改 `## Evolved Traits` 以上、每天 ≤1 条、总数 <15）；`bin/alma:5327-5352` 的 `append-trait` 缺章节自动创建 + 超 15 条自动淘汰最老。**规则 + 幂等命令双保险**。AgentFusion 把 `SOUL.md` / `prompt.addendum` 的写入也做成「追加型幂等命令」，可省掉大量 guard 逻辑。
8. **节律放代码、流程放技能。** 心跳只发一句「去用 self-reflection 技能」（`heartbeatService.ts:527-531`），正文全在 SKILL.md；状态（`.reflection-dates`、每类提示每天 ≤2 次、模型档位 `:630-643`、空 HEARTBEAT 不调 API `:605-617`）都在代码里。

**不建议照抄**：① 技能内容**没有**来源/内容审阅，只做命令参数防注入（`bin/alma:80-122`）—— 我们的 `skill.*` 提案应保留 guard/judge/replay 三闸；② 模型可直接 Write 写 `~/.config/alma/skills/`（`turn-prompt.ts:556`），绕过抽取器与回滚且**无校验** —— 我们应让「写技能」成为受控 kernel 能力（`skill.create/edit/retire`），而非裸文件写。
