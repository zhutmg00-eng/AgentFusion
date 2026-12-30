import "./_helpers/env.mjs";
import { test } from "node:test";
import assert from "node:assert/strict";

import { ToolRegistry } from "../src/kernel/tools/registry.js";
import { ToolExecutor } from "../src/kernel/tools/executor.js";
import * as toolsIndex from "../src/kernel/tools/index.js";

/* ------------------------------------------------------------------ helpers */

/** Build a KernelToolDef (see contracts.js). */
function tool(name, execute, extra = {}) {
  return {
    name,
    description: `工具 ${name}`,
    parameters: { type: "object", properties: {} },
    execute,
    ...extra,
  };
}

/** Concatenated text of a KernelToolResult. */
function textOf(result) {
  return result.content.map((block) => block?.text ?? "").join("");
}

/** One macrotask turn — lets a (wrongly) parallel implementation start work. */
function tick(ms = 5) {
  return new Promise((resolve) => setTimeout(resolve, ms));
}

/**
 * Poll until `predicate()` is true or the safety timeout expires. The timeout
 * only keeps a broken implementation from hanging the suite; every assertion
 * is on counters, never on elapsed time.
 */
async function waitUntil(predicate, { timeoutMs = 2000 } = {}) {
  const deadline = Date.now() + timeoutMs;
  while (!predicate()) {
    if (Date.now() > deadline) return false;
    await tick(1);
  }
  return true;
}

/* ------------------------------------------------- registry: registration */

test("ToolRegistry：注册、默认 parameters、source 优先级", () => {
  const registry = new ToolRegistry();
  const echo = tool("echo", () => "ok");

  const stored = registry.register(echo);
  assert.equal(stored.name, "echo");
  assert.deepEqual(stored.parameters, { type: "object", properties: {} }, "缺省 parameters 应为空 object schema");
  assert.equal(registry.has("echo"), true);
  assert.equal(registry.get("echo"), stored);
  assert.equal(registry.get("nope"), undefined);

  // source: option is used when def has none, def wins when it has one.
  const fromOption = registry.register(tool("m1", () => "ok"), { source: "mcp" });
  assert.equal(fromOption.source, "mcp");
  const fromDef = registry.register(tool("m2", () => "ok", { source: "builtin" }), { source: "mcp" });
  assert.equal(fromDef.source, "builtin");
  const none = registry.register(tool("m3", () => "ok"));
  assert.equal("source" in none, false);

  // names that match /^[A-Za-z0-9_.:-]{1,80}$/ are accepted
  registry.register(tool("a.b:c-d_e", () => "ok"));
  registry.register(tool("F".repeat(80), () => "ok"));
  assert.equal(registry.names().length, 6);
});

test("ToolRegistry：非法定义一律 throw", () => {
  const registry = new ToolRegistry();
  assert.throws(() => registry.register(null), /工具定义必须是对象/);
  assert.throws(() => registry.register("echo"), /工具定义必须是对象/);
  for (const bad of ["bad name", "", "a".repeat(81), "工具", "a/b", 123]) {
    assert.throws(() => registry.register(tool(bad, () => "ok")), /工具名不合法/, `应拒绝名字 ${JSON.stringify(bad)}`);
  }
  assert.throws(() => registry.register({ name: "x", parameters: {}, execute: () => "ok" }), /缺少 description/);
  assert.throws(
    () => registry.register({ name: "x", description: "d", parameters: [], execute: () => "ok" }),
    /parameters 必须是对象/,
  );
  assert.throws(
    () => registry.register({ name: "x", description: "d", parameters: "{}", execute: () => "ok" }),
    /parameters 必须是对象/,
  );
  assert.throws(() => registry.register({ name: "x", description: "d", parameters: {} }), /缺少 execute 函数/);
  assert.throws(() => registry.register({ name: "x", description: "d", execute: "no" }), /缺少 execute 函数/);
  assert.equal(registry.names().length, 0, "失败的注册不应留下痕迹");
});

test("ToolRegistry：重名覆盖、registerMany、unregister、clear、注册顺序", () => {
  const registry = new ToolRegistry();
  registry.register(tool("a", () => "v1"));
  registry.register(tool("b", () => "b"));
  const replaced = registry.register(tool("a", () => "v2"));
  assert.equal(replaced.name, "a");
  assert.equal(registry.names().length, 2, "重名应覆盖而不是新增");
  assert.deepEqual(registry.names(), ["a", "b"], "Map 覆盖保留原始插入位置");

  registry.registerMany([tool("c", () => "c"), tool("d", () => "d")], { source: "plugin" });
  assert.deepEqual(registry.names(), ["a", "b", "c", "d"]);
  assert.equal(registry.get("c").source, "plugin");
  assert.throws(() => registry.registerMany("nope"), /需要工具定义数组/);

  assert.equal(registry.unregister("c"), true);
  assert.equal(registry.unregister("c"), false, "重复注销返回 false");
  assert.equal(registry.has("c"), false);

  registry.clear();
  assert.deepEqual(registry.names(), []);
  assert.equal(registry.has("a"), false);
});

test("ToolRegistry：list / specs 的 allow、deny 过滤与 spec 形状", () => {
  const registry = new ToolRegistry();
  registry.register(tool("read_file", () => "ok"), { source: "builtin" });
  registry.register(tool("write_file", () => "ok", { readOnly: false }));
  registry.register(tool("grep", () => "ok", { readOnly: true, concurrency: "safe" }));

  assert.deepEqual(registry.list().map((d) => d.name), ["read_file", "write_file", "grep"]);
  assert.deepEqual(registry.list({ allow: ["grep", "read_file"] }).map((d) => d.name), ["read_file", "grep"]);
  assert.deepEqual(registry.list({ allow: new Set(["grep"]) }).map((d) => d.name), ["grep"]);
  assert.deepEqual(registry.list({ deny: ["write_file"] }).map((d) => d.name), ["read_file", "grep"]);
  assert.deepEqual(registry.list({ allow: ["grep", "write_file"], deny: ["write_file"] }).map((d) => d.name), ["grep"]);

  const specs = registry.specs({ deny: ["grep"] });
  assert.deepEqual(specs.map((s) => s.name), ["read_file", "write_file"]);
  for (const spec of specs) {
    assert.deepEqual(Object.keys(spec).sort(), ["description", "name", "parameters"], "spec 只含 name/description/parameters");
  }
  assert.deepEqual(specs[0].parameters, { type: "object", properties: {} });

  // The spec carries a shallow copy: mutating it must not corrupt the registry.
  specs[0].parameters.extra = true;
  assert.equal(registry.get("read_file").parameters.extra, undefined);
});

test("index.js 只重新导出 ToolRegistry 与 ToolExecutor", () => {
  assert.equal(toolsIndex.ToolRegistry, ToolRegistry);
  assert.equal(toolsIndex.ToolExecutor, ToolExecutor);
  assert.deepEqual(Object.keys(toolsIndex).sort(), ["ToolExecutor", "ToolRegistry"]);
});

/* ------------------------------------------------------- executor: pipeline */

test("execute：未知工具不调用 guard / execute，durationMs 为 0", async () => {
  const registry = new ToolRegistry();
  let guardCalls = 0;
  const executor = new ToolExecutor({
    registry,
    guard: async () => {
      guardCalls += 1;
      return { allow: true };
    },
    now: () => {
      throw new Error("未知工具不应读取时钟");
    },
  });
  const result = await executor.execute({ name: "ghost", args: { a: 1 }, callId: "c1" });
  assert.equal(result.isError, true);
  assert.equal(result.blocked, undefined, "未知工具不是 policy 拦截");
  assert.equal(result.toolCallId, "c1");
  assert.equal(result.toolName, "ghost");
  assert.equal(result.durationMs, 0);
  assert.deepEqual(result.content, [{ type: "text", text: "未知工具：ghost" }]);
  assert.equal(guardCalls, 0);
});

test("execute：参数不是普通对象时给出 参数必须是对象", async () => {
  const registry = new ToolRegistry();
  let executed = 0;
  let guardCalls = 0;
  registry.register(
    tool("echo", () => {
      executed += 1;
      return "ok";
    }),
  );
  const executor = new ToolExecutor({
    registry,
    guard: async () => {
      guardCalls += 1;
      return { allow: true };
    },
  });

  for (const bad of ["text", [], null, 42, true]) {
    const result = await executor.execute({ name: "echo", args: bad, callId: "c1" });
    assert.equal(result.isError, true, `应拒绝 args=${JSON.stringify(bad)}`);
    assert.equal(textOf(result), "参数必须是对象");
    assert.equal(result.toolCallId, "c1");
    assert.equal(result.toolName, "echo");
    assert.equal(typeof result.durationMs, "number");
  }
  assert.equal(executed, 0, "参数非法时不应执行工具");
  assert.equal(guardCalls, 0, "参数校验发生在 guard 之前");
});

test("execute：string / 对象 / 块数组返回值归一", async () => {
  const registry = new ToolRegistry();
  registry.register(tool("plain", () => "hello"));
  registry.register(tool("objString", () => ({ content: "文本", details: { a: 1 } })));
  registry.register(tool("objBlock", () => ({ content: { type: "text", text: "单块" } })));
  const image = { type: "image", data: "aGk=", mimeType: "image/png" };
  registry.register(tool("bareImage", () => image));
  registry.register(
    tool("objBlocks", () => ({
      content: [
        { type: "text", text: "x" },
        { type: "image", data: "aGk=", mimeType: "image/png" },
      ],
      isError: true,
      details: { n: 2 },
    })),
  );
  registry.register(tool("objEmpty", () => ({ content: [] })));
  registry.register(tool("nothing", () => undefined));
  registry.register(tool("payload", () => ({ files: [1, 2] })));
  const executor = new ToolExecutor({ registry });

  const plain = await executor.execute({ name: "plain", callId: "c1" });
  assert.deepEqual((await executor.execute({ name: "bareImage" })).content, [image]);
  assert.deepEqual(plain.content, [{ type: "text", text: "hello" }]);
  assert.equal(plain.isError, false);
  assert.equal("details" in plain, false);
  assert.equal("blocked" in plain, false);
  assert.equal(typeof plain.durationMs, "number");
  assert.equal(plain.toolCallId, "c1");
  assert.equal(plain.toolName, "plain");

  const objString = await executor.execute({ name: "objString", callId: "c2" });
  assert.deepEqual(objString.content, [{ type: "text", text: "文本" }]);
  assert.equal(objString.isError, false);
  assert.deepEqual(objString.details, { a: 1 });

  const objBlock = await executor.execute({ name: "objBlock", callId: "c3" });
  assert.deepEqual(objBlock.content, [{ type: "text", text: "单块" }]);
  assert.equal(objBlock.isError, false);

  const objBlocks = await executor.execute({ name: "objBlocks", callId: "c4" });
  assert.equal(objBlocks.content.length, 2);
  assert.deepEqual(objBlocks.content[1], { type: "image", data: "aGk=", mimeType: "image/png" });
  assert.equal(objBlocks.isError, true);
  assert.deepEqual(objBlocks.details, { n: 2 });

  const objEmpty = await executor.execute({ name: "objEmpty", callId: "c5" });
  assert.deepEqual(objEmpty.content, []);
  assert.equal(objEmpty.isError, false);

  const nothing = await executor.execute({ name: "nothing", callId: "c6" });
  assert.deepEqual(nothing.content, []);
  assert.equal(nothing.isError, false);

  // A plain payload object is kept visible as text instead of silently dropped.
  const payload = await executor.execute({ name: "payload", callId: "c7" });
  assert.deepEqual(payload.content, [{ type: "text", text: '{"files":[1,2]}' }]);
  assert.equal(payload.isError, false);
});

test("execute：工具抛异常归一为 isError 且带中文前缀", async () => {
  const registry = new ToolRegistry();
  registry.register(
    tool("boom", () => {
      throw new Error("炸了");
    }),
  );
  registry.register(
    tool("asyncBoom", async () => {
      throw "字符串错误";
    }),
  );
  const executor = new ToolExecutor({ registry });

  const boom = await executor.execute({ name: "boom", callId: "c1" });
  assert.equal(boom.isError, true);
  assert.equal(boom.toolCallId, "c1");
  assert.equal(boom.toolName, "boom");
  assert.equal(textOf(boom), "工具执行失败：炸了");
  assert.equal(typeof boom.durationMs, "number");

  const asyncBoom = await executor.execute({ name: "asyncBoom", callId: "c2" });
  assert.equal(asyncBoom.isError, true);
  assert.equal(textOf(asyncBoom), "工具执行失败：字符串错误");
});

test("execute：上下文补全 toolCallId / signal，并把参数传给工具", async () => {
  const registry = new ToolRegistry();
  /** @type {any[]} */
  const seen = [];
  registry.register(
    tool("probe", (args, ctx) => {
      seen.push({ args, ctx });
      return "ok";
    }),
  );
  const executor = new ToolExecutor({ registry });
  const controller = new AbortController();

  const result = await executor.execute({
    name: "probe",
    args: { q: "hi" },
    callId: "call_1",
    signal: controller.signal,
    context: { sessionId: "s1", turnId: "t1", cwd: "/work", meta: { a: 1 } },
  });

  assert.equal(result.isError, false);
  assert.equal(seen.length, 1);
  assert.deepEqual(seen[0].args, { q: "hi" });
  assert.equal(seen[0].ctx.sessionId, "s1");
  assert.equal(seen[0].ctx.turnId, "t1");
  assert.equal(seen[0].ctx.cwd, "/work");
  assert.deepEqual(seen[0].ctx.meta, { a: 1 });
  assert.equal(seen[0].ctx.toolCallId, "call_1");
  assert.equal(seen[0].ctx.signal, controller.signal, "传入的 signal 应原样进入 ctx");

  // Without an explicit signal/context a fallback context is still complete.
  await executor.execute({ name: "probe", callId: "call_2" });
  assert.equal(seen[1].ctx.sessionId, "");
  assert.equal(seen[1].ctx.cwd, "");
  assert.deepEqual(seen[1].ctx.meta, {});
  assert.equal(seen[1].ctx.signal instanceof AbortSignal, true);
});

test("execute：只读上下文拦阻变更类工具，只读工具放行", async () => {
  const registry = new ToolRegistry();
  let writes = 0;
  let guardCalls = 0;
  registry.register(
    tool("write_file", () => {
      writes += 1;
      return "wrote";
    }),
  );
  registry.register(tool("read_file", () => "内容", { readOnly: true }));
  const executor = new ToolExecutor({
    registry,
    guard: async () => {
      guardCalls += 1;
      return { allow: true };
    },
  });

  const blocked = await executor.execute({ name: "write_file", callId: "c1", context: { readOnly: true, sessionId: "s1" } });
  assert.equal(blocked.isError, true);
  assert.equal(blocked.blocked, true);
  assert.equal(blocked.toolCallId, "c1");
  assert.equal(blocked.toolName, "write_file");
  assert.equal(blocked.content[0].text, "当前会话为只读约束，禁止执行变更类工具 write_file。");
  assert.equal(writes, 0, "被拦阻的工具绝不能执行");
  assert.equal(guardCalls, 0, "只读拦阻发生在 guard 之前");

  const allowed = await executor.execute({ name: "read_file", callId: "c2", context: { readOnly: true } });
  assert.equal(allowed.isError, false);
  assert.equal(textOf(allowed), "内容");
  assert.equal(guardCalls, 1);
});

test("execute：guard 拒绝（带/不带 reason）与抛错的 fail-closed", async () => {
  const registry = new ToolRegistry();
  let executed = 0;
  registry.register(
    tool("rm", () => {
      executed += 1;
      return "removed";
    }),
  );

  const withReason = new ToolExecutor({ registry, guard: async () => ({ allow: false, reason: "需要用户确认" }) });
  const denied = await withReason.execute({ name: "rm", callId: "c1" });
  assert.equal(denied.isError, true);
  assert.equal(denied.blocked, true);
  assert.equal(denied.toolCallId, "c1");
  assert.equal(denied.toolName, "rm");
  assert.equal(textOf(denied), "工具调用被拒绝：需要用户确认");

  const noReason = new ToolExecutor({ registry, guard: async () => ({ allow: false }) });
  const deniedDefault = await noReason.execute({ name: "rm", callId: "c2" });
  assert.equal(deniedDefault.blocked, true);
  assert.equal(textOf(deniedDefault), "工具调用被拒绝：未获授权");

  const undefinedDecision = new ToolExecutor({ registry, guard: async () => undefined });
  const deniedUndefined = await undefinedDecision.execute({ name: "rm", callId: "c3" });
  assert.equal(deniedUndefined.blocked, true, "guard 未返回 allow: true 时一律拒绝");
  assert.equal(textOf(deniedUndefined), "工具调用被拒绝：未获授权");

  const truthyButNotTrue = new ToolExecutor({ registry, guard: async () => ({ allow: 1 }) });
  const deniedTruthy = await truthyButNotTrue.execute({ name: "rm", callId: "c4" });
  assert.equal(deniedTruthy.blocked, true, "只有 allow === true 才算通过");

  const throwing = new ToolExecutor({
    registry,
    guard: async () => {
      throw new Error("策略服务不可用");
    },
  });
  const deniedThrow = await throwing.execute({ name: "rm", callId: "c5" });
  assert.equal(deniedThrow.isError, true);
  assert.equal(deniedThrow.blocked, true);
  assert.equal(textOf(deniedThrow), "工具调用被拒绝：策略服务不可用");

  assert.equal(executed, 0, "任何被拒场景下工具都不应执行");
});

test("execute：guard 收到完整上下文且可以改写参数", async () => {
  const registry = new ToolRegistry();
  /** @type {any[]} */
  const seenArgs = [];
  registry.register(
    tool("write", (args) => {
      seenArgs.push(args);
      return "ok";
    }),
  );
  /** @type {any[]} */
  const guardCalls = [];
  const executor = new ToolExecutor({
    registry,
    guard: async (info) => {
      guardCalls.push(info);
      return { allow: true, args: { ...info.args, patched: true } };
    },
  });
  const controller = new AbortController();

  const result = await executor.execute({
    name: "write",
    args: { path: "a.txt" },
    callId: "c1",
    signal: controller.signal,
    context: { sessionId: "s1" },
  });

  assert.equal(result.isError, false);
  assert.equal(guardCalls.length, 1);
  const info = guardCalls[0];
  assert.equal(info.tool.name, "write");
  assert.deepEqual(info.args, { path: "a.txt" });
  assert.equal(info.callId, "c1");
  assert.equal(info.signal, controller.signal);
  assert.equal(info.context.sessionId, "s1");
  assert.equal(info.context.toolCallId, "c1");
  assert.deepEqual(seenArgs, [{ path: "a.txt", patched: true }], "工具应收到 guard 改写后的参数");
});

test("execute：clamp 在归一化之后运行并接管最终结果", async () => {
  const registry = new ToolRegistry();
  registry.register(tool("long", () => "x".repeat(100)));
  /** @type {any[]} */
  const clampCalls = [];
  const executor = new ToolExecutor({
    registry,
    clamp: async (info) => {
      clampCalls.push(info);
      return { ...info.result, content: [{ type: "text", text: "已裁剪" }], details: { clamped: true } };
    },
  });

  const result = await executor.execute({ name: "long", args: { n: 1 }, callId: "c1" });
  assert.equal(clampCalls.length, 1);
  assert.equal(clampCalls[0].tool.name, "long");
  assert.deepEqual(clampCalls[0].args, { n: 1 });
  assert.equal(clampCalls[0].callId, "c1");
  assert.equal(textOf(clampCalls[0].result), "x".repeat(100), "clamp 看到的是已归一化的结果");

  assert.equal(textOf(result), "已裁剪");
  assert.deepEqual(result.details, { clamped: true });
  assert.equal(result.toolCallId, "c1", "clamp 之后仍要补齐内核字段");
  assert.equal(result.toolName, "long");
  assert.equal(result.isError, false);
  assert.equal(typeof result.durationMs, "number");
});

test("execute：clamp 也处理 isError 结果，未给 content 时保留原 content", async () => {
  const registry = new ToolRegistry();
  registry.register(
    tool("boom", () => {
      throw new Error("炸了");
    }),
  );
  const executor = new ToolExecutor({
    registry,
    clamp: async ({ result }) => ({ ...result, details: { seenError: result.isError } }),
  });

  const result = await executor.execute({ name: "boom", callId: "c1" });
  assert.equal(result.isError, true);
  assert.equal(textOf(result), "工具执行失败：炸了");
  assert.deepEqual(result.details, { seenError: true });
  assert.equal(result.toolCallId, "c1");
  assert.equal(result.toolName, "boom");
});

test("execute：durationMs 用注入的 now 计算", async () => {
  let clock = 1_000;
  const registry = new ToolRegistry();
  registry.register(
    tool("slow", () => {
      clock += 42;
      return "ok";
    }),
  );
  const executor = new ToolExecutor({ registry, now: () => clock });

  const result = await executor.execute({ name: "slow", callId: "c1" });
  assert.equal(result.durationMs, 42);

  const unknown = await executor.execute({ name: "ghost", callId: "c2" });
  assert.equal(unknown.durationMs, 0, "未知工具固定返回 0");
});

test("ToolExecutor：构造参数校验", () => {
  assert.throws(() => new ToolExecutor(), /需要 ToolRegistry 实例/);
  assert.throws(() => new ToolExecutor({ registry: {} }), /需要 ToolRegistry 实例/);
  const registry = new ToolRegistry();
  assert.throws(() => new ToolExecutor({ registry, guard: "nope" }), /guard 必须是函数/);
  assert.throws(() => new ToolExecutor({ registry, clamp: 1 }), /clamp 必须是函数/);
  assert.throws(() => new ToolExecutor({ registry, now: 1 }), /now 必须是函数/);
  assert.doesNotThrow(() => new ToolExecutor({ registry, guard: null, clamp: undefined, defaults: { timeoutMs: 5000 } }));
});

/* ---------------------------------------------------- executor: batch */

test("executeBatch：safe 工具并发执行，结果顺序与输入一致", async () => {
  const registry = new ToolRegistry();
  let started = 0;
  let inFlight = 0;
  let maxInFlight = 0;
  /** @type {Array<() => void>} */
  const releases = [];
  for (const name of ["a", "b"]) {
    registry.register(
      tool(
        name,
        async (args) => {
          const me = started;
          started += 1;
          inFlight += 1;
          maxInFlight = Math.max(maxInFlight, inFlight);
          await new Promise((resolve) => {
            releases[me] = resolve;
          });
          inFlight -= 1;
          return `${name}:${args.v}`;
        },
        { concurrency: "safe" },
      ),
    );
  }
  const executor = new ToolExecutor({ registry });

  const promise = executor.executeBatch([
    { id: "c1", name: "a", args: { v: 1 } },
    { id: "c2", name: "b", args: { v: 2 } },
  ]);

  assert.equal(await waitUntil(() => started === 2), true, "两个 safe 工具必须同时启动");
  assert.equal(maxInFlight, 2, "safe 工具应当并发运行");
  assert.equal(releases.length, 2);

  releases.forEach((release) => release());
  const results = await promise;

  assert.deepEqual(results.map((r) => r.toolCallId), ["c1", "c2"]);
  assert.deepEqual(results.map((r) => r.toolName), ["a", "b"]);
  assert.deepEqual(results.map(textOf), ["a:1", "b:2"]);
  assert.deepEqual(results.map((r) => r.isError), [false, false]);
});

test("executeBatch：exclusive 工具单独串行执行", async () => {
  const registry = new ToolRegistry();
  let started = 0;
  let inFlight = 0;
  let maxInFlight = 0;
  /** @type {string[]} */
  const order = [];
  /** @type {Array<() => void>} */
  const releases = [];
  for (const name of ["x", "y"]) {
    registry.register(
      tool(
        name,
        async () => {
          const me = started;
          started += 1;
          order.push(`start:${name}`);
          inFlight += 1;
          maxInFlight = Math.max(maxInFlight, inFlight);
          await new Promise((resolve) => {
            releases[me] = resolve;
          });
          inFlight -= 1;
          order.push(`end:${name}`);
          return name;
        },
        { concurrency: "exclusive" },
      ),
    );
  }
  const executor = new ToolExecutor({ registry });

  const promise = executor.executeBatch([
    { id: "1", name: "x" },
    { id: "2", name: "y" },
  ]);

  assert.equal(await waitUntil(() => started === 1), true, "第一个 exclusive 工具应立即启动");
  await tick();
  assert.equal(started, 1, "第二个 exclusive 工具必须等第一个结束");

  releases[0]();
  assert.equal(await waitUntil(() => started === 2), true, "第一个结束后第二个才启动");
  releases[1]();
  const results = await promise;

  assert.equal(maxInFlight, 1, "exclusive 调用不能重叠");
  assert.deepEqual(order, ["start:x", "end:x", "start:y", "end:y"]);
  assert.deepEqual(results.map((r) => r.toolCallId), ["1", "2"]);
  assert.deepEqual(results.map(textOf), ["x", "y"]);
});

test("executeBatch：混合批次保持顺序，缺省 concurrency 按 exclusive 处理", async () => {
  const registry = new ToolRegistry();
  /** @type {string[]} */
  const started = [];
  /** @type {Record<string, () => void>} */
  const gates = {};
  const makeTool = (name, concurrency) =>
    tool(
      name,
      async () => {
        started.push(name);
        await new Promise((resolve) => {
          gates[name] = resolve;
        });
        return name;
      },
      concurrency ? { concurrency } : {},
    );
  registry.register(makeTool("s1", "safe"));
  registry.register(makeTool("s2", "safe"));
  registry.register(makeTool("p1"));
  registry.register(makeTool("s3", "safe"));
  const executor = new ToolExecutor({ registry });

  const promise = executor.executeBatch([
    { id: "1", name: "s1" },
    { id: "2", name: "s2" },
    { id: "3", name: "p1" },
    { id: "4", name: "s3" },
  ]);

  assert.equal(await waitUntil(() => started.length === 2), true, "连续两个 safe 调用应并发启动");
  assert.deepEqual(started, ["s1", "s2"]);

  gates.s1();
  gates.s2();
  assert.equal(await waitUntil(() => started.length === 3), true);
  assert.deepEqual(started, ["s1", "s2", "p1"], "缺省 concurrency 的工具应单独运行");

  await tick();
  assert.equal(started.length, 3, "exclusive 调用执行期间后续 safe 调用不得启动");

  gates.p1();
  assert.equal(await waitUntil(() => started.length === 4), true);
  gates.s3();
  const results = await promise;

  assert.deepEqual(results.map((r) => r.toolCallId), ["1", "2", "3", "4"]);
  assert.deepEqual(results.map(textOf), ["s1", "s2", "p1", "s3"]);
  assert.deepEqual(results.map((r) => r.isError), [false, false, false, false]);
});

test("executeBatch：allow / deny 过滤（deny 优先），被拒调用不执行", async () => {
  const registry = new ToolRegistry();
  /** @type {Record<string, number>} */
  const counts = { a: 0, b: 0, c: 0 };
  for (const name of Object.keys(counts)) {
    registry.register(
      tool(name, () => {
        counts[name] += 1;
        return name;
      }),
    );
  }
  const executor = new ToolExecutor({ registry });

  const results = await executor.executeBatch(
    [
      { id: "1", name: "a" },
      { id: "2", name: "b" },
      { id: "3", name: "c" },
    ],
    { allow: ["a", "b"], deny: ["b"] },
  );

  assert.deepEqual(counts, { a: 1, b: 0, c: 0 });
  assert.deepEqual(results.map((r) => r.toolCallId), ["1", "2", "3"]);
  assert.equal(results[0].isError, false);
  assert.equal(textOf(results[0]), "a");
  for (const [index, name] of [
    [1, "b"],
    [2, "c"],
  ]) {
    assert.equal(results[index].isError, true);
    assert.equal(results[index].blocked, true);
    assert.equal(results[index].toolName, name);
    assert.equal(textOf(results[index]), `工具不可用：${name}`);
    assert.equal(results[index].durationMs, 0);
  }
});

test("executeBatch：单个失败 / 未知工具不影响其它调用", async () => {
  const registry = new ToolRegistry();
  registry.register(tool("fine", () => "fine"));
  registry.register(
    tool("boom", () => {
      throw new Error("炸了");
    }),
  );
  const executor = new ToolExecutor({ registry });

  const results = await executor.executeBatch(
    [
      { id: "1", name: "fine" },
      { id: "2", name: "boom" },
      { id: "3", name: "ghost" },
      { id: "4", name: "fine" },
    ],
    { context: { sessionId: "s1" } },
  );

  assert.deepEqual(results.map((r) => r.toolCallId), ["1", "2", "3", "4"]);
  assert.deepEqual(results.map((r) => r.isError), [false, true, true, false]);
  assert.deepEqual(results.map(textOf), ["fine", "工具执行失败：炸了", "未知工具：ghost", "fine"]);
  assert.deepEqual(results.map((r) => r.toolName), ["fine", "boom", "ghost", "fine"]);
});

test("executeBatch：批次 context 传入每个工具", async () => {
  const registry = new ToolRegistry();
  /** @type {any[]} */
  const contexts = [];
  registry.register(
    tool(
      "probe",
      (args, ctx) => {
        contexts.push(ctx);
        return ctx.sessionId;
      },
      { concurrency: "safe" },
    ),
  );
  const executor = new ToolExecutor({ registry });
  const results = await executor.executeBatch(
    [
      { id: "c1", name: "probe", args: { i: 1 } },
      { id: "c2", name: "probe", args: { i: 2 } },
    ],
    { context: { sessionId: "s1", turnId: "t1", cwd: "/w" } },
  );
  assert.deepEqual(results.map(textOf), ["s1", "s1"]);
  assert.equal(contexts.length, 2);
  assert.deepEqual(contexts.map((c) => c.sessionId), ["s1", "s1"]);
  assert.deepEqual(contexts.map((c) => c.turnId), ["t1", "t1"]);
  assert.deepEqual(contexts.map((c) => c.cwd), ["/w", "/w"]);
  assert.deepEqual(contexts.map((c) => c.toolCallId).sort(), ["c1", "c2"]);
});

test("executeBatch：signal 已中止时所有未开始的调用返回 已中止", async () => {
  const registry = new ToolRegistry();
  let called = 0;
  registry.register(
    tool(
      "a",
      () => {
        called += 1;
        return "a";
      },
      { concurrency: "safe" },
    ),
  );
  registry.register(
    tool("b", () => {
      called += 1;
      return "b";
    }),
  );
  const executor = new ToolExecutor({ registry });
  const controller = new AbortController();
  controller.abort();

  const results = await executor.executeBatch(
    [
      { id: "c1", name: "a" },
      { id: "c2", name: "b" },
    ],
    { signal: controller.signal, context: { sessionId: "s1" } },
  );

  assert.equal(called, 0, "已中止时工具不得执行");
  assert.equal(results.length, 2);
  for (const result of results) {
    assert.equal(result.isError, true);
    assert.equal(textOf(result), "已中止");
    assert.equal(typeof result.durationMs, "number");
  }
  assert.deepEqual(results.map((r) => r.toolCallId), ["c1", "c2"]);
  assert.deepEqual(results.map((r) => r.toolName), ["a", "b"]);
});

test("executeBatch：执行中中止后，未开始的调用返回 已中止、已完成的保留结果", async () => {
  const registry = new ToolRegistry();
  const controller = new AbortController();
  let secondCalled = 0;
  registry.register(
    tool("first", () => {
      controller.abort();
      return "first done";
    }),
  );
  registry.register(
    tool("second", () => {
      secondCalled += 1;
      return "second done";
    }),
  );
  const executor = new ToolExecutor({ registry });

  const results = await executor.executeBatch(
    [
      { id: "1", name: "first" },
      { id: "2", name: "second" },
    ],
    { signal: controller.signal },
  );

  assert.equal(secondCalled, 0, "第一个调用中止后，后续调用不应启动");
  assert.equal(results[0].isError, false);
  assert.equal(textOf(results[0]), "first done");
  assert.equal(results[1].isError, true);
  assert.equal(textOf(results[1]), "已中止");
  assert.equal(results[1].toolCallId, "2");
});

test("executeBatch：空批次与非法入参", async () => {
  const registry = new ToolRegistry();
  const executor = new ToolExecutor({ registry });
  assert.deepEqual(await executor.executeBatch([]), []);
  assert.deepEqual(await executor.executeBatch([], { allow: ["a"] }), []);
  await assert.rejects(() => executor.executeBatch("nope"), /需要 calls 数组/);
  await assert.rejects(() => executor.executeBatch(undefined), /需要 calls 数组/);
});

test("等待审批期间取消，即使随后获批也不会开始写入", async () => {
  const registry = new ToolRegistry();
  const controller = new AbortController();
  let writes = 0;
  registry.register(tool("write", () => { writes++; }));
  const executor = new ToolExecutor({ registry, guard: async () => {
    controller.abort();
    return { allow: true };
  } });
  const result = await executor.execute({ name: "write", signal: controller.signal });
  assert.equal(result.isError, true);
  assert.equal(writes, 0);
});
