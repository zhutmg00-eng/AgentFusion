/**
 * BUG-05 Node 侧回归测试：
 * - 长会话（>2000 条或高序号 seq）必须使用数据库真实 MAX(seq) 而非 messages.length；
 * - GET /recap?defer_ack=1 不提前消耗 lastOpenedAt / lastAutoShownRecapId；
 * - 只有客户端解码并展示后调 POST /recap/ack 才幂等消耗，71h 不弹 / 73h 弹一次 / manual=1 可手动打开；
 * - aux 设置支持 camelCase 与 snake_case 双向兼容并跨重启持久化。
 */
import "./_helpers/env.mjs";
import assert from "node:assert/strict";
import { test } from "node:test";
import { startServer } from "../src/api/server.js";
import { closeKernelStores } from "../src/harness/kernel_backend.js";

const HOUR = 3600_000;

function httpClient(server) {
  return async (urlPath, method = "GET", body) => {
    const res = await fetch(server.url + urlPath, {
      method,
      ...(body !== undefined ? { headers: { "Content-Type": "application/json" }, body: JSON.stringify(body) } : {}),
    });
    let json = null;
    try { json = await res.json(); } catch { /* ignore */ }
    return { status: res.status, json };
  };
}

test("BUG-05 Node: 长会话使用真实 MAX(seq) 判过期，且 defer_ack + POST /recap/ack 不提前消耗展示资格", async (t) => {
  const server = await startServer({ host: "127.0.0.1", port: 0, skipGateway: true });
  t.after(async () => { await server.close(); closeKernelStores(); });
  const http = httpClient(server);

  const created = await http("/api/sessions", "POST", { session_id: "b05-long", allow_empty: true });
  assert.equal(created.status, 201);

  // 直接向 SQLite 写入高序号消息（模拟长会话窗口截断后 seq=2505，而内存中 messages.length 远小于 2505）
  server.app.store.prepare(
    "INSERT INTO harness_messages(session_id, seq, speaker, content, kind, ts) VALUES(?,?,?,?,?,?)",
  ).run("b05-long", 2500, "user", "早期长会话任务", "user", "2026-12-20T00:00:00.000Z");
  server.app.store.prepare(
    "INSERT INTO harness_messages(session_id, seq, speaker, content, kind, ts) VALUES(?,?,?,?,?,?)",
  ).run("b05-long", 2505, "assistant", "后续又推进了 5 条消息", "assistant", "2026-12-25T00:00:00.000Z");

  // 写入一份只覆盖到 seq=2500 的回顾（generatedAt 为数值毫秒时间戳，与生产一致）
  const recap = {
    id: "recap_long_2500",
    sessionId: "b05-long",
    coveredFrom: 1,
    coveredSeq: 2500,
    generatedAt: Date.now() - 10 * HOUR,
    sections: {
      done: [{ text: "完成了核心接口迁移", ref: 2500 }],
      pending: [{ text: "待确认压测阈值" }],
      next: [{ text: "执行回归测试", source: "user" }],
    },
    summary: "已完成：完成了核心接口迁移",
  };
  server.app.store.saveRecap("b05-long", recap);

  // 1) 71h 不弹
  const opened71 = Date.now() - 71 * HOUR;
  server.app.store.noteSessionOpened("b05-long", opened71);
  const r71 = await http("/api/sessions/b05-long/recap?defer_ack=1");
  assert.equal(r71.status, 200);
  assert.equal(r71.json.show, false);
  assert.equal(r71.json.reason, "interval_not_reached");
  assert.equal(server.app.store.getRecapState("b05-long").lastOpenedAt, opened71, "defer_ack=1 不得提前改写 lastOpenedAt");

  // 2) 73h + defer_ack=1：展示且基于真实 MAX(seq)=2505 > 2500 正确判定 stale=true！
  const opened73 = Date.now() - 73 * HOUR;
  server.app.store.noteSessionOpened("b05-long", opened73);
  const r73First = await http("/api/sessions/b05-long/recap?defer_ack=1");
  assert.equal(r73First.status, 200);
  assert.equal(r73First.json.show, true);
  assert.equal(r73First.json.stale, true, "真实 MAX(seq)=2505 > coveredSeq=2500 必须判为 stale=true（旧 messages.length=0 会误判 false！）");
  assert.equal(r73First.json.nextStepDraft, "执行回归测试");

  // 模拟客户端解码/渲染失败或中途切走：未调 /ack，再次打开依然必须能自动展示！
  const r73Retry = await http("/api/sessions/b05-long/recap?defer_ack=1");
  assert.equal(r73Retry.json.show, true, "未确认展示前不得消耗自动展示资格");
  assert.equal(server.app.store.getRecapState("b05-long").lastAutoShownRecapId, null);

  // 客户端成功渲染后调用 POST /recap/ack 幂等确认
  const ack = await http("/api/sessions/b05-long/recap/ack", "POST", { recap_id: recap.id, shown: true });
  assert.equal(ack.status, 200);
  assert.equal(server.app.store.getRecapState("b05-long").lastAutoShownRecapId, recap.id);
  // 幂等重放 ack
  const ack2 = await http("/api/sessions/b05-long/recap/ack", "POST", { recap_id: recap.id, shown: true });
  assert.equal(ack2.status, 200);

  // 确认后再切回来：不再自动弹出
  server.app.store.noteSessionOpened("b05-long", Date.now() - 73 * HOUR);
  const afterAck = await http("/api/sessions/b05-long/recap?defer_ack=1");
  assert.equal(afterAck.json.show, false);
  assert.equal(afterAck.json.reason, "already_shown");

  // 手动打开（?manual=1）仍可查看回顾内容
  const manual = await http("/api/sessions/b05-long/recap?manual=1");
  assert.equal(manual.status, 200);
  assert.equal(manual.json.show, true);
  assert.equal(manual.json.reason, "manual");
  assert.equal(manual.json.recap.id, recap.id);
});
