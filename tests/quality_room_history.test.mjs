import "./_helpers/env.mjs";
import assert from "node:assert/strict";
import { test } from "node:test";
import { startServer } from "../src/api/server.js";

const stamp = "2026-01-01T00:00:00.000Z";

test("harness transcript history stays ordered and session-scoped through bounded reads and reload", { timeout: 60000 }, async (t) => {
  const start = () => startServer({ host: "127.0.0.1", port: 0, skipGateway: true });
  let server = await start();
  t.after(() => server.close());
  const archive = server.app.harness.create({ title: "Archive", preset: "collaborate" });
  const other = server.app.harness.create({ title: "Other", preset: "collaborate" });
  const id = archive.session_id, otherId = other.session_id;
  const store = server.app.store;
  const count = 120;
  const body = (i) => "Entry " + i + " " + "\u6587\u4ef6\u{1f4cc}".repeat(6);

  store.tx(() => {
    for (let i = 1; i <= count; i++) {
      store.appendHarnessMessage(id, {
        speaker: i % 2 ? "user" : "assistant",
        content: body(i),
        kind: i % 2 ? "user" : "assistant",
        meta: { n: i },
        ts: stamp,
      });
    }
    store.appendHarnessMessage(otherId, { speaker: "user", content: "This must never appear in Archive", kind: "user", ts: stamp });
    store.appendHarnessMessage(otherId, { speaker: "assistant", content: "Other reply", kind: "assistant", ts: stamp });
  });

  const newest = store.listHarnessMessages(id, { limit: 50 });
  assert.equal(newest.length, 50);
  assert.deepEqual(newest.map((m) => m.seq), Array.from({ length: 50 }, (_, i) => count - 49 + i));
  assert.deepEqual(newest.at(-1), {
    session_id: id, seq: count, speaker: "assistant", content: body(count), kind: "assistant", meta: { n: count }, ts: stamp,
  });
  assert.ok(newest.every((m) => m.session_id === id));

  const after = store.listHarnessMessages(id, { afterSeq: 100, limit: 10 });
  assert.deepEqual(after.map((m) => m.seq), [101, 102, 103, 104, 105, 106, 107, 108, 109, 110]);
  assert.deepEqual(store.listHarnessMessages(id, { limit: 0 }), []);
  assert.deepEqual(store.listHarnessMessages(id, { limit: 100000 }).map((m) => m.seq), Array.from({ length: count }, (_, i) => i + 1));
  assert.equal(store.listHarnessMessages(id, { limit: 5000 }).length, count);
  assert.ok(store.listHarnessMessages(id, { limit: 5000 }).every((m) => !/Other reply|never appear/.test(m.content)));

  // Reload from SQLite: a freshly started server restores sessions and loads their persisted transcripts.
  await server.close();
  server = await start();
  const snapshot = await (await fetch(server.url + "/api/sessions/" + id)).json();
  assert.equal(snapshot.message_count, count);
  assert.equal(snapshot.messages.length, count);
  assert.deepEqual(snapshot.messages.map((m) => m.seq), Array.from({ length: count }, (_, i) => i + 1));
  assert.match(snapshot.last_preview, /^Entry 120 /);
  const otherSnapshot = await (await fetch(server.url + "/api/sessions/" + otherId)).json();
  assert.deepEqual(otherSnapshot.messages.map((m) => m.content), ["This must never appear in Archive", "Other reply"]);
  assert.equal(snapshot.state, "idle");
  assert.equal(otherSnapshot.state, "idle");
});
