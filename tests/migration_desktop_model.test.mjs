import "./_helpers/env.mjs";
import { test } from "node:test";
import assert from "node:assert/strict";
import { setImmediate as tick } from "node:timers/promises";
import { createModelBridge } from "../src/desktop/model_bridge.js";
import { createFrameWriter } from "../src/desktop/protocol.js";
import { createEngineTransportAdapter } from "../src/kernel/model/engine_transport.js";

const model = { id: "m", api: "openai-completions", baseUrl: "http://localhost/v1" };
const input = { model, apiKey: "synthetic", request: { modelId: model.id, messages: [] } };
function event(bridge, id, value) {
  const data = Buffer.from(JSON.stringify(value));
  for (let i = 0; i < data.length; i += 8192) {
    assert.equal(bridge.handleFrame({ type: "model_event", id, part: i / 8192,
      data: data.subarray(i, i + 8192).toString("base64"), more: i + 8192 < data.length }), true);
  }
}

test("desktop keeps private UTF-8 chunks ordered and pulls only after consumption", async () => {
  const frames = [];
  const writer = createFrameWriter({ write(bytes, done) { frames.push(JSON.parse(bytes)); done(); } }, { capture: false });
  const bridge = createModelBridge(writer.write);
  const content = "跨块🙂".repeat(90000);
  const it = bridge.stream({ ...input, request: { ...input.request, messages: [{ content }], signal: {} } });
  const next = it.next();
  await tick();
  assert.deepEqual(writer.sent, []);
  assert.equal(frames.length, 3);
  const wire = JSON.parse(Buffer.concat(frames.map((f, i) => {
    assert.equal(f.type, "model_request");
    assert.equal(f.more, i < 2);
    assert.equal(f.part, i);
    return Buffer.from(f.data, "base64");
  })));
  assert.equal(wire.request.messages[0].content, content);
  assert.equal("signal" in wire.request, false);
  event(bridge, 1, { type: "text_delta", text: content });
  assert.equal((await next).value.text, content);
  assert.equal(frames.length, 3);
  const last = it.next();
  await tick();
  assert.deepEqual(frames.at(-1), { type: "model_pull", id: 1 });
  event(bridge, 1, { type: "finish" });
  assert.equal((await last).value.type, "finish");
  assert.equal((await it.next()).done, true);
  assert.equal(frames.length, 4);
});

test("concurrent desktop calls isolate cancellation, late frames and shutdown", async () => {
  const frames = [];
  const bridge = createModelBridge(f => frames.push(f));
  const ac = new AbortController();
  const a = bridge.stream({ ...input, signal: ac.signal });
  const b = bridge.stream(input);
  const one = a.next(), two = b.next();
  ac.abort();
  event(bridge, 1, { type: "finish" });
  event(bridge, 2, { type: "text_delta", text: "second" });
  assert.equal((await one).value.code, "aborted");
  assert.equal((await two).value.text, "second");
  await a.return();
  await b.return();
  assert.deepEqual(frames.filter(f => f.type === "model_cancel").map(f => f.id), [1, 2]);
  const three = bridge.stream(input).next();
  bridge.close();
  assert.equal((await three).value.code, "aborted");
});

test("broken pipes and reordered chunks fail once without exposing data or invoking fetch", async () => {
  let fetched = 0;
  for (const broken of [true, false]) {
    const bridge = createModelBridge(() => { if (broken) throw Error(input.apiKey); });
    const adapter = createEngineTransportAdapter({ modelBridge: bridge, resolveModel: () => model,
      getApiKey: () => input.apiKey, getFetchImpl: () => () => { fetched++; } });
    const it = adapter.stream(input.request);
    const next = it.next();
    if (!broken) bridge.handleFrame({ type: "model_event", id: 1, part: 2, more: false, data: "YQ==" });
    const { value } = await next;
    assert.equal(value.type, "error");
    assert.equal(value.retryable, false);
    assert.equal(value.message.includes(input.apiKey), false);
    assert.equal((await it.next()).done, true);
  }
  assert.equal(fetched, 0);
});
