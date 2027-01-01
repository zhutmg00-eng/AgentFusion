/**
 * 03-aux-model §03 — 会话回顾：生成与展示分离。
 *  - 生成门槛：末轮结束空闲 10 分钟 + 内容条件（≥3 轮有效交流或有明确交付/
 *    未解决问题/执行中断）；寒暄、进行中、等审批跳过；无变化不重复生成。
 *  - 增量更新：旧摘要 + 覆盖序号之后的新增内容 + 产物引用。
 *  - 取消：新消息取消尚未开始的任务；执行中的旧结果只声明其实际覆盖范围。
 *  - 展示门槛：距上次实际打开 ≥72h 才自动展开一次（71h 不弹、切回不重复弹）；
 *    后台改标题/收摘要不刷新“上次打开”。
 *  - 区块：已完成需证据引用、待确认可省略、下一步区分用户安排与建议；
 *    卡片默认最多三条；回顾落后显示“截至上次整理”；填入下一步只写入输入框。
 */
import "./_helpers/env.mjs";
import { test } from "node:test";
import { setImmediate as nextTurn } from "node:timers/promises";
import assert from "node:assert/strict";

import { AUX_PURPOSES } from "../src/kernel/model/gateway.js";
import { AuxBudget } from "../src/auxmodel/budget.js";
import { AuxScheduler } from "../src/auxmodel/scheduler.js";
import {
  RECAP_DEFAULTS,
  RECAP_SECTIONS,
  RecapService,
  analyzeTranscript,
  buildRecapInput,
  nextStepDraft,
  parseRecapOutput,
  recapIsStale,
  shouldAutoShowRecap,
  shouldGenerateRecap,
} from "../src/auxmodel/recap.js";
import { createRecapStore, createStubGenerate, usageOf } from "./aux_helpers.mjs";

const HOUR = 3600 * 1000;
const MINUTE = 60 * 1000;
/* -------------------------------------------------------- transcript gates */

function rounds(n, extras = {}) {
  const messages = [];
  for (let i = 0; i < n; i += 1) {
    messages.push({ seq: i * 2 + 1, role: "user", text: `第 ${i + 1} 个具体任务请求` });
    messages.push({ seq: i * 2 + 2, role: "assistant", text: `对第 ${i + 1} 个请求的回复内容` });
  }
  return [...messages, ...(extras.append ?? [])];
}

test("analyzeTranscript：有效交流轮次、交付、错误、中断、纯寒暄识别", () => {
  const three = analyzeTranscript(rounds(3));
  assert.equal(three.effectiveRounds, 3);
  assert.equal(three.greetingOnly, false);

  const withTool = analyzeTranscript([
    { seq: 1, role: "user", text: "整理报价单" },
    { seq: 2, role: "tool", text: "write 报告成功", toolOk: true },
    { seq: 3, role: "tool", text: "grep 失败", toolOk: false },
    { seq: 4, role: "assistant", text: "完成", delivery: true },
    { seq: 5, role: "assistant", text: "被打断的回复", aborted: true },
  ]);
  assert.equal(withTool.effectiveRounds, 1);
  assert.equal(withTool.toolSuccess, 1);
  assert.equal(withTool.toolError, 1);
  assert.equal(withTool.deliveries, 1);
  assert.equal(withTool.interrupted, true);

  const greeting = analyzeTranscript([
    { seq: 1, role: "user", text: "你好" },
    { seq: 2, role: "assistant", text: "你好！有什么可以帮你？" },
    { seq: 3, role: "user", text: "😄" },
    { seq: 4, role: "assistant", text: "请说具体任务" },
  ]);
  assert.equal(greeting.greetingOnly, true, "纯寒暄会话");
  assert.equal(greeting.effectiveRounds, 0);
});

test("shouldGenerateRecap：10 分钟空闲 + 内容条件（3 轮或交付/未解决/中断）", () => {
  const now = 1_000_000_000_000;
  const base = {
    exists: true, busy: false, waitingApproval: false,
    lastActivityAt: now - 10 * MINUTE, lastMessageSeq: 6,
    recap: null, lastOpenedAt: null, lastAutoShownRecapId: null,
    recapEnabled: true, artifacts: [],
  };
  assert.equal(RECAP_DEFAULTS.idleDelayMs, 10 * 60 * 1000, "空闲窗口试用值 10 分钟");
  assert.equal(RECAP_DEFAULTS.displayIntervalHours, 72, "展示间隔试用值 72 小时");

  // 3 轮有效交流 → 生成。
  assert.deepEqual(
    shouldGenerateRecap(base, { messages: rounds(3), now, config: RECAP_DEFAULTS }).reason,
    "ok",
  );
  // 2 轮但有明确交付（助手给出结果）→ 生成。
  assert.equal(shouldGenerateRecap(base, {
    messages: rounds(2, { append: [{ seq: 5, role: "assistant", text: "交付物已完成", delivery: true }] }),
    now, config: RECAP_DEFAULTS,
  }).reason, "ok");
  // 2 轮但有未解决问题（工具失败）→ 生成。
  assert.equal(shouldGenerateRecap(base, {
    messages: rounds(2, { append: [{ seq: 5, role: "tool", text: "exit 1", toolOk: false }] }),
    now, config: RECAP_DEFAULTS,
  }).reason, "ok");
  // 2 轮但有执行中断 → 生成。
  assert.equal(shouldGenerateRecap(base, {
    messages: rounds(2, { append: [{ seq: 5, role: "assistant", text: "…", aborted: true }] }),
    now, config: RECAP_DEFAULTS,
  }).reason, "ok");
  // 真实产物（lane A 产物表）也算明确交付。
  assert.equal(shouldGenerateRecap({ ...base, artifacts: [{ id: "a1", name: "报告.md", version: 3 }] }, {
    messages: rounds(1), now, config: RECAP_DEFAULTS,
  }).reason, "ok");
  // 2 轮、无任何信号 → 跳过。
  assert.equal(shouldGenerateRecap(base, { messages: rounds(2), now, config: RECAP_DEFAULTS }).reason, "no_substance");

  // 跳过类：寒暄 / 进行中 / 等审批 / 未满 10 分钟 / 禁用 / 会话不存在。
  assert.equal(shouldGenerateRecap(base, {
    messages: [{ seq: 1, role: "user", text: "你好" }, { seq: 2, role: "assistant", text: "你好" }],
    now, config: RECAP_DEFAULTS,
  }).reason, "greeting_only");
  assert.equal(shouldGenerateRecap({ ...base, busy: true }, { messages: rounds(3), now, config: RECAP_DEFAULTS }).reason, "busy");
  assert.equal(shouldGenerateRecap({ ...base, waitingApproval: true }, { messages: rounds(3), now, config: RECAP_DEFAULTS }).reason, "waiting_approval");
  assert.equal(shouldGenerateRecap({ ...base, lastActivityAt: now - 9 * MINUTE }, { messages: rounds(3), now, config: RECAP_DEFAULTS }).reason, "not_idle_yet");
  assert.equal(shouldGenerateRecap({ ...base, lastActivityAt: now - 10 * MINUTE - 1 }, { messages: rounds(3), now, config: RECAP_DEFAULTS }).reason, "ok");
  assert.equal(shouldGenerateRecap({ ...base, recapEnabled: false }, { messages: rounds(3), now, config: RECAP_DEFAULTS }).reason, "disabled");
  assert.equal(shouldGenerateRecap(null, { messages: rounds(3), now, config: RECAP_DEFAULTS }).reason, "missing_session");
  assert.equal(shouldGenerateRecap({ ...base, lastActivityAt: null }, { messages: rounds(3), now, config: RECAP_DEFAULTS }).reason, "not_idle_yet");

  // 无变化：已有回顾覆盖到最新消息 → 不重复生成。
  const covered = { ...base, recap: { coveredSeq: 6 } };
  assert.equal(shouldGenerateRecap(covered, { messages: rounds(3), now, config: RECAP_DEFAULTS }).reason, "no_change");
  const uncovered = { ...base, lastMessageSeq: 9, recap: { coveredSeq: 6 } };
  assert.equal(shouldGenerateRecap(uncovered, { messages: rounds(3), now, config: RECAP_DEFAULTS }).reason, "ok");
});

/* ------------------------------------------------------------- input build */

test("buildRecapInput：首次全量；已有回顾 → 旧摘要 + 覆盖序号新增 + 产物引用", () => {
  const messages = [
    ...rounds(2), // seq 1..4
    { seq: 5, role: "user", text: "补充要求：加入成本核算" },
    { seq: 6, role: "assistant", text: "已加入成本核算并更新报告", delivery: true },
  ];
  const first = buildRecapInput({ messages, artifacts: [] });
  assert.ok(first.userContent.includes("[user] 第 1 个具体任务请求"));
  assert.ok(first.userContent.includes("[assistant] 已加入成本核算并更新报告"));
  assert.equal(first.coveredSeq, 6);
  assert.equal(first.coveredFrom, 1);
  assert.equal(first.newMessages, 6);

  const artifacts = [{ id: "art_1", name: "季度报告.md", version: 3 }];
  const incremental = buildRecapInput({
    messages: [...messages, { seq: 7, role: "user", text: "把结论导出为 PDF" }, { seq: 8, role: "assistant", text: "已导出" }],
    previousRecap: { coveredSeq: 4, summary: "已完成：报价整理\n下一步：加入成本核算" },
    artifacts,
  });
  assert.ok(incremental.userContent.includes("[上次回顾（截至消息 4）]"), "提交旧摘要");
  assert.ok(incremental.userContent.includes("加入成本核算"));
  assert.ok(incremental.userContent.includes("[新增对话记录（消息 5 起）]"));
  assert.ok(incremental.userContent.includes("[user] 补充要求：加入成本核算"));
  assert.ok(incremental.userContent.includes("把结论导出为 PDF"));
  assert.ok(!incremental.userContent.includes("第 1 个具体任务请求"), "旧消息不再重发");
  assert.ok(incremental.userContent.includes("[会话产物引用]"));
  assert.ok(incremental.userContent.includes("季度报告.md"));
  assert.equal(incremental.coveredSeq, 8);
  assert.equal(incremental.coveredFrom, 5);
  assert.equal(incremental.newMessages, 4);
});

/* ------------------------------------------------------------ output parse */

test("parseRecapOutput：区块结构、证据引用、卡片上限、待确认省略、下一步来源", () => {
  const raw = JSON.stringify({
    已完成: [
      { text: "报价单已整理", ref: 6 },
      { text: "计划中的迁移方案", ref: undefined }, // 仅提到的计划：无引用 → 不算完成
      { text: "报告已交付", artifact: { id: "art_1", version: 3 } },
      { text: "第二项也完成", ref: 4 },
      { text: "第三项也完成", ref: 5 },
      { text: "第四项也完成", ref: 3 },
    ],
    待确认: [{ text: "是否采用方案 B 折扣", ref: 4 }, "另一项待确认", { text: "", ref: 9 }],
    下一步: [
      { text: "按客户反馈调整条款", ref: 5, source: "user" },
      { text: "建议补充自动化测试", source: "建议" },
      { text: "普通建议无来源" },
    ],
  });
  const parsed = parseRecapOutput(raw);
  assert.equal(parsed.ok, true);
  assert.equal(parsed.sections.done.length, 3, "卡片默认最多三条");
  assert.ok(parsed.sections.done.every((item) => item.ref !== undefined || item.artifact !== undefined));
  assert.ok(!parsed.sections.done.some((item) => item.text === "计划中的迁移方案"), "无证据的完成项被剔除");
  assert.equal(parsed.sections.pending.length, 2);
  assert.equal(parsed.sections.next.length, 3);
  assert.equal(parsed.sections.next[0].source, "user", "用户明确安排优先");
  assert.equal(parsed.sections.next[1].source, "suggested");
  assert.equal(parsed.sections.next[2].source, "suggested");
  assert.ok(parsed.summary.includes("已完成："));
  assert.ok(parsed.summary.includes("下一步："));

  // 待确认为空 → 省略该节；代码围栏被剥离。
  const minimal = parseRecapOutput("```json\n{\"已完成\":[{\"text\":\"已完成分析\",\"ref\":2}],\"下一步\":[{\"text\":\"继续验证\",\"source\":\"user\"}]}\n```");
  assert.equal(minimal.ok, true);
  assert.deepEqual(minimal.sections.pending, []);
  assert.equal(nextStepDraft({ sections: minimal.sections }), "继续验证", "填入下一步取用户安排");

  // 拒绝类：非法 JSON / 全空 / 完成项全无证据。
  assert.equal(parseRecapOutput("这不是 JSON").reason, "invalid_json");
  assert.equal(parseRecapOutput('{"已完成":[],"待确认":[],"下一步":[]}').reason, "empty");
  assert.equal(parseRecapOutput('{"已完成":[{"text":"没有引用的完成"}]}').reason, "no_evidence");
  assert.equal(parseRecapOutput(42).reason, "not_string");
  assert.equal(nextStepDraft(null), "");
});

/* ------------------------------------------------------------ display gate */

test("shouldAutoShowRecap：71h 不弹、≥72h 自动展开一次、切回不重复、无摘要回退查看上次回复", () => {
  const now = 2_000_000_000_000;
  const recap = { id: "recap_x", coveredSeq: 6, sections: {} };
  const base = {
    exists: true, recap, lastMessageSeq: 6, lastAutoShownRecapId: null,
  };
  assert.equal(shouldAutoShowRecap({ ...base, lastOpenedAt: now - 71 * HOUR }, { now }).reason, "interval_not_reached", "71 小时不弹");
  assert.equal(shouldAutoShowRecap({ ...base, lastOpenedAt: now - 71.9 * HOUR }, { now }).reason, "interval_not_reached");
  const shown = shouldAutoShowRecap({ ...base, lastOpenedAt: now - 73 * HOUR }, { now });
  assert.equal(shown.show, true, "73 小时自动展开");
  assert.equal(shown.reason, "ok");
  assert.equal(shown.stale, false);
  assert.equal(shouldAutoShowRecap({ ...base, lastOpenedAt: now - 72 * HOUR }, { now }).show, true, "满 72 小时即展开");
  // 已展示过该版本回顾 → 切回不重复弹。
  assert.equal(shouldAutoShowRecap({ ...base, lastOpenedAt: now - 73 * HOUR, lastAutoShownRecapId: "recap_x" }, { now }).reason, "already_shown");
  // 新版本回顾（重新生成）→ 可以再次自动展开。
  assert.equal(shouldAutoShowRecap({ ...base, lastOpenedAt: now - 73 * HOUR, lastAutoShownRecapId: "recap_old" }, { now }).show, true);
  // 回顾落后于会话 → 标记“截至上次整理”。
  assert.equal(shouldAutoShowRecap({ ...base, lastOpenedAt: now - 73 * HOUR, lastMessageSeq: 12 }, { now }).stale, true);
  // 没有有效摘要 → 打开原会话 + 查看上次回复，绝不调用主模型补写。
  const noRecap = shouldAutoShowRecap({ exists: true, recap: null, lastOpenedAt: now - 100 * HOUR, lastMessageSeq: 6 }, { now });
  assert.equal(noRecap.show, false);
  assert.equal(noRecap.reason, "no_recap");
  assert.equal(noRecap.fallback, "last_reply");
  assert.equal(shouldAutoShowRecap({ ...base, lastOpenedAt: null }, { now }).reason, "no_open_history");
  assert.equal(shouldAutoShowRecap({ exists: false, recap, lastOpenedAt: now - 90 * HOUR }, { now }).reason, "missing_session");
});

test("recapIsStale：覆盖序号落后于最新消息 → 回顾落后", () => {
  assert.equal(recapIsStale({ coveredSeq: 6 }, 6), false);
  assert.equal(recapIsStale({ coveredSeq: 6 }, 9), true);
  assert.equal(recapIsStale(null, 9), false);
});

/* ----------------------------------------------------------------- service */

// These are background timers: a pending recap must not own the process.
// Advance this test's clock, not the lifetime of the production scheduler.
function recapTest(name, body) {
  test(name, (t) => {
    t.mock.timers.enable({ apis: ["setTimeout", "Date"], now: Date.now() });
    return body(t.mock.timers);
  });
}

async function drainAfterWindow(clock, service) {
  clock.tick(service.config.idleDelayMs);
  await service.scheduler.drain();
}


function makeService({
  sessions = {},
  scripts = [],
  config = {},
  budget = null,
  generate = undefined,
} = {}) {
  const store = createRecapStore(sessions);
  const stub = createStubGenerate(scripts);
  const service = new RecapService({
    store,
    generate: generate === undefined ? stub.generate : generate,
    scheduler: new AuxScheduler(),
    budget: budget ?? new AuxBudget(),
    config: { idleDelayMs: 25, ...config },
  });
  return { store, stub, service };
}

/** A session view with a 6-message, 3-round transcript, idle long enough. */
function idleSession() {
  return {
    lastActivityAt: Date.now() - 20 * MINUTE,
    lastMessageSeq: 6,
    recapEnabled: true,
    artifacts: [],
    messages: rounds(3),
  };
}

const recapJson = (done = [{ text: "报价单已整理", ref: 6 }], pending = [{ text: "是否采用方案 B", ref: 4 }], next = [{ text: "按客户反馈调整条款", ref: 5, source: "user" }]) =>
  JSON.stringify({ 已完成: done, 待确认: pending, 下一步: next });

recapTest("服务：末轮结束空闲后生成回顾（purpose=session_summary，区块入库）", async (clock) => {
  const { store, stub, service } = makeService({
    sessions: { s1: idleSession() },
    scripts: [{ ok: true, text: recapJson(), stopReason: "stop", usage: usageOf(900, 180) }],
  });
  service.onTurnEnded({ sessionId: "s1" });
  await drainAfterWindow(clock, service);
  assert.equal(stub.calls.length, 1);
  assert.equal(stub.calls[0].purpose, AUX_PURPOSES.SESSION_SUMMARY);
  assert.equal(stub.calls[0].maxOutputTokens, 240, "总结输出上限 240 tokens");
  assert.ok(stub.calls[0].userContent.includes("第 3 个具体任务请求"));

  const recap = store.state.get("s1").recap;
  assert.ok(recap, "回顾已保存");
  assert.equal(recap.coveredSeq, 6);
  assert.equal(recap.sections.done.length, 1);
  assert.equal(recap.sections.next[0].source, "user");
  assert.equal(store.openedLog.length, 0, "生成回顾不刷新“上次打开”");
  assert.equal(service.budget.spent().byPurpose[AUX_PURPOSES.SESSION_SUMMARY].input, 900);

  // 无新消息 → 不重复生成。
  store.state.get("s1").lastActivityAt = Date.now() - 20 * MINUTE;
  service.onTurnEnded({ sessionId: "s1" });
  await drainAfterWindow(clock, service);
  assert.equal(stub.calls.length, 1, "无变化不重复生成");
  assert.equal(store.savedLog.length, 1);
});

recapTest("服务：新一轮结束重新武装空闲窗口（replace），只检查最后一次安静期", async (clock) => {
  const { stub, service } = makeService({
    sessions: { s1: idleSession() },
    scripts: [{ ok: true, text: recapJson(), stopReason: "stop" }],
    config: { idleDelayMs: 60 },
  });
  service.onTurnEnded({ sessionId: "s1" });
  clock.tick(10);
  service.onTurnEnded({ sessionId: "s1" }); // 新回合 → 窗口重置
  clock.tick(50); // original deadline; the replacement still has 10 ms left
  await nextTurn();
  assert.equal(stub.calls.length, 0);
  clock.tick(10);
  await service.scheduler.drain();
  assert.equal(stub.calls.length, 1, "旧窗口任务被替换，不产生两次调用");
});

recapTest("服务：新消息到达取消尚未开始的回顾任务", async (clock) => {
  const { stub, service } = makeService({
    sessions: { s1: idleSession() },
    config: { idleDelayMs: 5_000 },
  });
  service.onTurnEnded({ sessionId: "s1" });
  assert.equal(service.scheduler.pending(), 1, "任务在 10 分钟窗口内等待");
  const { cancelled } = service.onUserMessageArrived({ sessionId: "s1" });
  assert.equal(cancelled, true);
  assert.equal(service.scheduler.pending(), 0);
  clock.tick(service.config.idleDelayMs);
  await nextTurn(); // flush the task microtasks if cancellation was ineffective
  assert.equal(stub.calls.length, 0, "取消后不再检查/生成");
});

recapTest("服务：执行中的旧结果不覆盖新进展 —— 只声明实际覆盖范围并标记落后", async (clock) => {
  const { store, stub, service } = makeService({ sessions: { s1: idleSession() } });
  service.onTurnEnded({ sessionId: "s1" });
  clock.tick(service.config.idleDelayMs);
  await nextTurn(); // let the real scheduler enter the deferred generator
  assert.equal(stub.pendingCount, 1, "生成进行中");
  // 生成期间新消息到达（未开始的检查任务已不存在，运行中的调用继续）。
  const session = store.state.get("s1");
  session.messages.push({ seq: 7, role: "user", text: "接着改第二版" }, { seq: 8, role: "assistant", text: "第二版已改" });
  session.lastMessageSeq = 8;
  session.lastActivityAt = Date.now();

  stub.respond({ ok: true, text: recapJson(), stopReason: "stop" });
  await service.scheduler.drain();

  const recap = store.state.get("s1").recap;
  assert.ok(recap);
  assert.equal(recap.coveredSeq, 6, "只声明生成时覆盖到的序号，不冒充最新状态");
  assert.equal(recapIsStale(recap, store.state.get("s1").lastMessageSeq), true, "展示时标注“截至上次整理”");
  assert.equal(store.openedLog.length, 0, "后台收摘要不刷新“上次打开”");
});

recapTest("服务：增量更新 —— 第二次生成提交旧摘要 + 新增内容", async (clock) => {
  const { store, stub, service } = makeService({
    sessions: { s1: idleSession() },
    scripts: [{ ok: true, text: recapJson(), stopReason: "stop" }],
  });
  service.onTurnEnded({ sessionId: "s1" });
  await drainAfterWindow(clock, service);
  assert.equal(stub.calls.length, 1);
  const firstRecap = store.state.get("s1").recap;

  // 新增两轮消息后再次空闲。
  const session = store.state.get("s1");
  session.messages.push({ seq: 7, role: "user", text: "把结论导出 PDF" }, { seq: 8, role: "assistant", text: "已导出 PDF", delivery: true });
  session.lastMessageSeq = 8;
  session.lastActivityAt = Date.now() - 20 * MINUTE;

  service.onTurnEnded({ sessionId: "s1" });
  stub.respond({ ok: true, text: recapJson([{ text: "PDF 已导出", ref: 8 }]), stopReason: "stop" });
  await drainAfterWindow(clock, service);

  assert.equal(stub.calls.length, 2);
  const secondInput = stub.calls[1].userContent;
  assert.ok(secondInput.includes("[上次回顾（截至消息 6）]"), "提交旧摘要");
  assert.ok(secondInput.includes(firstRecap.summary), "旧摘要内容进入增量输入");
  assert.ok(secondInput.includes("把结论导出 PDF"), "新增内容进入增量输入");
  assert.ok(!secondInput.includes("第 1 个具体任务请求"), "已覆盖的旧消息不再重发");

  const secondRecap = store.state.get("s1").recap;
  assert.equal(secondRecap.coveredSeq, 8);
  assert.notEqual(secondRecap.id, firstRecap.id, "新版本回顾有新 id");
});

recapTest("服务：模型超时/预算耗尽/输出无效 → 不保存，原文与既有回顾不受影响", async (clock) => {
  const bad = [
    { ok: false, error: "timeout" },
    { ok: true, text: "垃圾输出不是 JSON", stopReason: "stop" },
    { ok: true, text: recapJson(), stopReason: "length" },
  ];
  for (const script of bad) {
    const { store, stub, service } = makeService({
      sessions: { s1: idleSession() },
      scripts: [script],
    });
    service.onTurnEnded({ sessionId: "s1" });
    await drainAfterWindow(clock, service);
    assert.equal(store.state.get("s1").recap, null, "无效结果不落库");
    assert.equal(store.state.get("s1").messages.length, 6, "会话原文不受影响");
    assert.equal(stub.calls.length, 1);
  }
});

recapTest("服务：严格金额限制且价格未知 → 暂停无法估价的自动调用", async (clock) => {
  const budget = new AuxBudget({ moneyLimit: 0.01, prices: null });
  const { store, stub, service } = makeService({ sessions: { s1: idleSession() }, budget });
  service.onTurnEnded({ sessionId: "s1" });
  await drainAfterWindow(clock, service);
  assert.equal(stub.calls.length, 0, "费用未知 + 严格限额 → 暂停自动调用");
  assert.equal(store.state.get("s1").recap, null);
});

recapTest("服务：未配置辅助模型 → 零调用，展示回退“查看上次回复”", async (clock) => {
  const { store, service } = makeService({ sessions: { s1: idleSession() }, generate: null });
  service.onTurnEnded({ sessionId: "s1" });
  await drainAfterWindow(clock, service);
  assert.equal(store.state.get("s1").recap, null);

  const session = store.state.get("s1");
  session.lastOpenedAt = Date.now() - 100 * HOUR;
  const decision = await service.onSessionOpened({ sessionId: "s1" });
  assert.equal(decision.show, false);
  assert.equal(decision.fallback, "last_reply");
});

recapTest("服务：展示 —— 73h 自动展开一次并带下一步草稿；切回不重复弹；后台操作不刷新上次打开", async (clock) => {
  const { store, stub, service } = makeService({
    sessions: { s1: idleSession() },
    scripts: [{ ok: true, text: recapJson(), stopReason: "stop" }],
  });
  service.onTurnEnded({ sessionId: "s1" });
  await drainAfterWindow(clock, service);
  const session = store.state.get("s1");
  const recapId = session.recap.id;

  // 71h：不弹，但真实打开会刷新时间戳。
  session.lastOpenedAt = Date.now() - 71 * HOUR;
  const at71 = await service.onSessionOpened({ sessionId: "s1" });
  assert.equal(at71.show, false);
  assert.equal(at71.reason, "interval_not_reached");
  assert.equal(store.openedLog.length, 1);

  // 73h：自动展开一次；填入下一步只写入输入框（草稿文本）。
  session.lastOpenedAt = Date.now() - 73 * HOUR;
  const at73 = await service.onSessionOpened({ sessionId: "s1" });
  assert.equal(at73.show, true);
  assert.equal(at73.stale, false);
  assert.equal(at73.nextStepDraft, "按客户反馈调整条款", "“填入下一步”只填输入框，不自动发送");
  assert.equal(session.lastAutoShownRecapId, recapId);
  assert.equal(store.openedLog.length, 2);

  // 再次切回（又过了 74h）→ 同一版本回顾不重复弹出。
  session.lastOpenedAt = Date.now() - 74 * HOUR;
  const back = await service.onSessionOpened({ sessionId: "s1" });
  assert.equal(back.show, false);
  assert.equal(back.reason, "already_shown");
  assert.equal(store.openedLog.length, 3, "真实打开才计入");

  // 重新生成（新版本）后可再次自动展开。
  session.messages.push({ seq: 7, role: "user", text: "继续第二阶段" }, { seq: 8, role: "assistant", text: "第二阶段完成", delivery: true });
  session.lastMessageSeq = 8;
  session.lastActivityAt = Date.now() - 20 * MINUTE;
  service.onTurnEnded({ sessionId: "s1" });
  stub.respond({ ok: true, text: recapJson([{ text: "第二阶段完成", ref: 8 }]), stopReason: "stop" });
  await drainAfterWindow(clock, service);
  assert.equal(store.openedLog.length, 3, "后台生成不刷新上次打开");
  session.lastOpenedAt = Date.now() - 73 * HOUR;
  const renewed = await service.onSessionOpened({ sessionId: "s1" });
  assert.equal(renewed.show, true, "新版本回顾可再次展开一次");
});

recapTest("服务：回顾落后于会话时展示带“截至上次整理”标记；会话删除取消挂起任务", async (clock) => {
  const { store, service } = makeService({
    sessions: { s1: idleSession() },
    scripts: [{ ok: true, text: recapJson(), stopReason: "stop" }],
  });
  service.onTurnEnded({ sessionId: "s1" });
  await drainAfterWindow(clock, service);
  const session = store.state.get("s1");
  session.lastOpenedAt = Date.now() - 80 * HOUR;

  // 会话有新消息、回顾未更新 → 展示标记 stale。
  session.messages.push({ seq: 7, role: "user", text: "新增问题" });
  session.lastMessageSeq = 7;
  const stale = await service.onSessionOpened({ sessionId: "s1" });
  assert.equal(stale.show, true);
  assert.equal(stale.stale, true, "UI 显示“截至上次整理”，不把旧内容说成最新状态");

  // 会话删除 → 挂起任务取消。
  service.onTurnEnded({ sessionId: "s2" });
  service.onSessionGone({ sessionId: "s2" });
  assert.equal(service.scheduler.pending(), 0);
  const gone = await service.onSessionOpened({ sessionId: "s2" });
  assert.equal(gone.reason, "missing_session");
});
