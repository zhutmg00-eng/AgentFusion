import "./_helpers/env.mjs";
import assert from "node:assert/strict";
import { test } from "node:test";
import { startServer } from "../src/api/server.js";

test("session context reads tool evidence from the requested session even outside the latest 500 events", { timeout: 60000 }, async (t) => {
  const server = await startServer({ host: "127.0.0.1", port: 0, skipGateway: true });
  t.after(() => server.close());
  const archive = server.app.harness.create({ title: "Archive", preset: "collaborate" });
  const other = server.app.harness.create({ title: "Other", preset: "collaborate" });
  const bounded = server.app.harness.create({ title: "Bounded", preset: "collaborate" });
  const idA = archive.session_id, idB = other.session_id, idC = bounded.session_id;
  const pub = (sessionId, kind, payload, sender = "main") => server.app.events.publish({
    topic: "harness." + sender + "." + kind,
    sender,
    thread_id: "session:" + sessionId,
    payload,
  });
  const context = async (sessionId) => {
    const response = await fetch(server.url + "/api/sessions/" + sessionId + "/context");
    assert.equal(response.status, 200);
    return response.json();
  };

  // 630 events on Archive: only the very first call (outside the latest 500 events) failed.
  for (let k = 1; k <= 315; k++) {
    await pub(idA, "tool_invoked", { tool_call_id: "c" + k, turn: k, tool: "grep", args: "PRIVATE_ARG" });
    await pub(idA, "tool_result", { tool_call_id: "c" + k, turn: k, ok: k !== 1, ms: 2 + k, result: "PRIVATE_OUT" });
  }
  // Other session has its own failure + blocked call and must not leak into Archive.
  await pub(idB, "tool_invoked", { tool_call_id: "b1", turn: 1, tool: "bash" });
  await pub(idB, "tool_result", { tool_call_id: "b1", turn: 1, ok: false, ms: 7 });
  await pub(idB, "tool_blocked", { tool_call_id: "b2", turn: 1, tool: "bash" });
  await pub(idB, "request_usage", { total_prompt_tokens: 500, output_tokens: 10, cache_hit_tokens: 100, cache_reported: true });

  const reportA = await context(idA);
  assert.equal(reportA.session_id, idA);
  assert.equal(reportA.source, "live");
  assert.equal(reportA.truncated, false);
  assert.deepEqual(reportA.tool_calls, { total: 315, failed: 1, blocked: 0 });
  assert.deepEqual(reportA.tool_diagnostics, [
    { actor: "main", tool: "grep", turn: 1, tool_call_id: "c1", outcome: "failed", ms: 3 },
  ]);
  assert.doesNotMatch(JSON.stringify(reportA), /PRIVATE|"b1"|"b2"|bash/);
  assert.equal(reportA.cache.requests, 0);

  const reportB = await context(idB);
  assert.deepEqual(reportB.tool_calls, { total: 2, failed: 1, blocked: 1 });
  assert.deepEqual(reportB.tool_diagnostics.map((d) => [d.tool_call_id, d.outcome]), [["b2", "blocked"], ["b1", "failed"]]);
  assert.equal(reportB.cache.requests, 1);
  assert.equal(reportB.cache.hit_rate_pct, 20);

  // Bounded window: more than 1000 relevant events keep only the newest 1000 and flag truncation.
  for (let i = 1; i <= 1010; i++) {
    await pub(idC, "tool_blocked", { tool_call_id: "x" + i, turn: i, tool: "bash" });
  }
  const reportC = await context(idC);
  assert.equal(reportC.truncated, true);
  assert.equal(reportC.event_limit, 1000);
  assert.deepEqual(reportC.tool_calls, { total: 1000, failed: 0, blocked: 1000 });
  assert.equal(reportC.tool_diagnostics.length, 12);
  assert.equal(reportC.tool_diagnostics[0].tool_call_id, "x1010");
  assert.equal(reportC.tool_diagnostics.at(-1).tool_call_id, "x999");
});
