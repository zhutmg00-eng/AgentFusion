/**
 * HTTP 输入上限：请求 `model` 的长度、类型与模型目录校验。
 */
import "./_helpers/env.mjs";
import { test } from "node:test";
import assert from "node:assert/strict";
import { startServer } from "../src/api/server.js";

function client(server) {
  return async (url, method = "GET", body) => {
    const response = await fetch(server.url + url, {
      method,
      ...(body !== undefined ? { headers: { "Content-Type": "application/json" }, body: JSON.stringify(body) } : {}),
    });
    let json = null;
    try { json = await response.json(); } catch { /* non-JSON */ }
    return { status: response.status, json };
  };
}

test("model 参数：长度上限、类型与模型目录校验", async (t) => {
  const server = await startServer({ port: 0, host: "127.0.0.1", skipGateway: true });
  t.after(() => server.close());
  const req = client(server);
  const models = await req("/api/models");
  assert.equal(models.status, 200);
  const known = models.json.data[0].id;
  const before = (await req("/api/sessions")).json.sessions.length;

  for (const [model, code] of [["x".repeat(300), undefined], ["bad id", undefined], [123, undefined], ["nope/not-in-catalog", "UNKNOWN_MODEL"]]) {
    const r = await req("/api/sessions", "POST", { preset: "collaborate", prompt: "", allow_empty: true, model });
    assert.equal(r.status, 400, `model=${String(model).slice(0, 20)}`);
    if (code) assert.equal(r.json.code, code);
  }
  assert.equal((await req("/api/sessions")).json.sessions.length, before, "被拒请求不得留下会话");

  const ok = await req("/api/sessions", "POST", { session_id: "model-ok-1", preset: "collaborate", prompt: "", allow_empty: true, model: known });
  assert.equal(ok.status, 201, JSON.stringify(ok.json));
  const blank = await req("/api/sessions", "POST", { session_id: "model-ok-2", preset: "collaborate", prompt: "", allow_empty: true, model: "  " });
  assert.equal(blank.status, 201, "空白 model 视为缺省");

  const msg = await req("/api/sessions/model-ok-1/messages", "POST", { content: "你好", model: "nope/not-in-catalog" });
  assert.equal(msg.status, 400);
  assert.equal(msg.json.code, "UNKNOWN_MODEL");
  const longMsg = await req("/api/sessions/model-ok-1/messages", "POST", { content: "你好", model: "m".repeat(257) });
  assert.equal(longMsg.status, 400);
});
