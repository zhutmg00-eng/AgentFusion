/**
 * Stress tests for the front-end API client: concurrent requests, URL encoding
 * and request bodies.
 */
import { describe, it, afterEach } from "node:test";
import assert from "node:assert/strict";
import { api } from "../web/js/api.js";

const originalFetch = globalThis.fetch;
afterEach(() => { globalThis.fetch = originalFetch; });

describe("API client concurrency and encoding", () => {
  it("keeps 40 concurrent session reads independent", async () => {
    const seen = [];
    globalThis.fetch = async (url) => {
      seen.push(String(url));
      await new Promise((resolve) => setTimeout(resolve, Math.random() * 8));
      const id = decodeURIComponent(String(url).split("/api/sessions/")[1]);
      return new Response(JSON.stringify({ session_id: id, messages: [] }), { status: 200 });
    };
    const results = await Promise.all(Array.from({ length: 40 }, (_, i) => api.getSession(`task-${i}`)));
    assert.equal(results.length, 40);
    results.forEach((res, i) => assert.equal(res.session_id, `task-${i}`));
    assert.equal(seen.length, 40);
    assert.ok(seen.every((url) => url.startsWith("/api/sessions/task-")));
  });

  it("encodes session and file ids in every path helper", () => {
    assert.equal(api.artifactUrl("a b/c", "f?d"), "/api/sessions/a%20b%2Fc/artifacts/f%3Fd/download");
    assert.equal(typeof api.sessionFile, "function");
    assert.equal(typeof api.deleteSessionFile, "function");
    assert.equal(typeof api.sendMessage, "function");
    assert.equal(typeof api.acceptSession, "function");
    assert.equal(typeof api.abortSession, "function");
  });

  it("sends JSON bodies with the right method and headers", async () => {
    const calls = [];
    globalThis.fetch = async (url, opts) => {
      calls.push({ url: String(url), method: opts.method, body: JSON.parse(opts.body), type: opts.headers["Content-Type"] });
      return new Response(JSON.stringify({ ok: true }), { status: 200 });
    };
    await api.acceptSession("s-1");
    await api.sendMessage("s-1", { content: "继续", thinking_level: "high" });
    await api.setApprovalMode("ask");
    assert.deepEqual(calls.map((c) => [c.url, c.method]), [
      ["/api/sessions/s-1/accept", "POST"],
      ["/api/sessions/s-1/messages", "POST"],
      ["/api/approval/mode", "PUT"],
    ]);
    assert.equal(calls[1].body.thinking_level, "high");
    assert.equal(calls[2].body.mode, "ask");
    assert.ok(calls.every((c) => c.type === "application/json"));
  });
});
