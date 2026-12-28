import "./_helpers/env.mjs";
import assert from "node:assert/strict";
import { test } from "node:test";
import { randomUUID } from "node:crypto";
import { startServer } from "../src/api/server.js";
import { fetchGatewayModels } from "../src/engine/runtime.js";
import { GATEWAY_URL } from "../src/config.js";

const MODEL = process.env.FUSION_FLASH_ROUTE || "workbuddy/deepseek-v4.1-flash";

test("Magpie Flash 4.1 uses built-in researcher subagents to cite attachments and deliver a checked report", { timeout: 140000 }, async (t) => {
  assert.match(MODEL, /\/deepseek-v4\.1-flash$/i, "No substitutions outside Flash 4.1");
  const models = await fetchGatewayModels({ url: GATEWAY_URL, timeoutMs: 5000 });
  assert.ok(models.ok && models.models.some((model) => model.id === MODEL), `Magpie route unavailable: ${MODEL}`);
  process.env.FUSION_PI_ONLINE = "1";
  const server = await startServer({ host: "127.0.0.1", port: 0 });
  t.after(() => server.close());
  await server.app.engine.setDefaultModel(MODEL);
  assert.equal(server.app.engine.defaultModel?.id, MODEL);

  const request = (route, method = "GET", body) => fetch(server.url + route, {
    method, ...(body ? { headers: { "Content-Type": "application/json" }, body: JSON.stringify(body) } : {}),
  });
  const marker = `GARDEN-${randomUUID().slice(0, 8)}`;
  const taskRes = await request("/api/sessions", "POST", {
    request_id: randomUUID().replaceAll("-", ""), preset: "research",
    prompt: "只根据两份附件调研社区花园试验。用 subagent 把两份记录按各自 file_id 分别委派给 researcher 只读核对，再用 reviewer 核对关键依据，最后由你用 task_file_save 保存研究报告为 research.md。写出附件内的调查编号，逐条附两个来源 file_id。不联网，不调用终端。",
    inputs: [
      { name: "north.txt", content: `调查编号：${marker}。北区：2026 年单日观测，12 株有花。` },
      { name: "south.txt", content: "南区：2026 年单日观测，8 株有花。两区没有提供总株数，不能比较开花率。" },
    ],
  });
  assert.equal(taskRes.status, 201);
  const id = (await taskRes.json()).session_id;
  let snap, files;
  const until = Date.now() + 115000;
  while (Date.now() < until) {
    snap = await (await request(`/api/sessions/${id}`)).json();
    ({ files } = await (await request(`/api/sessions/${id}/files`)).json());
    if (!["queued", "running"].includes(snap.state)) break;
    await new Promise((resolve) => setTimeout(resolve, 800));
  }
  const events = server.app.store.listEvents({ thread_id: `session:${id}`, limit: 6000 });
  const tools = events.filter((event) => event.topic.endsWith(".tool_invoked"));
  const refIds = files.filter((file) => file.tags?.includes("input")).map((file) => file.file_id);
  assert.equal(refIds.length, 2);
  const subruns = snap.subruns || [];
  assert.ok(subruns.some((run) => run.agent === "researcher"), "No researcher subagent run");
  for (const ref of refIds) {
    assert.ok(subruns.some((run) => ["researcher", "explore", "reviewer"].includes(run.agent)
      && tools.some((event) => event.topic === `harness.${run.run_id}.tool_invoked`
        && event.payload.tool === "task_file_read" && String(event.payload.args).includes(ref))),
    `No read-only subagent read attachment ${ref}`);
  }
  assert.ok(!tools.some((event) => /^(?:browser_|computer_|bash$|powershell$|write$|edit$)/.test(event.payload.tool)));
  const output = files.find((file) => !file.tags?.includes("input") && /research\.md$/i.test(file.path || file.name));
  assert.ok(output, `No research report; state=${snap.state}; files=${JSON.stringify(files.map((f) => f.path || f.name))}`);
  const report = await (await request(`/api/sessions/${id}/files/${output.file_id}`)).json();
  assert.ok(report.content.includes(marker), "Missing exact evidence marker");
  for (const ref of refIds) assert.ok(report.content.includes(ref), `Missing attachment citation ${ref}`);
  assert.match(report.content, /未解决|待核实|无法|不宜/);
  const context = await (await request(`/api/sessions/${id}/context`)).json();
  assert.ok(context.members.some((member) => member.bot_id === "main" && member.model === MODEL));
  assert.ok(context.members.every((member) => member.model === MODEL));
  console.log(JSON.stringify({ route: MODEL, state: snap.state, tools: tools.map(({ sender, payload }) => [sender, payload.tool]) }));
});
