import "./_helpers/env.mjs";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import test from "node:test";
import { sumUsage } from "../src/kernel/contracts.js";
import { adapterForModel } from "../src/kernel/model/adapters/index.js";

function cases(name) {
  const url = new URL("../native/internal/kernel/usage/testdata/" + name + ".json", import.meta.url);
  const items = JSON.parse(readFileSync(url, "utf8"));
  assert.ok(items.length > 0);
  assert.equal(new Set(items.map(c => c.name)).size, items.length);
  return items;
}

// Feed provider-shaped SSE to the real adapters. No network or private JS exports.
function frames(api, samples) {
  switch (api) {
    case "openai-completions":
      return [...samples.map(usage => ({ choices: [], usage })), "[DONE]"];
    case "openai-responses":
      assert.equal(samples.length, 1);
      return [{ type: "response.completed", response: { status: "completed", output: [], usage: samples[0] } }];
    case "anthropic-messages":
      return [
        { type: "message_start", message: { usage: samples[0] } },
        ...samples.slice(1).map(usage => ({ type: "message_delta", delta: {}, usage })),
        { type: "message_stop" },
      ];
    default:
      assert.fail("Unknown fixture protocol " + api);
  }
}

const providers = cases("providers");
assert.deepEqual(new Set(providers.map(c => c.api)), new Set(["openai-completions", "openai-responses", "anthropic-messages"]));
for (const { name, api, samples, want } of providers) {
  test("migration usage / " + name, async () => {
    assert.ok(samples.length > 0);
    const model = { id: "offline", api, baseUrl: "http://127.0.0.1:1" };
    const body = frames(api, samples).map(f =>
      "data: " + (typeof f === "string" ? f : JSON.stringify(f)) + "\r\n\r\n"
    ).join("");
    const fetchImpl = async () => new Response(body, { headers: { "content-type": "text/event-stream" } });
    const events = await Array.fromAsync(adapterForModel(model).stream({ model, request: { messages: [] }, fetchImpl }));
    assert.deepEqual(events.map(e => e.type), ["start", "usage", "finish"]);
    assert.deepEqual(events[1].usage, want);
    assert.deepEqual(events[2].message.usage, want);
  });
}

for (const { name, a, b, want } of cases("sums")) {
  test("migration usage / " + name, () => assert.deepEqual(sumUsage(a, b), want));
}
