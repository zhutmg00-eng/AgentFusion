/**
 * H-13 — loopGuard as an array of independent guards.
 *
 *   createGuard({ loopGuard, guards: [...] })  runs the legacy ToolLoopGuard
 *   plus extra guards (argumentGrowthGuard, reasoningRepeatGuard, announceGuard);
 *   each one isolated (a throwing guard allows + reports `loop_guard_error`).
 */
import "./_helpers/env.mjs";
import { test } from "node:test";
import assert from "node:assert/strict";

import { createGuard } from "../src/kernel/guards/loop_guard.js";
import { createArgumentGrowthGuard, argumentUnits } from "../src/kernel/guards/argument_growth_guard.js";
import { createReasoningRepeatGuard, createAnnounceGuard } from "../src/kernel/guards/step_repeat_guards.js";
import { ToolLoopGuard } from "../src/engine/tool_accuracy.js";
import { createKernelGuards } from "../src/kernel/guards/index.js";

/* ------------------------------------------------------------------ helpers */

function toolDef(name, extra = {}) {
  return { name, description: `工具 ${name}`, parameters: { type: "object", properties: {} }, execute: () => "ok", ...extra };
}

/** A string of `chars` ASCII chars with the given prefix (distinct per prefix). */
function blob(prefix, chars) {
  const head = `${prefix}:${"x".repeat(8)}:`;
  return head + "y".repeat(Math.max(0, chars - head.length));
}

function runGuard(guard, { tool = "write", args = {}, callId = "c", step } = {}) {
  return guard({ tool: toolDef(tool), args, callId, ...(step !== undefined ? { step } : {}) });
}

/* ================================================ argumentGrowthGuard (unit) */

test("H-13 argumentGrowthGuard：同一参数单元累计满 16KB 才拦截；单元变化重新计量", () => {
  const guard = createArgumentGrowthGuard({ thresholdChars: 16 * 1024 });
  const unit = blob("body", 4 * 1024); // 4 KiB per call → 4 calls reach 16 KiB
  const args = { path: "a.txt", content: unit };

  assert.equal(guard.check("write", args).blocked, false); // 4 KiB
  assert.equal(guard.check("write", args).blocked, false); // 8 KiB
  assert.equal(guard.check("write", args).blocked, false); // 12 KiB
  const fourth = guard.check("write", args);                // 16 KiB → cut
  assert.equal(fourth.blocked, true);
  assert.equal(fourth.guard, "argument_growth");
  assert.equal(fourth.count, 4);
  assert.match(fourth.reason, /参数膨胀/);
  assert.match(fourth.reason, /content/);
  assert.match(fourth.reason, /引用/);

  // A *changed* unit is new work, not repetition: metered from zero.
  assert.equal(guard.check("write", { path: "a.txt", content: blob("other", 4 * 1024) }).blocked, false);
  // Short arguments (paths, flags) are never metered, however often repeated.
  for (let i = 0; i < 50; i += 1) assert.equal(guard.check("write", { path: "a.txt" }).blocked, false);
  // Per tool: the same unit on another tool starts fresh.
  assert.equal(guard.check("edit", args).blocked, false);

  guard.reset();
  assert.equal(guard.size(), 0);
  assert.equal(guard.check("write", args).blocked, false);
});

test("H-13 argumentGrowthGuard：小参数不计量、多参数各算各的、LRU 上限生效", () => {
  assert.deepEqual(argumentUnits({ path: "a", flag: true, body: "z".repeat(300) }).map((u) => u.key.split("#")[0]), ["body"]);
  assert.deepEqual(argumentUnits(null), []);
  assert.deepEqual(argumentUnits("not an object"), []);

  const guard = createArgumentGrowthGuard({ thresholdChars: 800, minUnitChars: 10, maxUnits: 2 });
  assert.equal(guard.check("write", { a: blob("a", 300), b: blob("b", 300) }).blocked, false); // 300 + 300
  assert.equal(guard.check("write", { a: blob("a", 300), b: blob("b", 300) }).blocked, false); // 600 + 600
  // a: 900 ≥ 800 → blocked (the first over-threshold unit wins); b: 600 < 800 is irrelevant.
  const verdict = guard.check("write", { a: blob("a", 300), b: blob("b", 300), c: blob("c", 300) });
  assert.equal(verdict.blocked, true);
  // Cap: at most maxUnits meters retained.
  const capped = createArgumentGrowthGuard({ thresholdChars: 1e9, maxUnits: 2 });
  capped.check("t", { a: blob("1", 300) });
  capped.check("t", { a: blob("2", 300) });
  capped.check("t", { a: blob("3", 300) });
  assert.equal(capped.size(), 2);
});

/* ============================================ step-level guards (unit) */

test("H-13 reasoningRepeatGuard：同一段 >4KB 推理逐字重复 4 次后拒绝下一次调用；内容变化即清零", () => {
  const guard = createReasoningRepeatGuard({ minChars: 4 * 1024, repeats: 4 });
  const block = blob("reasoning", 4200);
  const step = (thinking) => ({ thinking: [{ type: "thinking", text: thinking }], text: "", toolCalls: [] });

  for (let i = 1; i <= 3; i += 1) {
    assert.equal(guard.check("read", {}, { step: step(block) }).blocked, false, `第 ${i} 次不应拦截`);
  }
  const blocked = guard.check("read", { path: "a" }, { step: step(block) });
  assert.equal(blocked.blocked, true);
  assert.equal(blocked.guard, "reasoning_repeat");
  assert.match(blocked.reason, /推理循环/);
  // Same step re-checked within one batch must not inflate the counter.
  assert.equal(guard.check("grep", {}, { step: step(block) }).blocked, true);

  guard.reset();
  // Cosmetic whitespace differences still count as verbatim.
  assert.equal(guard.observe(step(block)).blocked, false);
  assert.equal(guard.observe(step(block.replace(/y/g, "y "))).blocked, false);
  // A short block resets.
  assert.equal(guard.observe(step("短")).blocked, false);
  assert.equal(guard.observe(step(block)).count, 1);
  // Falls back to the step text when there is no thinking.
  const textOnly = createReasoningRepeatGuard({ minChars: 100, repeats: 2 });
  assert.equal(textOnly.observe({ text: blob("t", 200), toolCalls: [] }).blocked, false);
  assert.equal(textOnly.observe({ text: blob("t", 200), toolCalls: [] }).blocked, true);
});

test("H-13 announceGuard：宣告下一步却无新结果连续 4 次后拒绝；产生新调用即清零", () => {
  const guard = createAnnounceGuard({ maxAnnouncements: 4 });
  const announceText = "我已经看完文件了。让我现在去运行测试。";
  const announceNoCall = { text: announceText, toolCalls: [] };
  const sameCall = { text: announceText, toolCalls: [{ name: "read", args: { path: "a" } }] };

  // Each step is a fresh object (the guard observes a step object once).
  for (let i = 1; i <= 3; i += 1) {
    assert.equal(guard.check("read", {}, { step: { ...announceNoCall } }).blocked, false, `第 ${i} 次不应拦截`);
  }
  const blocked = guard.check("read", {}, { step: { ...announceNoCall } });
  assert.equal(blocked.blocked, true);
  assert.equal(blocked.guard, "announce");
  assert.match(blocked.reason, /宣告下一步/);

  guard.reset();
  // Announcing but making a *different* call each time is progress, not a loop.
  assert.equal(guard.observe({ ...sameCall, toolCalls: [{ name: "read", args: { path: "1" } }] }).announced, false);
  assert.equal(guard.observe({ ...sameCall, toolCalls: [{ name: "read", args: { path: "2" } }] }).count, 0);
  // Announcing and repeating the identical call counts (the first occurrence registers the call key).
  assert.equal(guard.observe(sameCall).count, 0);
  assert.equal(guard.observe(sameCall).count, 1);
  assert.equal(guard.observe(sameCall).announced, true);
  // A plain (non-announcing) step resets.
  assert.equal(guard.observe({ text: "完成。", toolCalls: [] }).count, 0);
});

/* ============================================ createGuard runs an array */

test("H-13 createGuard：数组内各条独立命中，metric 带 guard 名，第一条 blocked 胜出", async () => {
  const metrics = [];
  const growth = createArgumentGrowthGuard({ thresholdChars: 1000, minUnitChars: 10 });
  const guard = createGuard({
    loopGuard: new ToolLoopGuard(),
    guards: [growth, createReasoningRepeatGuard({ minChars: 10, repeats: 2 })],
    onMetric: (m) => metrics.push(m),
  });
  const big = blob("big", 600);

  // argumentGrowthGuard alone: 600 + 600 ≥ 1000 → second call blocked by that guard.
  assert.equal((await runGuard(guard, { args: { content: big }, callId: "c1" })).allow, true);
  const denied = await runGuard(guard, { args: { content: big }, callId: "c2" });
  assert.equal(denied.allow, false);
  assert.match(denied.reason, /参数膨胀/);
  assert.deepEqual(metrics.map((m) => [m.type, m.guard]), [["loop_prevented", "argument_growth"]]);

  // ToolLoopGuard's own rule still fires first for identical consecutive calls.
  growth.reset();
  metrics.length = 0;
  const args = { path: "a.txt" };
  for (let i = 0; i < 2; i += 1) assert.equal((await runGuard(guard, { args, callId: `c${i}` })).allow, true);
  const loop = await runGuard(guard, { args, callId: "c9" });
  assert.equal(loop.allow, false);
  assert.match(loop.reason, /重复调用循环/);
  assert.deepEqual(metrics.map((m) => [m.type, m.guard]), [["loop_prevented", "loop"]]);
  assert.deepEqual(guard.guards.map((g) => g.name), ["loop", "argument_growth", "reasoning_repeat"]);
});

test("H-13 createGuard：单条 guard 抛异常不影响其它条（异常 guard 视为放行并记录 loop_guard_error）", async () => {
  const metrics = [];
  const exploding = {
    name: "exploding",
    check() {
      throw new Error("boom");
    },
  };
  const spike = {
    name: "spike",
    check: () => ({ blocked: false }),
    recordOutcome() {
      throw new Error("outcome boom");
    },
    reset() {
      throw new Error("reset boom");
    },
  };
  const guard = createGuard({
    loopGuard: null,
    guards: [exploding, spike, createArgumentGrowthGuard({ thresholdChars: 700, minUnitChars: 10 })],
    onMetric: (m) => metrics.push(m),
  });

  // The throwing guard neither denies the call nor stops the ones after it.
  // 300 → allow; 600 → allow; 900 ≥ 700 → the growth guard (after the broken one) denies.
  assert.deepEqual(await runGuard(guard, { args: { content: blob("x", 300) }, callId: "c1" }), { allow: true });
  assert.deepEqual(await runGuard(guard, { args: { content: blob("x", 300) }, callId: "c2" }), { allow: true });
  const denied = await runGuard(guard, { args: { content: blob("x", 300) }, callId: "c3" });
  assert.equal(denied.allow, false);
  assert.match(denied.reason, /参数膨胀/);

  const errors = metrics.filter((m) => m.type === "loop_guard_error");
  assert.equal(errors.length, 3);
  assert.ok(errors.every((m) => m.guard === "exploding" && /boom/.test(m.error)));
  assert.equal(metrics.filter((m) => m.type === "loop_prevented").length, 1);

  // recordOutcome / reset of a broken guard are isolated as well.
  assert.doesNotThrow(() => guard.recordOutcome("write", {}, true, "c3", []));
  assert.doesNotThrow(() => guard.reset());
  const stages = metrics.filter((m) => m.type === "loop_guard_error").map((m) => `${m.guard}:${m.stage ?? "check"}`);
  assert.deepEqual(stages, ["exploding:check", "exploding:check", "exploding:check", "spike:recordOutcome", "spike:reset"]);
});

test("H-13 createGuard：loopGuard 本身抛异常也放行；非函数条目被跳过；step 透传给 step 级 guard", async () => {
  const metrics = [];
  const guard = createGuard({
    loopGuard: { check() { throw new Error("legacy boom"); } },
    guards: [null, undefined, 42, { name: "noCheck" }, createReasoningRepeatGuard({ minChars: 5, repeats: 2 })],
    onMetric: (m) => metrics.push(m),
  });
  assert.deepEqual(guard.guards.map((g) => g.name), ["loop", "reasoning_repeat"]);

  const step = { text: "", thinking: [{ type: "thinking", text: blob("r", 50) }], toolCalls: [] };
  assert.deepEqual(await runGuard(guard, { step, callId: "c1" }), { allow: true });
  // The same step object re-checked within one batch is observed once (no inflation) …
  assert.deepEqual(await runGuard(guard, { step, callId: "c1b" }), { allow: true });
  // … a second step with the same verbatim reasoning is the repeat the guard is for.
  const second = await runGuard(guard, { step: { ...step }, callId: "c2" });
  assert.equal(second.allow, false, "step 经 ctx.step 透传，第二次同段推理被 reasoning_repeat 拦截");
  assert.match(second.reason, /推理循环/);
  assert.equal(metrics.filter((m) => m.type === "loop_guard_error").length, 3);
  assert.equal(metrics.at(-1).guard, "reasoning_repeat");
});

test("H-13 createKernelGuards：recordOutcome / reset 仍到达注入的 loopGuard（兼容既有契约）", async () => {
  const calls = [];
  const fake = {
    check: () => ({ blocked: false }),
    recordOutcome: (...a) => calls.push(["recordOutcome", ...a]),
    reset: () => calls.push(["reset"]),
  };
  const { guard, clamp, reset } = createKernelGuards({ loopGuard: fake, thresholdChars: 600 });
  assert.deepEqual(await guard({ tool: toolDef("grep"), args: { q: "x" } }), { allow: true });
  await clamp({ tool: toolDef("grep"), args: { q: "x" }, callId: "c9", result: { toolCallId: "c9", toolName: "grep", content: [{ type: "text", text: "ok" }], isError: false, durationMs: 1 } });
  reset();
  assert.equal(calls.length, 2);
  assert.equal(calls[0][0], "recordOutcome");
  assert.deepEqual(calls[0].slice(1, 5), ["grep", { q: "x" }, true, "c9"]);
  assert.deepEqual(calls[1], ["reset"]);
});
