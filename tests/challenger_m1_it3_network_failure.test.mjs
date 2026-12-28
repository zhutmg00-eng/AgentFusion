/**
 * Network-failure behaviour of the front-end API client (web/js/api.js).
 */
import { describe, it, afterEach } from "node:test";
import assert from "node:assert/strict";
import { api, normalizeModels } from "../web/js/api.js";

const originalFetch = globalThis.fetch;

afterEach(() => { globalThis.fetch = originalFetch; });

describe("API client network-failure handling", () => {
  it("propagates transport failures with a readable message", async () => {
    globalThis.fetch = async () => { throw new TypeError("fetch failed"); };
    await assert.rejects(() => api.health(), /fetch failed/);
  });

  it("surfaces the server error message and HTTP status on non-OK responses", async () => {
    globalThis.fetch = async () => new Response(JSON.stringify({ error: "任务描述须为 1 至 16000 字符" }), {
      status: 400, headers: { "content-type": "application/json" },
    });
    await assert.rejects(
      () => api.createSession({ prompt: "" }),
      (err) => err.message === "任务描述须为 1 至 16000 字符" && err.status === 400,
    );
  });

  it("maps AbortError to the local-service timeout message", async () => {
    globalThis.fetch = async () => { throw Object.assign(new Error("aborted"), { name: "AbortError" }); };
    await assert.rejects(() => api.context("s-1"), /请求超时/);
  });

  it("accepts plain-text responses for diagnostics endpoints", async () => {
    globalThis.fetch = async () => new Response("plain text", { status: 200 });
    assert.equal(await api.diagnostics(), "plain text");
  });

  it("normalizes model catalog shapes defensively", () => {
    assert.deepEqual(normalizeModels(["a", "b"]).map((m) => m.id), ["a", "b"]);
    assert.deepEqual(normalizeModels({ data: [{ id: "m1", context_length: 128000 }] })[0], {
      id: "m1", display_name: "m1", owned_by: "", context_length: 128000, reasoning: undefined,
    });
    assert.deepEqual(normalizeModels(null), []);
  });
});
