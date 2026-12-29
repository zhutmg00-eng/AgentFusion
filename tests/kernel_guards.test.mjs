import "./_helpers/env.mjs";
import { test } from "node:test";
import assert from "node:assert/strict";

import { createKernelGuards, canonicalizeToolSpecs } from "../src/kernel/guards/index.js";
import { ToolLoopGuard } from "../src/engine/tool_accuracy.js";
import { ToolExecutor } from "../src/kernel/tools/executor.js";
import { ToolRegistry } from "../src/kernel/tools/registry.js";

/* ------------------------------------------------------------------ helpers */

/** Minimal KernelToolDef (see src/kernel/contracts.js). */
function toolDef(name, extra = {}) {
  return {
    name,
    description: `工具 ${name}`,
    parameters: { type: "object", properties: {} },
    execute: () => "ok",
    ...extra,
  };
}

/** Minimal KernelToolResult. */
function makeResult({ toolName = "read", toolCallId = "c1", texts = ["ok"], isError = false, details } = {}) {
  const result = {
    toolCallId,
    toolName,
    content: texts.map((text) => ({ type: "text", text })),
    isError,
    durationMs: 1,
  };
  if (details !== undefined) result.details = details;
  return result;
}

/** Text long enough to trip both the kernel threshold and the engine's 512 floor. */
function longText(chars = 700) {
  const line = "0123456789abcdefghijklmnopqrstuvwxyz\n"; // 37 chars
  let out = "";
  while (out.length < chars) out += line;
  return out.slice(0, chars);
}

/* -------------------------------------------------------- guard: loop guard */

test("guard：连续相同调用第 3 次被 loopGuard 拦截并回报 loop_prevented 指标", async () => {
  const metrics = [];
  const { guard } = createKernelGuards({ thresholdChars: 600, onMetric: (m) => metrics.push(m) });
  const tool = toolDef("read");
  const args = { path: "a.txt" };

  assert.deepEqual(await guard({ tool, args, callId: "c1" }), { allow: true });
  assert.deepEqual(await guard({ tool, args, callId: "c2" }), { allow: true });

  const blocked = await guard({ tool, args, callId: "c3" });
  assert.equal(blocked.allow, false);
  assert.match(blocked.reason, /重复调用循环/);
  assert.match(blocked.reason, /read/);

  assert.equal(metrics.length, 1);
  assert.equal(metrics[0].type, "loop_prevented");
  assert.equal(metrics[0].tool, "read");
  assert.equal(metrics[0].toolCallId, "c3");
  assert.equal(metrics[0].count, 3);

  // 参数不同 → 不是同一个签名，照常放行。
  assert.deepEqual(await guard({ tool, args: { path: "b.txt" }, callId: "c4" }), { allow: true });
});

test("guard：reset() 后 loopGuard 重新计数", async () => {
  const { guard, reset } = createKernelGuards({ thresholdChars: 600 });
  const tool = toolDef("read");
  const args = { path: "a.txt" };

  await guard({ tool, args, callId: "c1" });
  await guard({ tool, args, callId: "c2" });
  assert.equal((await guard({ tool, args, callId: "c3" })).allow, false);

  reset();

  assert.deepEqual(await guard({ tool, args, callId: "c4" }), { allow: true });
  assert.deepEqual(await guard({ tool, args, callId: "c5" }), { allow: true });
  assert.equal((await guard({ tool, args, callId: "c6" })).allow, false);
});

test("guard：可注入自定义 loopGuard（只用其 check/recordOutcome/reset 契约）", async () => {
  const calls = [];
  const fakeLoopGuard = {
    check(name, args) {
      calls.push(["check", name, args]);
      return { blocked: calls.filter((c) => c[0] === "check").length >= 2, reason: "假护栏拦截", count: 2 };
    },
    recordOutcome(name, args, ok) {
      calls.push(["recordOutcome", name, args, ok]);
    },
    reset() {
      calls.push(["reset"]);
    },
  };
  const { guard, clamp, reset } = createKernelGuards({ thresholdChars: 600, loopGuard: fakeLoopGuard });

  assert.deepEqual(await guard({ tool: toolDef("grep"), args: { q: "x" } }), { allow: true });
  const denied = await guard({ tool: toolDef("grep"), args: { q: "x" }, callId: "c9" });
  assert.deepEqual(denied, { allow: false, reason: "假护栏拦截" });

  await clamp({ tool: toolDef("grep"), args: { q: "x" }, callId: "c9", result: makeResult({ toolName: "grep" }) });
  reset();

  assert.deepEqual(calls, [
    ["check", "grep", { q: "x" }],
    ["check", "grep", { q: "x" }],
    ["recordOutcome", "grep", { q: "x" }, true],
    ["reset"],
  ]);
});

/* --------------------------------------------------------- guard: the gate */

test("guard：gate 放行并收到正确的 event/ctx", async () => {
  const seen = [];
  const controller = new AbortController();
  const gate = async (event, ctx) => {
    seen.push({ event, ctx });
    return undefined;
  };
  const { guard } = createKernelGuards({ thresholdChars: 600, gate });

  const decision = await guard({
    tool: toolDef("bash"),
    args: { command: "ls" },
    callId: "call_1",
    signal: controller.signal,
  });

  assert.deepEqual(decision, { allow: true });
  assert.equal(seen.length, 1);
  assert.deepEqual(seen[0].event, { toolName: "bash", input: { command: "ls" }, toolCallId: "call_1" });
  assert.equal(seen[0].ctx.signal, controller.signal);
});

test("guard：gate 返回 block 时拒绝，并透传 reason", async () => {
  const { guard } = createKernelGuards({
    thresholdChars: 600,
    gate: async () => ({ block: true, reason: "需要人工审批，未获批准" }),
  });

  const decision = await guard({ tool: toolDef("bash"), args: {}, callId: "call_2" });
  assert.deepEqual(decision, { allow: false, reason: "需要人工审批，未获批准" });

  // block 但没给 reason → 使用默认中文原因。
  const { guard: guard2 } = createKernelGuards({ thresholdChars: 600, gate: async () => ({ block: true }) });
  assert.deepEqual(await guard2({ tool: toolDef("bash"), args: {} }), { allow: false, reason: "工具调用被拒绝" });
});

test("guard：gate 抛错时 fail-closed（不执行工具）", async () => {
  const { guard } = createKernelGuards({
    thresholdChars: 600,
    gate: async () => {
      throw new Error("审批层爆炸");
    },
  });

  const decision = await guard({ tool: toolDef("bash"), args: {}, callId: "call_3" });
  assert.equal(decision.allow, false);
  assert.equal(decision.reason, "工具调用被拒绝：审批层爆炸");
});

test("guard：gate 缺省时只做 loopGuard；被拦截的调用不会再走 gate", async () => {
  const { guard: noGate } = createKernelGuards({ thresholdChars: 600 });
  assert.deepEqual(await noGate({ tool: toolDef("ls"), args: {} }), { allow: true });

  let gateCalls = 0;
  const { guard } = createKernelGuards({
    thresholdChars: 600,
    gate: async () => {
      gateCalls += 1;
      return undefined;
    },
  });
  const tool = toolDef("ls");
  await guard({ tool, args: {} });
  await guard({ tool, args: {} });
  assert.equal(gateCalls, 2);
  const blocked = await guard({ tool, args: {} });
  assert.equal(blocked.allow, false);
  assert.equal(gateCalls, 2, "loopGuard 拦截后不应再调用 gate");
});

/* ----------------------------------------------------------- clamp: output */

test("clamp：短文本原样返回（内容与 details 都不变）", async () => {
  const { clamp } = createKernelGuards({ thresholdChars: 600 });
  const result = makeResult({ texts: ["短输出"], details: { foo: 1 } });

  const out = await clamp({ tool: toolDef("read"), args: {}, callId: "c1", result });

  assert.equal(out, result, "未发生截断时应原样返回同一个对象");
  assert.equal(out.content[0].text, "短输出");
  assert.deepEqual(out.details, { foo: 1 });
});

test("clamp：长文本被 spool 替换，details 标注 is_clamped/is_spooled", async () => {
  const metrics = [];
  const { clamp } = createKernelGuards({ thresholdChars: 600, onMetric: (m) => metrics.push(m) });
  const text = longText(9000); // 远大于 head(4096)+tail(1024)，存根必须显著变短
  const result = makeResult({ toolName: "bash", texts: [text], details: { exitCode: 0 } });

  const out = await clamp({ tool: toolDef("bash"), args: {}, callId: "c1", result });

  assert.notEqual(out, result);
  assert.notEqual(out.content[0].text, text);
  assert.match(out.content[0].text, /<persisted-output/);
  assert.ok(out.content[0].text.length < text.length, "spool 后应显著变短");
  assert.deepEqual(out.details, { exitCode: 0, is_clamped: true, is_spooled: true });

  // 原结果不被就地修改。
  assert.equal(result.content[0].text, text);
  assert.deepEqual(result.details, { exitCode: 0 });

  assert.deepEqual(metrics, [{ type: "tool_result", tool: "bash", ok: true }]);
});

test("clamp：useLegacy 分支使用 clampToolOutput 格式，is_spooled 为 false", async () => {
  const { clamp } = createKernelGuards({ thresholdChars: 600, useLegacy: true });
  const text = longText(700);
  const result = makeResult({ toolName: "bash", texts: [text] });

  const out = await clamp({ tool: toolDef("bash"), args: {}, callId: "c1", result });

  assert.notEqual(out.content[0].text, text);
  assert.match(out.content[0].text, /已截断/);
  assert.ok(!out.content[0].text.includes("<persisted-output"), "legacy 格式不应输出 persisted-output 存根");
  assert.deepEqual(out.details, { is_clamped: true, is_spooled: false });
});

test("clamp：多块只替换超阈值的那一块，其余块保持原样", async () => {
  const { clamp } = createKernelGuards({ thresholdChars: 600 });
  const text = longText(700);
  const result = makeResult({ texts: ["小文本", text] });

  const out = await clamp({ tool: toolDef("bash"), args: {}, callId: "c1", result });

  assert.equal(out.content.length, 2);
  assert.equal(out.content[0].text, "小文本");
  assert.match(out.content[1].text, /<persisted-output/);
  assert.equal(out.details.is_clamped, true);
});

test("clamp：task_file_read 且 details.paged === true 时跳过截断", async () => {
  const { clamp } = createKernelGuards({ thresholdChars: 600 });
  const text = longText(700);

  const paged = makeResult({ toolName: "task_file_read", texts: [text], details: { paged: true, page: 1 } });
  const pagedOut = await clamp({ tool: toolDef("task_file_read"), args: {}, callId: "c1", result: paged });
  assert.equal(pagedOut, paged);
  assert.equal(pagedOut.content[0].text, text);
  assert.deepEqual(pagedOut.details, { paged: true, page: 1 });

  // 非 paged 的 task_file_read 仍然会被截断。
  const unpaged = makeResult({ toolName: "task_file_read", texts: [text], details: { paged: false } });
  const unpagedOut = await clamp({ tool: toolDef("task_file_read"), args: {}, callId: "c2", result: unpaged });
  assert.match(unpagedOut.content[0].text, /<persisted-output/);
  assert.equal(unpagedOut.details.is_clamped, true);
  assert.equal(unpagedOut.details.is_spooled, true);
});

test("clamp：runner.fileSpace 为 null 时不抛错，也不做 room 归档", async () => {
  const { clamp } = createKernelGuards({
    thresholdChars: 600,
    runner: { fileSpace: null, sessionId: "s1", runnerKey: "rk" },
  });
  const text = longText(700);
  const result = makeResult({ toolName: "bash", texts: [text] });

  const out = await clamp({ tool: toolDef("bash"), args: {}, callId: "c1", result });

  assert.match(out.content[0].text, /<persisted-output/);
  assert.equal(out.details.is_clamped, true);
  assert.equal(out.details.is_spooled, true);
});

test("clamp：runner.fileSpace 可用时把原始输出登记到 room 文件", async () => {
  const saved = [];
  const fileSpace = {
    save(rec) {
      saved.push(rec);
      return { file_id: "file_123" };
    },
  };
  const { clamp } = createKernelGuards({
    thresholdChars: 600,
    runner: { fileSpace, sessionId: "sess_1", runnerKey: "rk" },
  });
  const text = longText(700);
  const result = makeResult({ toolName: "bash", texts: [text] });

  const out = await clamp({ tool: toolDef("bash"), args: {}, callId: "c1", result });

  assert.equal(saved.length, 1);
  assert.equal(saved[0].content, text);
  assert.equal(saved[0].actor, "system");
  assert.match(out.content[0].text, /file_id=file_123/);
});

test("clamp：内部异常时保留原始 result（不丢工具结果）", async () => {
  const metrics = [];
  const { clamp } = createKernelGuards({ thresholdChars: 600, onMetric: (m) => metrics.push(m) });
  const result = makeResult({ toolName: "bash", texts: [longText(700)] });
  Object.defineProperty(result, "content", {
    enumerable: true,
    get() {
      throw new Error("content 读取失败");
    },
  });

  const out = await clamp({ tool: toolDef("bash"), args: {}, callId: "c1", result });

  assert.equal(out, result, "clamp 内部异常必须原样返回");
  assert.deepEqual(metrics, [{ type: "tool_result", tool: "bash", ok: true }], "指标仍应被记录");
});

test("clamp：错误结果记录 ok:false，且不被截断", async () => {
  const metrics = [];
  const { clamp } = createKernelGuards({ thresholdChars: 600, onMetric: (m) => metrics.push(m) });
  const text = longText(700);
  const result = makeResult({ toolName: "bash", texts: [text], isError: true });

  const out = await clamp({ tool: toolDef("bash"), args: {}, callId: "c1", result });

  assert.equal(out, result);
  assert.equal(out.content[0].text, text);
  assert.deepEqual(metrics, [{ type: "tool_result", tool: "bash", ok: false }]);
});

test("clamp 记录的失败结果会喂给 loopGuard，从而拦截重复失败重试", async () => {
  const loopGuard = new ToolLoopGuard({ maxConsecutive: 12, maxRepeatedFailures: 2, windowSize: 12 });
  const { guard, clamp } = createKernelGuards({ thresholdChars: 600, loopGuard });
  const failing = toolDef("read");
  const other = toolDef("ls");
  const args = { path: "missing.txt" };

  for (let i = 0; i < 2; i += 1) {
    assert.deepEqual(await guard({ tool: failing, args, callId: `a${i}` }), { allow: true });
    await clamp({
      tool: failing,
      args,
      callId: `a${i}`,
      result: makeResult({ toolName: "read", isError: true, texts: ["boom"] }),
    });
    // 交错一个不同的工具，避免触发「连续相同调用」规则。
    assert.deepEqual(await guard({ tool: other, args: { dir: "." }, callId: `b${i}` }), { allow: true });
    await clamp({
      tool: other,
      args: { dir: "." },
      callId: `b${i}`,
      result: makeResult({ toolName: "ls", texts: ["ok"] }),
    });
  }

  const blocked = await guard({ tool: failing, args, callId: "a2" });
  assert.equal(blocked.allow, false);
  assert.match(blocked.reason, /失败重试循环/);
});

/* ------------------------------------------------- canonicalizeToolSpecs */

test("canonicalizeToolSpecs：按 name 的 code-unit 升序稳定排序且不改原数组", () => {
  const specs = [
    { name: "grep", description: "g", parameters: {} },
    { name: "Bash", description: "b", parameters: {} },
    { name: "read", description: "r1", parameters: {} },
    { name: "ls", description: "l", parameters: {} },
    { name: "read", description: "r2", parameters: {} },
    { name: "alpha", description: "a", parameters: {} },
  ];
  const before = specs.map((s) => s.name);

  const sorted = canonicalizeToolSpecs(specs);

  assert.notEqual(sorted, specs, "必须返回新数组");
  assert.deepEqual(specs.map((s) => s.name), before, "原数组顺序不受影响");
  assert.deepEqual(
    sorted.map((s) => s.name),
    ["Bash", "alpha", "grep", "ls", "read", "read"],
    "大写字母的 code-unit 小于小写字母",
  );
  // 同名条目保持原有相对顺序，元素引用不变。
  const reads = sorted.filter((s) => s.name === "read");
  assert.deepEqual(reads.map((s) => s.description), ["r1", "r2"]);
  assert.equal(sorted[0], specs[1]);
  assert.equal(reads[0], specs[2]);
  assert.equal(reads[1], specs[4]);
});

test("canonicalizeToolSpecs：幂等、空输入与非数组输入", () => {
  const specs = [{ name: "b" }, { name: "a" }];
  const once = canonicalizeToolSpecs(specs);
  const twice = canonicalizeToolSpecs(once);
  assert.deepEqual(twice.map((s) => s.name), ["a", "b"]);
  assert.deepEqual(canonicalizeToolSpecs([]), []);
  assert.deepEqual(canonicalizeToolSpecs(null), []);
  assert.deepEqual(canonicalizeToolSpecs(undefined), []);
});

/* ------------------------------------------- 与 ToolExecutor 的集成（可用性） */

test("ToolExecutor：guard/clamp 接线后拦截循环调用并截断大输出", async () => {
  const registry = new ToolRegistry();
  let executed = 0;
  registry.register(
    toolDef("read", {
      readOnly: true,
      execute: () => {
        executed += 1;
        return { content: [longText(900)], details: { lines: 10 } };
      },
    }),
  );

  const metrics = [];
  const { guard, clamp, reset } = createKernelGuards({
    thresholdChars: 600,
    gate: async () => undefined,
    onMetric: (m) => metrics.push(m),
  });
  const executor = new ToolExecutor({ registry, guard, clamp });

  const first = await executor.execute({ name: "read", args: { path: "a.txt" }, callId: "c1" });
  assert.equal(first.isError, false);
  assert.match(first.content[0].text, /<persisted-output/);
  assert.equal(first.details.is_clamped, true);
  assert.equal(first.details.lines, 10);
  assert.equal(executed, 1);
  // 未截断的原始输出不会被改写（原工具返回值保持不变）。
  await clamp({ tool: toolDef("read"), args: {}, callId: "c2", result: first });

  await executor.execute({ name: "read", args: { path: "a.txt" }, callId: "c2" });
  const third = await executor.execute({ name: "read", args: { path: "a.txt" }, callId: "c3" });

  assert.equal(third.isError, true);
  assert.equal(third.blocked, true);
  assert.match(third.content[0].text, /工具调用被拒绝：.*重复调用循环/);
  assert.equal(executed, 2, "被拦截的调用不应执行工具");
  assert.equal(metrics.filter((m) => m.type === "loop_prevented").length, 1);

  reset();
  const afterReset = await executor.execute({ name: "read", args: { path: "a.txt" }, callId: "c4" });
  assert.equal(afterReset.isError, false);
  assert.equal(executed, 3);
});
