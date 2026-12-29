import "./_helpers/env.mjs";
import { onCleanup, testPath } from "./_helpers/env.mjs";
import { test } from "node:test";
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";

import {
  SprintHarness,
  gradeEvaluation,
  settleEvaluation,
  createArtifactStore,
  buildPlannerPrompt,
  buildGeneratorPrompt,
  buildEvaluatorPrompt,
  buildSummaryPrompt,
} from "../src/kernel/mission/sprint/index.js";

/* --------------------------------------------------------------- fixtures */

/**
 * In-memory stand-in for the MissionStore subset SprintHarness needs
 * (contract §5.4). Everything is copied in and out so the harness cannot mutate
 * a stored record behind the store's back.
 */
function createFakeStore() {
  const missions = new Map();
  const sprints = new Map();
  const contracts = new Map();
  const evaluations = [];
  const missionPatches = [];
  const sprintPatches = [];
  let seq = 0;
  const now = () => new Date().toISOString();
  const nextId = (prefix) => `${prefix}_${(seq += 1)}`;

  return {
    missions,
    sprints,
    contracts,
    evaluations,
    missionPatches,
    sprintPatches,

    getSprintsByMissionId(missionId) {
      return [...sprints.values()]
        .filter((sprint) => sprint.missionId === missionId)
        .sort((a, b) => a.sprintNumber - b.sprintNumber)
        .map((sprint) => ({ ...sprint }));
    },

    getEvaluationsBySprintId(sprintId) {
      return evaluations.filter((evaluation) => evaluation.sprintId === sprintId).map((e) => ({ ...e }));
    },

    createMissionSprint(input) {
      const record = {
        id: nextId("sprint"),
        missionId: input.missionId,
        sprintNumber: input.sprintNumber,
        title: input.title,
        description: input.description,
        agentId: input.agentId ?? null,
        status: input.status ?? "pending",
        createdAt: now(),
        updatedAt: now(),
      };
      sprints.set(record.id, record);
      return { ...record };
    },

    updateMissionSprint(id, patch) {
      const current = sprints.get(id);
      if (!current) return null;
      sprintPatches.push({ id, patch: { ...patch } });
      Object.assign(current, patch, { updatedAt: now() });
      return { ...current };
    },

    createSprintContract(input) {
      const record = {
        id: nextId("contract"),
        sprintId: input.sprintId,
        version: input.version ?? 1,
        criteria: input.criteria,
        negotiationLog: input.negotiationLog ?? null,
        status: input.status ?? "agreed",
        createdAt: now(),
        updatedAt: now(),
      };
      contracts.set(record.id, record);
      return { ...record };
    },

    getActiveContractForSprint(sprintId) {
      const list = [...contracts.values()]
        .filter((contract) => contract.sprintId === sprintId && contract.status === "agreed")
        .sort((a, b) => a.version - b.version);
      const active = list.at(-1);
      return active ? { ...active } : null;
    },

    createSprintEvaluation(input) {
      const record = {
        id: nextId("evaluation"),
        sprintId: input.sprintId,
        contractId: input.contractId,
        attemptNumber: input.attemptNumber ?? 1,
        generatorRunId: input.generatorRunId ?? null,
        evaluatorRunId: input.evaluatorRunId ?? null,
        grades: input.grades,
        overallPassed: Boolean(input.overallPassed),
        feedbackSummary: input.feedbackSummary ?? null,
        createdAt: now(),
        updatedAt: now(),
      };
      evaluations.push(record);
      return { ...record };
    },

    updateAgentMission(id, patch) {
      const current = missions.get(id) || { id };
      missionPatches.push({ id, patch: { ...patch } });
      Object.assign(current, patch, { updatedAt: now() });
      missions.set(id, current);
      return { ...current };
    },
  };
}

/** Fresh mission env: temp artifact root under TEST_DATA_ROOT + fake ledger. */
function makeEnv(name) {
  const dataRoot = testPath(`sprint-harness-${name}`);
  fs.mkdirSync(dataRoot, { recursive: true });
  onCleanup(() => fs.rmSync(dataRoot, { recursive: true, force: true }));

  const artifacts = createArtifactStore({ dataRoot });
  const store = createFakeStore();
  const missionId = `mission-${name}`;
  store.updateAgentMission(missionId, { title: "测试任务", objective: "把功能做出来", status: "running" });

  return { dataRoot, artifacts, store, missionId, missionDir: artifacts.missionDir(missionId) };
}

const PLAN_TWO = [
  {
    number: 1,
    title: "地基",
    description: "搭好项目骨架与最小可运行路径",
    agent_id: "backend-dev",
    criteria: [
      { id: "c1", description: "package.json 存在并可安装依赖", threshold: 70, weight: 2, source: "user" },
      { id: "c2", description: "npm test 能跑通", threshold: 70, weight: 1, source: "planner" },
    ],
  },
  {
    number: 2,
    title: "功能",
    description: "实现核心接口",
    agent_id: "developer",
    criteria: [{ id: "c1", description: "POST /items 返回 201", threshold: 80, weight: 2, source: "user" }],
  },
];

const PLAN_ONE = [PLAN_TWO[0]];

const PLAN_THREE = [
  PLAN_TWO[0],
  PLAN_TWO[1],
  {
    number: 3,
    title: "收尾",
    description: "补文档",
    agent_id: "developer",
    criteria: [{ id: "c1", description: "README 有使用说明", threshold: 70, weight: 1, source: "user" }],
  },
];

/** Criterion ids of a plan entry (what the fake evaluator grades). */
function planCriteriaIds(plan, sprintNumber) {
  return plan.find((item) => item.number === sprintNumber)?.criteria?.map((c) => c.id) ?? ["c1"];
}

/**
 * Scripted executeAgent covering the three harness roles. `gradesFor` decides
 * what the evaluator writes for an attempt.
 */
function makeRun(env, { plan = PLAN_TWO, gradesFor, plannerResult = "# 规格摘要\n\n产品标题：待办清单" }) {
  const { store, artifacts, missionId, missionDir } = env;
  return async (req) => {
    if (req.harnessRole === "planner") {
      fs.mkdirSync(missionDir, { recursive: true });
      fs.writeFileSync(path.join(missionDir, "sprints.json"), JSON.stringify(plan, null, 2), "utf8");
      return { success: true, result: plannerResult };
    }
    if (req.harnessRole === "generator") {
      return { success: true, result: `generated code for ${req.description}` };
    }
    if (req.harnessRole === "evaluator") {
      const sprint = store.sprints.get(req.sprintId);
      const evalPath = path.join(artifacts.sprintDir(missionId, sprint.sprintNumber), `evaluation-${req.attemptNumber}.json`);
      assert.ok(
        req.prompt.includes(evalPath),
        `evaluator prompt 必须写明评估文件路径：${evalPath}`,
      );
      const report = gradesFor({ sprint, attempt: req.attemptNumber, req, env });
      if (report !== null && report !== undefined) {
        fs.mkdirSync(path.dirname(evalPath), { recursive: true });
        fs.writeFileSync(evalPath, typeof report === "string" ? report : JSON.stringify(report, null, 2), "utf8");
      }
      return { success: true, result: "QA 报告：见 evaluation 文件" };
    }
    throw new Error(`意外的 harnessRole: ${req.harnessRole}`);
  };
}

/** Evaluator that passes every criterion of the plan entry. */
const passAll = (plan) => ({ sprint }) => ({
  grades: planCriteriaIds(plan, sprint.sprintNumber).map((id) => ({
    criterionId: id,
    passed: true,
    score: 90,
    feedback: `证据：${id} 的验证命令全部通过`,
  })),
  overallPassed: true,
  feedbackSummary: `Sprint ${sprint.sprintNumber} 全部通过`,
});

/** Evaluator that fails every criterion. */
const failAll = (plan) => ({ sprint }) => ({
  grades: planCriteriaIds(plan, sprint.sprintNumber).map((id) => ({
    criterionId: id,
    passed: false,
    score: 10,
    feedback: `证据：${id} 的验证命令失败`,
  })),
  overallPassed: false,
  feedbackSummary: "全部不通过",
});

/** Build a harness around a run script, recording calls and progress events. */
function makeHarness(env, run, { onProgress = null, maxIterationsPerSprint = 5 } = {}) {
  const calls = [];
  const events = [];
  let harness;

  const executeAgent = async (req) => {
    calls.push(req);
    return run(req, { harness, calls, events });
  };

  harness = new SprintHarness({
    store: env.store,
    artifacts: env.artifacts,
    executeAgent,
    onProgress: (event) => {
      events.push(event);
      if (onProgress) onProgress(event);
    },
    maxIterationsPerSprint,
  });

  return { harness, calls, events };
}

/* ---------------------------------------------------------------- grading */

test("kernel-sprint-grading: 缺条目/重复条目/非法的 passed 与 score 一律判失败", () => {
  const criteria = [
    { id: "c1", description: "标准一", threshold: 70, weight: 1 },
    { id: "c2", description: "标准二", threshold: 70, weight: 1 },
    { id: "c3", description: "标准三", threshold: 70, weight: 1 },
    { id: "c4", description: "标准四", threshold: 70, weight: 1 },
    { id: "c5", description: "标准五", threshold: 70, weight: 1 },
  ];

  const { grades, overallPassed } = gradeEvaluation(criteria, {
    grades: [
      // c1 完全缺失
      { criterionId: "c2", passed: true, score: 90, feedback: "ok" },
      { criterionId: "c2", passed: false, score: 10, feedback: "dup" },
      { criterionId: "c3", passed: "yes", score: 90, feedback: "布尔值不对" },
      { criterionId: "c4", passed: true, score: "90", feedback: "score 不是数字" },
      { criterionId: "c5", passed: true, score: 100, feedback: "" },
    ],
    overallPassed: true,
  });

  assert.equal(grades.length, 5);
  assert.equal(overallPassed, false);

  const byId = Object.fromEntries(grades.map((g) => [g.criterionId, g]));

  assert.deepEqual(byId.c1, {
    criterionId: "c1",
    passed: false,
    score: 0,
    feedback: "The evaluator did not grade this criterion.",
  });

  assert.deepEqual(byId.c2, {
    criterionId: "c2",
    passed: false,
    score: 0,
    feedback: "The evaluator graded this criterion more than once.",
  });

  assert.equal(byId.c3.passed, false);
  assert.equal(byId.c3.score, 90);
  assert.match(byId.c3.feedback, /malformed \(passed must be a boolean, score a number\)/);
  assert.match(byId.c3.feedback, /布尔值不对/);

  assert.equal(byId.c4.passed, false);
  assert.equal(byId.c4.score, 0);
  assert.match(byId.c4.feedback, /malformed/);

  // 通过但 feedback 为空 → 回退默认文案
  assert.deepEqual(byId.c5, { criterionId: "c5", passed: true, score: 100, feedback: "No feedback provided" });
});

test("kernel-sprint-grading: 阈值边界（低于/等于）、overallPassed 只作否定票、缺 threshold 默认 70", () => {
  const criteria = [
    { id: "c1", description: "等于阈值", threshold: 70, weight: 1 },
    { id: "c2", description: "低于阈值", threshold: 70, weight: 1 },
    { id: "c3", description: "无阈值", weight: 1 },
  ];
  const report = {
    grades: [
      { criterionId: "c1", passed: true, score: 70, feedback: "刚好 70" },
      { criterionId: "c2", passed: true, score: 69.5, feedback: "差一点" },
      { criterionId: "c3", passed: true, score: 70, feedback: "默认阈值 70" },
    ],
    overallPassed: true,
  };

  const result = gradeEvaluation(criteria, report);
  const byId = Object.fromEntries(result.grades.map((g) => [g.criterionId, g]));

  assert.equal(byId.c1.passed, true, "score 等于 threshold 应通过");
  assert.equal(byId.c2.passed, false, "self-reported passed:true 但分数低于阈值 → 失败");
  assert.equal(byId.c2.score, 69.5);
  assert.equal(byId.c3.passed, true, "缺 threshold 按 70 判定");
  assert.equal(result.overallPassed, false);

  // 全部达标，但报告显式 overallPassed:false → 否定票生效
  const vetoed = gradeEvaluation(criteria, {
    grades: [
      { criterionId: "c1", passed: true, score: 80, feedback: "ok" },
      { criterionId: "c2", passed: true, score: 80, feedback: "ok" },
      { criterionId: "c3", passed: true, score: 80, feedback: "ok" },
    ],
    overallPassed: false,
  });
  assert.ok(vetoed.grades.every((g) => g.passed === true), "每条标准都达标");
  assert.equal(vetoed.overallPassed, false, "显式 overallPassed:false 是有效的否定票");

  // 报告不给 overallPassed，全过才算过
  assert.equal(
    gradeEvaluation(criteria, {
      grades: [
        { criterionId: "c1", passed: true, score: 80, feedback: "ok" },
        { criterionId: "c2", passed: true, score: 80, feedback: "ok" },
        { criterionId: "c3", passed: true, score: 80, feedback: "ok" },
      ],
    }).overallPassed,
    true,
  );

  // 空契约永远不能通过（没有标准就没有通过）
  assert.equal(gradeEvaluation([], { grades: [{ criterionId: "c1", passed: true, score: 100 }] }).overallPassed, false);
});

test("kernel-sprint-settle: run 失败一律全失败、缺 grades 失败、feedbackSummary 空转 null", () => {
  const criteria = [
    { id: "c1", description: "一", threshold: 70, weight: 1 },
    { id: "c2", description: "二", threshold: 70, weight: 1 },
  ];
  const reportPath = "D:/tmp/missions/m1/sprints/sprint-1/evaluation-1.json";

  // 1) run 失败：即使磁盘上有报告也不采信（report 传 null 或旧报告都一样）
  const runFailed = settleEvaluation(criteria, { success: false, error: "模型超时" }, null, reportPath);
  assert.equal(runFailed.overallPassed, false);
  assert.equal(runFailed.grades.length, 2);
  for (const grade of runFailed.grades) {
    assert.equal(grade.passed, false);
    assert.equal(grade.score, 0);
    assert.equal(grade.feedback, "The evaluator run failed.");
  }
  assert.equal(runFailed.feedbackSummary, "The evaluator run failed: 模型超时");

  // 无 error 字段时不带冒号
  assert.equal(
    settleEvaluation(criteria, { success: false }, null, reportPath).feedbackSummary,
    "The evaluator run failed",
  );

  // run 失败 + 残留的通过报告 → 仍然全失败
  const stalePassing = { grades: [{ criterionId: "c1", passed: true, score: 95 }], overallPassed: true };
  assert.equal(settleEvaluation(criteria, { success: false }, stalePassing, reportPath).overallPassed, false);

  // 2) run 成功但没写报告（grades 不是数组）
  const noReport = settleEvaluation(criteria, { success: true, result: "写完了" }, null, reportPath);
  assert.equal(noReport.overallPassed, false);
  assert.ok(noReport.grades.every((g) => g.passed === false && g.score === 0));
  assert.ok(noReport.grades.every((g) => g.feedback === "Evaluator did not write evaluation file."));
  assert.equal(
    noReport.feedbackSummary,
    `Evaluator did not write ${reportPath}. Ensure the evaluator uses the Write tool.`,
  );
  assert.equal(
    settleEvaluation(criteria, { success: true }, { overallPassed: true, grades: "nope" }, reportPath).overallPassed,
    false,
  );

  // 3) 正常报告：feedbackSummary 空字符串 → null
  const emptySummary = settleEvaluation(
    criteria,
    { success: true },
    {
      grades: [
        { criterionId: "c1", passed: true, score: 80, feedback: "ok" },
        { criterionId: "c2", passed: true, score: 80, feedback: "ok" },
      ],
      overallPassed: true,
      feedbackSummary: "",
    },
    reportPath,
  );
  assert.equal(emptySummary.overallPassed, true);
  assert.equal(emptySummary.feedbackSummary, null);

  // 4) 正常报告：feedbackSummary 原样保留
  const kept = settleEvaluation(
    criteria,
    { success: true },
    {
      grades: [
        { criterionId: "c1", passed: true, score: 80, feedback: "ok" },
        { criterionId: "c2", passed: false, score: 20, feedback: "缺测试" },
      ],
      overallPassed: true,
      feedbackSummary: "两条标准只过了一条",
    },
    reportPath,
  );
  assert.equal(kept.feedbackSummary, "两条标准只过了一条");
  assert.equal(kept.overallPassed, false, "有一条失败整体就不能通过，报告的 overallPassed 不算数");
});

/* -------------------------------------------------------------- artifacts */

test("kernel-sprint-artifacts: 目录布局与各类产物落盘内容", () => {
  const env = makeEnv("artifacts");
  const { artifacts, missionId, dataRoot } = env;

  assert.equal(artifacts.missionDir(missionId), path.join(dataRoot, "missions", missionId));
  assert.equal(
    artifacts.sprintDir(missionId, 2),
    path.join(dataRoot, "missions", missionId, "sprints", "sprint-2"),
  );
  assert.equal(
    artifacts.attemptDir(missionId, 2, 3),
    path.join(dataRoot, "missions", missionId, "sprints", "sprint-2", "attempt-3"),
  );

  const specPath = artifacts.writeSpecArtifact(missionId, "# 产品规格\n\n标题：待办清单");
  assert.equal(specPath, path.join(artifacts.missionDir(missionId), "spec.md"));
  assert.ok(fs.existsSync(specPath));
  assert.equal(artifacts.readSpecArtifact(missionId), "# 产品规格\n\n标题：待办清单");
  assert.equal(artifacts.readSpecArtifact("没有这个 mission"), null);

  const criteria = [{ id: "c1", description: "有单元测试", threshold: 70, weight: 2, source: "user" }];
  const contractPath = artifacts.writeContractArtifact(missionId, 1, 1, criteria);
  assert.equal(
    contractPath,
    path.join(artifacts.missionDir(missionId), "sprints", "sprint-1", "contract-v1.json"),
  );
  assert.deepEqual(JSON.parse(fs.readFileSync(contractPath, "utf8")), { version: 1, criteria });
  assert.match(fs.readFileSync(contractPath, "utf8"), /\n  "version": 1/, "JSON 应为 2 空格缩进");

  const genPath = artifacts.writeGeneratorArtifact(missionId, 1, 2, "生成者输出");
  assert.equal(genPath, path.join(artifacts.attemptDir(missionId, 1, 2), "generator-output.md"));
  assert.equal(fs.readFileSync(genPath, "utf8"), "生成者输出");

  const grades = [{ criterionId: "c1", passed: true, score: 88, feedback: "有证据" }];
  const evalPath = artifacts.writeEvaluationArtifact(missionId, 1, 2, grades, true, "都过了");
  assert.equal(evalPath, path.join(artifacts.attemptDir(missionId, 1, 2), "evaluation.json"));
  assert.deepEqual(JSON.parse(fs.readFileSync(evalPath, "utf8")), {
    grades,
    overallPassed: true,
    feedbackSummary: "都过了",
  });

  // feedbackSummary 省略时写 null；overallPassed 强制布尔
  artifacts.writeEvaluationArtifact(missionId, 1, 3, grades, 0);
  assert.deepEqual(JSON.parse(fs.readFileSync(artifacts.writeEvaluationArtifact(missionId, 1, 4, grades, 0), "utf8")), {
    grades,
    overallPassed: false,
    feedbackSummary: null,
  });

  const summaryPath = artifacts.writeSummaryArtifact(missionId, "## Mission Summary: 测试任务");
  assert.equal(summaryPath, path.join(artifacts.missionDir(missionId), "summary.md"));
  assert.equal(fs.readFileSync(summaryPath, "utf8"), "## Mission Summary: 测试任务");

  assert.throws(() => createArtifactStore({}), /dataRoot/);
});

test("kernel-sprint-artifacts: readJsonArtifact 的围栏/尾逗号/弯引号/注释修复与失败返回 null", () => {
  const env = makeEnv("json");
  const { artifacts } = env;
  const write = (name, content) => {
    const file = path.join(env.dataRoot, name);
    fs.mkdirSync(path.dirname(file), { recursive: true });
    fs.writeFileSync(file, content, "utf8");
    return file;
  };

  // 正常 JSON
  assert.deepEqual(artifacts.readJsonArtifact(write("plain.json", '{"a":1,"b":[1,2]}')), { a: 1, b: [1, 2] });

  // ```json 围栏 + 前后空白
  assert.deepEqual(
    artifacts.readJsonArtifact(write("fence.json", '\n```json\n{"sprints": [{"number": 1}]}\n```\n')),
    { sprints: [{ number: 1 }] },
  );

  // 无语言标记的围栏
  assert.deepEqual(artifacts.readJsonArtifact(write("fence2.json", "```\n[1, 2, 3]\n```")), [1, 2, 3]);

  // 对象 / 数组尾逗号
  assert.deepEqual(
    artifacts.readJsonArtifact(write("comma.json", '{"a": 1, "b": [1, 2, ], }')),
    { a: 1, b: [1, 2] },
  );

  // 弯引号（整体解析失败时才修复）+ 字符串内逗号不被破坏
  assert.deepEqual(
    artifacts.readJsonArtifact(write("curly.json", "{“a”: “x,y}”, “b”: 2}")),
    { a: "x,y}", b: 2 },
  );

  // 字符串里合法的弯引号原样保留（直接解析成功，不走修复路径）
  assert.deepEqual(
    artifacts.readJsonArtifact(write("curly-inside.json", '{"a": "it’s fine"}')),
    { a: "it’s fine" },
  );

  // // 行注释
  assert.deepEqual(
    artifacts.readJsonArtifact(write("comment.json", '{\n  // 这是注释\n  "a": 1 // 尾注释\n}')),
    { a: 1 },
  );

  // 字符串里的 // 不算注释
  assert.deepEqual(
    artifacts.readJsonArtifact(write("url.json", '{\n  "a": "http://example.com/x",\n}')),
    { a: "http://example.com/x" },
  );

  // 不可修复 → null（不抛）
  assert.equal(artifacts.readJsonArtifact(write("broken.json", "这不是 JSON {{{")), null);
  assert.equal(artifacts.readJsonArtifact(write("empty.json", "")), null);

  // 文件不存在 / 非法入参 → null
  assert.equal(artifacts.readJsonArtifact(path.join(env.dataRoot, "nope.json")), null);
  assert.equal(artifacts.readJsonArtifact(""), null);
});

/* ---------------------------------------------------------------- prompts */

test("kernel-sprint-prompts: 规划者提示词含用户简报、路径、schema 与全部硬规则", () => {
  const prompt = buildPlannerPrompt("做一个待办清单应用，必败条件：不允许丢失数据", "/data/missions/m1", null);

  // 简报与路径
  assert.match(prompt, /## 用户简报/);
  assert.ok(prompt.includes("做一个待办清单应用，必败条件：不允许丢失数据"));
  assert.ok(prompt.includes("/data/missions/m1/sprints.json"));

  // 步骤与拆分规模
  assert.match(prompt, /3-10 个 sprint/);
  assert.match(prompt, /5-15 个文件/);
  assert.match(prompt, /第一个 sprint 是地基/);
  assert.match(prompt, /唯一事实来源/);

  // 硬规则
  assert.match(prompt, /原文不可改写/);
  assert.match(prompt, /不得重新定义成功/);
  assert.match(prompt, /必败条件保持必败/);
  assert.match(prompt, /不要为了凑数/);
  assert.match(prompt, /能用工具验证|必须能用工具（shell 命令/);
  assert.match(prompt, /source["']?\s*:\s*"user"/);
  assert.match(prompt, /source["']?\s*:\s*"planner"/);

  // schema 示例
  assert.match(prompt, /"number": 1/);
  assert.match(prompt, /"criteria": \[/);
  assert.match(prompt, /"agent_id"/);
  assert.match(prompt, /"threshold": 70/);
  assert.match(prompt, /"weight": 2/);

  // 第二步摘要
  assert.match(prompt, /产品标题/);
  assert.match(prompt, /架构要点/);
  assert.match(prompt, /sprint 计划概览/);

  // 没有专家目录 → 要求 agent_id = developer
  assert.match(prompt, /`agent_id` 一律填 `"developer"`/);
  assert.ok(!prompt.includes("## 可用专家"));

  // 有专家目录 → 列出 id 并引导使用
  const withCatalog = buildPlannerPrompt("做一个站点", "/data/missions/m2", [
    { id: "frontend-dev", name: "前端工程师", description: "负责界面" },
    "backend-dev",
  ]);
  assert.match(withCatalog, /## 可用专家/);
  assert.ok(withCatalog.includes("frontend-dev"));
  assert.ok(withCatalog.includes("backend-dev"));
  assert.match(withCatalog, /不确定时填 `developer`/);
});

test("kernel-sprint-prompts: 生成者提示词含 sprint/契约/路径与上一轮反馈分段", () => {
  const sprint = { id: "sprint_1", sprintNumber: 2, title: "核心接口", description: "实现 POST /items" };
  const criteria = [
    { id: "c1", description: "POST /items 返回 201", threshold: 80, weight: 2, source: "user" },
    { id: "c2", description: "错误参数返回 400", threshold: 70, weight: 1, source: "planner" },
  ];
  const context = {
    specPath: "/data/missions/m1/spec.md",
    contractPath: "/data/missions/m1/sprints/sprint-2/contract-v1.json",
  };

  const first = buildGeneratorPrompt(sprint, criteria, context, null);
  assert.match(first, /Sprint 2/);
  assert.ok(first.includes("核心接口"));
  assert.ok(first.includes("实现 POST /items"));
  assert.ok(first.includes("- [c1] POST /items 返回 201 (threshold: 80/100, weight: 2)"));
  assert.ok(first.includes("- [c2] 错误参数返回 400 (threshold: 70/100, weight: 1)"));
  assert.ok(first.includes("/data/missions/m1/spec.md"));
  assert.ok(first.includes("/data/missions/m1/sprints/sprint-2/contract-v1.json"));
  assert.ok(!first.includes("Previous Attempt"), "首次实现不应出现上一轮反馈");
  assert.ok(!first.includes("FIX THESE"));
  // 工作流六步与自检要求
  assert.match(first, /## 工作流/);
  assert.match(first, /自检/);
  assert.match(first, /独立 evaluator/);

  const retry = buildGeneratorPrompt(
    sprint,
    criteria,
    { ...context, prevEvalPath: "/data/missions/m1/sprints/sprint-2/evaluation-1.json" },
    {
      attemptNumber: 1,
      feedbackSummary: "错误参数分支没覆盖",
      grades: [
        { criterionId: "c1", passed: true, score: 92, feedback: "证据：curl 返回 201" },
        { criterionId: "c2", passed: false, score: 40, feedback: "证据：缺 400 分支测试" },
      ],
    },
  );
  assert.ok(retry.includes("/data/missions/m1/sprints/sprint-2/evaluation-1.json"));
  assert.match(retry, /## Previous Attempt 1 Failed — Evaluator Feedback/);
  assert.match(retry, /### Failed Criteria \(FIX THESE\):/);
  assert.match(retry, /### Passed Criteria \(DO NOT REGRESS\):/);
  assert.ok(retry.includes("- [c2] 证据：缺 400 分支测试 (Score: 40)"));
  assert.ok(retry.includes("- [c1] 证据：curl 返回 201 (Score: 92)"));
  assert.match(retry, /### Evaluator Summary/);
  assert.ok(retry.includes("错误参数分支没覆盖"));
  assert.match(retry, /修复.*不回退/);
  // 失败项在通过项之前
  assert.ok(retry.indexOf("FIX THESE") < retry.indexOf("DO NOT REGRESS"));
});

test("kernel-sprint-prompts: 评估者提示词强调独立性、USER-STATED 与证据，并要求写评估文件", () => {
  const sprint = { id: "sprint_1", sprintNumber: 1, title: "地基", description: "搭骨架" };
  const criteria = [
    { id: "c1", description: "package.json 存在", threshold: 70, weight: 2, source: "user" },
    { id: "c2", description: "有日志输出", threshold: 70, weight: 1, source: "planner" },
    { id: "c3", description: "没有 source 的标准", threshold: 70, weight: 1 },
  ];
  const evalPath = "/data/missions/m1/sprints/sprint-1/evaluation-1.json";
  const prompt = buildEvaluatorPrompt(sprint, criteria, { specPath: "/data/missions/m1/spec.md" }, evalPath);

  assert.match(prompt, /独立、严格的质量评估者/);
  assert.match(prompt, /与生成者完全分离/);
  assert.match(prompt, /不要信任生成者/);
  assert.ok(prompt.includes("/data/missions/m1/spec.md"));
  assert.ok(prompt.includes(evalPath));

  // USER-STATED 只标在 source === "user" 的标准上
  assert.ok(prompt.includes("- [c1] package.json 存在 (threshold: 70/100, weight: 2) (USER-STATED)"));
  assert.ok(!prompt.includes("- [c2] 有日志输出 (threshold: 70/100, weight: 1) (USER-STATED)"));
  assert.ok(!prompt.includes("- [c3] 没有 source 的标准 (threshold: 70/100, weight: 1) (USER-STATED)"));

  // 流程与硬规则
  assert.match(prompt, /至少跑一条验证命令|至少跑一条/);
  assert.match(prompt, /空证据 = 自动 0 分/);
  assert.match(prompt, /看起来没问题/);
  assert.match(prompt, /部分实现按完成度给部分分/);
  assert.match(prompt, /不要四舍五入|要么过阈值要么失败/);
  assert.match(prompt, /无法验证/);
  assert.match(prompt, /按字面判定/);
  assert.match(prompt, /Glob/);
  assert.match(prompt, /Bash/);
  assert.ok(!/(这|那)里是 source/.test(prompt));

  // 输出格式
  assert.match(prompt, /"grades": \[/);
  assert.match(prompt, /"criterionId": "c1"/);
  assert.match(prompt, /"overallPassed": true/);
  assert.match(prompt, /"feedbackSummary"/);
  assert.match(prompt, /中文/);
});

test("kernel-sprint-prompts: 汇总提示词含标题、逐 sprint 结果、attempts===0 特例与总体计数", () => {
  const summary = buildSummaryPrompt("待办清单", [
    { sprint: { sprintNumber: 1, title: "地基" }, passed: true, attempts: 0 },
    { sprint: { sprintNumber: 2, title: "核心接口" }, passed: false, attempts: 2 },
    { sprint: { sprintNumber: 3, title: "收尾" }, passed: true, attempts: 1 },
  ]);

  assert.match(summary, /^## Mission Summary: 待办清单/);
  assert.match(summary, /### Results/);
  assert.ok(
    summary.includes('- Sprint 1 "地基": PASSED (passed in a previous run, evaluation on record)'),
  );
  assert.ok(summary.includes('- Sprint 2 "核心接口": FAILED (2 attempt(s))'));
  assert.ok(summary.includes('- Sprint 3 "收尾": PASSED (1 attempt(s))'));
  assert.match(summary, /### Overall: 2\/3 sprints passed/);
  assert.match(summary, /未完成的缺口/);
  assert.match(summary, /下一步建议/);

  // 标题为空与空结果也不炸
  const empty = buildSummaryPrompt("", []);
  assert.match(empty, /### Overall: 0\/0 sprints passed/);
  assert.match(empty, /## Mission Summary: \(未命名任务\)/);
});

/* ----------------------------------------------------------------- harness */

test("kernel-sprint-harness: happy path —— 规划→生成→评估全过，账本与产物完整", async () => {
  const env = makeEnv("happy");
  const { store, artifacts, missionId, missionDir } = env;
  const { harness, calls, events } = makeHarness(env, makeRun(env, { gradesFor: passAll(PLAN_TWO) }));

  const result = await harness.runMission({ missionId, userBrief: "做一个待办清单应用" });

  assert.equal(result.success, true);
  assert.equal(result.error, undefined);
  assert.match(result.result, /^Mission completed: 2\/2 sprints passed\./);
  assert.ok(result.result.includes("## Mission Summary:"));

  /* ---- ledger: mission ---- */
  const mission = store.missions.get(missionId);
  assert.equal(mission.harnessMode, "sprint-harness");
  assert.equal(mission.maxIterations, 5);
  assert.equal(mission.currentPhase, "completed");
  assert.equal(mission.status, "completed");
  assert.equal(mission.specArtifactPath, path.join(missionDir, "spec.md"));

  /* ---- ledger: sprints ---- */
  const sprints = store.getSprintsByMissionId(missionId);
  assert.equal(sprints.length, 2);
  assert.deepEqual(sprints.map((s) => s.sprintNumber), [1, 2]);
  assert.deepEqual(sprints.map((s) => s.title), ["地基", "功能"]);
  assert.deepEqual(sprints.map((s) => s.agentId), ["backend-dev", "developer"]);
  assert.deepEqual(sprints.map((s) => s.status), ["passed", "passed"]);
  assert.equal(mission.currentSprintId, sprints[1].id);

  /* ---- ledger: contracts ---- */
  const contracts = [...store.contracts.values()];
  assert.equal(contracts.length, 2);
  for (const contract of contracts) {
    assert.equal(contract.version, 1);
    assert.equal(contract.status, "agreed");
  }
  const firstCriteria = contracts.find((c) => c.sprintId === sprints[0].id).criteria;
  assert.deepEqual(firstCriteria, [
    { id: "c1", description: "package.json 存在并可安装依赖", threshold: 70, weight: 2, source: "user" },
    { id: "c2", description: "npm test 能跑通", threshold: 70, weight: 1, source: "planner" },
  ]);

  /* ---- ledger: evaluations ---- */
  assert.equal(store.evaluations.length, 2);
  const sprint1Evaluations = store.getEvaluationsBySprintId(sprints[0].id);
  assert.equal(sprint1Evaluations.length, 1);
  assert.equal(sprint1Evaluations[0].overallPassed, true);
  assert.equal(sprint1Evaluations[0].contractId, contracts.find((c) => c.sprintId === sprints[0].id).id);
  assert.equal(sprint1Evaluations[0].attemptNumber, 1);
  assert.equal(sprint1Evaluations[0].grades.length, 2);
  assert.deepEqual(Object.keys(sprint1Evaluations[0].grades[0]).sort(), [
    "criterionId",
    "feedback",
    "passed",
    "score",
  ]);

  /* ---- artifacts on disk ---- */
  assert.equal(artifacts.readSpecArtifact(missionId), "# 规格摘要\n\n产品标题：待办清单");
  assert.ok(fs.existsSync(path.join(missionDir, "sprints.json")));
  for (const [sprintNumber, expectedWeight] of [
    [1, 2],
    [2, 2],
  ]) {
    const contractFile = path.join(artifacts.sprintDir(missionId, sprintNumber), "contract-v1.json");
    assert.ok(fs.existsSync(contractFile), `应写出 ${contractFile}`);
    const contractJson = JSON.parse(fs.readFileSync(contractFile, "utf8"));
    assert.equal(contractJson.version, 1);
    assert.equal(contractJson.criteria[0].weight, expectedWeight);
  }
  const genFile = path.join(artifacts.attemptDir(missionId, 1, 1), "generator-output.md");
  assert.ok(fs.existsSync(genFile));
  assert.match(fs.readFileSync(genFile, "utf8"), /generated code for Build Sprint 1 \(attempt 1\)/);
  const evalArtifact = JSON.parse(
    fs.readFileSync(path.join(artifacts.attemptDir(missionId, 2, 1), "evaluation.json"), "utf8"),
  );
  assert.equal(evalArtifact.overallPassed, true);
  assert.equal(evalArtifact.feedbackSummary, "Sprint 2 全部通过");
  assert.equal(evalArtifact.grades.length, 1);
  const summaryFile = path.join(missionDir, "summary.md");
  assert.match(fs.readFileSync(summaryFile, "utf8"), /## Mission Summary: 做一个待办清单应用/);

  /* ---- progress phases ---- */
  assert.deepEqual(
    events.map((e) => e.phase),
    [
      "planning",
      "planning",
      "generating",
      "evaluating",
      "evaluating",
      "generating",
      "evaluating",
      "evaluating",
      "completed",
    ],
  );
  assert.equal(events[0].detail, "Running planner agent to produce product specification");
  assert.equal(events[1].detail, "Planner produced 2 sprints");
  assert.equal(events[2].detail, "Sprint 1 attempt 1");
  assert.equal(events[2].sprintNumber, 1);
  assert.equal(events[2].attemptNumber, 1);
  assert.match(events[4].detail, /Sprint 1 attempt 1: 2\/2 criteria passed ✓/);
  assert.equal(events.at(-1).detail, "Mission completed: 2/2 sprints passed.");

  /* ---- executeAgent requests ---- */
  assert.equal(calls.length, 5);
  assert.equal(calls[0].harnessRole, "planner");
  assert.equal(calls[0].description, "Plan product specification");
  assert.equal(calls[0].subagentType, "Plan");
  assert.equal(calls[0].agentProfileId, "planner");
  assert.equal(calls[0].sprintId, undefined);
  assert.equal(calls[0].signal, null);
  assert.ok(calls[0].prompt.includes("做一个待办清单应用"), "planner prompt 必须带用户简报");
  assert.ok(calls[0].prompt.includes(missionDir), "planner prompt 必须带产物目录");

  const generator = calls.find((c) => c.harnessRole === "generator");
  assert.equal(generator.description, "Build Sprint 1 (attempt 1)");
  assert.equal(generator.subagentType, "coder");
  assert.equal(generator.agentProfileId, "backend-dev");
  assert.equal(generator.sprintId, sprints[0].id);
  assert.equal(generator.attemptNumber, 1);
  assert.ok(generator.prompt.includes("- [c1] package.json 存在并可安装依赖 (threshold: 70/100, weight: 2)"));
  assert.ok(generator.prompt.includes(path.join(missionDir, "spec.md")));
  assert.ok(generator.prompt.includes(path.join(artifacts.sprintDir(missionId, 1), "contract-v1.json")));

  const evaluator = calls.find((c) => c.harnessRole === "evaluator");
  assert.equal(evaluator.description, "Evaluate Sprint 1 (attempt 1)");
  assert.equal(evaluator.subagentType, "general-purpose");
  assert.equal(evaluator.agentProfileId, "evaluator");
  assert.equal(evaluator.attemptNumber, 1);
  assert.ok(evaluator.prompt.includes("(USER-STATED)"), "user 标准必须在评估提示里标 USER-STATED");
});

test("kernel-sprint-harness: 重试 —— 第一次失败后把反馈喂给第 2 次生成者提示，第 2 次通过", async () => {
  const env = makeEnv("retry");
  const { store, missionId, missionDir } = env;

  const gradesFor = ({ sprint, attempt }) => {
    if (attempt === 1) {
      return {
        grades: [
          { criterionId: "c1", passed: true, score: 92, feedback: "证据：npm test 通过" },
          { criterionId: "c2", passed: false, score: 40, feedback: "证据：缺 e2e 用例" },
        ],
        overallPassed: false,
        feedbackSummary: "一条标准未达标",
      };
    }
    return passAll(PLAN_ONE)({ sprint, attempt });
  };

  const { harness, calls, events } = makeHarness(env, makeRun(env, { plan: PLAN_ONE, gradesFor }), {
    maxIterationsPerSprint: 4,
  });

  const result = await harness.runMission({ missionId, userBrief: "做一个待办清单应用" });

  assert.equal(result.success, true);
  assert.match(result.result, /Mission completed: 1\/1 sprints passed\./);

  const sprints = store.getSprintsByMissionId(missionId);
  assert.equal(sprints.length, 1);
  assert.equal(sprints[0].status, "passed");

  // 两次评估都落账，第一次未通过、第二次通过
  const evaluations = store.getEvaluationsBySprintId(sprints[0].id);
  assert.equal(evaluations.length, 2);
  assert.equal(evaluations[0].attemptNumber, 1);
  assert.equal(evaluations[0].overallPassed, false);
  assert.equal(evaluations[0].feedbackSummary, "一条标准未达标");
  assert.equal(evaluations[1].attemptNumber, 2);
  assert.equal(evaluations[1].overallPassed, true);

  // 第 2 次生成者的提示必须带失败反馈
  const generators = calls.filter((c) => c.harnessRole === "generator");
  assert.equal(generators.length, 2);
  assert.equal(generators[0].attemptNumber, 1);
  assert.ok(!generators[0].prompt.includes("FIX THESE"));
  const retryPrompt = generators[1].prompt;
  assert.equal(generators[1].attemptNumber, 2);
  assert.match(retryPrompt, /## Previous Attempt 1 Failed — Evaluator Feedback/);
  assert.match(retryPrompt, /FIX THESE/);
  assert.match(retryPrompt, /DO NOT REGRESS/);
  assert.ok(retryPrompt.includes("- [c2] 证据：缺 e2e 用例 (Score: 40)"));
  assert.ok(retryPrompt.includes("- [c1] 证据：npm test 通过 (Score: 92)"));
  assert.ok(retryPrompt.includes("一条标准未达标"));
  assert.ok(
    retryPrompt.includes(path.join(env.artifacts.sprintDir(missionId, 1), "evaluation-1.json")),
    "重试必须把上一轮的评估文件路径写进提示",
  );

  // 每轮评估文件独立落盘
  assert.ok(fs.existsSync(path.join(env.artifacts.sprintDir(missionId, 1), "evaluation-1.json")));
  assert.ok(fs.existsSync(path.join(env.artifacts.sprintDir(missionId, 1), "evaluation-2.json")));
  assert.ok(fs.existsSync(path.join(env.artifacts.attemptDir(missionId, 1, 2), "generator-output.md")));

  // 进度里出现失败后重试的提示与最终通过
  assert.ok(events.some((e) => /attempt 1 failed, retrying/.test(e.detail)));
  assert.match(events.at(-1).detail, /Mission completed/);

  // 汇总里 attempts 应为 2
  const summary = fs.readFileSync(path.join(missionDir, "summary.md"), "utf8");
  assert.ok(summary.includes('- Sprint 1 "地基": PASSED (2 attempt(s))'));
});

test("kernel-sprint-harness: 失败停机 —— 用满 maxIterationsPerSprint 后 mission failed，后续 sprint 标 skipped", async () => {
  const env = makeEnv("halt");
  const { store, missionId, missionDir } = env;
  const { harness, calls, events } = makeHarness(
    env,
    makeRun(env, { plan: PLAN_THREE, gradesFor: failAll(PLAN_THREE) }),
    { maxIterationsPerSprint: 5 },
  );

  const result = await harness.runMission({
    missionId,
    userBrief: "做一个待办清单应用",
    maxIterationsPerSprint: 2,
  });

  assert.equal(result.success, false);
  assert.equal(result.error, "3 sprint(s) failed");
  assert.match(result.result, /^Mission partially completed: 0\/3 sprints passed\./);

  const mission = store.missions.get(missionId);
  assert.equal(mission.currentPhase, "failed");
  assert.equal(mission.status, "failed");
  assert.equal(mission.maxIterations, 2, "maxIterationsPerSprint 参数应写入 mission");

  const sprints = store.getSprintsByMissionId(missionId);
  assert.equal(sprints.length, 3);
  assert.deepEqual(sprints.map((s) => s.status), ["failed", "skipped", "skipped"]);

  // 只有第一个 sprint 被生成/评估过（2 次尝试 × 2 角色 = 4 次调用 + 1 次 planner）
  assert.equal(calls.filter((c) => c.harnessRole === "planner").length, 1);
  assert.equal(calls.filter((c) => c.harnessRole === "generator").length, 2);
  assert.equal(calls.filter((c) => c.harnessRole === "evaluator").length, 2);
  assert.ok(calls.filter((c) => c.harnessRole === "generator").every((c) => c.sprintId === sprints[0].id));

  // 失败尝试也都落账，且都未通过
  const evaluations = store.getEvaluationsBySprintId(sprints[0].id);
  assert.equal(evaluations.length, 2);
  assert.ok(evaluations.every((e) => e.overallPassed === false));
  assert.equal(store.getEvaluationsBySprintId(sprints[1].id).length, 0);

  // 汇总仍然写出（只汇总真正跑过的 sprint；Overall 的 total 是结果条数）
  const summary = fs.readFileSync(path.join(missionDir, "summary.md"), "utf8");
  assert.ok(summary.includes('- Sprint 1 "地基": FAILED (2 attempt(s))'));
  assert.match(summary, /### Overall: 0\/1 sprints passed/);
  assert.ok(!summary.includes("Sprint 2"), "未执行的 sprint 不进汇总结果");

  // 停机事件
  const failedEvent = events.find((e) => e.phase === "failed");
  assert.equal(failedEvent.detail, "Sprint 1 failed after 2 attempts. Halting.");
  assert.equal(failedEvent.sprintNumber, 1);
  assert.equal(events.at(-1).detail, "Mission partially completed: 0/3 sprints passed.");
});

test("kernel-sprint-harness: 续跑 —— 已 passed 且有评估记录才跳过，不调用 planner", async () => {
  const env = makeEnv("resume");
  const { store, artifacts, missionId, missionDir } = env;

  // 预置：sprint 1 已 passed 且有 overallPassed 评估；sprint 2 仍 pending
  const sprint1 = store.createMissionSprint({
    missionId,
    sprintNumber: 1,
    title: "地基",
    description: "搭好项目骨架",
    agentId: "backend-dev",
  });
  store.updateMissionSprint(sprint1.id, { status: "passed" });
  store.createSprintEvaluation({
    sprintId: sprint1.id,
    contractId: "contract_seed",
    attemptNumber: 1,
    grades: [{ criterionId: "c1", passed: true, score: 95, feedback: "证据：通过" }],
    overallPassed: true,
    feedbackSummary: "上一轮已通过",
  });
  const sprint2 = store.createMissionSprint({
    missionId,
    sprintNumber: 2,
    title: "功能",
    description: "实现核心接口",
    agentId: "developer",
  });

  // 磁盘上留着上次的 sprints.json（续跑时用来还原 criteria）
  fs.mkdirSync(missionDir, { recursive: true });
  fs.writeFileSync(path.join(missionDir, "sprints.json"), JSON.stringify(PLAN_TWO, null, 2), "utf8");

  const { harness, calls, events } = makeHarness(env, makeRun(env, { gradesFor: passAll(PLAN_TWO) }));
  const patchesBefore = store.sprintPatches.length;
  const result = await harness.runMission({ missionId, userBrief: "做一个待办清单应用" });

  assert.equal(result.success, true);
  assert.match(result.result, /Mission completed: 2\/2 sprints passed\./);

  // 没有调用 planner，也没有重跑 sprint 1
  assert.equal(calls.filter((c) => c.harnessRole === "planner").length, 0);
  assert.deepEqual(
    calls.map((c) => c.harnessRole),
    ["generator", "evaluator"],
  );
  assert.ok(calls.every((c) => c.sprintId === sprint2.id));

  // sprint 1 未被改动，sprint 2 通过
  const sprints = store.getSprintsByMissionId(missionId);
  assert.equal(sprints.length, 2, "续跑不应新建 sprint");
  assert.deepEqual(sprints.map((s) => s.status), ["passed", "passed"]);
  assert.ok(
    !store.sprintPatches.slice(patchesBefore).some((p) => p.id === sprint1.id),
    "有评估记录的 passed sprint 不应被改动",
  );
  assert.equal(store.getEvaluationsBySprintId(sprint1.id).length, 1, "sprint 1 不应新增评估");

  // 续跑进度
  assert.equal(events[0].phase, "planning");
  assert.equal(
    events[0].detail,
    "Resuming mission — 1/2 sprints already passed, continuing from sprint 2",
  );
  assert.deepEqual(
    events.map((e) => e.phase),
    ["planning", "generating", "evaluating", "evaluating", "completed"],
  );
  assert.equal(store.missions.get(missionId).currentPhase, "completed");
  assert.equal(store.missions.get(missionId).status, "completed");

  // summary 里 sprint 1 标注为「上一轮通过」，attempts 记 0
  const summary = fs.readFileSync(path.join(missionDir, "summary.md"), "utf8");
  assert.ok(summary.includes('- Sprint 1 "地基": PASSED (passed in a previous run, evaluation on record)'));
  assert.ok(summary.includes('- Sprint 2 "功能": PASSED (1 attempt(s))'));
  assert.ok(artifacts.missionDir(missionId).startsWith(env.dataRoot));
});

test("kernel-sprint-harness: 续跑证据校验 —— passed 但没有 overallPassed 评估记录 → 重置 pending 并重跑", async () => {
  const env = makeEnv("resume-no-evidence");
  const { store, missionId, missionDir } = env;

  const sprint1 = store.createMissionSprint({
    missionId,
    sprintNumber: 1,
    title: "地基",
    description: "搭好项目骨架",
    agentId: "backend-dev",
  });
  store.updateMissionSprint(sprint1.id, { status: "passed" });
  // 只有一条未通过的评估记录（声称 passed 无证据）
  store.createSprintEvaluation({
    sprintId: sprint1.id,
    contractId: "contract_seed",
    attemptNumber: 1,
    grades: [{ criterionId: "c1", passed: false, score: 30, feedback: "证据：失败" }],
    overallPassed: false,
    feedbackSummary: "上一轮未通过",
  });
  const sprint2 = store.createMissionSprint({
    missionId,
    sprintNumber: 2,
    title: "功能",
    description: "实现核心接口",
    agentId: "developer",
  });

  fs.mkdirSync(missionDir, { recursive: true });
  fs.writeFileSync(path.join(missionDir, "sprints.json"), JSON.stringify(PLAN_TWO, null, 2), "utf8");

  const { harness, calls, events } = makeHarness(env, makeRun(env, { gradesFor: passAll(PLAN_TWO) }));
  const result = await harness.runMission({ missionId, userBrief: "做一个待办清单应用" });

  assert.equal(result.success, true);
  assert.equal(calls.filter((c) => c.harnessRole === "planner").length, 0);

  // 被重置为 pending 后重跑
  assert.ok(
    store.sprintPatches.some((p) => p.id === sprint1.id && p.patch.status === "pending"),
    "无通过评估记录的 passed sprint 必须被重置为 pending",
  );
  assert.deepEqual(
    calls.map((c) => c.harnessRole),
    ["generator", "evaluator", "generator", "evaluator"],
  );
  assert.deepEqual(
    calls.filter((c) => c.harnessRole === "generator").map((c) => c.sprintId),
    [sprint1.id, sprint2.id],
    "sprint 1 被重跑，sprint 2 也照常执行",
  );
  assert.equal(
    events[0].detail,
    "Resuming mission — 0/2 sprints already passed, continuing from sprint 1",
  );

  // sprint 1 重新评估并真正落了一条通过记录
  const sprint1Evaluations = store.getEvaluationsBySprintId(sprint1.id);
  assert.equal(sprint1Evaluations.length, 2);
  assert.equal(sprint1Evaluations[1].overallPassed, true);
  assert.deepEqual(
    store.getSprintsByMissionId(missionId).map((s) => s.status),
    ["passed", "passed"],
  );
  assert.equal(store.missions.get(missionId).status, "completed");
});

test("kernel-sprint-harness: 旧评估文件不得通过 —— 评估前先删，评估 run 失败即全失败", async () => {
  const env = makeEnv("stale");
  const { store, artifacts, missionId, missionDir } = env;

  // 磁盘上预先放一个「通过」的 evaluation-1.json
  const evalPath = path.join(artifacts.sprintDir(missionId, 1), "evaluation-1.json");
  fs.mkdirSync(path.dirname(evalPath), { recursive: true });
  fs.writeFileSync(
    evalPath,
    JSON.stringify(
      {
        grades: planCriteriaIds(PLAN_ONE, 1).map((id) => ({ criterionId: id, passed: true, score: 99, feedback: "旧文件" })),
        overallPassed: true,
        feedbackSummary: "旧的通过报告",
      },
      null,
      2,
    ),
    "utf8",
  );
  assert.ok(fs.existsSync(evalPath));

  let staleFileSeenAtEvalTime = null;
  const { harness } = makeHarness(env, async (req) => {
    if (req.harnessRole === "planner") {
      fs.mkdirSync(missionDir, { recursive: true });
      fs.writeFileSync(path.join(missionDir, "sprints.json"), JSON.stringify(PLAN_ONE, null, 2), "utf8");
      return { success: true, result: "# 规格摘要" };
    }
    if (req.harnessRole === "generator") return { success: true, result: "generated code" };
    // 评估者挂了，什么都没有写
    staleFileSeenAtEvalTime = fs.existsSync(evalPath);
    return { success: false, error: "评估者进程崩溃" };
  });

  const result = await harness.runMission({ missionId, userBrief: "做一个待办清单应用", maxIterationsPerSprint: 1 });

  assert.equal(result.success, false);
  assert.equal(staleFileSeenAtEvalTime, false, "评估前必须删掉旧的 evaluation-<attempt>.json");
  assert.equal(fs.existsSync(evalPath), false, "旧报告不能被留下");

  const sprints = store.getSprintsByMissionId(missionId);
  assert.equal(sprints[0].status, "failed");
  const evaluations = store.getEvaluationsBySprintId(sprints[0].id);
  assert.equal(evaluations.length, 1);
  assert.equal(evaluations[0].overallPassed, false);
  assert.equal(evaluations[0].feedbackSummary, "The evaluator run failed: 评估者进程崩溃");
  assert.ok(evaluations[0].grades.every((g) => g.passed === false && g.score === 0));

  // attempt 产物也写成了失败版本
  const artifact = JSON.parse(
    fs.readFileSync(path.join(artifacts.attemptDir(missionId, 1, 1), "evaluation.json"), "utf8"),
  );
  assert.equal(artifact.overallPassed, false);
  assert.ok(artifact.grades.every((g) => g.feedback === "The evaluator run failed."));

  assert.equal(store.missions.get(missionId).status, "failed");
  assert.equal(result.error, "1 sprint(s) failed");
  assert.ok(fs.existsSync(path.join(missionDir, "summary.md")));
});

test("kernel-sprint-harness: 规划失败 —— 没写 sprints.json / planner 失败 / 文件不可解析", async () => {
  /* 1) planner 说成功但没写文件 */
  const noFile = makeEnv("plan-no-file");
  const { harness: harness1 } = makeHarness(noFile, async () => ({ success: true, result: "我写完了" }));
  const res1 = await harness1.runMission({ missionId: noFile.missionId, userBrief: "随便做点什么" });
  assert.equal(res1.success, false);
  assert.equal(res1.result, "");
  assert.match(res1.error, /did not write/);
  assert.ok(res1.error.includes(noFile.missionDir));
  assert.equal(noFile.store.missions.get(noFile.missionId).status, "failed");
  assert.equal(noFile.store.missions.get(noFile.missionId).currentPhase, "failed");
  assert.equal(noFile.store.getSprintsByMissionId(noFile.missionId).length, 0);

  /* 2) planner 运行失败 */
  const failed = makeEnv("plan-failed");
  const { harness: harness2 } = makeHarness(failed, async () => ({ success: false, error: "模型 500" }));
  const res2 = await harness2.runMission({ missionId: failed.missionId, userBrief: "随便做点什么" });
  assert.equal(res2.success, false);
  assert.equal(res2.error, "Planner failed: 模型 500");
  assert.equal(failed.store.missions.get(failed.missionId).status, "failed");

  /* 3) planner 写了文件但不是合法 JSON */
  const garbage = makeEnv("plan-garbage");
  const { harness: harness3 } = makeHarness(garbage, async () => {
    fs.mkdirSync(garbage.missionDir, { recursive: true });
    fs.writeFileSync(path.join(garbage.missionDir, "sprints.json"), "这不是 JSON {{{", "utf8");
    return { success: true, result: "# 规格摘要" };
  });
  const res3 = await harness3.runMission({ missionId: garbage.missionId, userBrief: "随便做点什么" });
  assert.equal(res3.success, false);
  assert.match(res3.error, /could not be parsed as a non-empty sprint array/);
  assert.equal(garbage.store.missions.get(garbage.missionId).status, "failed");

  /* 4) planner 写了空数组 */
  const empty = makeEnv("plan-empty");
  const { harness: harness4 } = makeHarness(empty, async () => {
    fs.mkdirSync(empty.missionDir, { recursive: true });
    fs.writeFileSync(path.join(empty.missionDir, "sprints.json"), "[]", "utf8");
    return { success: true, result: "# 规格摘要" };
  });
  const res4 = await harness4.runMission({ missionId: empty.missionId, userBrief: "随便做点什么" });
  assert.equal(res4.success, false);
  assert.match(res4.error, /could not be parsed as a non-empty sprint array/);
});

test("kernel-sprint-harness: 契约回退 —— 无 criteria 生成默认 c1(70/2)，缺 threshold/weight 补默认值", async () => {
  const env = makeEnv("contract-fallback");
  const { store, artifacts, missionId, missionDir } = env;

  const plan = [
    { number: 1, title: "无标准", description: "planner 忘了写标准", agent_id: "developer" },
    {
      number: 2,
      title: "部分字段",
      description: "标准缺字段",
      agent_id: "developer",
      criteria: [{ id: "x", description: "有日志输出" }, { description: "缺 id 的标准", threshold: 85 }],
    },
  ];

  // 评估者按 store 里真正的契约逐条给通过分：证明 harness 用的是归一化后的标准
  const gradesFor = ({ req }) => {
    const contract = [...store.contracts.values()].find((c) => c.sprintId === req.sprintId);
    return {
      grades: contract.criteria.map((c) => ({ criterionId: c.id, passed: true, score: 85, feedback: `证据：${c.id} 通过` })),
      overallPassed: true,
      feedbackSummary: "全部通过",
    };
  };

  const { harness } = makeHarness(env, makeRun(env, { plan, gradesFor }));
  const result = await harness.runMission({ missionId, userBrief: "做一个待办清单应用" });

  assert.equal(result.success, true);
  assert.match(result.result, /Mission completed: 2\/2 sprints passed\./);

  const sprints = store.getSprintsByMissionId(missionId);
  const contract1 = [...store.contracts.values()].find((c) => c.sprintId === sprints[0].id);
  assert.deepEqual(contract1.criteria, [
    {
      id: "c1",
      description: 'Sprint 1 "无标准" is fully implemented and working',
      threshold: 70,
      weight: 2,
    },
  ]);
  assert.equal("source" in contract1.criteria[0], false, "默认标准不带 source");

  const contract2 = [...store.contracts.values()].find((c) => c.sprintId === sprints[1].id);
  assert.deepEqual(contract2.criteria, [
    { id: "x", description: "有日志输出", threshold: 70, weight: 1 },
    { id: "c2", description: "缺 id 的标准", threshold: 85, weight: 1 },
  ]);
  assert.equal("source" in contract2.criteria[0], false, "source 缺失时不应凭空补上");

  // 契约文件与账本一致
  const contractFile1 = JSON.parse(
    fs.readFileSync(path.join(artifacts.sprintDir(missionId, 1), "contract-v1.json"), "utf8"),
  );
  assert.deepEqual(contractFile1.criteria, contract1.criteria);
  const contractFile2 = JSON.parse(
    fs.readFileSync(path.join(artifacts.sprintDir(missionId, 2), "contract-v1.json"), "utf8"),
  );
  assert.deepEqual(contractFile2.criteria, contract2.criteria);

  // 评估记录覆盖了全部归一化标准
  const evals1 = store.getEvaluationsBySprintId(sprints[0].id);
  assert.equal(evals1[0].grades.length, 1);
  assert.equal(evals1[0].grades[0].criterionId, "c1");
  assert.equal(store.getEvaluationsBySprintId(sprints[1].id)[0].grades.length, 2);
  assert.ok(fs.existsSync(path.join(missionDir, "summary.md")));
});

test("kernel-sprint-harness: 并发锁 —— 同一 mission 二次调用立即返回 already running，结束后解锁", async () => {
  const env = makeEnv("lock");
  const { store, missionId, missionDir } = env;

  const nested = [];
  const calls = [];
  let harness;
  harness = new SprintHarness({
    store,
    artifacts: env.artifacts,
    executeAgent: async (req) => {
      calls.push(req);
      if (req.harnessRole === "planner") {
        nested.push(await harness.runMission({ missionId, userBrief: "并发请求" }));
        fs.mkdirSync(missionDir, { recursive: true });
        fs.writeFileSync(path.join(missionDir, "sprints.json"), JSON.stringify(PLAN_ONE, null, 2), "utf8");
        return { success: true, result: "# 规格摘要" };
      }
      if (req.harnessRole === "generator") return { success: true, result: "generated code" };
      return makeRun(env, { plan: PLAN_ONE, gradesFor: passAll(PLAN_ONE) })(req);
    },
  });

  const first = await harness.runMission({ missionId, userBrief: "做一个待办清单应用" });
  assert.equal(first.success, true);

  assert.equal(nested.length, 1);
  assert.deepEqual(nested[0], {
    success: false,
    result: "",
    error: "Mission harness is already running for this mission",
  });

  // 结束后锁已释放：再次调用不会返回 already running（这里走续跑路径，两个 sprint 都已完成）
  const second = await harness.runMission({ missionId, userBrief: "再来一次" });
  assert.equal(second.success, true);
  assert.match(second.result, /Mission completed: 1\/1 sprints passed\./);
  assert.equal(calls.filter((c) => c.harnessRole === "planner").length, 1, "第二次不应重新规划");
});

test("kernel-sprint-harness: signal 中止 —— 中途 abort 返回失败并标记 mission failed", async () => {
  const env = makeEnv("abort");
  const { store, missionId, missionDir } = env;
  const controller = new AbortController();

  const calls = [];
  const events = [];
  const harness = new SprintHarness({
    store,
    artifacts: env.artifacts,
    executeAgent: async (req) => {
      calls.push(req);
      if (req.harnessRole === "planner") {
        fs.mkdirSync(missionDir, { recursive: true });
        fs.writeFileSync(path.join(missionDir, "sprints.json"), JSON.stringify(PLAN_ONE, null, 2), "utf8");
        return { success: true, result: "# 规格摘要" };
      }
      if (req.harnessRole === "generator") return { success: true, result: "generated code" };
      // 评估者给出失败结果，并在返回前中止任务
      const sprint = store.sprints.get(req.sprintId);
      const evalPath = path.join(env.artifacts.sprintDir(missionId, sprint.sprintNumber), `evaluation-${req.attemptNumber}.json`);
      fs.mkdirSync(path.dirname(evalPath), { recursive: true });
      fs.writeFileSync(
        evalPath,
        JSON.stringify({ grades: [], overallPassed: false, feedbackSummary: "中途被叫停" }, null, 2),
        "utf8",
      );
      controller.abort();
      return { success: true, result: "QA 报告" };
    },
    onProgress: (event) => events.push(event),
    maxIterationsPerSprint: 3,
  });

  const result = await harness.runMission({ missionId, userBrief: "做一个待办清单应用", signal: controller.signal });

  assert.equal(result.success, false);
  assert.equal(result.result, "");
  assert.match(result.error, /cancelled/i);

  const mission = store.missions.get(missionId);
  assert.equal(mission.currentPhase, "failed");
  assert.equal(mission.status, "failed");

  // 第二轮尝试不会开始
  assert.equal(calls.filter((c) => c.harnessRole === "generator").length, 1);
  assert.equal(calls.filter((c) => c.harnessRole === "evaluator").length, 1);
  assert.ok(events.every((e) => e.phase !== "completed"));

  // signal 必须透传给 agent 调用
  assert.equal(calls[0].signal, controller.signal);
  assert.equal(calls.filter((c) => c.harnessRole === "generator")[0].signal, controller.signal);
  assert.equal(calls.filter((c) => c.harnessRole === "evaluator")[0].signal, controller.signal);
});

test("kernel-sprint-harness: onProgress 抛错不影响运行；maxIterationsPerSprint 会被 clamp 到 1-20", async () => {
  /* onProgress 抛错 */
  const env = makeEnv("progress-throws");
  const { harness } = makeHarness(env, makeRun(env, { gradesFor: passAll(PLAN_TWO) }), {
    onProgress: () => {
      throw new Error("进度回调炸了");
    },
  });
  const result = await harness.runMission({ missionId: env.missionId, userBrief: "做一个待办清单应用" });
  assert.equal(result.success, true, "进度回调抛错不能中断任务");
  assert.equal(env.store.missions.get(env.missionId).status, "completed");

  /* clamp: 0 → 回退默认 5 */
  const zero = makeEnv("clamp-zero");
  const h0 = makeHarness(zero, makeRun(zero, { plan: PLAN_ONE, gradesFor: passAll(PLAN_ONE) }), {
    maxIterationsPerSprint: 0,
  });
  await h0.harness.runMission({ missionId: zero.missionId, userBrief: "做一个待办清单应用" });
  assert.equal(zero.store.missions.get(zero.missionId).maxIterations, 5);

  /* clamp: 99 → 20 */
  const high = makeEnv("clamp-high");
  const hHigh = makeHarness(high, makeRun(high, { plan: PLAN_ONE, gradesFor: passAll(PLAN_ONE) }), {
    maxIterationsPerSprint: 99,
  });
  await hHigh.harness.runMission({ missionId: high.missionId, userBrief: "做一个待办清单应用" });
  assert.equal(high.store.missions.get(high.missionId).maxIterations, 20);

  /* 单次调用覆盖构造参数，且下界是 1 */
  const low = makeEnv("clamp-low");
  const hLow = makeHarness(low, makeRun(low, { plan: PLAN_ONE, gradesFor: failAll(PLAN_ONE) }));
  const resLow = await hLow.harness.runMission({
    missionId: low.missionId,
    userBrief: "做一个待办清单应用",
    maxIterationsPerSprint: -3,
  });
  assert.equal(low.store.missions.get(low.missionId).maxIterations, 1);
  assert.equal(hLow.calls.filter((c) => c.harnessRole === "generator").length, 1, "下界 1 → 只尝试一次");
  assert.equal(resLow.success, false);
});

test("kernel-sprint-harness: 未处理 sprint 的收尾与 updateAgentMission 失败只警告", async () => {
  const env = makeEnv("resilient");
  const { store, missionId, missionDir } = env;

  // updateAgentMission 抛错时不得中断任务
  let updateCalls = 0;
  const originalUpdate = store.updateAgentMission.bind(store);
  store.updateAgentMission = (id, patch) => {
    updateCalls += 1;
    if (updateCalls === 2) throw new Error("账本暂时不可写");
    return originalUpdate(id, patch);
  };

  const { harness } = makeHarness(env, makeRun(env, { plan: PLAN_ONE, gradesFor: passAll(PLAN_ONE) }));
  const result = await harness.runMission({ missionId, userBrief: "做一个待办清单应用" });

  assert.equal(result.success, true, "updateAgentMission 抛错只能警告，不能中断任务");
  assert.ok(updateCalls > 2);
  assert.equal(store.getSprintsByMissionId(missionId)[0].status, "passed");
  assert.ok(fs.existsSync(path.join(missionDir, "summary.md")));
});

test("即使评估者给出通过，取消也不能标记完成或遗留 active", async () => {
  const env = makeEnv("cancel-pass");
  const controller = new AbortController();
  const run = makeRun(env, { gradesFor: passAll(PLAN_TWO) });
  const { harness } = makeHarness(env, async (req) => {
    const result = await run(req);
    if (req.harnessRole === "evaluator") controller.abort();
    return result;
  });
  const result = await harness.runMission({ missionId: env.missionId, userBrief: "交付", signal: controller.signal });
  assert.equal(result.success, false);
  assert.match(result.error, /cancelled/);
  assert.deepEqual(env.store.getSprintsByMissionId(env.missionId).map((s) => s.status), ["failed", "skipped"]);
  assert.equal(env.store.missions.get(env.missionId).status, "failed");
});

test("拒绝重复编号的计划，不能产生部分账本或覆盖已有产物", async () => {
  const env = makeEnv("duplicate-numbers");
  const plan = [PLAN_TWO[0], { ...PLAN_TWO[1], number: 1 }];
  const { harness } = makeHarness(env, makeRun(env, { plan, gradesFor: passAll(plan) }));
  const outcome = await harness.runMission({ missionId: env.missionId, userBrief: "测试" });
  assert.equal(outcome.success, false);
  assert.match(outcome.error, /duplicate sprint number/);
  assert.equal(env.store.getSprintsByMissionId(env.missionId).length, 0);
});

test("评分越界或验收阈值越界时禁止通过", () => {
  for (const [score, threshold] of [[101, 70], [90, -1]]) {
    const report = { grades: [{ criterionId: "c1", score, passed: true, feedback: "ok" }] };
    assert.equal(gradeEvaluation([{ id: "c1", threshold }], report).overallPassed, false);
  }
});
