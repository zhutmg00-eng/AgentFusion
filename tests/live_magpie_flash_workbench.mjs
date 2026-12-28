import "./_helpers/env.mjs";
import assert from "node:assert/strict";
import { test } from "node:test";
import { randomUUID } from "node:crypto";
import { startServer } from "../src/api/server.js";
import { fetchGatewayModels } from "../src/engine/runtime.js";
import { GATEWAY_URL } from "../src/config.js";

const MODEL = process.env.FUSION_FLASH_ROUTE || "workbuddy/deepseek-v4.1-flash";
test("Magpie Flash 4.1 completes a workbench document and reports measured request context", { timeout: 135000 }, async (t) => {
  assert.match(MODEL, /\/deepseek-v4\.1-flash$/i, "No substitutions outside Flash 4.1");
  const models = await fetchGatewayModels({ url: GATEWAY_URL, timeoutMs: 5000 });
  assert.ok(models.ok && models.models.some((model) => model.id === MODEL), `Magpie route unavailable: ${MODEL}`);
  process.env.FUSION_PI_ONLINE = "1";
  const server = await startServer({ host: "127.0.0.1", port: 0 });
  t.after(() => server.close());
  await server.app.engine.setDefaultModel(MODEL);
  assert.equal(server.app.engine.defaultModel?.id, MODEL);

  const request = (endpoint, method = "GET", body) => fetch(server.url + endpoint, {
    method, ...(body ? { headers: { "Content-Type": "application/json" }, body: JSON.stringify(body) } : {}),
  });
  const marker = `CANOPY-${randomUUID().slice(0, 8)}`;
  const project = server.app.store.getActiveProjectId();
  const created = await request("/api/sessions", "POST", {
    request_id: randomUUID().replaceAll("-", ""), preset: "document", project_id: project,
    prompt: "Read the attached source via task_file_read and deliver handoff.md in the task file space as Markdown with task_file_save. Include its exact reference code. Have a reviewer subagent read the delivered file (by file_id) to check the code. Do not use the terminal or write to the project.",
    inputs: [{ name: "reference.txt", content: `Public demo reference code: ${marker}\n` }],
  });
  assert.equal(created.status, 201);
  const id = (await created.json()).session_id;
  const checkUntil = Date.now() + 110000;
  let snap, files, trace;
  while (Date.now() < checkUntil) {
    snap = await (await request(`/api/sessions/${id}`)).json();
    ({ files } = await (await request(`/api/sessions/${id}/files`)).json());
    trace = server.app.store.listEvents({ thread_id: `session:${id}`, limit: 6000 });
    if (!["queued", "running"].includes(snap.state)) break;
    await new Promise((resolve) => setTimeout(resolve, 850));
  }
  const report = await (await request(`/api/sessions/${id}/context`)).json();
  const invocations = trace.filter((e) => e.topic.endsWith(".tool_invoked"));
  for (const event of invocations) assert.doesNotMatch(event.payload.tool, /^(bash|powershell|write|edit)$/);
  const output = files.find((file) => !file.tags?.includes("input") && /handoff\.md$/.test(file.path || file.name));
  assert.ok(output, `No handoff.md; state=${snap.state}; got ${JSON.stringify(files.map((f) => f.path || f.name))}`);
  const reviewerRun = (snap.subruns || []).find((run) => run.agent === "reviewer");
  assert.ok(reviewerRun, "No reviewer subagent run");
  assert.ok(
    invocations.some((event) => event.topic === `harness.${reviewerRun.run_id}.tool_invoked`
      && event.payload.tool === "task_file_read" && String(event.payload.args).includes(output.file_id)),
    "Reviewer must read the delivered file by id",
  );
  const view = await (await request(`/api/sessions/${id}/files/${output.file_id}`)).json();
  assert.ok(view.content.includes(marker));
  assert.ok(report.cache.requests >= 3);
  assert.ok(report.members.length >= 2 && report.members.every((member) => member.model === MODEL && member.input_tokens > 0));
  assert.ok(report.tool_calls.total > 0);
  console.log(JSON.stringify({ route: MODEL, state: snap.state, report, tools: invocations.map(({ sender, payload }) => [sender, payload.tool]) }));
});
