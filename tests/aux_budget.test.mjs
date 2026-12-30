/**
 * 03-aux-model §04 — 调用预算（试用值，含提示词）：
 *   标题 320/32、总结 1600/240、复盘 2000/320；
 *   超预算先压缩输入；日预算按最大用量预留（50 标题 + 10 总结 + 2 复盘 →
 *   输入 36,000 / 输出 4,640 tokens，费用 0.036A + 0.00464B）、按实际消耗结算；
 *   严格金额限制且价格未知 → 暂停无法估价的自动调用。
 */
import "./_helpers/env.mjs";
import { test } from "node:test";
import assert from "node:assert/strict";

import { AUX_PURPOSES } from "../src/kernel/model/gateway.js";
import {
  AUX_BUDGET_DEFAULTS,
  AUX_DAILY_COUNTS,
  AuxBudget,
  KEEP,
} from "../src/auxmodel/budget.js";

test("试用预算上限：标题 320/32、总结 1600/240、复盘 2000/320（含提示词）", () => {
  assert.deepEqual({ ...AUX_BUDGET_DEFAULTS[AUX_PURPOSES.TITLE] }, { input: 320, output: 32 });
  assert.deepEqual({ ...AUX_BUDGET_DEFAULTS[AUX_PURPOSES.SESSION_SUMMARY] }, { input: 1600, output: 240 });
  assert.deepEqual({ ...AUX_BUDGET_DEFAULTS[AUX_PURPOSES.REFLECTION] }, { input: 2000, output: 320 });

  const budget = new AuxBudget();
  assert.deepEqual(budget.purposeCaps(AUX_PURPOSES.TITLE), { input: 320, output: 32 });
  assert.deepEqual(budget.purposeCaps(AUX_PURPOSES.SESSION_SUMMARY), { input: 1600, output: 240 });
  assert.deepEqual(budget.purposeCaps(AUX_PURPOSES.REFLECTION), { input: 2000, output: 320 });
  assert.equal(budget.purposeCaps("main"), null);
  assert.equal(budget.purposeCaps("nope"), null);
  assert.equal(budget.planRequest("nope").fits, false);
});

test("planRequest：输入超上限先压缩（head/tail 两种取向），输出取上限", () => {
  const budget = new AuxBudget();
  const system = "你是会话标题生成器。规则若干。";

  // 标题：超长输入 → 保留开头（head），估算不超 320。
  const longTitle = budget.planRequest(AUX_PURPOSES.TITLE, {
    system,
    userContent: "首条消息开头".repeat(200),
  });
  assert.equal(longTitle.fits, true);
  assert.equal(longTitle.compressed, true);
  assert.equal(longTitle.maxOutputTokens, 32);
  assert.ok(longTitle.estimatedInputTokens <= 320, `实际 ${longTitle.estimatedInputTokens}`);
  assert.ok(longTitle.userContent.startsWith("首条消息开头"));

  // 未超限 → 不压缩。
  const short = budget.planRequest(AUX_PURPOSES.TITLE, { system, userContent: "找出预算超支项" });
  assert.equal(short.compressed, false);
  assert.equal(short.userContent, "找出预算超支项");

  // 总结：保留结尾（tail，最新进展优先）。
  const summary = budget.planRequest(AUX_PURPOSES.SESSION_SUMMARY, {
    system: "回顾生成器",
    userContent: Array.from({ length: 900 }, (_, i) => `消息${i}的详细内容记录`.repeat(2)).join("\n"),
    keep: KEEP.TAIL,
  });
  assert.equal(summary.compressed, true);
  assert.equal(summary.maxOutputTokens, 240);
  assert.ok(summary.estimatedInputTokens <= 1600);
  assert.ok(summary.userContent.endsWith("消息899的详细内容记录消息899的详细内容记录"), "keep=tail 保留最新内容");
  assert.ok(!summary.userContent.includes("消息0的详细内容记录"), "更早的内容被压缩");

  // 提示词本身超过上限 → 无法压缩 → fits:false（调用方推迟/放弃）。
  const pathological = budget.planRequest(AUX_PURPOSES.TITLE, {
    system: "字".repeat(2000),
    userContent: "x",
  });
  assert.equal(pathological.fits, false);
  assert.equal(pathological.reason, "prompt_too_large");
});

test("日预算按最大用量预留：50 标题 + 10 总结 + 2 复盘 = 输入 36,000 / 输出 4,640", () => {
  assert.deepEqual({ ...AUX_DAILY_COUNTS }, {
    [AUX_PURPOSES.TITLE]: 50,
    [AUX_PURPOSES.SESSION_SUMMARY]: 10,
    [AUX_PURPOSES.REFLECTION]: 2,
  });
  const budget = new AuxBudget();
  const reserved = budget.reservation();
  assert.equal(reserved.input, 50 * 320 + 10 * 1600 + 2 * 2000, "输入预留 36,000 tokens");
  assert.equal(reserved.input, 36000);
  assert.equal(reserved.output, 50 * 32 + 10 * 240 + 2 * 320, "输出预留 4,640 tokens");
  assert.equal(reserved.output, 4640);
  assert.equal(reserved.cost, null, "未配置价格 → 费用未知");

  // 费用估算：0.036A + 0.00464B。
  const priced = new AuxBudget({ prices: { inputPerMillion: 3, outputPerMillion: 12 } });
  const cost = priced.reservation().cost;
  const expected = 0.036 * 3 + 0.00464 * 12;
  assert.ok(Math.abs(cost - expected) < 1e-12, `0.036A + 0.00464B = ${expected}，实际 ${cost}`);
  assert.ok(Math.abs(priced.estimateCost({ input: 36000, output: 4640 }) - expected) < 1e-12);
});

test("按实际消耗结算：canAfford 检查剩余额度；耗尽后拒绝", () => {
  const budget = new AuxBudget({
    dailyCounts: { [AUX_PURPOSES.TITLE]: 2, [AUX_PURPOSES.SESSION_SUMMARY]: 1 },
  });
  // 预留：输入 2*320+1600=2240，输出 2*32+240=304。
  assert.deepEqual(budget.canAfford(AUX_PURPOSES.TITLE), { ok: true });
  budget.record(AUX_PURPOSES.TITLE, { input: 300, output: 30, cost: 0.001 });
  assert.deepEqual(budget.canAfford(AUX_PURPOSES.TITLE), { ok: true }, "300 + 320 ≤ 2240");

  // 用实际较小的输入估算也可以通过。
  assert.deepEqual(budget.canAfford(AUX_PURPOSES.TITLE, { estimatedInput: 100, estimatedOutput: 10 }), { ok: true });
  budget.record(AUX_PURPOSES.TITLE, { input: 1700, output: 250 }); // 总计 2000 输入 / 280 输出
  const spent = budget.spent();
  assert.equal(spent.input, 2000);
  assert.equal(spent.output, 280);
  assert.equal(spent.calls, 2);
  assert.equal(spent.byPurpose[AUX_PURPOSES.TITLE].input, 2000);

  // 第 3 次标题（最坏 320 输入）→ 输入越界；输出 280+32=312 > 304 也越界。
  const third = budget.canAfford(AUX_PURPOSES.TITLE);
  assert.equal(third.ok, false);
  assert.equal(third.reason, "daily_input");
  // 总结仍有额度（1600 输入 + 已用 2000 = 3600 > 2240 → 也拒绝）。
  assert.equal(budget.canAfford(AUX_PURPOSES.SESSION_SUMMARY).ok, false);
  // 未知 purpose 直接拒绝。
  assert.equal(budget.canAfford("nope").reason, "unknown_purpose");
  // 结算不受未知 purpose 影响、不抛错。
  budget.record("nope", { input: 999 });
  assert.equal(budget.spent().input, 2000);
});

test("严格金额限制：价格未知 → 暂停无法估价的自动调用；有价格 → 按限额检查", () => {
  const unknown = new AuxBudget({ moneyLimit: 0.05, prices: null });
  assert.equal(unknown.canAfford(AUX_PURPOSES.TITLE).ok, false);
  assert.equal(unknown.canAfford(AUX_PURPOSES.TITLE).reason, "price_unknown");

  const priced = new AuxBudget({
    moneyLimit: 0.05,
    prices: { inputPerMillion: 100, outputPerMillion: 100 }, // 一次标题最坏 0.032+0.0032=0.0352
  });
  assert.deepEqual(priced.canAfford(AUX_PURPOSES.TITLE), { ok: true }, "0.0352 ≤ 0.05");
  priced.record(AUX_PURPOSES.TITLE, { input: 320, output: 32, cost: 0.0352 });
  const second = priced.canAfford(AUX_PURPOSES.TITLE);
  assert.equal(second.ok, false);
  assert.equal(second.reason, "money_limit", "累计费用超限后暂停");

  // snapshot：缺少价格时显示 Token 与“费用未知”。
  const snap = unknown.snapshot();
  assert.equal(snap.costKnown, false);
  assert.equal(snap.reserved.input, 36000);
  assert.equal(snap.moneyLimit, 0.05);
});

test("按天结算：跨日清零（可注入时钟）", () => {
  let fakeNow = Date.UTC(2026, 11, 30, 10, 0, 0); // 2026-12-30
  const budget = new AuxBudget({ now: () => fakeNow });
  budget.record(AUX_PURPOSES.TITLE, { input: 320, output: 32 });
  assert.equal(budget.spent().input, 320);
  fakeNow = Date.UTC(2026, 11, 31, 0, 30, 0); // 次日
  const rolled = budget.spent();
  assert.equal(rolled.input, 0, "新的一天重新结算");
  assert.deepEqual(budget.canAfford(AUX_PURPOSES.TITLE), { ok: true });
});

test("自用上限可调（两个时间参数与预算都是可调参数）", () => {
  const budget = new AuxBudget({
    purposes: { [AUX_PURPOSES.TITLE]: { input: 512, output: 48 } },
    dailyCounts: { [AUX_PURPOSES.TITLE]: 10 },
  });
  assert.deepEqual(budget.purposeCaps(AUX_PURPOSES.TITLE), { input: 512, output: 48 });
  assert.equal(budget.purposeCaps(AUX_PURPOSES.SESSION_SUMMARY), null, "未配置的用途不可调用");
  assert.equal(budget.reservation().input, 5120);
});
