/**
 * Isolation fix regression tests for the SSE layer (`src/api/server.js`):
 *   1. `?thread=<id>` server-side filtering (thread events + global events),
 *      with the no-parameter behavior byte-identical to the legacy protocol.
 *   2. Backpressure guard: a client that stops reading is disconnected once its
 *      pending server-side write buffer crosses the threshold.
 */
import "./_helpers/env.mjs";
import assert from "node:assert/strict";
import http from "node:http";
import { test } from "node:test";
import { startServer } from "../src/api/server.js";

const delay = (ms) => new Promise((resolve) => setTimeout(resolve, ms));

/** Connect and read SSE frames until `idleMs` passes with no bytes / stream ends. */
async function readSse(url, { idleMs = 1500, headers = {} } = {}) {
  const controller = new AbortController();
  const response = await fetch(url, { headers, signal: controller.signal });
  assert.equal(response.status, 200);
  const reader = response.body.getReader();
  const decoder = new TextDecoder();
  let text = "";
  const deadline = Date.now() + idleMs;
  try {
    while (Date.now() < deadline) {
      const next = await Promise.race([reader.read(), delay(150).then(() => null)]);
      if (!next) continue;
      if (next.done) break;
      text += decoder.decode(next.value, { stream: true });
    }
  } finally {
    controller.abort();
  }
  return text;
}

/** Connect but NEVER read: the response stays paused so the server buffer grows. */
function connectStalled(url) {
  return new Promise((resolve, reject) => {
    const req = http.get(url, (res) => {
      // Deliberately no 'data' listener and no resume() — a stuck/slow client.
      resolve({ req, res });
    });
    req.on("error", reject);
  });
}

test("SSE ?thread= 过滤：只收该 thread + 全局事件；不传参数时收全部（向后兼容）", async (t) => {
  const server = await startServer({ host: "127.0.0.1", port: 0, skipGateway: true });
  t.after(() => server.close());

  // Subscribe both clients first — a fresh connection starts at the live edge,
  // so the fixture events must be published AFTER the clients are attached.
  const [bare, prefixed, plain] = await Promise.all([
    readSseStart(`${server.url}/api/events?thread=a-1`, server),
    readSseStart(`${server.url}/api/events?thread=session:a-1`, server),
    readSseStart(`${server.url}/api/events`, server),
  ]);

  const global = await server.app.events.publish({ topic: "global.ping", payload: { n: 1 } });
  await server.app.events.publish({ topic: "session.a-1.state_changed", payload: { n: 2 }, thread_id: "session:a-1" });
  await server.app.events.publish({ topic: "session.b-2.state_changed", payload: { n: 3 }, thread_id: "session:b-2" });

  const [bareFrames, prefixedFrames, plainFrames] = await Promise.all([bare(), prefixed(), plain()]);

  // Bare session id and `session:<id>` forms filter identically.
  for (const frames of [bareFrames, prefixedFrames]) {
    assert.match(frames, /global\.ping/, "全局（无 thread）事件必须下发");
    assert.match(frames, /session\.a-1\.state_changed/, "本 thread 事件必须下发");
    assert.doesNotMatch(frames, /session\.b-2/, "其他 thread 的事件必须被过滤");
  }

  // No parameter → every event is delivered, exactly like the legacy protocol.
  assert.match(plainFrames, /global\.ping/);
  assert.match(plainFrames, /session\.a-1\.state_changed/);
  assert.match(plainFrames, /session\.b-2\.state_changed/);

  // Replay path (Last-Event-ID reconnect) is filtered too.
  const replayFrames = await readSse(`${server.url}/api/events?thread=a-1`, {
    idleMs: 1200,
    headers: { "Last-Event-ID": String(global.seq) },
  });
  assert.match(replayFrames, /session\.a-1\.state_changed/, "回放必须包含本 thread 事件");
  assert.doesNotMatch(replayFrames, /session\.b-2/, "回放必须过滤其他 thread 事件");
});

/** Connect now, resolve a `frames()` promise after the fixture events were published. */
async function readSseStart(url, server) {
  const response = await fetch(url);
  assert.equal(response.status, 200);
  const reader = response.body.getReader();
  const decoder = new TextDecoder();
  // First bytes prove the handler ran and the subscription is live.
  const first = await reader.read();
  assert.equal(first.done, false);
  return async () => {
    let text = decoder.decode(first.value || new Uint8Array(), { stream: true });
    const deadline = Date.now() + 1500;
    while (Date.now() < deadline) {
      const next = await Promise.race([reader.read(), delay(150).then(() => null)]);
      if (!next) continue;
      if (next.done) break;
      text += decoder.decode(next.value, { stream: true });
    }
    await response.body.cancel().catch(() => {});
    return text;
  };
}

test("SSE 背压：停止读取的慢客户端在待写缓冲超阈值后被断开", async (t) => {
  const server = await startServer({ host: "127.0.0.1", port: 0, skipGateway: true });
  t.after(() => server.close());

  const stalled = await connectStalled(`${server.url}/api/events`);
  t.after(() => stalled.req.destroy());
  await delay(300);
  assert.equal(server.app.sse.size, 1, "连接建立后客户端应在 SSE 集合中");
  const [sseClient] = Array.from(server.app.sse);
  assert.ok(sseClient?.res, "应能拿到服务端持有的 SSE client 对象");

  // Flood ≫ 4MB: 512 events × 32KB payloads. The stalled client never drains,
  // so the server-side pending buffer must cross the threshold and disconnect.
  const blob = "x".repeat(32 * 1024);
  for (let i = 0; i < 512; i += 1) {
    await server.app.events.publish({ topic: `flood.${i}`, payload: { blob } });
  }

  // The stalled client must be dropped: unsubscribed + removed from the SSE set,
  // and its response terminated server-side. (A client-side 'close' event is not
  // a reliable witness here — this client deliberately never reads, so its
  // paused stream observes the reset only platform-dependently.)
  const deadline = Date.now() + 10_000;
  // Unsubscribing is synchronous. The OS completes pending writes and Node
  // releases their buffers asynchronously when the server socket closes.
  while (Date.now() < deadline && (server.app.sse.size > 0 || !sseClient.res.closed || sseClient.res.writableLength > 0)) {
    await delay(100);
  }
  assert.equal(server.app.sse.size, 0, "慢客户端应被从 SSE 集合断开（停止写事件）");
  assert.equal(sseClient.res.closed, true, "服务端应收到连接关闭通知");
  assert.ok(
    sseClient.res.destroyed || sseClient.res.writableEnded,
    "服务端应已终止该连接（destroy 或 end）",
  );
  assert.equal(sseClient.res.writableLength, 0, "断开时不得残留待写缓冲");

  // Further events must not re-grow anything for the dropped client.
  await server.app.events.publish({ topic: "flood.after", payload: { blob } });
  assert.equal(server.app.sse.size, 0);
});
