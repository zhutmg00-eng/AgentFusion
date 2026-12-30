/**
 * BUG-03 & BUG-08 回归测试：
 * - BUG-03：未配置辅助模型期间创建的历史会话不得积压成 queued 任务并在后续配置/重启后批量回放计费；
 *           旧库遗留未授权 queued 任务也不得回放；禁用/切模型/切服务商必须取消待执行任务。
 * - BUG-08：pre-aux 老库升级与已错误迁移的库中，历史/手动标题不得被自动命名覆盖；
 *           手动重命名不改会话排序字段且立即取消在途标题任务；纯附件与粘贴长文区分正确。
 */
import "./_helpers/env.mjs";
import assert from "node:assert/strict";
import path from "node:path";
import { DatabaseSync } from "node:sqlite";
import { test } from "node:test";
import { TEST_DATA_ROOT } from "./_helpers/env.mjs";
import { Store } from "../src/store.js";
import { startServer } from "../src/api/server.js";
import { AUX_PURPOSES, ModelGateway } from "../src/kernel/model/gateway.js";
import { closeKernelStores } from "../src/harness/kernel_backend.js";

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

async function until(pred, label, timeoutMs = 4000) {
  const deadline = Date.now() + timeoutMs;
  while (Date.now() < deadline) {
    if (pred()) return;
    await new Promise((r) => setTimeout(r, 20));
  }
  throw new Error(`timeout waiting for: ${label}`);
}

function makeFakeEngine(onAux) {
  const auxCalls = [];
  const adapter = {
    async *stream(request) {
      if (request.purpose === "main") {
        yield { type: "text_delta", delta: "ok" };
        yield {
          type: "finish",
          message: { role: "assistant", content: [{ type: "text", text: "ok" }], stopReason: "stop", usage: { input: 10, output: 5, total: 15, cost: 0 } },
        };
        return;
      }
      auxCalls.push(request);
      const reply = onAux ? await onAux(request, auxCalls.length) : "自动生成的新标题";
      const usage = { input: 80, output: 10, total: 90, cost: 0 };
      yield { type: "text_delta", delta: reply };
      yield {
        type: "finish",
        message: { role: "assistant", content: [{ type: "text", text: reply }], stopReason: "stop", usage },
      };
    },
  };
  const mainModel = { id: "main-m", provider: "fake", contextWindow: 128000, maxTokens: 4096, reasoning: false };
  const auxModelA = { id: "aux-a", provider: "fake", contextWindow: 32000, maxTokens: 1024, reasoning: false };
  const auxModelB = { id: "aux-b", provider: "fake", contextWindow: 32000, maxTokens: 1024, reasoning: false };
  const engine = {
    provider: "fake",
    gatewayUrl: "http://127.0.0.1:11434/v1",
    defaultModelId: mainModel.id,
    defaultModel: mainModel,
    models: [mainModel, auxModelA, auxModelB],
    modelGateway: new ModelGateway({ adapter, defaultModelId: mainModel.id }),
    getModel: (id) => engine.models.find((m) => m.id === id) || null,
    gatewayStatus: { ok: true, error: null },
  };
  return { engine, auxCalls };
}

test("BUG-03: 未配置辅助模型时创建多个会话，后续配置并重启不得批量补跑历史会话；旧库未授权 queued 也不得回放", async (t) => {
  const { engine: eng1, auxCalls: calls1 } = makeFakeEngine();
  let server1 = await startServer({ host: "127.0.0.1", port: 0, engine: eng1, skipGateway: true });
  t.after(async () => { if (server1) { await server1.close(); server1 = null; } closeKernelStores(); });
  const http1 = httpClient(server1);

  // 未配置 aux 模型期间创建 3 个会话（其中 1 个手动重命名）
  const s1 = await http1("/api/sessions", "POST", { prompt: "历史会话一：整理财务报表" });
  const s2 = await http1("/api/sessions", "POST", { prompt: "历史会话二：排查接口超时" });
  const s3 = await http1("/api/sessions", "POST", { prompt: "历史会话三：编写部署脚本" });
  assert.equal(s1.status, 201);
  assert.equal(s2.status, 201);
  assert.equal(s3.status, 201);
  for (const r of [s1, s2, s3]) await server1.app.harness.get(r.json.session_id).waitForIdle();
  await http1(`/api/sessions/${s2.json.session_id}`, "PATCH", { title: "用户手动命名的历史会话" });

  assert.equal(calls1.length, 0, "未配置辅助模型期间零调用");
  // 未配置期间不得落库 status=queued
  assert.notEqual(server1.app.store.getTitleState(s1.json.session_id).titleTask?.status, "queued", "未配置模型不得积压 queued 任务");

  // 同时手工注入一条旧版本遗留的未授权 queued 任务，验证升级后同样不会被回放
  server1.app.store.upsertHarnessSession({ session_id: "legacy-backlog", title: "旧版遗留标题", preset: "collaborate" });
  server1.app.store.compareAndSaveTitle("legacy-backlog", {
    expectRevision: 0,
    titleTask: { status: "queued", triggerSeq: 1, baseRevision: 0, excerpt: "旧版遗留内容" },
  });

  // 配置辅助模型，然后真实重启服务
  const cfg = await http1("/api/settings", "PUT", { aux: { modelId: "aux-a" } });
  assert.equal(cfg.status, 200);
  await server1.close();
  server1 = null;
  closeKernelStores();

  const { engine: eng2, auxCalls: calls2 } = makeFakeEngine();
  const server2 = await startServer({ host: "127.0.0.1", port: 0, engine: eng2, skipGateway: true });
  t.after(async () => { await server2.close(); closeKernelStores(); });
  const http2 = httpClient(server2);

  // 等待足够时间，确认历史会话与遗留未授权 queued 零回放调用
  await new Promise((r) => setTimeout(r, 250));
  assert.equal(calls2.length, 0, `重启后不得对未配置期间的历史会话或旧库遗留队列发起批量调用，实际调用了 ${calls2.length} 次`);
  assert.equal(server2.app.store.getHarnessSession(s1.json.session_id).title, "历史会话一：整理财务报表");
  assert.equal(server2.app.store.getHarnessSession(s2.json.session_id).title, "用户手动命名的历史会话");
  assert.equal(server2.app.store.getHarnessSession("legacy-backlog").title, "旧版遗留标题");

  // 配置后新建的会话必须正常触发一次自动标题
  const sNew = await http2("/api/sessions", "POST", { prompt: "新会话：核对线上网关限流配置" });
  assert.equal(sNew.status, 201);
  await server2.app.harness.get(sNew.json.session_id).waitForIdle();
  await until(() => server2.app.store.getTitleState(sNew.json.session_id).titleTask?.status === "done", "新会话触发标题生成");
  assert.equal(calls2.length, 1, "仅新会话触发一次辅助调用");
  assert.equal(server2.app.store.getHarnessSession(sNew.json.session_id).title, "自动生成的新标题");

  // 纯附件首轮零调用 → 后续补充文本触发一次
  const sAtt = await http2("/api/sessions", "POST", {
    inputs: [{ name: "长文本.md", content: "这是用户真正上传的同名文件，不是粘贴长文" }],
  });
  assert.equal(sAtt.status, 201);
  assert.equal(sAtt.json.title, "已添加 1 份资料", "同名真实附件仍应显示纯附件本地占位");
  await new Promise((r) => setTimeout(r, 120));
  assert.equal(calls2.length, 1, "纯附件首轮不得调用辅助模型");
  await http2(`/api/sessions/${sAtt.json.session_id}/messages`, "POST", { content: "帮我总结这份资料里的风险点" });
  await server2.app.harness.get(sAtt.json.session_id).waitForIdle();
  await until(() => server2.app.store.getTitleState(sAtt.json.session_id).titleTask?.status === "done", "补充文字后触发一次标题生成");
  assert.equal(calls2.length, 2, "补充文字后恰好多调用一次");
});

test("BUG-08: pre-aux 老库升级与已错误迁移的库中，历史/手动标题在继续对话后均不得被自动命名覆盖", async (t) => {
  // 1) 构造真正没有 title_source 列的 pre-aux 老库
  const oldDbPath = path.join(TEST_DATA_ROOT, `bug08-pre-aux-${Date.now()}.db`);
  const raw = new DatabaseSync(oldDbPath);
  raw.exec(`
    CREATE TABLE harness_sessions(
      session_id TEXT PRIMARY KEY,
      title TEXT,
      preset TEXT DEFAULT 'collaborate',
      project_id TEXT,
      status TEXT DEFAULT 'active',
      state TEXT DEFAULT 'idle',
      error TEXT,
      model TEXT,
      settings_json TEXT,
      created_at TEXT,
      updated_at TEXT,
      last_message_at TEXT
    );
    CREATE TABLE harness_messages(
      session_id TEXT NOT NULL,
      seq INTEGER NOT NULL,
      speaker TEXT,
      content TEXT,
      kind TEXT DEFAULT 'message',
      meta_json TEXT,
      ts TEXT,
      PRIMARY KEY(session_id, seq)
    );
  `);
  raw.prepare(
    `INSERT INTO harness_sessions(session_id, title, preset, status, state, created_at, updated_at, last_message_at)
     VALUES(?, ?, 'collaborate', 'active', 'idle', '2026-10-01T00:00:00.000Z', '2026-10-01T00:00:00.000Z', '2026-10-01T00:00:00.000Z')`,
  ).run("pre-aux-1", "老库手写标题：核心客户架构评审");
  raw.prepare(
    `INSERT INTO harness_messages(session_id, seq, speaker, content, kind, ts)
     VALUES('pre-aux-1', 1, 'user', '之前的讨论内容', 'user', '2026-10-01T00:00:00.000Z')`,
  ).run();
  raw.close();

  // 用真实 Store 升级打开老库
  const upgraded = new Store(oldDbPath);
  const upgradedState = upgraded.getTitleState("pre-aux-1");
  assert.notEqual(upgradedState.titleSource, "auto", "老库非空标题升级后绝不能标记为可覆盖的 auto");
  upgraded.close();

  // 2) 在完整服务中验证：已错误迁移成 title_source='auto'、title_task=null 但已有历史消息的老会话，继续对话不得被覆盖
  const { engine, auxCalls } = makeFakeEngine();
  const server = await startServer({ host: "127.0.0.1", port: 0, engine, skipGateway: true });
  t.after(async () => { await server.close(); closeKernelStores(); });
  const http = httpClient(server);
  await http("/api/settings", "PUT", { aux: { modelId: "aux-a" } });

  // 模拟一个已经被上一版错误迁移打成 title_source='auto'、revision=0、task=null 的老会话
  server.app.store.upsertHarnessSession({
    session_id: "buggy-migrated-1",
    title: "已升级旧库中的手写标题",
    preset: "collaborate",
    title_source: "auto",
  });
  server.app.store.appendHarnessMessage("buggy-migrated-1", { speaker: "user", content: "早期的需求", kind: "user" });
  server.app.store.appendHarnessMessage("buggy-migrated-1", { speaker: "assistant", content: "早期回复", kind: "assistant" });
  // 恢复进 harness manager
  await server.app.harness.restore();

  const msg = await http("/api/sessions/buggy-migrated-1/messages", "POST", { content: "补充一条新要求，排查支付回调" });
  assert.equal(msg.status, 202);
  await server.app.harness.get("buggy-migrated-1").waitForIdle();
  await new Promise((r) => setTimeout(r, 150));

  assert.equal(auxCalls.length, 0, "来源不明的历史非空标题不得触发自动命名覆盖");
  assert.equal(server.app.store.getHarnessSession("buggy-migrated-1").title, "已升级旧库中的手写标题");

  // 3) 手动重命名必须保留排序字段 updated_at / last_message_at 不变，且取消正在进行的标题生成
  let releaseTitle;
  const titleInFlight = new Promise((r) => { releaseTitle = r; });
  const { engine: engSlow, auxCalls: slowCalls } = makeFakeEngine(async () => {
    await titleInFlight;
    return "迟到的自动标题";
  });
  const serverSlow = await startServer({ host: "127.0.0.1", port: 0, engine: engSlow, skipGateway: true });
  t.after(async () => { releaseTitle(); await serverSlow.close(); closeKernelStores(); });
  const httpSlow = httpClient(serverSlow);
  await httpSlow("/api/settings", "PUT", { aux: { modelId: "aux-a" } });

  const created = await httpSlow("/api/sessions", "POST", { prompt: "请帮我写一份容灾演练方案" });
  const sid = created.json.session_id;
  await until(() => slowCalls.length === 1, "标题请求已在途");
  await serverSlow.app.harness.get(sid).waitForIdle();
  const beforeRename = serverSlow.app.store.getHarnessSession(sid);

  // 通过 PATCH 手动重命名
  await new Promise((r) => setTimeout(r, 30));
  const patched = await httpSlow(`/api/sessions/${sid}`, "PATCH", { title: "用户手动锁定标题" });
  assert.equal(patched.status, 200);
  const afterRename = serverSlow.app.store.getHarnessSession(sid);
  assert.equal(afterRename.title, "用户手动锁定标题");
  assert.equal(afterRename.title_source, "manual");
  assert.equal(afterRename.updated_at, beforeRename.updated_at, "手动重命名不得修改 updated_at 破坏排序");
  assert.equal(afterRename.last_message_at, beforeRename.last_message_at, "手动重命名不得修改 last_message_at");

  // 放行迟到的模型结果，必须被锁定守卫拒绝
  releaseTitle();
  await new Promise((r) => setTimeout(r, 120));
  assert.equal(serverSlow.app.store.getHarnessSession(sid).title, "用户手动锁定标题", "迟到模型结果绝不得覆盖手动重命名");

  // 4) 切换辅助模型或关闭辅助模型时，已排队但未执行的旧配置任务必须取消，不得在重启后沿旧队列执行
  serverSlow.app.store.upsertHarnessSession({ session_id: "switch-pending", title: "切模型前占位", preset: "collaborate" });
  serverSlow.app.store.compareAndSaveTitle("switch-pending", {
    expectRevision: 0,
    titleTask: {
      status: "queued",
      authorized: true,
      modelId: "aux-a",
      provider: "fake",
      gatewayUrl: "http://127.0.0.1:11434/v1",
      triggerSeq: 1,
      baseRevision: 0,
      excerpt: "切换前排队的任务",
    },
  });
  await httpSlow("/api/settings", "PUT", { aux: { modelId: "aux-b" } });
  const afterSwitch = serverSlow.app.store.getTitleState("switch-pending");
  assert.equal(afterSwitch.titleTask.status, "skipped", "切换辅助模型后旧模型排队任务必须立即置为 skipped");
  assert.equal(afterSwitch.titleTask.reason, "aux_config_changed");
});
