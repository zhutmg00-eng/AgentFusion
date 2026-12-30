import { TEST_TEMP_DIR } from "./_helpers/env.mjs";
import assert from "node:assert/strict";
import test from "node:test";
import { ToolExecutor, ToolRegistry } from "../src/kernel/tools/index.js";
import { createKernelGuards } from "../src/kernel/guards/index.js";
import { createBuiltinTools } from "../src/kernel/tools/builtins/index.js";

function setup(defs, gate) {
  const registry = new ToolRegistry();
  registry.registerMany(defs.map((def) => ({ description: def.name, ...def })));
  const guards = createKernelGuards({ gate });
  return { registry, tools: new ToolExecutor({ registry, ...guards }), reset: guards.reset };
}

const schema = {
  type: "object", additionalProperties: false, required: ["rows"],
  properties: {
    rows: { type: "array", minItems: 1, items: {
      type: "object", required: ["mode", "limit"], additionalProperties: false,
      properties: {
        mode: { enum: ["all", "one"] }, limit: { type: "integer", minimum: 1, maximum: 10 },
        exact: { type: "boolean" }, tag: { type: ["string", "null"] },
      },
    } },
  },
};

test("nested schema errors identify fields before approval, without mutating the input or registry", async () => {
  const approved = [], seen = [];
  const { tools, registry } = setup([
    { name: "scan", parameters: schema, readOnly: true, execute(args) { seen.push(args); } },
  ], ({ input }) => { approved.push(input); });
  registry.specs()[0].parameters.properties.rows.minItems = 0;
  for (const [args, field] of [
    [{}, "/rows"], [{ rows: [] }, "/rows"], [{ rows: [{}] }, "/rows/0/mode"],
    [{ rows: [{ mode: "ALL", limit: 2 }] }, '可选值 ["all","one"]'],
    [{ rows: [{ mode: "one", limit: "2.5" }] }, "/rows/0/limit"],
    [{ rows: [{ mode: "one", limit: 11 }] }, "/rows/0/limit"],
    [{ rows: [{ mode: "one", limit: 1, extra: 1 }] }, "/rows/0/extra"],
    [{ rows: [{ mode: "one", limit: 1, exact: "yes" }] }, "/rows/0/exact"],
  ]) {
    const result = await tools.execute({ name: "scan", args });
    assert.equal(result.recovery.executed, false);
    assert.equal(result.recovery.kind, "arguments");
    assert.ok(result.content[0].text.includes(field), result.content[0].text);
  }
  const rows = [{ mode: "all", limit: "2", exact: "false", tag: null }];
  const args = { rows: JSON.stringify(rows) };
  const result = await tools.execute({ name: "scan", args });
  assert.equal(result.isError, false);
  assert.deepEqual(approved, [{ rows: [{ mode: "all", limit: 2, exact: false, tag: null }] }]);
  assert.deepEqual(seen, approved);
  assert.equal(args.rows, JSON.stringify(rows));
});

test("mixed batch isolates invalid calls, preserves IDs and never guesses write targets or contents", async () => {
  const ran = [], gate = [];
  const { tools } = setup(createBuiltinTools(TEST_TEMP_DIR).map((tool) => ({
    ...tool, execute(args) { ran.push(args); return "ok"; },
  })), ({ input }) => { gate.push(input); });
  const calls = [
    ["read", { path: " a ", limit: "3" }],
    ["write", { file_path: "a", content: "ok" }],
    ["write", { path: 1, content: "ok" }],
    ["edit", { path: "a", edits: [{ oldText: "a" }] }],
    ["write", { path: "a", content: ["a", "b"] }],
    ["bash", { command: " ", timeout: -1 }],
    ["grep", { pattern: "a", literal: "true" }],
    ["edit", { path: "a", oldText: "a", newText: "" }],
    ["write", { path: "'a'", content: "" }],
    ["write", { content: "", path: "'a'" }],
  ].map(([name, args], id) => ({ name, args, id: String(id) }));
  const results = await tools.executeBatch(calls);
  assert.deepEqual(results.map((r) => r.toolCallId), calls.map((call) => call.id));
  assert.deepEqual(results.map((r) => !r.isError), [true, false, false, false, false, false, true, true, true, false]);
  assert.match(results[3].content[0].text, /edits\/0\/newText/);
  assert.match(results.at(-1).content[0].text, /已成功/);
  assert.deepEqual(ran, [
    { path: " a ", limit: 3 }, { pattern: "a", literal: true },
    { path: "a", edits: [{ oldText: "a", newText: "" }] }, { path: "'a'", content: "" },
  ]);
  assert.deepEqual(gate, ran);
});

test("external hints never grant access, schema revisions are isolated and invalid schemas fail closed", async () => {
  let runs = 0;
  const def = {
    name: "mcp__test__status", description: "status", readOnly: false,
    annotations: { readOnlyHint: true }, execute() { return String(++runs); },
    parameters: {
      $schema: "https://json-schema.org/draft/2020-12/schema",
      type: "object", properties: { delete: { type: "boolean" } }, required: ["delete"],
    },
  };
  const { tools, registry } = setup([def]);
  const call = { name: def.name, args: { delete: false } };
  assert.equal((await tools.execute({ ...call, context: { readOnly: true } })).blocked, true);
  assert.equal((await tools.execute({ ...call, args: { delete: "true" } })).recovery.kind, "arguments");
  assert.equal((await tools.execute(call)).isError, false);
  assert.equal((await tools.execute(call)).isError, false);
  registry.register({ ...def, parameters: { type: "object", required: ["id"] } });
  assert.equal((await tools.execute(call)).recovery.kind, "arguments");
  registry.register({ ...def, parameters: { type: "invalid" } });
  assert.equal((await tools.execute(call)).recovery.kind, "environment");
  assert.equal(runs, 2);
});

test("guard replacement cannot bypass validation or trigger a second repair", async () => {
  const registry = new ToolRegistry();
  let ran = 0;
  registry.register({ name: "scan", description: "", parameters: schema, execute() { ran++; } });
  const tools = new ToolExecutor({ registry, guard: () => ({
    allow: true, args: { rows: [{ mode: "one", limit: "2" }] },
  }) });
  const result = await tools.execute({ name: "scan", args: { rows: [{ mode: "one", limit: 1 }] } });
  assert.equal(result.recovery.kind, "arguments");
  assert.equal(ran, 0);
});

test("denial never counts as success, successful writes survive exploration and reset per turn", async () => {
  let attempts = 0, writes = 0;
  const { tools, reset } = setup([
    { name: "write", readOnly: false, execute() { writes++; } },
    { name: "read", readOnly: true, execute() { return "ok"; } },
  ], ({ toolName }) => ({ block: toolName === "write" && ++attempts === 1, reason: "未获授权" }));
  const write = (content) => tools.execute({ name: "write", args: { path: "a", content } });
  const denied = await write("x");
  assert.equal(denied.recovery.executed, false);
  assert.equal(denied.recovery.kind, "permission");
  assert.equal(writes, 0);
  assert.equal((await write("x")).isError, false);
  for (let offset = 1; offset <= 20; offset++) {
    assert.equal((await tools.execute({ name: "read", args: { path: "a", offset } })).isError, false);
  }
  assert.equal((await write("x")).blocked, true);
  assert.equal(attempts, 2);
  assert.equal((await write("y")).isError, false);
  assert.equal((await write("x")).isError, false);
  reset();
  assert.equal((await write("x")).isError, false);
  assert.equal(writes, 4);
});

test("file creation clears prior read failures, and changing output allows continued observation", async () => {
  let version = 0;
  const { tools } = setup([
    { name: "read", readOnly: true, execute() {
      return version ? String(version++) : { isError: true, content: "文件不存在" };
    } },
    { name: "write", readOnly: false, execute() { version++; } },
  ]);
  const read = () => tools.execute({ name: "read", args: { path: "new.txt" } });
  assert.equal((await read()).recovery.kind, "not_found");
  assert.equal((await read()).recovery.kind, "not_found");
  assert.equal((await read()).blocked, true);
  await tools.execute({ name: "write", args: { path: "new.txt", content: "1" } });
  for (let i = 1; i <= 5; i++) assert.equal((await read()).content[0].text, String(i));
});

test("thrown and returned errors keep details, classify failure and allow verification after recovery", async () => {
  let attempt = 0;
  const { tools } = setup([{ name: "read", readOnly: true, execute({ code }) {
    if (code === "busy" && ++attempt > 1) return "found";
    if (code === "busy") throw Object.assign(new Error("busy"), { code: "ETIMEDOUT" });
    return { isError: true, content: "failed", details: { code } };
  } }]);
  const run = (code) => tools.execute({ name: "read", args: { code } });
  for (const [code, kind] of [["ENOENT", "not_found"], ["EPERM", "permission"], ["MODULE_NOT_FOUND", "environment"]]) {
    const result = await run(code);
    assert.equal(result.recovery.kind, kind);
    assert.equal(result.recovery.executed, true);
    assert.deepEqual(result.details, { code });
  }
  assert.equal((await run("busy")).recovery.kind, "transient");
  assert.equal((await run("busy")).isError, false);
  assert.equal((await run("busy")).isError, false);
  assert.equal((await run("ENOENT")).isError, true);
  assert.equal((await run("ENOENT")).blocked, true);
});
