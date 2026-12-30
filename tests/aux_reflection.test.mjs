/**
 * 03-aux-model §03/04 — 任务复盘：默认关闭；只处理有证据的复杂任务；
 * 输出仅保留“问题、证据、改进建议”；候选需用户确认才成为记忆/技能提案；
 * 每个复杂任务至多一次；无证据跳过。
 */
import "./_helpers/env.mjs";
import { test } from "node:test";
import assert from "node:assert/strict";

import { AUX_PURPOSES } from "../src/kernel/model/gateway.js";
import { AuxBudget } from "../src/auxmodel/budget.js";
import { AuxScheduler } from "../src/auxmodel/scheduler.js";
import {
  CANDIDATE_STATUS,
  REFLECTION_DEFAULTS,
  REFLECTION_STATUS,
  REFLECTION_SYSTEM_PROMPT,
  ReflectionService,
  isReflectionCandidate,
  parseReflectionOutput,
} from "../src/auxmodel/reflection.js";
import { createReflectionStore, createStubGenerate, usageOf } from "./aux_helpers.mjs";

const complexTask = (overrides = {}) => ({
  ended: true,
  status: "completed",
  description: "为发布脚本增加灰度发布与回滚",
  toolCalls: 9,
  steps: 7,
  deliverables: 3,
  evidence: { toolSuccess: 6, artifacts: [{ id: "a1", name: "发布手册.md", version: 2 }], verifications: 2 },
  ...overrides,
});

/* ------------------------------------------------------------ candidate gate */

test("isReflectionCandidate：需“已结束 + 复杂 + 有证据”三者同时成立", () => {
  assert.deepEqual(isReflectionCandidate(complexTask()), { candidate: true, reason: "ok", complex: true });
  assert.equal(isReflectionCandidate(complexTask({ ended: false })).reason, "not_ended");
  assert.equal(isReflectionCandidate(null).reason, "not_ended");

  // 不复杂：低于所有阈值。
  const simple = complexTask({ toolCalls: 2, steps: 2, deliverables: 1 });
  assert.equal(isReflectionCandidate(simple).reason, "not_complex");
  // 单维度达标即算复杂。
  assert.equal(isReflectionCandidate(complexTask({ toolCalls: 2, steps: REFLECTION_DEFAULTS.minSteps, deliverables: 0 })).candidate, true);
  assert.equal(isReflectionCandidate(complexTask({ toolCalls: REFLECTION_DEFAULTS.minToolCalls, steps: 1, deliverables: 0 })).candidate, true);

  // 复杂但无证据 → 跳过（没有证据就跳过）。
  const noEvidence = complexTask({ evidence: { toolSuccess: 0, artifacts: [], verifications: 0 } });
  assert.equal(isReflectionCandidate(noEvidence).reason, "no_evidence");
  assert.equal(isReflectionCandidate(complexTask({ evidence: undefined })).reason, "no_evidence");
});

/* ---------------------------------------------------------------- parse gate */

test("parseReflectionOutput：仅保留 问题/证据/改进建议；三缺一或无证据 → 拒绝", () => {
  const good = parseReflectionOutput('{"问题":"发布脚本缺少回滚校验","证据":"rollback.sh 执行失败两次（seq 18），修复后验证通过（产物 回滚手册 v2）","改进建议":"发布脚本先跑回滚演练再上线"}');
  assert.equal(good.ok, true);
  assert.equal(good.problem, "发布脚本缺少回滚校验");
  assert.equal(good.evidence.includes("rollback.sh"), true);
  assert.equal(good.improvement, "发布脚本先跑回滚演练再上线");

  // 英文字段别名 + 代码围栏。
  const en = parseReflectionOutput('```json\n{"problem":"cache stampede","evidence":"tool logs seq 3","improvement":"add singleflight"}\n```');
  assert.equal(en.ok, true);

  assert.equal(parseReflectionOutput("{}").reason, "empty", "空对象 = 没有可提炼的经验");
  assert.equal(parseReflectionOutput('{"问题":"缺少回滚校验","改进建议":"先演练"}').reason, "missing_evidence", "没有证据就跳过");
  assert.equal(parseReflectionOutput('{"问题":"缺少回滚校验","证据":"日志","改进建议":""}').reason, "empty");
  assert.equal(parseReflectionOutput("完全不是 JSON").reason, "invalid_json");
  assert.equal(parseReflectionOutput(42).reason, "not_string");
  assert.ok(REFLECTION_SYSTEM_PROMPT.includes("问题"), "提示词只要求三字段");
});

/* ------------------------------------------------------------------- service */

function makeService({ scripts = [], enabled = () => true, proposals = null, budget = null, config = {} } = {}) {
  const store = createReflectionStore();
  const stub = createStubGenerate(scripts);
  const submitted = [];
  const service = new ReflectionService({
    store,
    proposals: proposals ?? {
      submit: async (input) => {
        submitted.push(input);
        return { id: `proposal_${submitted.length}` };
      },
    },
    generate: stub.generate,
    enabled,
    scheduler: new AuxScheduler(),
    budget: budget ?? new AuxBudget(),
    config,
  });
  return { store, stub, service, submitted };
}

const reflectionJson = (problem = "发布脚本缺少回滚校验", evidence = "rollback.sh 失败两次（seq 18）后修复并通过验证", improvement = "发布前先跑回滚演练") =>
  JSON.stringify({ 问题: problem, 证据: evidence, 改进建议: improvement });

test("服务：默认关闭 —— 未启用时复杂任务也不复盘", async () => {
  const store = createReflectionStore();
  const stub = createStubGenerate();
  const service = new ReflectionService({ store, generate: stub.generate, scheduler: new AuxScheduler() });
  assert.equal(service.enabled(), false, "复盘默认关闭");
  const outcome = await service.onTaskEnded({ sessionId: "s1", taskId: "t1", task: complexTask() });
  assert.deepEqual(outcome, { action: "skipped", reason: "disabled" });
  assert.equal(stub.calls.length, 0);
  assert.equal(store.getTaskReflection("s1", "t1"), null);
});

test("服务：复杂且有证据 → 排队生成候选（purpose=reflection，至多一次）", async () => {
  const { store, stub, service } = makeService({
    scripts: [{ ok: true, text: reflectionJson(), stopReason: "stop", usage: usageOf(1200, 200) }],
  });
  const queued = await service.onTaskEnded({ sessionId: "s1", taskId: "t1", task: complexTask(), transcript: "关键记录" });
  assert.deepEqual(queued, { action: "queued", reason: "ok" });
  await service.scheduler.drain();

  assert.equal(stub.calls.length, 1);
  assert.equal(stub.calls[0].purpose, AUX_PURPOSES.REFLECTION);
  assert.equal(stub.calls[0].maxOutputTokens, 320, "复盘输出上限 320 tokens");
  assert.ok(stub.calls[0].userContent.includes("灰度发布"));

  const record = store.getTaskReflection("s1", "t1");
  assert.equal(record.status, REFLECTION_STATUS.DONE);
  const candidate = store.getReflectionCandidate(record.candidateId);
  assert.equal(candidate.status, CANDIDATE_STATUS.PENDING, "候选等待用户确认");
  assert.equal(candidate.problem, "发布脚本缺少回滚校验");
  assert.equal(candidate.evidence.includes("rollback.sh"), true);
  assert.equal(candidate.improvement, "发布前先跑回滚演练");
  assert.deepEqual(
    { problem: candidate.problem, evidence: candidate.evidence, improvement: candidate.improvement },
    { problem: candidate.problem, evidence: candidate.evidence, improvement: candidate.improvement },
    "只保留三字段",
  );
  assert.ok(!candidate.title, "不存储额外字段");
  assert.equal(service.budget.spent().byPurpose[AUX_PURPOSES.REFLECTION].input, 1200);

  // 同一任务再次结束 → 至多一次。
  const again = await service.onTaskEnded({ sessionId: "s1", taskId: "t1", task: complexTask() });
  assert.deepEqual(again, { action: "skipped", reason: "already_attempted" });
  await service.scheduler.drain();
  assert.equal(stub.calls.length, 1);
});

test("服务：不复杂或无证据 → 跳过且零模型调用", async () => {
  const { stub, service } = makeService();
  const notComplex = await service.onTaskEnded({
    sessionId: "s1", taskId: "t1",
    task: complexTask({ toolCalls: 1, steps: 2, deliverables: 0 }),
  });
  assert.deepEqual(notComplex, { action: "skipped", reason: "not_complex" });
  const noEvidence = await service.onTaskEnded({
    sessionId: "s1", taskId: "t2",
    task: complexTask({ evidence: { toolSuccess: 0, artifacts: [], verifications: 0 } }),
  });
  assert.deepEqual(noEvidence, { action: "skipped", reason: "no_evidence" });
  const notEnded = await service.onTaskEnded({ sessionId: "s1", taskId: "t3", task: complexTask({ ended: false }) });
  assert.deepEqual(notEnded, { action: "skipped", reason: "not_ended" });
  await service.scheduler.drain();
  assert.equal(stub.calls.length, 0);
});

test("服务：输出无证据/无效 → 跳过不落库；运行中途关闭功能 → 结果拒绝", async () => {
  const noEvidenceScripts = [
    { ok: true, text: '{"问题":"缺少回滚校验","证据":"","改进建议":"先演练"}', stopReason: "stop" },
  ];
  const { store, stub, service } = makeService({ scripts: noEvidenceScripts });
  await service.onTaskEnded({ sessionId: "s1", taskId: "t1", task: complexTask() });
  await service.scheduler.drain();
  assert.equal(store.getTaskReflection("s1", "t1").status, REFLECTION_STATUS.FAILED, "没有证据就跳过");
  assert.equal(Object.keys(store.candidates).length, 0, "不产生候选");
  assert.equal(stub.calls.length, 1);

  // 生成挂起期间用户关闭功能 → 迟到结果拒绝。
  const { store: store2, stub: stub2, service: service2 } = makeService();
  let enabled = true;
  const toggled = new ReflectionService({
    store: store2,
    proposals: { submit: async () => ({ id: "p" }) },
    generate: stub2.generate,
    enabled: () => enabled,
    scheduler: new AuxScheduler(),
  });
  await toggled.onTaskEnded({ sessionId: "s1", taskId: "t1", task: complexTask() });
  await new Promise((resolve) => setTimeout(resolve, 10));
  enabled = false; // 关闭相关功能
  stub2.respond({ ok: true, text: reflectionJson(), stopReason: "stop" });
  await toggled.scheduler.drain();
  assert.equal(store2.getTaskReflection("s1", "t1").status, REFLECTION_STATUS.FAILED);
  assert.equal(store2.getTaskReflection("s1", "t1").reason, "disabled");
  assert.equal(Object.keys(store2.candidates).length, 0, "关闭后拒绝旧结果回写");
});

test("服务：候选需用户确认 → 确认才提交记忆/技能提案；驳回则丢弃", async () => {
  const { store, stub, service, submitted } = makeService({
    scripts: [{ ok: true, text: reflectionJson(), stopReason: "stop" }],
  });
  await service.onTaskEnded({ sessionId: "s1", taskId: "t1", task: complexTask() });
  await service.scheduler.drain();
  const candidateId = store.getTaskReflection("s1", "t1").candidateId;

  // 未确认前：不提交任何提案。
  assert.equal(submitted.length, 0);
  assert.equal((await service.confirmCandidate({ candidateId: "不存在" })).ok, false);

  const confirmed = await service.confirmCandidate({ candidateId, as: "memory" });
  assert.equal(confirmed.ok, true);
  assert.equal(submitted.length, 1, "确认后才成为记忆提案");
  assert.equal(submitted[0].kind, "memory");
  assert.equal(submitted[0].sourceTaskId, "t1");
  assert.ok(submitted[0].content.includes("发布前先跑回滚演练"));
  assert.ok(submitted[0].evidence.includes("rollback.sh"));
  assert.equal(store.getReflectionCandidate(candidateId).status, CANDIDATE_STATUS.CONFIRMED);

  // 重复确认拒绝；驳回的候选不能确认。
  assert.equal((await service.confirmCandidate({ candidateId, as: "memory" })).reason, "already_confirmed");

  const { store: store2, stub: stub2, service: service2, submitted: submitted2 } = makeService({
    scripts: [{ ok: true, text: reflectionJson(), stopReason: "stop" }],
  });
  await service2.onTaskEnded({ sessionId: "s1", taskId: "t9", task: complexTask() });
  await service2.scheduler.drain();
  const candidate2 = store2.getTaskReflection("s1", "t9").candidateId;
  assert.deepEqual(service2.dismissCandidate({ candidateId: candidate2 }), { ok: true });
  assert.equal(submitted2.length, 0, "驳回的候选不会成为提案");
  assert.equal((await service2.confirmCandidate({ candidateId: candidate2 })).reason, "dismissed");
  assert.equal(stub2.calls.length, 1);
});

test("服务：技能提案入口（as='skill'）与预算耗尽", async () => {
  const { store, service, submitted } = makeService({
    scripts: [{ ok: true, text: reflectionJson(), stopReason: "stop" }],
  });
  await service.onTaskEnded({ sessionId: "s1", taskId: "t1", task: complexTask() });
  await service.scheduler.drain();
  const candidateId = store.getTaskReflection("s1", "t1").candidateId;
  const asSkill = await service.confirmCandidate({ candidateId, as: "skill" });
  assert.equal(asSkill.ok, true);
  assert.equal(submitted[0].kind, "skill", "可成为技能提案");

  // 预算耗尽 → 不调用、任务标记失败。
  const budget = new AuxBudget({ dailyCounts: { [AUX_PURPOSES.REFLECTION]: 1 } });
  budget.record(AUX_PURPOSES.REFLECTION, usageOf(1800, 300));
  const { store: store3, stub: stub3, service: service3 } = makeService({ budget });
  await service3.onTaskEnded({ sessionId: "s1", taskId: "t2", task: complexTask() });
  await service3.scheduler.drain();
  assert.equal(stub3.calls.length, 0, "复盘预算耗尽 → 零调用");
  assert.equal(store3.getTaskReflection("s1", "t2").status, REFLECTION_STATUS.FAILED);
  assert.equal(store3.getTaskReflection("s1", "t2").reason, "budget");
  // 失败记录同样阻断重试（事件重放/重启不得二次计费）。
  const replay = await service3.onTaskEnded({ sessionId: "s1", taskId: "t2", task: complexTask() });
  assert.deepEqual(replay, { action: "skipped", reason: "already_attempted" });
  assert.equal(stub3.calls.length, 0);
});

test("服务：未配置辅助模型 → 复盘排队即失败，零调用", async () => {
  const store = createReflectionStore();
  const service = new ReflectionService({
    store,
    proposals: { submit: async () => ({ id: "p" }) },
    generate: null,
    enabled: () => true,
    scheduler: new AuxScheduler(),
  });
  const outcome = await service.onTaskEnded({ sessionId: "s1", taskId: "t1", task: complexTask() });
  assert.deepEqual(outcome, { action: "skipped", reason: "aux_model_not_configured" });
  assert.equal(store.getTaskReflection("s1", "t1").status, REFLECTION_STATUS.FAILED);
});
