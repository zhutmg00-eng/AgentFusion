/**
 * Core tests for the single-harness architecture:
 * agent profiles, presets, task file space, native subagent tool, approval
 * classification, store roundtrip, session lifecycle and an offline end-to-end
 * run through a real kernel session with the LLM HTTP boundary mocked.
 */
import "./_helpers/env.mjs";
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import { test } from "node:test";
import { TEST_DATA_ROOT, testPath } from "./_helpers/env.mjs";
import { Store } from "../src/store.js";
import { EventBus } from "../src/events.js";
import { DIRS } from "../src/config.js";
import { createApproval } from "../src/approval.js";
import { createMemory } from "../src/memory.js";
import { createEngine } from "../src/engine/runtime.js";
import {
  agentSummary, agentSystemPrompt, builtinAgents, getAgent, listAgents, renderAgentCatalog, AGENT_NAME_RE,
  resetAgentsCache,
} from "../src/harness/agents.js";
import { DEFAULT_PRESET_KEY, getPreset, listPresets, presetPrompt } from "../src/harness/presets.js";
import { FileSpace, resolveSessionFilePath, sanitizeRelative, sessionFileRoot } from "../src/harness/files.js";
import { SUBAGENT_LIMITS, SUBAGENT_TOOL_NAME, createSubagentTool, sumPiUsage } from "../src/harness/subagent.js";
import { memoryTools, taskFileTools } from "../src/harness/tools.js";
import { HarnessRunner } from "../src/harness/runner.js";
import { HarnessManager } from "../src/harness/manager.js";
import { closeKernelStores, kernelDbPath } from "../src/harness/kernel_backend.js";
import { SessionStore } from "../src/kernel/session/store.js";
import { TaskStore } from "../src/kernel/task/store.js";

function tempStore(name) {
  return new Store(path.join(TEST_DATA_ROOT, "data", name + ".db"));
}

/* ------------------------------------------------------------------ agents */

test("agent profiles: builtins, frontmatter discovery, user/project overrides", (t) => {
  const builtins = builtinAgents();
  assert.deepEqual(builtins.map((a) => a.name), ["worker", "explore", "reviewer", "researcher"]);
  const byName = Object.fromEntries(builtins.map((a) => [a.name, a]));
  assert.equal(byName.worker.tools, "all");
  assert.equal(byName.worker.readOnly, false);
  for (const name of ["explore", "reviewer", "researcher"]) {
    assert.equal(byName[name].readOnly, true);
    assert.ok(!byName[name].tools.includes("subagent"));
    for (const banned of ["write", "edit", "bash", "powershell"]) assert.ok(!byName[name].tools.includes(banned));
    assert.ok(byName[name].tools.includes("task_file_read"));
  }
  assert.match(agentSystemPrompt(byName.researcher), /内置深度调研流程/);
  assert.doesNotMatch(agentSystemPrompt(byName.worker), /内置深度调研流程/);
  const catalog = renderAgentCatalog(builtins.map(agentSummary));
  for (const name of ["worker", "explore", "reviewer", "researcher"]) assert.match(catalog, new RegExp(name));
  assert.equal(agentSummary(byName.worker).tools, "all");
  assert.deepEqual(agentSummary(byName.explore).tools, ["read", "grep", "find", "ls", "task_file_list", "task_file_read", "skill_list", "skill_invoke"]);

  // Unknown agent falls back to the default worker profile.
  assert.equal(getAgent("does-not-exist").name, "worker");
  assert.equal(getAgent("  Researcher ").name, "researcher");

  // User-level definition in <DATA>/.fusion/agents.
  fs.mkdirSync(DIRS.harnessAgents, { recursive: true });
  const userFile = path.join(DIRS.harnessAgents, "scout.md");
  const projectDir = testPath("agents-project");
  const projectAgents = path.join(projectDir, ".fusion", "agents");
  fs.mkdirSync(projectAgents, { recursive: true });
  const projectFile = path.join(projectAgents, "scout.md");
  fs.writeFileSync(userFile, `---\nname: scout\ndescription: User scout\ntools: read, grep\nmodel: deepseek-flash\nthinking_level: high\nread_only: true\n---\n\n你是用户级侦察代理。\n`, "utf8");
  fs.writeFileSync(projectFile, `---\nname: scout\ndescription: Project scout\ntools: all\n---\n\n你是项目级侦察代理。\n`, "utf8");
  fs.writeFileSync(path.join(DIRS.harnessAgents, "bad-name.md"), `---\nname: 9invalid\ndescription: ignored\n---\n`, "utf8");
  fs.writeFileSync(path.join(DIRS.harnessAgents, "no-desc.md"), `---\nname: nodesc\n---\n`, "utf8");
  // listAgents 带 5s TTL 目录缓存：写盘后显式失效，保证本测试立即看到新文件。
  resetAgentsCache();
  t.after(() => {
    resetAgentsCache();
    for (const file of [userFile, projectFile, path.join(DIRS.harnessAgents, "bad-name.md"), path.join(DIRS.harnessAgents, "no-desc.md")]) {
      fs.rmSync(file, { force: true });
    }
    fs.rmSync(projectDir, { recursive: true, force: true });
  });

  const userScout = getAgent("scout");
  assert.equal(userScout.source, "user");
  assert.equal(userScout.description, "User scout");
  assert.deepEqual(userScout.tools, ["read", "grep"]);
  assert.equal(userScout.model, "deepseek-flash");
  assert.equal(userScout.thinkingLevel, "high");
  assert.equal(userScout.readOnly, true);
  assert.match(agentSystemPrompt(userScout), /你是用户级侦察代理。/);
  assert.equal(new RegExp(AGENT_NAME_RE.source).test(userScout.name), true);

  const projectScout = getAgent("scout", { projectDir });
  assert.equal(projectScout.source, "project");
  assert.equal(projectScout.description, "Project scout");
  assert.equal(projectScout.tools, "all");
  assert.equal(projectScout.readOnly, false);
  assert.match(agentSystemPrompt(projectScout), /你是项目级侦察代理。/);
  const names = listAgents({ projectDir }).map((a) => a.name);
  assert.ok(!names.includes("9invalid"));
  assert.ok(!names.includes("nodesc"));
  assert.deepEqual(names, [...names].sort((a, b) => a.localeCompare(b)));
});

/* ----------------------------------------------------------------- presets */

test("presets configure one harness: flags, subagent allow-lists and resulting tool surfaces", () => {
  assert.equal(DEFAULT_PRESET_KEY, "collaborate");
  const presets = listPresets();
  assert.deepEqual(presets.map((p) => p.key), ["collaborate", "document", "review", "research", "plan", "goal", "operate"]);
  const listed = Object.fromEntries(presets.map((p) => [p.key, p]));
  assert.equal(listed.collaborate.read_only, false);
  assert.equal(listed.collaborate.allow_subagents, true);
  assert.equal(listed.collaborate.subagents, null);
  assert.equal(listed.document.read_only, false);
  assert.deepEqual(listed.document.subagents, ["explore", "researcher", "reviewer"]);
  assert.equal(listed.review.read_only, true);
  assert.equal(listed.research.read_only, true);
  assert.equal(listed.research.allow_subagents, true);
  assert.deepEqual(listed.research.subagents, ["researcher", "explore", "reviewer"]);
  assert.equal(listed.operate.allow_subagents, false);
  assert.equal(getPreset("Collaborate").key, "collaborate");
  assert.equal(getPreset("nope"), null);

  const toolsFor = (key, extra = {}) => new HarnessRunner({ sessionId: "preset-" + key, preset: getPreset(key), ...extra }).activeToolNames();
  const collaborate = toolsFor("collaborate", {
    memory: { contextBlock: () => "" },
    skills: { list: () => [], get: () => null },
  });
  for (const name of ["subagent", "memory", "skill_list", "skill_invoke", "write", "edit", "bash", "powershell", "read", "grep"]) {
    assert.ok(collaborate.includes(name), `collaborate should expose ${name}`);
  }
  const review = toolsFor("review");
  assert.ok(review.includes("subagent"));
  assert.ok(!review.some((name) => /^(?:write|edit|bash|powershell)$/.test(name)));
  const research = toolsFor("research");
  assert.ok(research.includes("subagent"));
  assert.ok(!research.some((name) => /^(?:write|edit|bash|powershell)$/.test(name)));
  const operate = toolsFor("operate", { fileSpace: { list: () => [] } });
  assert.ok(!operate.includes("subagent"));
  assert.ok(!operate.some((name) => /^(?:write|edit|bash|powershell)$/.test(name)));
  assert.ok(operate.includes("task_file_save"));

  // Subagent allow-list trims the catalog offered to the model.
  const researchRunner = new HarnessRunner({ sessionId: "preset-research", preset: getPreset("research") });
  assert.deepEqual(researchRunner._availableSubagentAgents().map((a) => a.name), ["explore", "researcher", "reviewer"]);
  const documentRunner = new HarnessRunner({ sessionId: "preset-document", preset: getPreset("document"), readOnly: false });
  assert.deepEqual(documentRunner._availableSubagentAgents().map((a) => a.name), ["explore", "researcher", "reviewer"]);

  // Children never see the subagent tool and only see their allow-listed read-only tools.
  const child = new HarnessRunner({
    sessionId: "preset-research",
    role: "subagent",
    agentDef: getAgent("explore"),
    preset: getPreset("research"),
    readOnly: true,
    toolAllowlist: getAgent("explore").tools,
  });
  const childTools = child.activeToolNames();
  assert.ok(!childTools.includes("subagent"));
  assert.ok(!childTools.some((name) => /^(?:write|edit|bash|powershell)$/.test(name)));
  for (const name of childTools) assert.ok(getAgent("explore").tools.includes(name), `unexpected child tool ${name}`);
  assert.match(new HarnessRunner({ sessionId: "preset-research", preset: getPreset("research") }).buildSystemPrompt(), /内置深度调研流程/);
  assert.match(new HarnessRunner({ sessionId: "preset-collaborate", preset: getPreset("collaborate") }).buildSystemPrompt(), /主代理（单一 harness）/);
  assert.doesNotMatch(new HarnessRunner({ sessionId: "preset-collaborate", preset: getPreset("collaborate") }).buildSystemPrompt(), /内置深度调研流程/);
  assert.match(presetPrompt(getPreset("operate")), /桌面操作/);
  assert.doesNotMatch(presetPrompt(getPreset("operate")), /# 子代理（subagent）/);
});

/* --------------------------------------------------------------- file space */

test("task file space: sanitize, save/move/remove, bounded paging and near file_id hints", async (t) => {
  const store = tempStore("harness-files");
  const events = new EventBus(store);
  t.after(() => store.close());
  const seen = [];
  events.subscribe((evt) => seen.push(evt));

  assert.equal(sanitizeRelative("..\\..\\etc/passwd"), "etc/passwd");
  assert.equal(sanitizeRelative("C:\\tmp\\a<b>.md"), "tmp/a_b_.md");
  assert.equal(sanitizeRelative("a/../b.md"), "a/b.md");
  assert.equal(sanitizeRelative("", "fallback.md"), "fallback.md");
  assert.equal(resolveSessionFilePath("fs-1", "../../etc/passwd"), null);
  assert.equal(resolveSessionFilePath("fs-1", ""), null);
  assert.equal(resolveSessionFilePath("fs-1", "reports/a.md"), path.resolve(sessionFileRoot("fs-1"), "reports", "a.md"));

  const fs1 = new FileSpace({ sessionId: "fs-1", store, events });
  const long = Array.from({ length: 150 }, (_, i) => `L${i + 1}${i === 76 || i === 139 ? " needle here" : " payload"}`).join("\n");
  const first = await fs1.save({ name: "reports/long.txt", content: long, description: "长文件", tags: ["draft", "source"], actor: "main" });
  assert.match(first.file_id, /^[0-9a-f]{8}$/);
  assert.equal(first.path, "reports/long.txt");
  assert.equal(first.file_id, fs1.fileIdForPath("reports/long.txt"));
  assert.equal(fs1.exists("reports/long.txt"), true);
  assert.equal(fs1.read({ fileId: first.file_id }).content, long);
  const again = await fs1.save({ name: "reports/long.txt", content: "short now", tags: ["v2"] });
  assert.equal(again.file_id, first.file_id, "saving the same path keeps the file_id");
  assert.equal(fs1.list().length, 1);
  assert.deepEqual(fs1.get(first.file_id).tags, ["v2"]);
  await fs1.save({ name: "reports/long.txt", content: long, description: "长文件" });

  // Paging walks every line exactly once with explicit continuation.
  const walked = [];
  let page = fs1.readPage({ fileId: first.file_id, lineCount: 60 });
  for (let guard = 0; guard < 10; guard++) {
    for (const row of page.content.split("\n")) walked.push(Number(/^L(\d+)/.exec(row)[1]));
    if (!page.next) break;
    assert.equal(page.next.start_line, walked.length + 1);
    page = fs1.readPage({ fileId: first.file_id, startLine: page.next.start_line, startColumn: page.next.start_column, lineCount: 60 });
  }
  assert.equal(walked.length, 150);
  assert.deepEqual(walked, Array.from({ length: 150 }, (_, i) => i + 1));

  const found = fs1.readPage({ fileId: first.file_id, contains: "needle" });
  assert.equal(found.matched, 2);
  assert.deepEqual(found.content.split("\n").map((line) => Number(/^\[(\d+)\]/.exec(line)[1])), [77, 140]);
  assert.equal(found.next, null);
  assert.throws(() => fs1.readPage({ fileId: first.file_id, startLine: 0 }), /start_line/);
  assert.throws(() => fs1.readPage({ fileId: first.file_id, lineCount: 101 }), /line_count/);
  assert.throws(() => fs1.readPage({ fileId: first.file_id, contains: "a\nb" }), /contains/);
  assert.throws(() => fs1.readPage({ fileId: first.file_id, contains: "needle", startColumn: 2 }), /contains/);
  assert.throws(() => fs1.readPage({ fileId: "deadbeef" }), (err) => err.code === "SESSION_FILE_ID_NOT_FOUND" && /Use task_file_list/.test(err.message));
  const realId = first.file_id;
  const nearId = realId.slice(0, 3) + (realId[3] === "0" ? "1" : "0") + realId.slice(4);
  assert.throws(() => fs1.readPage({ fileId: nearId }), (err) => err.code === "SESSION_FILE_ID_NOT_FOUND" && err.message.includes(`Verify file_id=${realId}`));

  // Move keeps the file_id and the old path is gone.
  await fs1.save({ name: "notes/a.md", content: "alpha" });
  const noteId = fs1.fileIdForPath("notes/a.md");
  const moved = await fs1.move({ fileId: noteId, path: "archive/b.md", description: "moved" });
  assert.equal(moved.file_id, noteId);
  assert.equal(moved.path, "archive/b.md");
  assert.equal(fs1.exists("notes/a.md"), false);
  assert.equal(fs1.read({ fileId: noteId }).content, "alpha");
  assert.equal(fs1.indexText().includes("b.md"), true);

  fs1.remove({ fileId: noteId });
  assert.equal(fs1.get(noteId), null);
  assert.equal(fs1.exists("archive/b.md"), false);
  assert.deepEqual(seen.filter((e) => e.topic.startsWith("session.fs-1.file_")).map((e) => e.topic), [
    "session.fs-1.file_saved", "session.fs-1.file_saved", "session.fs-1.file_saved", "session.fs-1.file_saved",
    "session.fs-1.file_moved",
  ]);
  assert.ok(seen.filter((e) => e.topic.startsWith("session.fs-1.file_")).every((e) => e.thread_id === "session:fs-1"));
});

test("task file space: Unicode long lines page without loss, >200KB reads are truncated, paths are confined, index survives reopen", async (t) => {
  const dbPath = path.join(TEST_DATA_ROOT, "data", "harness-files-reopen.db");
  const store = new Store(dbPath);
  t.after(() => store.close());
  const space = new FileSpace({ sessionId: "fs-2", store, events: null });

  // A single very long Unicode line: contains-search keeps the hit; paging reassembles every code point in order.
  const source = "🌿".repeat(4000) + "TOKEN-ONLY-HERE" + "秋".repeat(4000);
  const record = await space.save({ name: "unicode.txt", content: source, description: "长行" });
  const extracted = space.readPage({ fileId: record.file_id, contains: "TOKEN-ONLY-HERE" });
  assert.match(extracted.content, /TOKEN-ONLY-HERE/);
  assert.equal(extracted.partial_line, true);
  assert.ok(!extracted.content.includes("\uFFFD"), "no split surrogate pairs or replacement characters");
  let next = { start_line: 1, start_column: 1 };
  let joined = "";
  let pages = 0;
  while (next) {
    assert.ok(++pages < 12, "paging always advances");
    const page = space.readPage({ fileId: record.file_id, startLine: next.start_line, startColumn: next.start_column });
    assert.ok(page.content.length <= 6000);
    joined += page.content;
    next = page.next;
  }
  assert.ok(pages > 1);
  assert.equal(joined, source);

  // Files larger than 200KB are truncated for direct reads and flagged.
  const big = "x".repeat(250_000);
  const bigFile = await space.save({ name: "big.txt", content: big, description: "大文件" });
  const direct = space.read({ fileId: bigFile.file_id });
  assert.equal(direct.truncated, true);
  assert.equal(direct.bytes, 250_000);
  assert.ok(direct.content.length < big.length);
  assert.match(direct.content, /已截断/);

  // Traversal and absolute paths are neutralised inside the session root.
  const escaped = await space.save({ name: "../../../evil.md", content: "pwned" });
  assert.equal(escaped.path, "evil.md");
  assert.ok(!escaped.path.includes(".."));
  const absolute = await space.save({ name: "D:\\tmp\\abs.md", content: "x" });
  assert.equal(absolute.path, "tmp/abs.md");
  assert.equal(space.read({ fileId: absolute.file_id }).content, "x");

  // The index is durable: a fresh Store + FileSpace on the same DB still resolves the same file_id.
  const savedPersisted = await space.save({ name: "persisted.md", content: "survives restart", description: "持久" });
  store.close();
  const reopened = new Store(dbPath);
  t.after(() => reopened.close());
  const again = new FileSpace({ sessionId: "fs-2", store: reopened, events: null });
  const readAgain = again.read({ fileId: savedPersisted.file_id });
  assert.equal(readAgain.path, "persisted.md");
  assert.equal(readAgain.content, "survives restart");
  assert.equal(readAgain.description, "持久");
});

test("harness tools: task_file_* respects allowWrite; memory tool maps session/global scopes", async (t) => {
  const store = tempStore("harness-tools");
  t.after(() => store.close());
  const events = new EventBus(store);
  const fileSpace = new FileSpace({ sessionId: "tools-1", store, events });
  const writeTools = taskFileTools({ fileSpace, actor: "main", allowWrite: true });
  assert.deepEqual(writeTools.map((tool) => tool.name), ["task_file_list", "task_file_read", "task_file_save", "task_file_move"]);
  assert.deepEqual(taskFileTools({ fileSpace, actor: "child", allowWrite: false }).map((tool) => tool.name), ["task_file_list", "task_file_read"]);

  const save = writeTools.find((tool) => tool.name === "task_file_save");
  const saved = await save.execute("tc1", { name: "out.md", content: "hello task file", description: "交付", tags: ["final"] });
  assert.match(saved.content[0].text, /已保存：file_id=[0-9a-f]{8}/);
  const fileId = saved.details.file_id;
  const read = writeTools.find((tool) => tool.name === "task_file_read");
  const page = await read.execute("tc2", { file_id: fileId });
  assert.match(page.content[0].text, /hello task file/);
  assert.equal(page.details.paged, true);
  assert.equal(page.details.truncated, false);

  // Regression: the tool's snake_case continuation params must advance through readPage.
  const multi = await save.execute("tc-lines", { name: "lines.md", content: "one\ntwo\nthree\nfour\nfive" });
  const part1 = await read.execute("tc-l1", { file_id: multi.details.file_id, line_count: 2 });
  assert.match(part1.content[0].text, /第 1–2 行/);
  assert.match(part1.content[0].text, /未读完；继续使用 task_file_read/);
  assert.deepEqual(part1.details.next, { start_line: 3, start_column: 1 });
  const part2 = await read.execute("tc-l2", { file_id: multi.details.file_id, start_line: 3, line_count: 2 });
  assert.match(part2.content[0].text, /第 3–4 行/);
  assert.match(part2.content[0].text, /\nthree\nfour\n\n未读完/);
  assert.equal(part2.details.next.start_line, 5);
  const part3 = await read.execute("tc-l3", { file_id: multi.details.file_id, start_line: 5, line_count: 2 });
  assert.match(part3.content[0].text, /\nfive$/);
  assert.equal(part3.details.next, null);
  assert.equal(part3.details.truncated, false);
  const keywordRead = await read.execute("tc-l4", { file_id: multi.details.file_id, contains: "four" });
  assert.match(keywordRead.content[0].text, /\[4\] four/);
  const listed = await writeTools.find((tool) => tool.name === "task_file_list").execute("tc3", {});
  assert.match(listed.content[0].text, /out\.md/);
  const move = writeTools.find((tool) => tool.name === "task_file_move");
  const moved = await move.execute("tc4", { file_id: fileId, path: "final/out.md" });
  assert.equal(moved.details.path, "final/out.md");
  assert.equal(moved.details.file_id, fileId);
  await assert.rejects(() => read.execute("tc5", { file_id: "00000000" }), /file_id not found/);

  const memory = createMemory({ store });
  const tool = memoryTools({ memory, sessionId: "tools-1", botId: "main" })[0];
  assert.equal(tool.name, "memory");
  const sessionSave = await tool.execute("m1", { action: "save", content: "本项目使用 D 盘数据根", tags: "project,disk", scope: "session" });
  assert.match(sessionSave.content[0].text, /已记住（session\/memory）/);
  assert.equal(sessionSave.details.entry.scope, "room");
  const globalSave = await tool.execute("m2", { action: "save", content: "用户偏好简洁的中文回答", target: "user", scope: "global", pinned: true });
  assert.match(globalSave.content[0].text, /已记住（global\/user）/);
  assert.equal(globalSave.details.entry.scope, "global");
  // Session memory is isolated per session id.
  const otherTool = memoryTools({ memory, sessionId: "tools-2", botId: "main" })[0];
  assert.match((await otherTool.execute("m3", { action: "list", scope: "session" })).content[0].text, /暂无记忆/);
  const sessionList = await tool.execute("m4", { action: "list", scope: "session" });
  assert.match(sessionList.content[0].text, /D 盘数据根/);
  assert.doesNotMatch(sessionList.content[0].text, /简洁的中文回答/);
  const globalList = await tool.execute("m5", { action: "list", scope: "global", target: "user" });
  assert.match(globalList.content[0].text, /\[置顶\]/);
  const search = await tool.execute("m6", { action: "search", query: "数据根", scope: "session" });
  assert.match(search.content[0].text, /D 盘数据根/);
  const replaced = await tool.execute("m7", { action: "replace", id: sessionSave.details.entry.id, content: "本项目数据根固定在 D 盘" });
  assert.match(replaced.content[0].text, /已更新记忆/);
  const removed = await tool.execute("m8", { action: "remove", id: globalSave.details.entry.id });
  assert.match(removed.content[0].text, /已删除记忆/);
  await assert.rejects(() => tool.execute("m9", { action: "explode" }), /未知 action/);
});

/* ---------------------------------------------------------------- subagent */

test("subagent tool: validation, single/parallel/chain modes, failure text, usage sum and lifecycle", async () => {
  const agents = builtinAgents();
  const baseUsage = { input: 10, output: 5, cacheRead: 2, cacheWrite: 1, totalTokens: 18, cost: { input: 0.1, output: 0.2, cacheRead: 0.05, cacheWrite: 0.01, total: 0.36 } };
  const make = (spawnChild, extra = {}) => {
    const lifecycle = [];
    const tool = createSubagentTool({
      agents,
      spawnChild,
      onLifecycle: (kind, payload) => lifecycle.push([kind, payload]),
      ...extra,
    });
    return { tool, lifecycle };
  };

  // Validation happens before any child is spawned.
  let spawned = 0;
  const { tool } = make(async () => { spawned += 1; return { text: "x" }; });
  await assert.rejects(() => tool.execute("c", {}), /需要提供 task/);
  await assert.rejects(() => tool.execute("c", { task: "a", tasks: [{ task: "b" }] }), /只能提供一种模式/);
  await assert.rejects(() => tool.execute("c", { tasks: Array.from({ length: 9 }, (_, i) => ({ task: "t" + i })) }), /最多 8 个/);
  await assert.rejects(() => tool.execute("c", { chain: Array.from({ length: 9 }, (_, i) => ({ task: "t" + i })) }), /最多 8 步/);
  await assert.rejects(() => tool.execute("c", { tasks: [{ agent: "explore", task: "ok" }, { agent: "explore", task: "   " }] }), /parallel\[1\]\.task 不能为空/);
  await assert.rejects(() => tool.execute("c", { task: "x".repeat(SUBAGENT_LIMITS.taskMaxChars + 1) }), /过长/);
  await assert.rejects(() => tool.execute("c", { agent: "ghost", task: "hi" }), /未知或不可用/);
  assert.equal(spawned, 0);
  assert.equal(tool.name, SUBAGENT_TOOL_NAME);
  assert.match(tool.description, /explore/);
  assert.equal(tool.parameters.additionalProperties, false);

  // Single success.
  {
    const seenJobs = [];
    const { tool, lifecycle } = make(async (job, hooks) => {
      seenJobs.push(job);
      hooks.onEvent({ type: "text_delta", delta: "partial" });
      hooks.onEvent({ type: "tool_start", tool: "ls", args: {} });
      hooks.onEvent({ type: "thinking_delta", delta: "hmm" });
      return { text: "## 结论\n目录为空。", usage: { input: 7, output: 3, cacheRead: 1, cacheWrite: 0 }, usageRaw: baseUsage, ms: 12, model: "deepseek-flash" };
    });
    const result = await tool.execute("tc-single", { agent: "explore", task: "列出目录" }, undefined, () => {});
    assert.equal(seenJobs.length, 1);
    assert.equal(seenJobs[0].agent, "explore");
    assert.match(seenJobs[0].runId, /^sr_[0-9a-f]{8}$/);
    assert.match(result.content[0].text, /## 子代理 explore/);
    assert.match(result.content[0].text, /目录为空。/);
    assert.equal(result.isError, undefined);
    assert.equal(result.details.mode, "single");
    assert.equal(result.details.runs[0].status, "done");
    assert.equal(result.details.runs[0].run_id, seenJobs[0].runId);
    assert.deepEqual(result.usage, sumPiUsage([baseUsage]));
    assert.equal(result.usage.input, 10);
    assert.equal(result.usage.cost.total, 0.36);
    assert.deepEqual(lifecycle.map(([kind]) => kind), ["started", "activity", "activity", "activity", "finished"]);
    // Streaming deltas are forwarded live but never enter the persisted activity log.
    const finished = lifecycle.at(-1)[1];
    assert.deepEqual(finished.activity.map((evt) => evt.type), ["tool_start"]);
    assert.equal(finished.status, "done");
  }

  // Single failure keeps the partial text and reports isError.
  {
    const { tool } = make(async () => ({ text: "已查到的部分", error: "模型超时" }));
    const result = await tool.execute("tc-fail", { task: "做点事" });
    assert.equal(result.isError, true);
    assert.match(result.content[0].text, /## 子代理 worker/);
    assert.match(result.content[0].text, /状态：失败/);
    assert.match(result.content[0].text, /错误：模型超时/);
    assert.match(result.content[0].text, /已产出的部分结果：\n已查到的部分/);
    assert.equal(result.details.runs[0].status, "error");
    assert.equal(result.details.runs[0].result, "已查到的部分");
  }

  // Thrown spawn errors become an error entry instead of rejecting the tool call.
  {
    const { tool, lifecycle } = make(async () => { throw new Error("spawn exploded"); });
    const result = await tool.execute("tc-throw", { task: "做点事" });
    assert.equal(result.isError, true);
    assert.match(result.content[0].text, /错误：spawn exploded/);
    assert.equal(result.details.runs[0].status, "error");
    assert.equal(lifecycle.filter(([kind]) => kind === "finished").length, 1);
  }

  // Parallel: max 4 concurrent, results keep submission order, usage is summed.
  {
    let active = 0, peak = 0;
    const { tool, lifecycle } = make(async (job) => {
      active += 1;
      peak = Math.max(peak, active);
      await new Promise((resolve) => setTimeout(resolve, 25));
      active -= 1;
      return { text: `结果${job.index}`, usage: { input: 1, output: 1, cacheRead: 0, cacheWrite: 0 }, usageRaw: { input: 2, output: 1, cacheRead: 0, cacheWrite: 0, totalTokens: 3, cost: { total: 0.5 } } };
    });
    const tasks = Array.from({ length: 6 }, (_, i) => ({ agent: i % 2 ? "reviewer" : "explore", task: "并行任务 " + i }));
    const result = await tool.execute("tc-par", { tasks });
    assert.equal(peak, SUBAGENT_LIMITS.maxConcurrency);
    assert.equal(result.isError, undefined);
    assert.equal(result.details.mode, "parallel");
    assert.deepEqual(result.details.runs.map((run) => run.result), ["结果0", "结果1", "结果2", "结果3", "结果4", "结果5"]);
    assert.deepEqual(result.details.runs.map((run) => run.agent), ["explore", "reviewer", "explore", "reviewer", "explore", "reviewer"]);
    assert.equal(result.usage.input, 12);
    assert.equal(result.usage.output, 6);
    assert.equal(result.usage.cost.total, 3);
    for (let i = 0; i < 6; i++) assert.match(result.content[0].text, new RegExp(`## 子任务 ${i + 1}/6`));
    assert.equal(lifecycle.filter(([kind]) => kind === "started").length, 6);
    assert.equal(lifecycle.filter(([kind]) => kind === "finished").length, 6);
  }

  // Parallel abort: started task aborts, unstarted tasks get explicit aborted entries.
  {
    const controller = new AbortController();
    const { tool } = make(async (job) => {
      if (job.index === 0) {
        controller.abort();
        return { text: "", aborted: true, error: "已手动停止" };
      }
      return { text: "should not run" };
    });
    const tasks = Array.from({ length: 4 }, (_, i) => ({ task: "中止任务 " + i }));
    const result = await tool.execute("tc-abort", { tasks }, controller.signal);
    assert.equal(result.isError, true);
    assert.equal(result.details.runs.length, 4);
    assert.ok(result.details.runs.every((run) => run.status === "aborted"));
    assert.match(result.content[0].text, /状态：已中止/);
    assert.match(result.content[0].text, /父回合已中止，子任务未启动/);
  }

  // Chain: {previous} interpolation, implicit previous context, failure skips the rest.
  {
    const received = [];
    const { tool, lifecycle } = make(async (job) => {
      received.push(job.task);
      if (job.task.includes("STEP_FAIL")) return { text: "部分", error: "第二步失败" };
      return { text: `output-${job.index}` };
    });
    const ok = await tool.execute("tc-chain", {
      chain: [
        { agent: "explore", task: "第一步" },
        { agent: "reviewer", task: "第二步基于：{previous}" },
        { agent: "worker", task: "第三步" },
      ],
    });
    assert.equal(ok.isError, undefined);
    assert.equal(ok.details.mode, "chain");
    assert.deepEqual(ok.details.runs.map((run) => run.status), ["done", "done", "done"]);
    assert.equal(received[0], "第一步");
    assert.equal(received[1], "第二步基于：output-0");
    assert.equal(received[2], "第三步\n\n## 上一步结果（供参考）\noutput-1");
    assert.match(ok.content[0].text, /## 子任务 2\/3 · reviewer/);
    assert.equal(lifecycle.every(([kind, payload]) => kind !== "started" || payload.mode === "chain"), true);

    received.length = 0;
    const failed = await tool.execute("tc-chain-fail", {
      chain: [
        { agent: "explore", task: "第一步" },
        { agent: "reviewer", task: "STEP_FAIL" },
        { agent: "worker", task: "第三步" },
      ],
    });
    assert.equal(failed.isError, true);
    assert.deepEqual(failed.details.runs.map((run) => run.status), ["done", "error", "skipped"]);
    assert.equal(failed.details.runs[1].failed_step, 2);
    assert.equal(failed.details.runs[2].result, "");
    assert.match(failed.content[0].text, /前一步子任务未成功/);
    assert.equal(received.length, 2, "the skipped step never reaches spawnChild");
  }

  // Oversized child output is capped rather than returned whole.
  {
    const { tool } = make(async () => ({ text: "A".repeat(80 * 1024) }));
    const result = await tool.execute("tc-big", { task: "大输出" });
    assert.ok(result.content[0].text.length < SUBAGENT_LIMITS.perTaskChars + 600);
    assert.match(result.content[0].text, /已截断/);
  }
});

/* ---------------------------------------------------------------- approval */

test("approval gate smart-allows session-scoped harness tools and keeps ask mode strict", (t) => {
  const store = tempStore("harness-approval");
  t.after(() => store.close());
  const appr = createApproval({ store });
  assert.equal(appr.getMode(), "smart");
  const ctx = { roomId: "session-a", botId: "main" };
  for (const tool of ["subagent", "memory", "task_file_save", "task_file_move"]) {
    const verdict = appr.evaluate({ tool, input: { task: "x", action: "list", name: "a.md", content: "y" }, ctx });
    assert.equal(verdict.decision, "allow", `${tool} should be smart-allowed`);
  }
  for (const tool of ["task_file_list", "task_file_read", "skill_list", "skill_invoke"]) {
    assert.equal(appr.evaluate({ tool, input: {}, ctx }).decision, "allow", `${tool} should be allowed`);
  }
  // A subagent child gets its own approval identity (botId = run id) but still auto-allows.
  assert.equal(appr.evaluate({ tool: "task_file_read", input: { file_id: "abcd1234" }, ctx: { roomId: "session-a", botId: "sr_12345678" } }).decision, "allow");

  appr.setMode("ask");
  assert.equal(appr.evaluate({ tool: "subagent", input: { task: "x" }, ctx }).decision, "ask");
  assert.equal(appr.evaluate({ tool: "task_file_save", input: { name: "a.md", content: "b" }, ctx }).decision, "ask");
  // Floors still win even for harness tools.
  const floor = appr.evaluate({ tool: "write", input: { path: "C:\\temp\\x.txt", content: "x" }, ctx });
  assert.equal(floor.decision, "deny");
});

/* ------------------------------------------------------------------- store */

test("store: harness sessions, messages, files and subruns roundtrip and cascade on delete", (t) => {
  const store = tempStore("harness-store");
  t.after(() => store.close());
  const saved = store.upsertHarnessSession({ session_id: "store-1", title: "初稿", preset: "document", state: "idle", settings: { thinking_level: "off", custom: true } });
  assert.equal(saved.title, "初稿");
  assert.equal(saved.settings.custom, true);
  const patched = store.patchHarnessSession("store-1", { title: "修改后", state: "ready", settings: { ...saved.settings, thinking_level: "high" } });
  assert.equal(patched.title, "修改后");
  assert.equal(patched.state, "ready");
  assert.equal(patched.settings.thinking_level, "high");
  assert.equal(patched.preset, "document");
  assert.deepEqual(store.listHarnessSessions().map((row) => row.session_id), ["store-1"]);
  assert.equal(store.patchHarnessSession("missing", { title: "x" }), null);

  const m1 = store.appendHarnessMessage("store-1", { speaker: "user", content: "第一句", kind: "user" });
  const m2 = store.appendHarnessMessage("store-1", { speaker: "assistant", content: "第二句", kind: "assistant", meta: { ms: 12, timeline: [{ type: "text", text: "第二句" }] } });
  assert.deepEqual([m1.seq, m2.seq], [1, 2]);
  assert.equal(m2.meta.ms, 12);
  assert.equal(store.getHarnessSession("store-1").last_message_at, m2.ts);

  store.upsertHarnessFile("store-1", { file_id: "abcd1234", path: "inputs/1-a.txt", description: "附件", tags: ["input"] });
  store.upsertHarnessFile("store-1", { file_id: "abcd1234", path: "inputs/1-a.txt", description: "改名", tags: ["input", "kept"] });
  assert.deepEqual(store.getHarnessFile("store-1", "abcd1234").tags, ["input", "kept"]);
  assert.equal(store.listHarnessFiles("store-1").length, 1);

  store.upsertHarnessSubrun("store-1", { run_id: "sr_aaaaaaaa", tool_call_id: "tc1", agent: "explore", task: "查看", status: "running", events: [] });
  assert.equal(store.getHarnessSubrun("store-1", "sr_aaaaaaaa").status, "running");
  store.upsertHarnessSubrun("store-1", { run_id: "sr_aaaaaaaa", status: "done", result: "完成", usage: { input: 5, output: 2 }, ms: 20, events: [{ type: "tool_start", tool: "ls" }] });
  const run = store.getHarnessSubrun("store-1", "sr_aaaaaaaa");
  assert.equal(run.agent, "explore");
  assert.equal(run.status, "done");
  assert.equal(run.result, "完成");
  assert.deepEqual(run.usage, { input: 5, output: 2 });
  assert.equal(run.ms, 20);
  assert.equal(run.events.length, 1);
  assert.equal(store.listHarnessSubruns("store-1").length, 1);

  store.deleteHarnessSession("store-1");
  assert.equal(store.getHarnessSession("store-1"), null);
  assert.deepEqual(store.listHarnessMessages("store-1"), []);
  assert.deepEqual(store.listHarnessFiles("store-1"), []);
  assert.deepEqual(store.listHarnessSubruns("store-1"), []);
});

/* ---------------------------------------------------------------- lifecycle */

test("HarnessSession lifecycle: queued/running → ready, busy guards, subruns, usage totals, accept", async (t) => {
  const store = tempStore("harness-life");
  const events = new EventBus(store);
  t.after(() => store.close());
  const timelineOf = [];
  let release = null;
  let reviewTurn = false;
  const fakeRunner = (options) => ({
    engine: null,
    run: async ({ onEvent, onArtifactDelivered }) => {
      onEvent({ type: "text_delta", delta: "你好" });
      onEvent({ type: "text_delta", delta: "，世界" });
      onEvent({ type: "text_segment", text: "你好，世界" });
      onEvent({ type: "tool_start", tool: "grep", args: { pattern: "x" }, toolCallId: "t1" });
      onEvent({ type: "tool_end", tool: "grep", toolCallId: "t1", error: false, ms: 12 });
      onEvent({ type: "subagent_started", run_id: "sr_00000001", tool_call_id: "t2", agent: "explore", task: "看看目录", mode: "single" });
      const child = (event) => onEvent({ type: "subagent_activity", run_id: "sr_00000001", tool_call_id: "t2", agent: "explore", event });
      child({ type: "thinking_delta", delta: "核对" });
      child({ type: "thinking_delta", delta: "文件数量" });
      child({ type: "tool_start", tool: "ls" });
      child({ type: "text_delta", delta: "找到了" });
      child({ type: "text_segment", text: "找到了 3 个文件" });
      onEvent({ type: "subagent_finished", run_id: "sr_00000001", tool_call_id: "t2", agent: "explore", task: "看看目录", status: "done", result: "找到了 3 个文件", error: null, usage: { input: 5, output: 3, cacheRead: 1, cacheWrite: 0 }, model: "deepseek-flash", ms: 7, activity: [{ type: "tool_start", tool: "ls" }] });
      onEvent({ type: "tool_end", tool: "subagent", toolCallId: "t2", error: false, ms: 7 });
      if (release) await release;
      // BUG-11 修正后：进入 ready 必须经过正式产物交付（ArtifactManager.deliver）并通知回合回调，
      // 不再依赖旧 filesBefore 新增 file_id 启发式。
      if (reviewTurn) {
        onEvent({ type: "tool_start", tool: "skill_invoke", args: { name: "review" }, toolCallId: "t3" });
        onEvent({ type: "tool_end", tool: "skill_invoke", toolCallId: "t3", error: false, ms: 3 });
        const rec = await options.fileSpace.save({ name: "审阅报告.md", content: "# 审阅报告\n通过。", description: "审阅交付", tags: ["deliverable"], actor: "main" });
        const { ArtifactManager, DELIVER_ACTION_AGENT } = await import("../src/artifacts/index.js");
        const artMgr = new ArtifactManager({ store: options.store });
        const del = artMgr.deliver({ fileSpace: options.fileSpace, fileId: rec.file_id, actor: "main", action: DELIVER_ACTION_AGENT });
        if (del.ok && del.created) {
          onArtifactDelivered?.({ artifact_id: del.artifact.artifact_id, version: del.version.version, file_id: rec.file_id, title: del.artifact.title });
        }
      }
      return {
        text: reviewTurn ? "已按 review 技能完成审阅，报告见附件。" : "你好，世界",
        segments: [reviewTurn ? "已按 review 技能完成审阅，报告见附件。" : "你好，世界"],
        usage: { input: 100, output: 20, cacheRead: 50, cacheWrite: 0 },
        ms: 42,
        model: "deepseek-flash",
        toolsUsed: reviewTurn ? ["grep", "subagent", "skill_invoke"] : ["grep", "subagent"],
        toolCalls: [],
      };
    },
    dispose() {},
  });
  const manager = new HarnessManager({ store, events, engine: null, runnerFactory: fakeRunner });
  const session = manager.create({ session_id: "life-1", title: "Life", preset: "collaborate" });
  const ephemeral = [];
  events.subscribe((evt) => {
    if (evt.ephemeral) ephemeral.push(evt);
  });
  assert.equal(session.state, "idle");
  assert.equal(session.busy, false);
  assert.throws(() => session.accept(), (err) => err.status === 409 && /还未完成执行/.test(err.message));

  const { promise: hold, resolve: unhold } = Promise.withResolvers();
  release = hold;
  const accepted = await session.say({ speaker: "user", content: "整理一下项目" });
  assert.equal(accepted.status, "accepted");
  assert.equal(session.busy, true);
  await assert.rejects(() => session.say({ content: "插队" }), (err) => err.status === 409);
  assert.throws(() => session.accept(), (err) => err.status === 409);
  unhold();
  await session.waitForIdle();
  release = null;

  assert.equal(session.state, "idle");
  assert.equal(session.error, null);
  const snap = session.snapshot();
  assert.deepEqual(snap.messages.map((m) => [m.speaker, m.content]), [["user", "整理一下项目"], ["assistant", "你好，世界"]]);
  const assistant = snap.messages[1];
  assert.equal(assistant.meta.preset, "collaborate");
  assert.equal(assistant.meta.ms, 42);
  assert.deepEqual(assistant.meta.tools_used, ["grep", "subagent"]);
  assert.deepEqual(assistant.meta.timeline, [
    { type: "text", text: "你好，世界" },
    { type: "tool", tool_call_id: "t1", name: "grep", args_preview: "{\"pattern\":\"x\"}", ok: true, ms: 12 },
    { type: "subagent_call", tool_call_id: "t2", name: "subagent", mode: "single", ok: true, ms: 7, subrun_ids: ["sr_00000001"] },
  ]);
  assert.equal(snap.subrun_count, 1);
  assert.equal(snap.subruns[0].run_id, "sr_00000001");
  assert.equal(snap.subruns[0].status, "done");
  assert.equal(snap.subruns[0].result, "找到了 3 个文件");
  assert.deepEqual(snap.subruns[0].usage, { input: 5, output: 3, cacheRead: 1, cacheWrite: 0 });
  assert.equal(snap.usage.turns, 1);
  assert.equal(snap.usage.input, 100);
  assert.equal(snap.usage.output, 20);
  assert.equal(snap.usage.cache_read, 50);
  assert.equal(snap.usage.subagents.runs, 1);
  assert.equal(snap.usage.subagents.input, 5);
  assert.equal(snap.usage.subagents.output, 3);
  assert.equal(snap.usage.subagents.cache_read, 1);
  timelineOf.push(...assistant.meta.timeline);

  // Text deltas are batched into one ephemeral stream frame; turn events are never persisted.
  const streams = ephemeral.filter((evt) => evt.payload.type === "stream");
  assert.equal(streams.length, 3);
  assert.deepEqual(streams.slice(1).map(({payload:p}) => [p.run_id, p.kind, p.delta]), [
    ["sr_00000001", "thinking", "核对文件数量"], ["sr_00000001", "text", "找到了"],
  ]);
  assert.deepEqual(snap.subruns[0].events.map((e) => e.type), ["thinking", "tool_start", "text_segment"]);
  assert.equal(streams[0].seq, null);
  assert.equal(streams[0].ephemeral, true);
  assert.deepEqual(streams[0].payload, { type: "stream", kind: "text", delta: "你好，世界", turn_id: assistant.meta.turn_id });
  assert.ok(ephemeral.some((evt) => evt.payload.type === "tool_start" && evt.payload.tool === "grep"));
  assert.ok(ephemeral.some((evt) => evt.payload.type === "subagent_finished" && evt.payload.run_id === "sr_00000001"));
  assert.ok(ephemeral.every((evt) => evt.topic === "session.life-1.turn_event"));
  const persisted = store.listEvents({ thread_id: "session:life-1" });
  assert.ok(persisted.every((evt) => !evt.topic.endsWith(".turn_event")));
  const topics = persisted.map((evt) => evt.topic.split(".").pop());
  for (const kind of ["created", "message", "turn_started", "turn_completed", "state_changed", "updated"]) {
    assert.ok(topics.includes(kind), `missing persisted session event ${kind}`);
  }

  // 自然对话化：普通回合结束是 idle（保留在最近会话、可继续输入），不进待验收；
  // 只有「明确要求审阅」并交付了产物的回合才进入 ready（审阅队列）。
  assert.throws(() => session.accept(), (err) => err.status === 409 && /还未完成执行/.test(err.message));
  reviewTurn = true;
  await session.say({ content: "请审阅这份材料并给出审阅报告，完成后交付等我验收" });
  await session.waitForIdle();
  reviewTurn = false;
  assert.equal(session.state, "ready");
  assert.equal(session.error, null);
  assert.equal(session.snapshot().files.filter((f) => !f.path.startsWith("inputs/")).length, 1, "审阅回合交付了产物");

  const acceptedSnap = session.accept();
  assert.equal(acceptedSnap.state, "accepted");
  assert.equal(acceptedSnap.settings.workbench.state, "accepted");
  assert.equal(session.accept().state, "accepted");
  assert.equal(store.getHarnessSession("life-1").state, "accepted");

  // Restored sessions keep their messages/subruns; a session stuck in running becomes interrupted.
  store.patchHarnessSession("life-1", { state: "running" });
  const restoredManager = new HarnessManager({ store, events, engine: null });
  await restoredManager.restore();
  const restored = restoredManager.get("life-1");
  assert.equal(restored.state, "interrupted");
  assert.match(restored.error, /服务重启/);
  assert.equal(restored.busy, false);
  assert.equal(restored.messages.length, 4);
  assert.equal(restored.subruns.get("sr_00000001").result, "找到了 3 个文件");
  assert.equal(restored.subruns.get("sr_00000001").events[0].text, "核对文件数量");
  restoredManager.dispose();

  assert.throws(() => manager.create({ preset: "nope" }), /请选择有效的任务方式/);
  const byRequest = manager.create({ request_id: "a".repeat(32), preset: "document" });
  assert.equal(byRequest.session_id, "task-" + "a".repeat(32));
  assert.equal(manager.create({ request_id: "a".repeat(32), preset: "document" }).session_id, byRequest.session_id);
  const deleted = manager.delete(byRequest.session_id);
  assert.equal(deleted.ok, true);
  assert.equal(manager.get(byRequest.session_id), null);
  assert.equal(store.getHarnessSession(byRequest.session_id), null);
  assert.ok(store.listEvents({ thread_id: "session:" + byRequest.session_id }).some((evt) => evt.topic.endsWith(".deleted")));
  manager.dispose();
});

test("HarnessSession failure, abort and watchdog outcomes", async (t) => {
  const store = tempStore("harness-outcomes");
  const events = new EventBus(store);
  t.after(() => store.close());

  // Failure → attention with the error persisted on the assistant message.
  const failing = new HarnessManager({
    store, events, engine: null,
    runnerFactory: () => ({ engine: null, run: async () => ({ error: "上游返回 500", text: "做到一半", toolsUsed: [], segments: [] }), dispose() {} }),
  });
  const failSession = failing.create({ session_id: "out-fail", preset: "collaborate" });
  await failSession.say({ content: "触发失败" });
  await failSession.waitForIdle();
  assert.equal(failSession.state, "attention");
  assert.equal(failSession.error, "上游返回 500");
  const failSnap = failSession.snapshot();
  assert.equal(failSnap.messages.at(-1).content, "做到一半");
  assert.equal(failSnap.messages.at(-1).meta.error, "上游返回 500");
  assert.throws(() => failSession.accept(), (err) => err.status === 409);
  failing.dispose();

  // Manual abort → 主动停止不记失败（自然对话化 §03）：状态是 idle，停止原因留在消息 meta。
  const { promise: started, resolve: signalStarted } = Promise.withResolvers();
  const aborting = new HarnessManager({
    store, events, engine: null,
    runnerFactory: () => ({
      engine: null,
      run: ({ signal }) => new Promise((resolve) => {
        signalStarted(signal);
        signal.addEventListener("abort", () => resolve({ aborted: true, text: "部分输出", toolsUsed: [] }), { once: true });
      }),
      dispose() {},
    }),
  });
  const abortSession = aborting.create({ session_id: "out-abort", preset: "collaborate" });
  await abortSession.say({ content: "会被停止" });
  const signal = await started;
  assert.equal(abortSession.abort(), true);
  assert.equal(abortSession.abort(), false, "aborting twice is a no-op");
  await abortSession.waitForIdle();
  assert.equal(signal.aborted, true);
  assert.equal(abortSession.state, "idle");
  assert.equal(abortSession.error, null, "主动停止不把会话标成异常");
  const abortMsg = abortSession.snapshot().messages.at(-1);
  assert.equal(abortMsg.meta.aborted, true);
  assert.match(abortMsg.meta.error, /已手动停止/);
  assert.equal(abortMsg.content, "部分输出");
  aborting.dispose();

  // Idle watchdog → attention（超时是异常，给出失败原因）。
  // No model socket is present in this runner. Observe the armed watchdog
  // through the actual run signal and advance its configured minimum deadline.
  t.mock.timers.enable({ apis: ["setTimeout"] });
  const slowStarted = Promise.withResolvers();
  const slow = new HarnessManager({
    store, events, engine: null,
    runnerFactory: () => ({
      engine: null,
      run: ({ signal }) => new Promise((resolve) => {
        signal.addEventListener("abort", () => resolve({ aborted: true, text: "", toolsUsed: [] }), { once: true });
        slowStarted.resolve(signal);
      }),
      dispose() {},
    }),
  });
  const slowSession = slow.create({ session_id: "out-slow", preset: "collaborate", settings: { watchdog_timeout_ms: 60 } });
  await slowSession.say({ content: "很慢的任务" });
  const slowSignal = await slowStarted.promise;
  t.mock.timers.tick(999);
  assert.equal(slowSignal.aborted, false, "watchdog must not fire before its 1 s minimum");
  t.mock.timers.tick(1);
  assert.equal(slowSignal.aborted, true);
  await slowSession.waitForIdle();
  assert.equal(slowSession.state, "attention");
  assert.match(slowSession.snapshot().messages.at(-1).meta.error, /执行超时/);
  slow.dispose();
});

/* ------------------------------------------------- real kernel integration (offline) */

test("real kernel session (mocked LLM): main harness delegates parallel explore subagents, aggregates results and persists timeline", { timeout: 30000 }, async (t) => {
  const modelId = "deepseek-flash";
  const engine = await createEngine({
    provider: "deepseek",
    apiKey: "test-key-not-real",
    defaultModel: modelId,
    fetchImpl: async () => ({ ok: true, status: 200, json: async () => ({ data: [{ id: modelId }] }) }),
  });
  const store = tempStore("harness-pi");
  const events = new EventBus(store);
  const manager = new HarnessManager({ store, events, engine });
  t.after(() => {
    manager.dispose();
    store.close();
    closeKernelStores();
  });

  const calls = [];
  const childToolSets = [];
  const parentToolSets = [];
  const origFetch = globalThis.fetch;
  globalThis.fetch = async (target, options) => {
    if (options?.method === "GET" || !String(target).includes("/chat/completions")) return origFetch(target, options);
    const body = JSON.parse(options.body);
    const sys = String(body.messages?.find((m) => m.role === "system")?.content || "");
    const isChild = sys.includes("你是 AgentFusion 的子代理，在隔离的上下文窗口中运行");
    const toolNames = (body.tools || []).map((tool) => tool.function?.name);
    const hasToolResult = (body.messages || []).some((m) => m.role === "tool");
    calls.push({ isChild, hasToolResult });
    if (isChild) {
      childToolSets.push(toolNames);
      assert.match(sys, /只读侦察子代理（explore）/);
      assert.doesNotMatch(sys, /# 子代理（subagent）/);
    } else {
      parentToolSets.push(toolNames);
      assert.match(sys, /你是 AgentFusion 的主代理（单一 harness）/);
    }
    const chunk = { id: "chatcmpl-test", object: "chat.completion.chunk", created: 0, model: modelId };
    const frame = (delta, finish_reason) => "data: " + JSON.stringify({ ...chunk, choices: [{ index: 0, delta, finish_reason }] }) + "\n\n";
    let payload;
    if (isChild) {
      payload = !hasToolResult
        ? frame({ role: "assistant", content: "我先看一下目录。", tool_calls: [{ index: 0, id: "child_tc_1", type: "function", function: { name: "ls", arguments: JSON.stringify({ path: "." }) } }] }, null) + frame({}, "tool_calls")
        : frame({ role: "assistant", content: "## 结论\n目录已列出，子代理完成。" }, null) + frame({}, "stop");
    } else {
      payload = !hasToolResult
        ? frame({ role: "assistant", content: "让我派两个子代理并行探查。", tool_calls: [{ index: 0, id: "tc_parent_1", type: "function", function: { name: "subagent", arguments: JSON.stringify({ tasks: [{ agent: "explore", task: "列出当前工作区" }, { agent: "explore", task: "再查一遍" }] }) } }] }, null) + frame({}, "tool_calls")
        : frame({ role: "assistant", content: "主代理汇总完成。" }, null) + frame({}, "stop");
    }
    return new Response(payload + "data: [DONE]\n\n", { headers: { "content-type": "text/event-stream" } });
  };
  t.after(() => { globalThis.fetch = origFetch; });

  const ephemeral = [];
  events.subscribe((evt) => { if (evt.ephemeral) ephemeral.push(evt.payload); });
  const session = manager.create({ session_id: "pi-1", title: "PI 集成", preset: "collaborate" });
  await session.say({ content: "帮我并行检查这个项目" });
  await session.waitForIdle();

  const snap = session.snapshot();
  // 自然对话化：多步委派回合没有交付产物也不是「明确要求审阅」→ 回到正常会话（idle）。
  assert.equal(snap.state, "idle", snap.error || "");
  assert.equal(snap.error, null);
  const assistant = snap.messages.at(-1);
  assert.equal(assistant.speaker, "assistant");
  assert.equal(assistant.content, "让我派两个子代理并行探查。\n\n主代理汇总完成。");
  assert.equal(assistant.meta.tools_used.includes("subagent"), true);
  const subagentCalls = assistant.meta.timeline.filter((item) => item.type === "subagent_call");
  assert.equal(subagentCalls.length, 1);
  assert.equal(subagentCalls[0].mode, "parallel");
  assert.equal(subagentCalls[0].ok, true);
  assert.equal(subagentCalls[0].subrun_ids.length, 2);
  assert.deepEqual(snap.subruns.map((run) => run.agent), ["explore", "explore"]);
  assert.ok(snap.subruns.every((run) => run.status === "done"));
  assert.ok(snap.subruns.every((run) => /目录已列出，子代理完成。/.test(run.result)));
  assert.ok(snap.subruns.every((run) => run.events.some((evt) => evt.type === "tool_start" && evt.tool === "ls")));
  assert.ok(snap.usage.subagents.runs === 2);
  // The mocked stream carries no usage payload; child runs still record a normalized usage object.
  assert.ok(snap.subruns.every((run) => run.usage && typeof run.usage.input === "number" && typeof run.usage.output === "number"));

  // Main and child tool surfaces are both enforced at the kernel session level.
  assert.ok(parentToolSets.length >= 2 && parentToolSets.every((names) => names.includes("subagent")));
  assert.equal(childToolSets.length, 4, "two children x (tool call + final answer)");
  for (const names of childToolSets) {
    assert.ok(!names.includes("subagent"));
    for (const name of names) assert.ok(getAgent("explore").tools.includes(name), `child exposed unexpected tool ${name}`);
    assert.ok(!names.some((name) => /^(?:write|edit|bash|powershell)$/.test(name)));
  }

  // Live stream carried child output to the UI; the event log stayed free of ephemeral frames.
  assert.ok(ephemeral.some((payload) => payload.type === "subagent_started" && payload.agent === "explore"));
  assert.ok(ephemeral.some((payload) => payload.type === "stream" && payload.run_id && payload.delta.includes("子代理完成")));
  const persisted = store.listEvents({ thread_id: "session:pi-1" });
  const topics = persisted.map((evt) => evt.topic);
  for (const topic of ["harness.main.turn_started", "harness.main.request_usage", "harness.main.tool_invoked", "harness.main.tool_result"]) {
    assert.ok(topics.includes(topic), `missing persisted event ${topic}`);
  }
  assert.ok(topics.includes("harness.main.tool_invoked"));
  const subInvoked = persisted.find((evt) => evt.topic === "harness.main.tool_invoked" && evt.payload.tool === "subagent");
  assert.ok(subInvoked, "subagent tool call is persisted as a tool_invoked event");
  // P6: child jobs are durable kernel tasks (`kernel_tasks`) on their own
  // `task:<id>` kernel sessions — the runner no longer publishes `harness.sr_*`
  // events, and every child tool call lives in its task session instead.
  assert.equal(persisted.filter((evt) => /^harness\.sr_/.test(evt.topic)).length, 0, "child runs are kernel tasks, not runner-published subagent events");
  const taskStore = new TaskStore({ dbPath: kernelDbPath() });
  try {
    const tasks = taskStore.listTasks({ status: "completed" });
    assert.equal(tasks.length, 2, "two completed kernel_tasks rows for the parallel explore children");
    assert.ok(tasks.every((task) => task.lane === "explore"));
    assert.ok(tasks.every((task) => String(task.sessionId).startsWith("task:")));
  } finally {
    taskStore.close();
  }
  const kernelInspect = new SessionStore({ dbPath: kernelDbPath() });
  try {
    for (const run of snap.subruns) {
      const taskSession = `task:${run.run_id}`;
      assert.ok(kernelInspect.getSession(taskSession), `task session exists for ${run.run_id}`);
      const messages = kernelInspect
        .getBranch(taskSession)
        .filter((entry) => entry.kind === "message")
        .map((entry) => entry.payload.message);
      assert.ok(messages.some((message) => message.role === "tool" && message.toolName === "ls"), "child tool calls are attributed to the task session");
      assert.ok(messages.some((message) => message.role === "assistant"), "child assistant output is stored in the task session");
    }
  } finally {
    kernelInspect.close();
  }
  assert.ok(persisted.some((evt) => evt.topic === "harness.main.tool_result" && evt.payload.tool === "subagent"));

  // 自然对话化：idle 状态没有可验收的交付，accept 拒绝；用户可直接继续对话。
  assert.throws(() => session.accept(), (err) => err.status === 409);
  assert.equal(calls.filter((call) => call.isChild).length >= 4, true);
});

test("manager delete 关闭该会话专属的浏览器会话（${id}-main）", async (t) => {
  const store = tempStore("harness-delete-browser");
  const events = new EventBus(store);
  t.after(() => store.close());
  const closed = [];
  const manager = new HarnessManager({
    store, events, engine: null,
    automation: { browser: { close: async (name) => { closed.push(name); return { closed: true }; } } },
  });
  const session = manager.create({ session_id: "del-browser-1", preset: "collaborate", settings: { allow_browser: true } });
  const report = manager.delete(session.session_id, { artifactsMode: "detach" });
  assert.equal(report.ok, true);
  // sessionKey 与 runner.js 挂载处的 `${sessionId}-main` 一致；fire-and-forget 也得等到。
  await new Promise((r) => setImmediate(r));
  assert.deepEqual(closed, ["af-del-browser-1-main"]);

  // 没有 automation / 浏览器依赖时删除照常（不抛错）。
  const bare = new HarnessManager({ store, events, engine: null });
  const bareSession = bare.create({ session_id: "del-browser-2", preset: "collaborate" });
  assert.equal(bare.delete(bareSession.session_id, { artifactsMode: "detach" }).ok, true);
  manager.dispose();
  bare.dispose();
});

test("manager 默认按需提供浏览器，显式禁用仍然有效", (t) => {
  const store = tempStore("harness-create-allow-browser");
  const events = new EventBus(store);
  t.after(() => store.close());
  const manager = new HarnessManager({ store, events, engine: null });

  // 非 operate 预设 + 显式开关：settings 展开覆盖预设默认（manager.js:219）。
  const on = manager.create({ session_id: "allow-browser-1", preset: "collaborate", settings: { allow_browser: true } });
  assert.equal(on.settings.allow_browser, true);
  const auto = manager.create({ session_id: "default-browser" });
  assert.equal(auto.settings.allow_browser, true);
  const off = manager.create({ session_id: "allow-browser-2", preset: "collaborate", settings: { allow_browser: false } });
  assert.equal(off.settings.allow_browser, false);
  // operate 预设自身授权。
  const viaPreset = manager.create({ session_id: "allow-browser-3", preset: "operate" });
  assert.equal(viaPreset.settings.allow_browser, true);
  // 存量库恢复后开关仍在（重启不丢授权）。
  const restored = manager.get("allow-browser-1");
  assert.equal(restored.settings.allow_browser, true);
  manager.dispose();
});

test("Real kernel: ask_user resumes the same turn, then Plan approval activates Goal and browser tools", { timeout: 15000 }, async t => {
  const modelId = "deepseek-flash";
  const engine = await createEngine({
    provider: "deepseek", apiKey: "offline-test", defaultModel: modelId,
    fetchImpl: async () => ({ ok: true, status: 200, json: async () => ({ data: [{ id: modelId }] }) }),
  });
  const store = tempStore("ask-kernel");
  const events = new EventBus(store);
  const manager = new HarnessManager({ store, events, engine, approval: createApproval({ store }),
    approvalTimeoutMs: 4000, automation: { browser: {} } });
  t.after(() => { manager.dispose(); store.close(); closeKernelStores(); });
  const calls = [];
  const frames = [
    ["ask_user", { question: "使用哪个目录？", options: ["甲", "乙"] }],
    ["task_file_save", { name: "计划.md", content: "# 计划\n核对乙目录下的文件并报告结果。", deliver: true }],
    "计划待批准。",
    ["task_file_save", { name: "结果.md", content: "# 结果\n已核对文件，验收通过。", deliver: true }],
    "达标进度已核对。",
  ];
  t.mock.method(globalThis, "fetch", async (target, opts) => {
    assert.match(String(target), /chat\/completions/);
    const req = JSON.parse(opts.body);
    calls.push({ names: req.tools.map(tool => tool.function.name), messages: req.messages });
    const next = frames.shift();
    const tool = Array.isArray(next);
    const delta = tool ? { role: "assistant", tool_calls: [
      { index: 0, id: "call_" + calls.length, type: "function", function: { name: next[0], arguments: JSON.stringify(next[1]) } },
    ] } : { role: "assistant", content: next || "停止" };
    const chunk = (delta, finish_reason) => "data: " + JSON.stringify({ id: "test", object: "chat.completion.chunk", model: modelId,
      choices: [{ index: 0, delta, finish_reason }] }) + "\n\n";
    return new Response(chunk(delta, null) + chunk({}, tool ? "tool_calls" : "stop") + "data: [DONE]\n\n",
      { headers: { "content-type": "text/event-stream" } });
  });
  const session = manager.create({ session_id: "interactive-kernel",
    settings: { plan_mode: true, goal_mode: true } });
  events.subscribe(event => {
    if (event.topic.endsWith(".ask_requested")) session.answerAsk(event.payload.id, "乙");
  });
  await session.say({ content: "核对目录" });
  await session.waitForIdle();
  assert.equal(session.state, "ready", session.error);
  assert.ok(calls[0].names.includes("ask_user"));
  assert.ok(!calls[0].names.includes("browser_open"));
  assert.ok(calls[1].messages.some(m => m.role === "tool" && JSON.stringify(m.content).includes("用户的回答：乙")));
  await session.say({ content: "执行", approvePlan: session.summary().pending_review });
  await session.waitForIdle();
  assert.equal(session.state, "ready", session.error);
  assert.equal(session.summary().plan_pending, false);
  assert.ok(calls[3].names.includes("browser_open"));
  assert.ok(calls[3].messages.some(m => m.role === "system" && m.content.includes("达标进度")));
  assert.equal(frames.length, 0);
});
