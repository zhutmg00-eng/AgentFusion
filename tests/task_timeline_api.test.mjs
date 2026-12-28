import "./_helpers/env.mjs";
import assert from "node:assert/strict";
import { test } from "node:test";
import { startServer } from "../src/api/server.js";

test("session event replay is scoped to the session thread, honors after_seq/limit, and never persists ephemeral turn events", async (t) => {
  const s = await startServer({ host: "127.0.0.1", port: 0, skipGateway: true });
  t.after(() => s.close());
  const mine = s.app.harness.create({ title: "回放测试", preset: "collaborate" });
  const other = s.app.harness.create({ title: "另一个任务", preset: "collaborate" });
  const id = mine.session_id, otherId = other.session_id;
  const thread = "session:" + id, otherThread = "session:" + otherId;
  const pub = (topic, payload, thread_id = thread) => s.app.events.publish({ topic, thread_id, payload });
  const read = async (query = "") => (await fetch(s.url + "/api/thread/" + encodeURIComponent(thread) + "/events" + (query ? "?" + query : ""))).json();

  const first = await pub("session." + id + ".message", { message: { content: "PUBLIC_FIRST" } });
  await pub("session." + otherId + ".message", { message: { content: "PRIVATE_OTHER" } }, otherThread);
  // Same topic, wrong thread: must not leak into this session's replay.
  await pub("session." + id + ".turn_completed", { content: "PRIVATE_THREAD_MISMATCH" }, otherThread);
  await pub("harness.main.tool_invoked", { tool: "grep", args: "PRIVATE_ARG" }, otherThread);
  for (let i = 2; i <= 5; i++) await pub("session." + id + ".updated", { message_count: i });
  const seqBeforeEphemeral = s.app.store.lastEventSeq();
  s.app.events.publishEphemeral({
    topic: "session." + id + ".turn_event",
    sender: "harness",
    thread_id: thread,
    payload: { type: "stream", kind: "text", delta: "EPHEMERAL_DELTA" },
  });
  assert.equal(s.app.store.lastEventSeq(), seqBeforeEphemeral, "ephemeral events are never written to the event log");

  const all = await read("after_seq=0&limit=500");
  assert.equal(all.thread_id, thread);
  // session.<id>.created is published when the session is created; then the event we published first, then 4 updates.
  assert.equal(all.events.length, 6);
  assert.ok(all.events.every((event) => event.thread_id === thread && event.topic.startsWith("session." + id + ".")));
  assert.equal(all.events[0].topic, "session." + id + ".created");
  assert.equal(all.events[1].seq, first.seq);
  assert.equal(all.events[1].payload.message.content, "PUBLIC_FIRST");
  assert.deepEqual(all.events.map((event) => event.seq), all.events.map((event) => event.seq).slice().sort((a, b) => a - b));
  assert.doesNotMatch(JSON.stringify(all), /PRIVATE|EPHEMERAL/);

  const page = await read("after_seq=" + first.seq + "&limit=2");
  assert.equal(page.events.length, 2);
  assert.equal(page.events[0].seq, all.events[2].seq);
  assert.equal(page.events[1].seq, all.events[3].seq);
  assert.equal(page.events[0].topic, "session." + id + ".updated");

  const otherReplay = await (await fetch(s.url + "/api/thread/" + encodeURIComponent(otherThread) + "/events")).json();
  assert.deepEqual(otherReplay.events.map((event) => event.topic), [
    "session." + otherId + ".created",
    "session." + otherId + ".message",
    "session." + id + ".turn_completed",
    "harness.main.tool_invoked",
  ]);
  assert.doesNotMatch(JSON.stringify(otherReplay), /PUBLIC_FIRST|EPHEMERAL/);

  const empty = await read("after_seq=" + s.app.store.lastEventSeq() + "&limit=10");
  assert.deepEqual(empty.events, []);
});
