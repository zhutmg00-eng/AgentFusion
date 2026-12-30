import "./_helpers/env.mjs";
import assert from "node:assert/strict";
import { test } from "node:test";
import { startServer } from "../src/api/server.js";
import { ArtifactManager, DELIVER_ACTION_AGENT } from "../src/artifacts/index.js";

test("desktop task gives one harness time to finish successive successful actions", async (t) => {
  const server = await startServer({ host: "127.0.0.1", port: 0, skipGateway: true });
  t.after(() => server.close());
  const create = server.app.harness.create.bind(server.app.harness);
  let completed = false;
  let realTools = null;
  server.app.harness.create = (input) => {
    const session = create(input);
    realTools = session.ensureRunner().activeToolNames();
    session.settings.watchdog_timeout_ms = 1000;
    session.ensureRunner = () => ({
      engine: session.engine,
      async run({ signal, onEvent }) {
        for (const tool of ["browser_snapshot", "computer_type", "computer_hotkey"]) {
          await new Promise((resolve) => setTimeout(resolve, 450));
          signal.throwIfAborted();
          onEvent({ type: "tool_start", tool, args: {}, toolCallId: `call-${tool}` });
          onEvent({ type: "tool_end", tool, toolCallId: `call-${tool}`, error: false, ms: 450 });
        }
        completed = true;
        return { text: "已保存表格", toolsUsed: ["computer_hotkey"], toolCalls: [] };
      },
      dispose() {},
    });
    return session;
  };
  const response = await fetch(server.url + "/api/sessions", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ request_id: "34567890123456789012345678901234", preset: "operate", prompt: "查资料并录入表格" }),
  });
  assert.equal(response.status, 201);
  const task = await response.json();
  assert.equal(task.preset, "operate");
  assert.deepEqual(task.subagents, { enabled: false, allowed: [] });
  assert.equal(task.settings.allow_browser, true);
  assert.equal(task.settings.allow_computer, true);
  assert.ok(!realTools.includes("subagent"));
  assert.ok(!realTools.some((name) => /^(?:bash|powershell|write|edit)$/.test(name)));
  assert.ok(realTools.includes("task_file_save"));

  const session = server.app.harness.get(task.session_id);
  await session.waitForIdle();
  assert.ok(completed);
  // 新语义：多步执行完成回正常会话（idle），不进待验收。
  assert.equal(session.state, "idle");
  const snapshot = session.snapshot();
  assert.equal(snapshot.state, "idle");
  assert.equal(snapshot.active, null);
  const assistant = snapshot.messages.find((message) => message.speaker === "assistant");
  assert.equal(assistant.content, "已保存表格");
  assert.deepEqual(assistant.meta.timeline.filter((item) => item.type === "tool").map((item) => [item.name, item.ok]), [
    ["browser_snapshot", true],
    ["computer_type", true],
    ["computer_hotkey", true],
  ]);
});

test("harness sessions bind a project, persist inputs and outputs, and reopen after acceptance", { timeout: 15000 }, async (t) => {
  const start = () => startServer({ host: "127.0.0.1", port: 0, skipGateway: true });
  let server = await start();
  t.after(() => server.close());
  const request = (path, method = "GET", body) => fetch(server.url + path, {
    method,
    ...(body !== undefined ? { headers: { "Content-Type": "application/json" }, body: JSON.stringify(body) } : {}),
  });

  const create = server.app.harness.create.bind(server.app.harness);
  const { promise: started, resolve: begin } = Promise.withResolvers();
  const { promise: released, resolve: finish } = Promise.withResolvers();
  t.after(() => finish());
  let notifyDelivered = null;
  server.app.harness.create = (input) => {
    const created = create(input);
    created.ensureRunner = () => ({
      engine: created.engine,
      async run({ signal, onArtifactDelivered }) {
        notifyDelivered = onArtifactDelivered;
        begin();
        await Promise.race([released, new Promise((resolve) => signal.addEventListener("abort", resolve, { once: true }))]);
        return { text: "文档已准备。", toolsUsed: [] };
      },
      dispose() {},
    });
    return created;
  };

  const projectId = server.app.store.getActiveProjectId();
  const payload = {
    request_id: "01020304050607080910111213141516",
    preset: "document",
    project_id: projectId,
    // 明确请求审阅 + 回合中交付产物（下方 finish 前保存交接.md）→ 新语义下唯一进入
    // ready/验收队列的路径（01-natural-dialog §03「明确要求审阅」）。
    prompt: "撰写项目说明，完成后请审阅。",
    inputs: [{ name: "项目.txt", content: "项目名称：松枝。" }],
  };
  assert.equal((await request("/api/sessions", "POST", { ...payload, project_id: "missing" })).status, 400);
  assert.equal((await request("/api/sessions", "POST", { ...payload, inputs: [{ name: "../bad.txt", content: "x" }] })).status, 400);
  const created = await request("/api/sessions", "POST", payload);
  assert.equal(created.status, 201);
  const task = await created.json();
  assert.equal(task.project_id, projectId);
  assert.equal(task.preset, "document");
  assert.equal(task.settings.workbench.preset, "document");
  assert.deepEqual(task.subagents, { enabled: true, allowed: ["explore", "researcher", "reviewer"] });

  const sessionId = task.session_id;
  await started;
  const active = await (await request("/api/sessions")).json();
  const listed = active.sessions.find((session) => session.session_id === sessionId);
  assert.equal(listed?.busy, true);
  assert.equal(listed?.state, "running");
  assert.ok(listed?.active);
  const duplicate = await request("/api/sessions", "POST", payload);
  assert.equal(duplicate.status, 200);
  assert.equal((await duplicate.json()).session_id, sessionId);
  assert.equal((await request(`/api/sessions/${sessionId}/messages`, "POST", { content: "重复发送" })).status, 409);
  assert.equal((await request(`/api/sessions/${sessionId}/accept`, "POST")).status, 409);
  const { files } = await (await request(`/api/sessions/${sessionId}/files`)).json();
  assert.equal(files.length, 1);
  assert.deepEqual(files[0].tags, ["input"]);
  assert.equal(files[0].path, "inputs/1-项目.txt");
  const source = await (await request(`/api/sessions/${sessionId}/files/${files[0].file_id}`)).json();
  assert.equal(source.content, "项目名称：松枝。");

  const session = server.app.harness.get(sessionId);
  const output = await session.fileSpace.save({ name: "交接.md", content: "# 项目交接\n" });
  // BUG-11：正式交付才触发审阅队列并绑定产物版本，不再用 filesBefore 启发式猜测。
  const artMgr = new ArtifactManager({ store: server.app.store });
  const delivered = artMgr.deliver({
    sessionId,
    fileId: output.file_id,
    fileSpace: session.fileSpace,
    projectId,
    action: DELIVER_ACTION_AGENT,
    note: "项目交接文档",
    eventKey: `workbench_test:${sessionId}:${output.file_id}`,
  });
  assert.equal(delivered.ok, true);
  notifyDelivered?.({
    artifact_id: delivered.artifact.artifact_id,
    version: delivered.version.version,
    file_id: output.file_id,
    title: output.path,
  });
  finish();
  await session.waitForIdle();
  assert.equal(session.state, "ready");
  assert.equal(session.snapshot().active, null);
  const download = await request(`/api/sessions/${sessionId}/artifacts/${output.file_id}/download`);
  assert.equal(download.status, 200);
  assert.equal(download.headers.get("content-type"), "application/octet-stream");
  assert.match(download.headers.get("content-disposition"), /%E4%BA%A4%E6%8E%A5\.md/);
  assert.equal(await download.text(), "# 项目交接\n");

  const accepted = await (await request(`/api/sessions/${sessionId}/accept`, "POST")).json();
  assert.equal(accepted.settings.workbench.state, "accepted");
  await server.close();
  server = await start();
  const restored = await (await request(`/api/sessions/${sessionId}`)).json();
  assert.equal(restored.settings.workbench.state, "accepted");
  assert.equal(restored.file_count, 2);
});
