/**
 * H-9 — calling an unavailable tool returns a "Did you mean" candidate hint.
 *
 * Acceptance (UPGRADE-CHECKLIST §三 H-9):
 *   - calling `shell` when bash/powershell are registered lists them as candidates,
 *   - calling an unrelated name (`zzzz`) keeps the original plain message,
 *   - no new npm dependency (hand-written edit distance).
 */
import "./_helpers/env.mjs";
import { test } from "node:test";
import assert from "node:assert/strict";

import { ToolRegistry } from "../src/kernel/tools/registry.js";
import { ToolExecutor, suggestToolNames, unavailableToolMessage } from "../src/kernel/tools/executor.js";

/* ------------------------------------------------------------------ helpers */

function tool(name, execute = () => "ok", extra = {}) {
  return { name, description: `工具 ${name}`, parameters: { type: "object", properties: {} }, execute, ...extra };
}

function textOf(result) {
  return result.content.map((block) => block?.text ?? "").join("");
}

/** bash / powershell / read / grep … — the typical builtin set. */
function builtinRegistry() {
  const registry = new ToolRegistry();
  registry.registerMany([
    tool("bash"),
    tool("powershell"),
    tool("read"),
    tool("write"),
    tool("edit"),
    tool("ls"),
    tool("grep"),
    tool("glob"),
  ]);
  return registry;
}

/* ------------------------------------------------------- suggestToolNames */

test("H-9 suggestToolNames：shell → bash / powershell（同族候选，按相似度排序，最多 3 个）", () => {
  const names = builtinRegistry().names();
  const candidates = suggestToolNames("shell", names);
  assert.ok(candidates.includes("bash"), `应包含 bash：${candidates}`);
  assert.ok(candidates.includes("powershell"), `应包含 powershell：${candidates}`);
  assert.ok(candidates.length <= 3, "候选最多 3 个");
  assert.equal(candidates[0], "powershell", "子串匹配应排在纯同族匹配之前");
  assert.ok(!candidates.includes("shell"), "不会把请求的名字本身列为候选");
});

test("H-9 suggestToolNames：大小写不敏感、前缀名（mcp__srv__shell）与笔误（basj）", () => {
  const names = builtinRegistry().names();
  assert.deepEqual(suggestToolNames("SHELL", names).slice().sort(), ["bash", "powershell"]);
  assert.ok(suggestToolNames("mcp__srv__shell", names).includes("bash"), "MCP 前缀按最后一段匹配");
  assert.deepEqual(suggestToolNames("basj", names), ["bash"], "编辑距离 1 的笔误");
  assert.deepEqual(suggestToolNames("Bash", ["bash", "read"]), ["bash"], "仅大小写不同也给出候选");
  assert.ok(suggestToolNames("fnde", ["find", "read"]).includes("find"));
});

test("H-9 suggestToolNames：完全无关的名字没有候选；短名字不会被误配", () => {
  const names = builtinRegistry().names();
  assert.deepEqual(suggestToolNames("zzzz", names), []);
  assert.deepEqual(suggestToolNames("ghost", names), []);
  assert.deepEqual(suggestToolNames("write", ["read", "ls"]), [], "write 与 read 编辑距离为 4，不应匹配");
  assert.deepEqual(suggestToolNames("ls", ["read", "write"]), [], "2 字母名字不做编辑距离匹配");
  assert.deepEqual(suggestToolNames("cp", ["ls", "mv"]), []);
});

test("H-9 suggestToolNames：边界输入安全返回空数组", () => {
  assert.deepEqual(suggestToolNames("", ["bash"]), []);
  assert.deepEqual(suggestToolNames("   ", ["bash"]), []);
  assert.deepEqual(suggestToolNames(undefined, ["bash"]), []);
  assert.deepEqual(suggestToolNames("shell", []), []);
  assert.deepEqual(suggestToolNames("shell", undefined), []);
  assert.deepEqual(suggestToolNames("shell", "bash"), [], "字符串不是候选列表");
  assert.deepEqual(suggestToolNames("shell", [null, 42, "bash"]).length, 1, "非字符串项被忽略");
  assert.deepEqual(suggestToolNames("read", ["read"]), [], "只有自己时无候选");
});

test("H-9 unavailableToolMessage：有候选时含 Did you mean，无候选时保持原文案", () => {
  const names = builtinRegistry().names();
  const withHint = unavailableToolMessage("未知工具：shell", "shell", names);
  assert.match(withHint, /^未知工具：shell /, "保留原前缀，便于下游正则识别");
  assert.match(withHint, /Tool "shell" is not available in this session\./);
  assert.match(withHint, /Did you mean: [a-z, ]+\?/);
  assert.ok(withHint.includes("bash") && withHint.includes("powershell"));

  assert.equal(unavailableToolMessage("未知工具：zzzz", "zzzz", names), "未知工具：zzzz", "无候选保持原样");
  assert.equal(unavailableToolMessage("工具不可用：c", "c", []), "工具不可用：c");
});

/* ------------------------------------------------------ executor.execute */

test("H-9 execute：调 shell 的报错含 bash / powershell 候选", async () => {
  const executor = new ToolExecutor({ registry: builtinRegistry() });
  const result = await executor.execute({ name: "shell", args: { command: "ls" }, callId: "c1" });

  assert.equal(result.isError, true);
  assert.equal(result.toolName, "shell");
  assert.equal(result.toolCallId, "c1");
  assert.equal(result.durationMs, 0, "未知工具固定返回 0");
  assert.equal(result.blocked, undefined, "不是 policy 拦截");
  assert.equal(result.recovery?.kind, "unavailable");
  const text = textOf(result);
  assert.match(text, /Did you mean: /);
  assert.match(text, /\bbash\b/);
  assert.match(text, /\bpowershell\b/);
});

test("H-9 execute：完全无关的名字（zzzz）保持原样文案", async () => {
  const registry = builtinRegistry();
  registry.register(tool("fine"));
  const executor = new ToolExecutor({ registry });

  for (const name of ["zzzz", "ghost", "qqqq"]) {
    const result = await executor.execute({ name, args: {}, callId: "c" });
    assert.deepEqual(result.content, [{ type: "text", text: `未知工具：${name}` }], `${name} 不应有候选`);
  }
});

test("H-9 execute：未知工具仍然不调用 guard / execute / 时钟，候选来自 registry.names()", async () => {
  const registry = new ToolRegistry();
  let executed = 0;
  registry.register(tool("bash", () => { executed += 1; return "ran"; }));
  const executor = new ToolExecutor({
    registry,
    guard: async () => { throw new Error("未知工具不应调用 guard"); },
    now: () => { throw new Error("未知工具不应读取时钟"); },
  });

  const result = await executor.execute({ name: "shell", args: {} });
  assert.match(textOf(result), /bash/);
  assert.equal(executed, 0);
});

test("H-9 execute：没有 names() 的最小 registry 也不会抛错", async () => {
  const minimal = { get: () => undefined };
  const executor = new ToolExecutor({ registry: minimal });
  const result = await executor.execute({ name: "shell", args: {} });
  assert.deepEqual(result.content, [{ type: "text", text: "未知工具：shell" }]);
});

/* --------------------------------------------------- executor.executeBatch */

test("H-9 executeBatch：被 allow/deny 过滤掉的名字，候选只来自同样可调用的工具", async () => {
  const registry = builtinRegistry();
  registry.register(tool("subagent_shell"));
  const executor = new ToolExecutor({ registry });

  // `shell` 不在 allow 内 → 工具不可用；候选 bash/powershell 在 allow 内
  const results = await executor.executeBatch(
    [
      { id: "1", name: "shell" },
      { id: "2", name: "zzzz" },
      { id: "3", name: "grep" },
    ],
    { allow: ["bash", "powershell", "grep"] },
  );

  assert.equal(results[0].isError, true);
  assert.equal(results[0].blocked, true);
  assert.equal(results[0].durationMs, 0);
  const text = textOf(results[0]);
  assert.match(text, /^工具不可用：shell /, "保留原前缀");
  assert.match(text, /Did you mean: /);
  assert.ok(/bash/.test(text) && /powershell/.test(text), `应含 bash/powershell：${text}`);
  assert.ok(!text.includes("subagent_shell"), "不在 allow 内的工具不应成为候选");

  assert.equal(textOf(results[1]), "工具不可用：zzzz", "无候选保持原样");
  assert.equal(results[2].isError, false, "可调用的工具正常执行");
});

test("H-9 executeBatch：deny 过滤时被禁工具不会成为候选（包括未登记名字走 unknown 分支的情况）", async () => {
  const registry = builtinRegistry();
  const executor = new ToolExecutor({ registry });
  // `bash` 被 deny，模型再调笔误 `basj`（未登记 → 走 unknown 分支）；
  // 直接 execute 时 basj 的唯一候选是 bash，deny 后它必须被剔除 → 无候选，保持原文案。
  const [result] = await executor.executeBatch([{ id: "1", name: "basj" }], { deny: ["bash"] });
  const text = textOf(result);
  assert.equal(result.isError, true);
  assert.equal(result.blocked, undefined, "未登记名字是 unknown 分支，不是 policy 拦截");
  assert.equal(text, "未知工具：basj", "唯一候选 bash 被 deny 后不应再推荐任何被禁工具");

  // 直接 execute（无 allow/deny 上下文）则不受影响，仍推荐 bash
  const direct = await executor.execute({ name: "basj" });
  assert.match(textOf(direct), /Did you mean: bash/);

  // deny 一个与候选无关的名字，候选保持不变
  const [unaffected] = await executor.executeBatch([{ id: "1", name: "basj" }], { deny: ["powershell"] });
  assert.match(textOf(unaffected), /Did you mean: bash/);
});
