/**
 * HTTP 输入上限：ask 回答长度上限与 413 透传。
 */
import "./_helpers/env.mjs";
import { test } from "node:test";
import assert from "node:assert/strict";
import http from "node:http";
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

// 原始请求：写完整超大正文后读取响应，确认收到的是 413 而不是连接被直接掐断。
function rawPost(server, url, payload) {
  return new Promise((resolve, reject) => {
    const target = new URL(server.url + url);
    const req = http.request({ hostname: target.hostname, port: target.port, path: target.pathname, method: "POST", headers: { "Content-Type": "application/json", "Content-Length": Buffer.byteLength(payload) } }, (res) => {
      const chunks = [];
      res.on("data", (c) => chunks.push(c));
      res.on("end", () => resolve({ status: res.statusCode, text: Buffer.concat(chunks).toString("utf8") }));
    });
    req.on("error", reject);
    req.end(payload);
  });
}

test("ask answer: 限 16000 字符，超大正文如实返回 413", async (t) => {
  const server = await startServer({ port: 0, host: "127.0.0.1", skipGateway: true });
  t.after(() => server.close());
  const req = client(server);
  const created = await req("/api/sessions", "POST", { session_id: "ask-limit-1", preset: "collaborate", prompt: "", allow_empty: true });
  assert.equal(created.status, 201);
  const session = server.app.harness.get("ask-limit-1");
  session._handleAsk({ question: "写多少？", options: ["a"] });
  const [{ id }] = session.pendingAsksView();
  const answerUrl = `/api/sessions/ask-limit-1/asks/${id}/answer`;

  const tooLong = await req(answerUrl, "POST", { text: "字".repeat(16001) });
  assert.equal(tooLong.status, 400);
  assert.equal(tooLong.json.code, "ANSWER_TOO_LONG");
  assert.equal(session.pendingAsksView().length, 1, "超长回答不得注入");

  const huge = await rawPost(server, answerUrl, JSON.stringify({ text: "x".repeat(11 * 1024 * 1024) }));
  assert.equal(huge.status, 413, huge.text);
  assert.equal(session.pendingAsksView().length, 1, "413 不得当成回答");

  const exact = await req(answerUrl, "POST", { text: "字".repeat(16000) });
  assert.equal(exact.status, 200);
  assert.equal(exact.json.ask.answer.length, 16000);
});
