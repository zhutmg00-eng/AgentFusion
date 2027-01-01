/**
 * HTTP API tests for the single-harness surface: /api/presets, /api/agents,
 * /api/sessions* (CRUD, messages, abort, accept, files, artifacts, context),
 * restart restore, and session_id aliases on approvals / memory.
 * Group-chat endpoints (rooms / dms / workbench tasks / bots / avatars) are gone.
 */
import "./_helpers/env.mjs";
import assert from "node:assert/strict";
import { test } from "node:test";
import { startServer } from "../src/api/server.js";

function client(server) {
  return async (path, method = "GET", body) => {
    const response = await fetch(server.url + path, {
      method,
      ...(body !== undefined ? { headers: { "Content-Type": "application/json" }, body: JSON.stringify(body) } : {}),
    });
    let json = null;
    try { json = await response.json(); } catch { /* non-JSON */ }
    return { status: response.status, json };
  };
}

function installFakeRunner(server, result = {}) {
  const create = server.app.harness.create.bind(server.app.harness);
  server.app.harness.create = (input) => {
    const session = create(input);
    session.ensureRunner = () => ({
      engine: session.engine,
      run: async () => ({
        text: "答复内容",
        segments: ["答复内容"],
        usage: { input: 10, output: 5, cacheRead: 2, cacheWrite: 0 },
        ms: 12,
        model: "deepseek-flash",
        toolsUsed: [],
        toolCalls: [],
        ...result,
      }),
      dispose() {},
    });
    return session;
  };
}

test("catalog and health expose the single-harness surface and removed group-chat endpoints are gone", async (t) => {
  const server = await startServer({ host: "127.0.0.1", port: 0, skipGateway: true });
  t.after(() => server.close());
  const http = client(server);

  const presets = await http("/api/presets");
  assert.equal(presets.status, 200);
  assert.equal(presets.json.default_preset, "collaborate");
  assert.deepEqual(presets.json.presets.map((preset) => preset.key), ["collaborate", "document", "review", "research", "plan", "goal", "operate"]);
  for (const preset of presets.json.presets) {
    assert.ok(preset.label && preset.tagline && preset.description);
    assert.equal(typeof preset.read_only, "boolean");
    assert.equal(typeof preset.allow_subagents, "boolean");
  }

  const agents = await http("/api/agents");
  assert.equal(agents.status, 200);
  const byName = Object.fromEntries(agents.json.agents.map((agent) => [agent.name, agent]));
  assert.deepEqual(Object.keys(byName).sort(), ["explore", "researcher", "reviewer", "worker"]);
  assert.equal(byName.worker.read_only, false);
  assert.equal(byName.worker.tools, "all");
  assert.equal(byName.explore.read_only, true);
  assert.ok(Array.isArray(byName.explore.tools) && byName.explore.tools.includes("read"));
  assert.equal(byName.explore.source, "builtin");
  assert.equal(byName.explore.body, undefined, "agent prompt bodies are not exposed over HTTP");

  const health = await http("/api/health");
  assert.equal(health.status, 200);
  assert.equal(health.json.status, "ok");
  assert.equal(health.json.wiring.harness, "ok");
  assert.equal(health.json.sessions, 0);
  assert.equal(health.json.agents, 4);
  assert.equal(health.json.presets, 7);
  for (const legacy of ["rooms", "bots", "dms"]) assert.equal(Object.hasOwn(health.json, legacy), false, `health should not expose ${legacy}`);
  assert.equal(Object.hasOwn(health.json.wiring, "rooms"), false);
  assert.equal(Object.hasOwn(health.json.wiring, "chief"), false);

  // Removed group-chat product surfaces.
  for (const [method, route] of [
    ["GET", "/api/rooms"],
    ["POST", "/api/rooms"],
    ["GET", "/api/rooms/abc"],
    ["GET", "/api/rooms/abc/messages"],
    ["POST", "/api/rooms/abc/say"],
    ["GET", "/api/dms"],
    ["PUT", "/api/dm/coder"],
    ["POST", "/api/workbench/tasks"],
    ["GET", "/api/workbench/tasks"],
    ["GET", "/api/bots"],
    ["GET", "/api/avatars"],
    ["POST", "/api/task"],
  ]) {
    const res = await http(route, method, method === "GET" ? undefined : {});
    assert.equal(res.status, 404, `${method} ${route} should be removed`);
  }
});

test("long Markdown drafts persist verbatim, work with three inputs and stay separate across turns", async (t) => {
  const server = await startServer({ host: "127.0.0.1", port: 0, skipGateway: true });
  const requestId = "abcde0123456789f".repeat(2);
  t.after(async () => {
    server.app.harness.delete("task-" + requestId);
    await server.close();
  });
  const http = client(server);
  installFakeRunner(server);
  const source = "  整理文档。\r\n" + "中文🌙\n".repeat(11000) + "  \n";
  const body = {
    request_id: requestId,
    markdown_input: source,
    inputs: ["a.txt", "b.md", "c.log"].map(name => ({ name, content: "资料" })),
  };
  for (const markdown_input of ["  ", {}, "x".repeat(2_000_001)]) {
    assert.equal((await http("/api/sessions", "POST", { markdown_input })).status, 400);
  }
  // An unsuccessful initial save must not turn the retry into a false 200.
  const create = server.app.harness.create;
  server.app.harness.create = input => {
    const session = create(input);
    const save = session.fileSpace.save.bind(session.fileSpace);
    session.fileSpace.save = async options => {
      if (options.name.endsWith("/长文本.md")) {
        session.fileSpace.save = save;
        throw Object.assign(new Error("write failed"), {status: 500});
      }
      return save(options);
    };
    return session;
  };
  assert.equal((await http("/api/sessions", "POST", body)).status, 500);
  const created = await http("/api/sessions", "POST", body);
  assert.equal(created.status, 201);
  const session = server.app.harness.get(created.json.session_id);
  await session.waitForIdle();
  assert.equal(created.json.title, "整理文档");
  assert.equal(created.json.files.length, 4);
  const file = created.json.files.find(f => f.name === "长文本.md");
  assert.deepEqual(file.tags, ["input"]);
  assert.ok(session.fileSpace.read({fileId: file.file_id}).content === source);
  assert.ok(created.json.messages[0].content.includes(file.file_id));
  assert.ok(created.json.messages[0].content.length < 100);
  const duplicate = await http("/api/sessions", "POST", body);
  assert.equal(duplicate.status, 200);
  assert.equal(duplicate.json.files.length, 4);

  const route = `/api/sessions/${session.session_id}/messages`;
  const followUp = { content: "提取要点", markdown_input: "# 新一轮\n" + source };
  let instruction;
  const runner = session.ensureRunner();
  session.ensureRunner = () => ({
    ...runner, run: async input => {
      instruction = input.prompt;
      return runner.run(input);
    },
  });
  assert.equal((await http(route, "POST", { markdown_input: 12 })).status, 400);
  assert.equal((await http(route, "POST", followUp)).status, 202);
  await session.waitForIdle();
  const next = session.filesView().find(f => f.name === file.name && f.file_id !== file.file_id);
  assert.ok(session.fileSpace.read({fileId: next.file_id}).content === followUp.markdown_input);
  assert.ok(session.fileSpace.read({fileId: file.file_id}).content === source);
  assert.ok(instruction.includes(next.file_id) && instruction.includes("提取要点") && instruction.includes("task_file_read"));
  assert.ok(!instruction.includes(source));

  // A pending save reserves the turn before yielding.
  const pending = session.say({markdown: source});
  await assert.rejects(session.say({content: "重复", markdown: source}), {status: 409});
  await pending;
  await session.waitForIdle();
  assert.equal(session.filesView().length, 6);
});

test("sessions API: validation, create/dedupe, live turn, files, artifacts, messages, accept and delete", { timeout: 20000 }, async (t) => {
  const server = await startServer({ host: "127.0.0.1", port: 0, skipGateway: true });
  t.after(() => server.close());
  installFakeRunner(server);
  const http = client(server);

  const requestId = "0123456789abcdef0123456789abcdef";
  const base = {
    request_id: requestId,
    preset: "document",
    prompt: "撰写项目说明。\n更多细节",
    inputs: [{ name: "项目.txt", content: "项目名称：松枝。" }],
  };
  assert.equal((await http("/api/sessions", "POST", { preset: "document" })).status, 400);
  assert.equal((await http("/api/sessions", "POST", { prompt: "x".repeat(16001) })).status, 400);
  assert.equal((await http("/api/sessions", "POST", { prompt: "ok", preset: "ghost" })).status, 400);
  assert.equal((await http("/api/sessions", "POST", { prompt: "ok", preset: "ghost", allow_empty: true })).status, 400, "an explicit invalid preset is never ignored");
  assert.equal((await http("/api/sessions", "POST", { prompt: "ok", request_id: "not-hex" })).status, 400);
  assert.equal((await http("/api/sessions", "POST", { prompt: "ok", thinking_level: "turbo" })).status, 400);
  assert.equal((await http("/api/sessions", "POST", { prompt: "ok", project_id: "missing" })).status, 400);
  assert.equal((await http("/api/sessions", "POST", { prompt: "ok", inputs: [{ name: "a.exe", content: "x" }] })).status, 400);
  assert.equal((await http("/api/sessions", "POST", { prompt: "ok", inputs: [{ name: "a/b.txt", content: "x" }] })).status, 400);
  assert.equal((await http("/api/sessions", "POST", { prompt: "ok", inputs: [{ name: "a.txt", content: "y".repeat(102401) }] })).status, 400);
  assert.equal((await http("/api/sessions", "POST", { prompt: "ok", inputs: Array.from({ length: 4 }, (_, i) => ({ name: `f${i}.txt`, content: "x" })) })).status, 400);

  const created = await http("/api/sessions", "POST", base);
  assert.equal(created.status, 201);
  const sessionId = created.json.session_id;
  assert.equal(sessionId, "task-" + requestId);
  assert.equal(created.json.title, "撰写项目说明");
  assert.equal(created.json.preset, "document");
  assert.equal(created.json.preset_label, "文档交付");
  assert.equal(created.json.project_id, server.app.store.getActiveProjectId(), "sessions bind the active project when none is specified");
  assert.deepEqual(created.json.subagents, { enabled: true, allowed: ["explore", "researcher", "reviewer"] });

  const session = server.app.harness.get(sessionId);
  await session.waitForIdle();
  const settled = await http(`/api/sessions/${sessionId}`);
  assert.equal(settled.status, 200);
  // 新语义（01-natural-dialog §03）：普通回合完成后停在 idle，不进待验收。
  assert.equal(settled.json.state, "idle");
  assert.equal(settled.json.busy, false);
  assert.deepEqual(settled.json.messages.map((m) => [m.speaker, m.content]), [["user", "撰写项目说明。\n更多细节"], ["assistant", "答复内容"]]);
  assert.equal(settled.json.messages[1].meta.usage.input, 10);
  assert.equal(settled.json.messages[1].meta.ms, 12);
  assert.equal(settled.json.usage.turns, 1);
  assert.equal(settled.json.usage.input, 10);
  assert.equal(settled.json.file_count, 1);

  // Aggregate stats / context report the single-harness counts.
  const stats = await http("/api/stats");
  assert.equal(stats.status, 200);
  assert.equal(stats.json.counts.sessions, 1);
  assert.equal(stats.json.counts.sessions_by_state.idle, 1);
  assert.equal(stats.json.counts.subruns, 0);
  assert.equal(stats.json.counts.agents, 4);
  assert.ok(stats.json.tokens.prompt >= 10);
  const aggregateContext = await http("/api/context");
  assert.equal(aggregateContext.status, 200);

  // Duplicate request_id returns the existing session (200) without appending a message.
  const duplicate = await http("/api/sessions", "POST", base);
  assert.equal(duplicate.status, 200);
  assert.equal(duplicate.json.session_id, sessionId);
  assert.equal(duplicate.json.messages.length, 2);

  // Empty prompt is allowed for a blank task, with an explicit session id.
  const blank = await http("/api/sessions", "POST", { session_id: "blank_task-1", preset: "document", allow_empty: true });
  assert.equal(blank.status, 201);
  assert.equal(blank.json.session_id, "blank_task-1");
  assert.equal(blank.json.title, "文档交付");
  assert.equal(blank.json.messages.length, 0);
  assert.equal(blank.json.state, "idle");
  assert.equal((await http("/api/sessions", "POST", { session_id: "bad id!", preset: "document", allow_empty: true })).status, 201, "invalid session_id falls back to a generated id");

  const list = await http("/api/sessions");
  assert.equal(list.status, 200);
  const ids = list.json.sessions.map((item) => item.session_id);
  assert.ok(ids.includes(sessionId));
  assert.ok(ids.includes("blank_task-1"));
  const summary = list.json.sessions.find((item) => item.session_id === sessionId);
  assert.equal(summary.state, "idle");
  assert.equal(summary.preset, "document");
  assert.equal(summary.file_count, 1);
  assert.equal(summary.last_speaker, "assistant");
  assert.match(summary.last_preview, /答复内容/);
  assert.equal(list.json.active_project_id, server.app.store.getActiveProjectId());
  assert.deepEqual((await http("/api/sessions?project_id=missing")).json.sessions, []);

  // Rename + settings patch.
  const patched = await http(`/api/sessions/${sessionId}`, "PATCH", { title: "改名后的任务", settings: { thinking_level: "high", subagents_enabled: false } });
  assert.equal(patched.status, 200);
  assert.equal(patched.json.title, "改名后的任务");
  assert.equal(patched.json.settings.thinking_level, "high");
  assert.equal(patched.json.settings.subagents_enabled, false);
  assert.equal(session._runner, null, "settings patch resets the cached runner");

  // Inputs: preview, list, delete; missing ids are 404.
  const files = await http(`/api/sessions/${sessionId}/files`);
  assert.equal(files.status, 200);
  assert.equal(files.json.files.length, 1);
  const inputFile = files.json.files[0];
  assert.equal(inputFile.path, "inputs/1-项目.txt");
  assert.deepEqual(inputFile.tags, ["input"]);
  const preview = await http(`/api/sessions/${sessionId}/files/${inputFile.file_id}`);
  assert.equal(preview.status, 200);
  assert.equal(preview.json.path, "inputs/1-项目.txt");
  assert.equal(preview.json.content, "项目名称：松枝。");
  assert.equal(preview.json.binary, false);
  assert.equal((await http(`/api/sessions/${sessionId}/files/deadbeef`)).status, 404);
  const removed = await http(`/api/sessions/${sessionId}/files/${inputFile.file_id}`, "DELETE");
  assert.equal(removed.status, 200);
  assert.equal(removed.json.file_id, inputFile.file_id);
  assert.deepEqual((await http(`/api/sessions/${sessionId}/files`)).json.files, []);
  assert.equal((await http(`/api/sessions/${sessionId}/files/${inputFile.file_id}`)).status, 404);

  // Deliverables: artifacts download as attachments with an encoded filename.
  const output = await session.fileSpace.save({ name: "报告.md", content: "# 报告\n\n正文", description: "交付物", tags: ["deliverable"] });
  const download = await fetch(`${server.url}/api/sessions/${sessionId}/artifacts/${output.file_id}/download?session_id=${sessionId}`);
  assert.equal(download.status, 200);
  assert.equal(download.headers.get("content-type"), "application/octet-stream");
  assert.match(download.headers.get("content-disposition"), /attachment; filename\*=UTF-8''%E6%8A%A5%E5%91%8A\.md/);
  assert.equal(await download.text(), "# 报告\n\n正文");
  assert.equal((await http(`/api/sessions/${sessionId}/artifacts/deadbeef/download`)).status, 404);

  // Context report is session-scoped.
  const context = await http(`/api/sessions/${sessionId}/context`);
  assert.equal(context.status, 200);
  assert.equal(context.json.session_id, sessionId);
  assert.equal(context.json.source, "unavailable");
  assert.equal(context.json.event_limit, 1000);
  assert.equal(context.json.cache.requests, 0);
  assert.equal((await http("/api/sessions/no-such-session/context")).status, 404);

  // Follow-up turn + accept flow.
  assert.equal((await http(`/api/sessions/${sessionId}/messages`, "POST", { content: "   " })).status, 400);
  assert.equal((await http(`/api/sessions/${sessionId}/messages`, "POST", { content: "x", thinking_level: "turbo" })).status, 400);
  const followUp = await http(`/api/sessions/${sessionId}/messages`, "POST", { content: "再来一次", thinking_level: "low" });
  assert.equal(followUp.status, 202);
  assert.equal(followUp.json.status, "accepted");
  assert.equal(followUp.json.session_id, sessionId);
  await session.waitForIdle();
  const afterFollowUp = await http(`/api/sessions/${sessionId}`);
  assert.equal(afterFollowUp.json.state, "idle");
  assert.deepEqual(afterFollowUp.json.messages.map((m) => m.speaker), ["user", "assistant", "user", "assistant"]);
  assert.equal(afterFollowUp.json.usage.turns, 2);

  const steerPath = `/api/sessions/${sessionId}/steer`;
  assert.equal((await http(steerPath, "POST", { content: "迟到", turn_id: "stale" })).status, 409);
  assert.equal((await http(steerPath, "POST", { content: " " })).status, 400);
  assert.deepEqual((await http(`/api/sessions/${sessionId}/abort`, "POST", {})).json, { ok: true, session_id: sessionId, aborted: false });
  assert.deepEqual((await http(`/api/sessions/${sessionId}/abort`, "POST", { turn_id: "stale-turn" })).json, { ok: true, session_id: sessionId, aborted: false });

  // 新语义：未明确请求审阅的会话停在 idle，验收被 409 拒绝（不自动确认交付）；
  // ready→accepted 的完整验收链路由 workbench_tasks 的「请审阅」场景覆盖。
  assert.equal((await http(`/api/sessions/${sessionId}/accept`, "POST")).status, 409);
  assert.equal((await http("/api/sessions/no-such-session/accept", "POST")).status, 404);

  const deleted = await http(`/api/sessions/${sessionId}`, "DELETE");
  assert.equal(deleted.status, 200);
  assert.deepEqual(deleted.json, { ok: true, session_id: sessionId });
  assert.equal((await http(`/api/sessions/${sessionId}`)).status, 404);
  assert.equal((await http(`/api/sessions/${sessionId}/files`)).status, 404);
  assert.equal((await http(`/api/sessions/${sessionId}/accept`, "POST")).status, 404);
  assert.equal(server.app.store.getHarnessSession(sessionId), null);
  assert.ok(!(await http("/api/sessions")).json.sessions.some((item) => item.session_id === sessionId));
  assert.equal((await http("/api/sessions/blank_task-1/accept", "POST")).status, 409, "idle sessions cannot be accepted");
});

test("restart restores sessions (running → interrupted) and approvals/memory accept session_id aliases", { timeout: 20000 }, async (t) => {
  const start = () => startServer({ host: "127.0.0.1", port: 0, skipGateway: true });
  let server = await start();
  t.after(() => server.close());
  installFakeRunner(server);
  let http = client(server);

  const created = await http("/api/sessions", "POST", { session_id: "keep-1", preset: "collaborate", prompt: "第一项任务" });
  assert.equal(created.status, 201);
  await server.app.harness.get("keep-1").waitForIdle();
  const stuck = server.app.harness.create({ session_id: "stuck-1", title: "被中断的任务", preset: "collaborate" });
  server.app.store.patchHarnessSession(stuck.session_id, { state: "running" });

  // Approvals: pending requests and mode overrides are keyed by session_id.
  const pending = server.app.approval.request({ tool: "bash", input: { command: "npm install left-pad" }, ctx: { roomId: "sess-x", botId: "main" } });
  assert.equal(pending.status, "pending");
  const otherPending = server.app.approval.request({ tool: "bash", input: { command: "npm install right-pad" }, ctx: { roomId: "sess-y", botId: "main" } });
  assert.equal(otherPending.status, "pending");
  const listedApprovals = await http("/api/approvals?session_id=sess-x");
  assert.equal(listedApprovals.status, 200);
  assert.deepEqual(listedApprovals.json.approvals.map((item) => item.id), [pending.id]);
  assert.equal(listedApprovals.json.mode, "smart");
  assert.deepEqual((await http("/api/approvals?session_id=sess-y")).json.approvals.map((item) => item.id), [otherPending.id]);
  assert.equal((await http("/api/approval/mode?session_id=sess-x")).json.mode, "smart");
  const modeSet = await http("/api/approval/mode", "PUT", { mode: "ask", session_id: "sess-x" });
  assert.equal(modeSet.status, 200);
  assert.deepEqual(modeSet.json, { ok: true, mode: "ask" });
  assert.equal((await http("/api/approval/mode?session_id=sess-x")).json.mode, "ask");
  assert.equal((await http("/api/approval/mode?session_id=sess-y")).json.mode, "smart");
  assert.equal((await http("/api/approval/mode", "PUT", { mode: "bogus" })).status, 400);
  const resolved = await http(`/api/approvals/${pending.id}`, "POST", { decision: "allow", scope: "once", by: "tester" });
  assert.equal(resolved.status, 200);
  assert.equal(resolved.json.ok, true);
  assert.deepEqual((await http("/api/approvals?session_id=sess-x")).json.approvals, []);

  // Memory: session scope rows are keyed by session_id.
  const savedMemory = await http("/api/memory", "POST", { scope: "room", session_id: "sess-x", bot_id: "main", content: "记住这个会话的约定", tags: ["conv"] });
  assert.equal(savedMemory.status, 201);
  const memoryId = savedMemory.json.entry.id;
  assert.equal(savedMemory.json.entry.roomId, "sess-x");
  const memoryList = await http("/api/memory?scope=room&session_id=sess-x");
  assert.equal(memoryList.status, 200);
  assert.deepEqual(memoryList.json.entries.map((entry) => entry.id), [memoryId]);
  assert.deepEqual((await http("/api/memory?scope=room&session_id=sess-y")).json.entries, []);
  const search = await http(`/api/memory/search?q=${encodeURIComponent("会话的约定")}&scope=room&session_id=sess-x`);
  assert.ok(search.json.results.some((hit) => hit.entry.id === memoryId));

  // Restart: transcripts survive; a session left in "running" becomes interrupted.
  await server.close();
  server = await start();
  http = client(server);
  const restored = await http("/api/sessions/keep-1");
  assert.equal(restored.status, 200);
  assert.equal(restored.json.state, "idle");
  assert.deepEqual(restored.json.messages.map((m) => [m.speaker, m.content]), [["user", "第一项任务"], ["assistant", "答复内容"]]);
  const restoredStuck = await http("/api/sessions/stuck-1");
  assert.equal(restoredStuck.json.state, "interrupted");
  assert.match(restoredStuck.json.error, /服务重启，上一回合被中断/);
  assert.equal(restoredStuck.json.busy, false);
  assert.equal((await http("/api/sessions/stuck-1/accept", "POST")).status, 409);
  const list = await http("/api/sessions");
  const restoredIds = list.json.sessions.map((item) => item.session_id);
  assert.ok(restoredIds.includes("keep-1"));
  assert.ok(restoredIds.includes("stuck-1"));
  // Session memory and approval mode persisted across the restart.
  assert.deepEqual((await http("/api/memory?scope=room&session_id=sess-x")).json.entries.map((entry) => entry.id), [memoryId]);
  assert.equal((await http("/api/approval/mode?session_id=sess-x")).json.mode, "ask");
});
