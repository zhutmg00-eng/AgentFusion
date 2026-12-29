/**
 * Sprint harness prompts — the four Chinese prompt builders used by the harness.
 *
 * Roles: planner (product spec + sprint plan) → generator (implements one sprint)
 * → evaluator (independent, strict QA) → summary (mission report). The prompt
 * text carries the hard rules from contract §5.3: user criteria are verbatim,
 * success may not be redefined, evidence is mandatory, `sprints.json` is the
 * single source of truth.
 *
 * Pure functions: no I/O, no side effects.
 */

/** Sprint number of a sprint record or plan item (`sprintNumber` from the store, `number` from the plan). */
function sprintNumberOf(sprint) {
  const value = sprint?.sprintNumber ?? sprint?.number;
  return value === undefined || value === null ? "?" : value;
}

/** Title of a sprint record or plan item. */
function sprintTitle(sprint) {
  return String(sprint?.title ?? "").trim() || "(未命名 sprint)";
}

/** Description of a sprint record or plan item. */
function sprintDescription(sprint) {
  return String(sprint?.description ?? "").trim() || "(没有额外描述)";
}

/**
 * Normalise an optional agent catalog into `{ id, name, description }` rows.
 * Accepts an array of ids/objects or a plain `{ id: value }` map.
 * @param {any} agentCatalog
 * @returns {{ id: string, name: string, description: string }[]}
 */
function normalizeCatalog(agentCatalog) {
  if (!agentCatalog) return [];
  let rows = [];
  if (Array.isArray(agentCatalog)) {
    rows = agentCatalog.map((entry) => {
      if (typeof entry === "string") return { id: entry, name: entry, description: "" };
      if (entry && typeof entry === "object") return entry;
      return null;
    });
  } else if (typeof agentCatalog === "object") {
    rows = Object.entries(agentCatalog).map(([id, value]) =>
      value && typeof value === "object" ? { id, ...value } : { id, name: id, description: String(value ?? "") },
    );
  }
  return rows
    .filter((row) => row && (row.id || row.name))
    .map((row) => ({
      id: String(row.id ?? row.name),
      name: String(row.name ?? row.id),
      description: String(row.description ?? row.role ?? "").trim(),
    }));
}

/**
 * One contract line, shared by the generator and evaluator prompts.
 * @param {import("../../contracts.js").SprintCriterion} criterion
 * @returns {string}
 */
function criterionLine(criterion) {
  const threshold = typeof criterion?.threshold === "number" ? criterion.threshold : 70;
  const weight = typeof criterion?.weight === "number" ? criterion.weight : 1;
  const description = String(criterion?.description ?? "").trim();
  return `- [${criterion?.id ?? "?"}] ${description} (threshold: ${threshold}/100, weight: ${weight})`;
}

/**
 * Planner prompt: turn a user brief into `sprints.json` + a Chinese spec summary.
 *
 * @param {string} userBrief The user's original brief.
 * @param {string} artifactDir Mission artifact directory (absolute path).
 * @param {any} [agentCatalog] Optional expert catalog; `null` → every sprint uses `developer`.
 * @returns {string}
 */
export function buildPlannerPrompt(userBrief, artifactDir, agentCatalog = null) {
  const brief = String(userBrief ?? "").trim() || "(空)";
  const dir = String(artifactDir ?? "").trim();
  const catalog = normalizeCatalog(agentCatalog);

  const catalogSection =
    catalog.length > 0
      ? [
          "## 可用专家",
          "",
          "下面的专家 id 可以填进 sprint 的 `agent_id`（优先选最匹配的；不确定时填 `developer`）：",
          "",
          ...catalog.map((row) => `- ${row.id}${row.name && row.name !== row.id ? ` (${row.name})` : ""}${row.description ? `：${row.description}` : ""}`),
          "",
        ].join("\n")
      : [
          "## 专家",
          "",
          '没有可用的专家目录：每个 sprint 的 `agent_id` 一律填 `"developer"`。',
          "",
        ].join("\n");

  return [
    "你是一名战略产品规划者（Strategic Product Planner）。你要把用户的模糊想法变成一份可执行、可验证的产品规格，并拆分成按依赖排序的 sprint 计划。",
    "",
    "## 用户简报",
    "",
    brief,
    "",
    "## 规划步骤",
    "",
    "1. 分析需求：明确目标用户、核心价值与成功标准。用户简报含糊时做合理假设，并在规格摘要里写清假设。",
    "2. 设计架构：确定技术栈、目录结构、模块边界与数据流。需要时用 Read/Grep/Glob 探索现有代码库，或联网检索资料。",
    "3. 拆分 sprint：把整个交付拆成 3-10 个 sprint，按依赖顺序排列（后面的 sprint 依赖前面的产出，不要并行重叠）。",
    "4. 写验收标准：为每个 sprint 写可验证的验收标准，每条都要能用工具（执行 shell 命令 / 读取文件 / 发起 HTTP 请求）判定真假。",
    `5. 落盘计划：用 Write 工具把计划写进 \`${dir}/sprints.json\`（见下方 schema）。`,
    "",
    catalogSection,
    "## 验收标准硬规则（必须遵守）",
    "",
    '- 用户明确给出的标准必须**原文不可改写**地写进 `criteria`，并标记 `source: "user"`；不要润色、不要缩写、不要合并。',
    "- 不得重新定义成功：如果用户说的成功条件是「必败条件保持必败」，就必须保持必败；不允许换成「记录失败即通过」这类被弱化的表述。",
    '- 你自己追加的标准标记 `source: "planner"`，而且要少而精：用户没有依据的样式/格式要求（命名风格、目录约定、文档格式等）不要加。',
    "- 如果用户只给了 1 条明确标准，就只写这 1 条，不要为了凑数而编造更多标准。",
    "- 每条标准都必须能用工具验证（shell 命令、读文件、HTTP 请求）。「体验好」「代码优雅」这类无法判定的主观描述不算验收标准。",
    "- 每条标准带 `threshold`（0-100 的通过分数线，默认 70）与 `weight`（相对权重，默认 1）；关键标准给更高 weight。",
    "",
    `## 输出文件：${dir}/sprints.json`,
    "",
    "`sprints.json` 是唯一事实来源：后续的生成者与评估者只认这个文件。必须是 JSON 数组，结构如下：",
    "",
    "```json",
    "[",
    "  {",
    '    "number": 1,',
    '    "title": "Sprint 标题",',
    '    "description": "这个 sprint 要交付什么，具体到文件/接口/行为",',
    '    "agent_id": "developer",',
    '    "criteria": [',
    '      { "id": "c1", "description": "可验证的验收标准", "threshold": 70, "weight": 2, "source": "user" },',
    '      { "id": "c2", "description": "planner 追加的验收标准", "threshold": 70, "weight": 1, "source": "planner" }',
    "    ]",
    "  }",
    "]",
    "```",
    "",
    "## 拆分规则",
    "",
    "- sprint 要小：单个 sprint 通常只改动 5-15 个文件，能在一次实现回合内完成。",
    "- 第一个 sprint 是地基：搭好项目骨架、依赖与最小可运行路径，后续 sprint 在此之上叠加。",
    "- 每个 sprint 必须有 `number`（从 1 递增）、`title`、`description`、`agent_id`、`criteria`（至少 1 条）。",
    "- `sprints.json` 是唯一事实来源；任何后续调整都必须写回这个文件。",
    "",
    "## 第二步：给用户的中文规格摘要",
    "",
    "写完 `sprints.json` 之后，用中文给用户一份干净的规格摘要，必须包含：",
    "",
    "- 产品标题",
    "- 概述（解决什么问题、给谁用）",
    "- 架构要点（技术栈、目录结构、关键模块）",
    "- sprint 计划概览（每个 sprint 一行：编号、标题、核心交付）",
    "",
    "摘要只写结论，不要复述这些步骤，也不要输出思考过程。",
  ].join("\n");
}

/**
 * Generator prompt: implement exactly one sprint, honouring the agreed contract.
 *
 * @param {any} sprint Sprint record or plan item (`sprintNumber`/`title`/`description`).
 * @param {import("../../contracts.js").SprintCriterion[]} criteria The agreed contract.
 * @param {{ specPath?: string, contractPath?: string, prevEvalPath?: string }} [context] Artifact paths.
 * @param {{ grades?: import("../../contracts.js").SprintGrade[], feedbackSummary?: string|null, attemptNumber?: number }|null} [priorFeedback]
 *   Previous failing attempt's feedback, when this is a retry.
 * @returns {string}
 */
export function buildGeneratorPrompt(sprint, criteria, { specPath, contractPath, prevEvalPath } = {}, priorFeedback = null) {
  const number = sprintNumberOf(sprint);
  const list = Array.isArray(criteria) ? criteria : [];

  const lines = [
    `你是一名软件工程师，负责实现 Sprint ${number}。` + "无论计划怎么写，最终交出的东西必须逐条满足下面的验收契约。",
    "",
    `## Sprint ${number}：${sprintTitle(sprint)}`,
    "",
    sprintDescription(sprint),
    "",
    "## 验收契约（每条都必须通过）",
    "",
    ...list.map(criterionLine),
    "",
    "## 上下文文件",
    "",
    `- 产品规格：${specPath || "(未提供)"}`,
    `- 验收契约 JSON：${contractPath || "(未提供)"}`,
  ];

  if (prevEvalPath) lines.push(`- 上一轮评估报告：${prevEvalPath}`);

  if (priorFeedback && (Array.isArray(priorFeedback.grades) || priorFeedback.feedbackSummary)) {
    const attemptNumber = priorFeedback.attemptNumber ?? 1;
    const grades = Array.isArray(priorFeedback.grades) ? priorFeedback.grades : [];
    const failed = grades.filter((g) => !g.passed);
    const passed = grades.filter((g) => g.passed);
    lines.push(
      "",
      `## Previous Attempt ${attemptNumber} Failed — Evaluator Feedback`,
      "",
      "### Failed Criteria (FIX THESE):",
      "",
    );
    if (failed.length > 0) {
      for (const g of failed) {
        lines.push(`- [${g.criterionId}] ${g.feedback} (Score: ${g.score})`);
      }
    } else {
      lines.push("- (没有失败项)");
    }
    lines.push("", "### Passed Criteria (DO NOT REGRESS):", "");
    if (passed.length > 0) {
      for (const g of passed) {
        lines.push(`- [${g.criterionId}] ${g.feedback} (Score: ${g.score})`);
      }
    } else {
      lines.push("- (没有已通过项)");
    }
    lines.push("", "### Evaluator Summary", "");
    lines.push(String(priorFeedback.feedbackSummary ?? "").trim() || "(评估者没有给出总结)");
    lines.push(
      "",
      "修复上面的失败项，同时保持已通过项不回退：已经通过的验收标准必须继续通过，不要把代码改回去。",
    );
  }

  lines.push(
    "",
    "## 工作流",
    "",
    "1. 读规格与契约：先读产品规格文件与验收契约 JSON，确认本 sprint 的范围边界。",
    "2. 读代码：用 Read/Grep/Glob 看清现有代码与目录结构，不要凭想象改文件。",
    "3. 计划：再动手。列出要新增/修改的文件与实现顺序。",
    "4. 实现：把代码、配置、脚本真正写进磁盘（用 Write/Edit，不要只在回答里贴代码）。",
    "5. 自检：逐条对照验收契约验证——每个标准都要自己跑测试、读文件或调接口确认，不能靠「看起来没问题」。",
    "6. 总结：用中文说明改了哪些文件、每个标准是怎么验证的、还有什么已知缺口。",
    "",
    "## 自检要求",
    "",
    "- 每条验收标准都要亲自验证一遍（执行测试/命令、Read 结果文件、curl 接口等），并记录实际输出。",
    "- 独立 evaluator 会逐条挑刺，不信任你的自述；没有证据的结论一律按失败处理。",
    "- 只做本 sprint 契约要求的事：超范围改动会引入回退风险。",
  );

  return lines.join("\n");
}

/**
 * Evaluator prompt: independent, strict QA against the contract.
 *
 * @param {any} sprint Sprint record or plan item.
 * @param {import("../../contracts.js").SprintCriterion[]} criteria The agreed contract.
 * @param {{ specPath?: string }} [context] Artifact paths.
 * @param {string} evaluationFilePath Absolute path where the JSON report must be written.
 * @returns {string}
 */
export function buildEvaluatorPrompt(sprint, criteria, { specPath } = {}, evaluationFilePath) {
  const number = sprintNumberOf(sprint);
  const list = Array.isArray(criteria) ? criteria : [];
  const criteriaLines = list.map((criterion) => {
    const line = criterionLine(criterion);
    return criterion?.source === "user" ? `${line} (USER-STATED)` : line;
  });

  return [
    `你是一名独立、严格的质量评估者（Independent QA Evaluator），负责评估 Sprint ${number} 的交付。`,
    "",
    "你与生成者完全分离：生成者是另一个独立运行的 agent。模型天然倾向自夸，生成者的自述一律不作为证据，不要信任生成者说「已完成」「测试通过」——只相信你自己读到、跑出来的东西。",
    "",
    `## Sprint ${number}：${sprintTitle(sprint)}`,
    "",
    sprintDescription(sprint),
    "",
    "## 验收契约（逐条评估）",
    "",
    ...criteriaLines,
    "",
    "## 上下文",
    "",
    "- 产品规格：" + (specPath ? `${specPath}` : "(未提供)"),
    "- 评分口径：每条标准 0-100 分，`threshold` 是该条的通过分数线（默认 70）；只有 score >= threshold 才可以判 passed。",
    "",
    "## 评估流程（每条标准都要走一遍）",
    "",
    "1. 读代码/文件：用 Read/Grep/Glob 检查实际落盘的实现，不是看摘要或生成者的总结。",
    "2. 至少跑一条验证命令：执行测试、curl 接口、node 脚本、grep 关键字等，用真实输出当证据。",
    "3. 记录具体证据：把命令与关键输出写进 `feedback`（引用文件名、行号、命令输出）。",
    "4. 打分：按完成度给 0-100 分；部分实现给部分分。",
    "5. 判定：只在 score >= threshold 时 `passed: true`，否则 `passed: false`。",
    "",
    "## 硬规则",
    "",
    "- 空证据 = 自动 0 分并失败：没有读到代码、没有跑命令，就写不出证据，按 0 分判失败。",
    "- 「看起来没问题」但没有执行任何命令 → 失败。",
    "- 部分实现按完成度给部分分，不要因为「方向对」就给通过分。",
    "- 要么过阈值要么失败，不要四舍五入凑到阈值。",
    "- 无法验证（例如服务没启动、依赖装不上）→ 记 0 分并说明原因，不要假设它能跑。",
    "- USER-STATED 的标准按字面判定：不得重新解释、不得弱化、不得替换成别的说法。字面检查失败就是失败，即使实现「等效」。",
    "- 判分要保守：任何一条标准失败，`overallPassed` 必须为 `false`。",
    "",
    "## 验证方式",
    "",
    "- Glob 找文件是否存在，Grep 找关键实现，Read 读实际代码内容（不要只读摘要）。",
    "- Bash 跑测试/脚本/命令，拿到真实输出作为证据。",
    "",
    "## 输出（必须做两件事）",
    "",
    `1. 用 Write 工具把 JSON 报告写入 \`${evaluationFilePath}\`：`,
    "",
    "```json",
    "{",
    '  "grades": [',
    '    { "criterionId": "c1", "passed": true, "score": 85, "feedback": "证据：..." }',
    "  ],",
    '  "overallPassed": true,',
    '  "feedbackSummary": "一句话总结本次评估"',
    "}",
    "```",
    "",
    "   - `grades` 必须覆盖契约里的每一条标准，每条只出现一次，`criterionId` 与契约 id 完全一致。",
    "   - `passed` 必须是布尔值，`score` 必须是数字，`feedback` 必须带具体证据。",
    "2. 在文件写完之后，再用中文给用户一份 QA 报告：每条标准的分数与证据要点、结论（通过/不通过）、最值得优先修复的问题。",
  ].join("\n");
}

/**
 * Mission summary prompt: describe how the mission ended.
 *
 * @param {string} missionTitle Mission title (or the brief, already truncated by the caller).
 * @param {{ sprint: any, passed: boolean, attempts: number }[]} sprintResults Per-sprint outcome.
 * @returns {string}
 */
export function buildSummaryPrompt(missionTitle, sprintResults) {
  const results = Array.isArray(sprintResults) ? sprintResults : [];
  const title = String(missionTitle ?? "").trim() || "(未命名任务)";
  const passedCount = results.filter((r) => r?.passed).length;

  const resultLines = results.map((entry) => {
    const sprint = entry?.sprint ?? entry;
    const number = sprintNumberOf(sprint);
    const attempts = Number(entry?.attempts) || 0;
    const attemptText =
      attempts === 0 ? "passed in a previous run, evaluation on record" : `${attempts} attempt(s)`;
    return `- Sprint ${number} "${sprintTitle(sprint)}": ${entry?.passed ? "PASSED" : "FAILED"} (${attemptText})`;
  });

  return [
    `## Mission Summary: ${title}`,
    "",
    "### Results",
    "",
    ...(resultLines.length > 0 ? resultLines : ["- (没有 sprint 执行结果)"]),
    "",
    `### Overall: ${passedCount}/${results.length} sprints passed`,
    "",
    "### 需要总结的内容",
    "",
    "- 做了什么：交付了哪些 sprint、留下了哪些产物（规格、契约、评估、代码）。",
    "- 关键决定：重要的架构/实现取舍，以及为什么这么选。",
    "- 未完成的缺口：哪个 sprint 失败或被跳过、哪条验收标准还没过、有什么已知风险。",
    "- 下一步建议：用户接下来该做什么（修复顺序、需要人来做的事）。",
    "",
    "请用中文写这份总结，结论先行，不要复述流程。",
  ].join("\n");
}
