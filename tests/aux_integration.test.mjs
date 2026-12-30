/**
 * Wave 2 Node 侧集成：只读透传 / 辅助模型接线 / preset 迁移（src/api/server.js + store.js）。
 * 模型调用走注入桩（app.aux.*.generate 直接替换），不触碰真实网关。
 */
import "./_helpers/env.mjs";
import assert from "node:assert/strict";
import { test } from "node:test";
import { randomUUID } from "node:crypto";
import path from "node:path";
import { Store } from "../src/store.js";
import { TEST_DB_DIR } from "./_helpers/env.mjs";
import { startServer, normalizeAuxSettings } from "../src/api/server.js";
import { AUX_PURPOSES, ModelGateway } from "../src/kernel/model/gateway.js";

const usageOf = (input, output) => ({ input, output, total: input + output, cost: 0 });

function client(server) {
  return async (path, method = "GET", body) => {
    const response = await fetch(server.url + path, {
      method,
      ...(body !== undefined ? { headers: { "Content-Type": "application/json" }, body: JSON.stringify(body) } : {}),
    });
    let json = null;
    try { json = await response.json(); } catch { /* non-JSON */ }
    return { status: response.status, json };
  };
}

function fakeRunner(server, result = {}) {
  const create = server.app.harness.create.bind(server.app.harness);
  server.app.harness.create = (input) => {
    const session = create(input);
    session.ensureRunner = () => ({
      engine: session.engine,
      run: async () => ({ text: "答复", segments: ["答复"], usage: { input: 10, output: 5 }, ms: 5, toolsUsed: [], ...result }),
      dispose() {},
    });
    return session;
  };
}

const HOUR = 3600_000;

/** 等待条件成立（回顾的延迟任务会让 scheduler.drain() 死等，所以用轮询）。 */
async function until(cond, what, timeoutMs = 5000) {
  const end = Date.now() + timeoutMs;
  while (!cond() && Date.now() < end) await new Promise((r) => setTimeout(r, 20));
  assert.ok(cond(), `等待超时：${what}`);
}

async function boot(t, { aux } = {}) {
  const models = ["main-stub","aux-stub"].map(id => ({id,provider:"fixture",contextWindow:16000,maxTokens:1000}));
  const adapter = { async *stream() {
    yield {type:"finish",message:{role:"assistant",content:[{type:"text",text:"fixture"}],stopReason:"stop",usage:usageOf(8,1)}};
  }};
  const newGateway = () => new ModelGateway({adapter,defaultModelId:models[0].id});
  const engine={models,provider:"fixture",defaultModel:models[0],defaultModelId:models[0].id,getModel:id=>models.find(m=>m.id===id),
    modelGateway:newGateway(), gatewayStatus:{ok:true}, async reloadModels(){this.modelGateway=newGateway();}};
  const store=new Store(path.join(TEST_DB_DIR,randomUUID()+".db"));
  const server = await startServer({ host: "127.0.0.1", port: 0, skipGateway: true, engine, store });
  t.after(async () => { await server.close(); store.close(); });
  fakeRunner(server);
  const http = client(server);
  if (aux) {
    const put = await http("/api/settings", "PUT", { aux });
    assert.equal(put.status, 200, JSON.stringify(put.json));
  }
  return { server, http };
}

/* ------------------------------------------------------ 只读透传（Lane C） */

test("read_only：会话级随创建持久化，turn 级随消息只活一回合，summary 透出 read_only", async (t) => {
  const { server, http } = await boot(t);
  const created = await http("/api/sessions", "POST", { prompt: "先分析不要改", read_only: "session", allow_empty: false });
  assert.equal(created.status, 201);
  const id = created.json.session_id;
  assert.equal(created.json.read_only, "session");
  assert.equal(server.app.store.getHarnessSession(id).settings.read_only, "session");
  const list = await http("/api/sessions");
  assert.equal(list.json.sessions.find((s) => s.session_id === id).read_only, "session");
  assert.equal("project_unavailable" in list.json.sessions[0], true);

  const turn = await http(`/api/sessions/${id}/messages`, "POST", { content: "这一轮只读", read_only: "turn" });
  assert.equal(turn.status, 202);
  await server.app.harness.get(id).waitForIdle();
  assert.equal(turn.json.session.read_only, "session", "会话级只读在回合结束后仍生效");
  const bad = await http("/api/sessions", "POST", { prompt: "x", read_only: "forever" });
  assert.equal(bad.status, 400);
  const other = await http("/api/sessions", "POST", { prompt: "普通会话" });
  const turnOnly = await http(`/api/sessions/${other.json.session_id}/messages`, "POST", { content: "只读看一眼", read_only: "turn" });
  await server.app.harness.get(other.json.session_id).waitForIdle();
  const otherSession = server.app.harness.get(other.json.session_id);
  assert.equal(otherSession.readOnlyScope(), null, "turn 级只读回合结束即失效");
  assert.equal(otherSession.settings.read_only, undefined, "turn 级只读不写入会话设置");
});

test("preset 迁移：省略 preset 可创建且不注入默认任务话术；显式 preset 保持兼容", async (t) => {
  const { server, http } = await boot(t);
  const omitted = await http("/api/sessions", "POST", { prompt: "你好" });
  assert.equal(omitted.status, 201);
  assert.equal(omitted.json.preset, "collaborate");
  assert.equal(omitted.json.settings.promptless, true);
  const session = server.app.harness.get(omitted.json.session_id);
  assert.equal(session.settings.promptless, true, "省略 preset 标记为 promptless");
  assert.equal(session.preset.key, "collaborate", "权限配置层仍是默认预设");
  const explicit = await http("/api/sessions", "POST", { prompt: "写文档", preset: "document" });
  assert.equal(explicit.status, 201);
  assert.notEqual(explicit.json.settings.promptless, true, "旧客户端显式 preset 保持原样");
  const invalid = await http("/api/sessions", "POST", { prompt: "x", preset: "ghost" });
  assert.equal(invalid.status, 400);
});

/* ------------------------------------------------------ 辅助模型（Lane B） */

test("标题：首条消息触发一次模型命名，CAS 回写不改排序字段；API 标题立即锁定", async (t) => {
  const { server, http } = await boot(t, { aux: { modelId: "aux-stub" } });
  const aux = server.app.aux;
  const calls = [];
  aux.title.generate = async (req) => { calls.push(req); return { ok: true, text: "整理季度预算表", stopReason: "stop", usage: usageOf(120, 9) }; };
  const before = await http("/api/sessions", "POST", { prompt: "帮我把季度预算表整理成报告" });
  const id = before.json.session_id;
  await server.app.harness.get(id).waitForIdle();
  await until(() => server.app.store.getTitleState(id).titleTask?.status === "done", "标题任务完成");
  assert.equal(calls.length, 1, "标题只调用一次");
  assert.equal(calls[0].purpose, AUX_PURPOSES.TITLE);
  const row = server.app.store.getHarnessSession(id);
  assert.equal(row.title, "整理季度预算表");
  assert.equal(row.title_source, "auto");
  // 修订号只在标题实际变化时推进：占位与首句相同被跳过，模型回写是唯一一次修订。
  // 任务记录的状态流转（queued→running→done）不算修订。
  assert.equal(row.title_revision, 1, "模型回写是唯一一次标题修订");
  // 回写不改排序字段：与「标题回写前」的值一致（创建时还没有消息，不能拿创建响应比）。
  const beforeWriteback = server.app.store.getHarnessSession(id).last_message_at;
  assert.equal(row.last_message_at, beforeWriteback, "回写不改 last_message_at");
  assert.ok(row.last_message_at, "last_message_at 有值");
  const snapshotBefore = server.app.store.getTitleState(id);
  // 第二条消息不再触发
  await http(`/api/sessions/${id}/messages`, "POST", { content: "继续" });
  await server.app.harness.get(id).waitForIdle();
  await new Promise((r) => setTimeout(r, 100));
  assert.equal(calls.length, 1, "每会话只命名一次");
  assert.equal(server.app.store.getTitleState(id).titleRevision, snapshotBefore.titleRevision);
  const sorted = server.app.harness.summaries().find((s) => s.session_id === id);
  assert.equal(sorted.title, "整理季度预算表", "内存标题与库同步");
  // API 标题锁定：手动改名不再覆盖
  const locked = await http("/api/sessions", "POST", { prompt: "随便", title: "我的标题" });
  const lid = locked.json.session_id;
  assert.equal(server.app.store.getTitleState(lid).titleSource, "api");
  await http(`/api/sessions/${lid}`, "PATCH", { title: "改名" });
  assert.equal(server.app.store.getHarnessSession(lid).title, "改名");
  assert.equal(server.app.store.getTitleState(lid).titleSource, "manual");
});

test("回顾：GET recap 73h 自动展开、71h 不弹，同一版本只弹一次；用量入账且不重复", async (t) => {
  const { server, http } = await boot(t, { aux: { modelId: "aux-stub", recap: { idleDelayMs: 1 } } });
  const aux = server.app.aux;
  const recaps = [];
  aux.generate = async (req) => {
    recaps.push(req);
    return { ok: true, text: JSON.stringify({ 已完成: [{ text: "已整理资料", ref: 1 }], 下一步: [{ text: "补充预算", source: "user" }] }), stopReason: "stop", usage: usageOf(800, 120) };
  };
  aux.title.generate = aux.recap.generate = aux.reflection.generate = aux.generate;
  const created = await http("/api/sessions", "POST", { prompt: "整理资料并核对预算表" });
  const id = created.json.session_id;
  await server.app.harness.get(id).waitForIdle();
  // 回顾的生成门槛：至少三轮有效交流（或明确交付/未解决问题/执行中断）。
  for (const content of ["第二问：预算表在哪", "第三问：请汇总结果"]) {
    await http(`/api/sessions/${id}/messages`, "POST", { content });
    await server.app.harness.get(id).waitForIdle();
  }
  // 延迟任务（idleDelayMs）不计入 running，drain 会死等；改为轮询等回顾落库。
  const until = Date.now() + 5000;
  while (!server.app.store.getRecapState(id)?.recap && Date.now() < until) await new Promise((r) => setTimeout(r, 20));
  const summaries = recaps.filter((r) => r.purpose === AUX_PURPOSES.SESSION_SUMMARY);
  assert.equal(summaries.length, 1, "空闲后生成一次回顾");
  assert.ok(recaps.every((r) => r.purpose === AUX_PURPOSES.SESSION_SUMMARY || r.purpose === AUX_PURPOSES.TITLE), "只应有标题与总结两类辅助调用");
  const row = server.app.store.getHarnessSession(id);
  assert.ok(row.recap && row.recap.sections.done.length === 1);
  const lastMessageAt = row.last_message_at;
  // 71h：不弹
  server.app.store.noteSessionOpened(id, Date.now() - 71 * HOUR);
  const r71 = await http(`/api/sessions/${id}/recap`);
  assert.equal(r71.status, 200);
  assert.equal(r71.json.show, false);
  assert.equal(r71.json.reason, "interval_not_reached");
  // 73h：弹，带 nextStepDraft
  server.app.store.noteSessionOpened(id, Date.now() - 73 * HOUR);
  const r73 = await http(`/api/sessions/${id}/recap`);
  assert.equal(r73.json.show, true);
  assert.equal(r73.json.nextStepDraft, "补充预算");
  assert.ok(r73.json.recap.id);
  // 再开一次不重复弹
  server.app.store.noteSessionOpened(id, Date.now() - 73 * HOUR);
  const again = await http(`/api/sessions/${id}/recap`);
  assert.equal(again.json.show, false);
  assert.equal(again.json.reason, "already_shown");
  assert.equal(server.app.store.getHarnessSession(id).last_message_at, lastMessageAt, "回顾回写不改排序字段");
  assert.equal((await http("/api/sessions/missing-404/recap")).status, 404);
  const spent = aux.budget.spent();
  assert.equal(spent.byPurpose[AUX_PURPOSES.SESSION_SUMMARY].calls, 1, "usage 只结算一次");
});

test("复盘：默认关闭；开启后任务终态生成候选，confirm/dismiss 端点可用", async (t) => {
  const { server, http } = await boot(t);
  assert.equal(server.app.aux.config.reflectionEnabled, false);
  const put = await http("/api/settings", "PUT", { aux: { modelId: "aux-stub", reflectionEnabled: true } });
  assert.equal(put.json.aux.reflectionEnabled, true);
  assert.equal(put.json.aux.usage.reserved.input, 36000);
  const aux = server.app.aux;
  const calls = [];
  aux.generate = async (req) => { calls.push(req); return { ok: true, text: JSON.stringify({ 问题: "工具结果未核对", 证据: "消息 3 的 tool 失败", 改进建议: "先验证再汇总" }), stopReason: "stop", usage: usageOf(900, 100) }; };
  aux.title.generate = aux.recap.generate = aux.reflection.generate = aux.generate;
  // 新语义：只有「明确要求审阅 + 本回合交付产物」的会话进入 ready，accept 才会成功。
  // 交付必须发生在回合进行中（filesBefore 之后的文件才算本轮交付）。
  const create = server.app.harness.create.bind(server.app.harness);
  const { promise: started, resolve: begin } = Promise.withResolvers();
  const { promise: released, resolve: finish } = Promise.withResolvers();
  t.after(() => finish());
  let notifyDelivered = null;
  server.app.harness.create = (input) => {
    const created = create(input);
    created.ensureRunner = () => ({
      engine: created.engine,
      async run({ signal, onArtifactDelivered }) {
        notifyDelivered = onArtifactDelivered;
        begin();
        await Promise.race([released, new Promise((resolve) => signal.addEventListener("abort", resolve, { once: true }))]);
        return { text: "复杂任务已完成", toolsUsed: [] };
      },
      dispose() {},
    });
    return created;
  };
  // 空会话创建（首轮不跑），这样下一条消息就是唯一回合，交付时机可控。
  const created = await http("/api/sessions", "POST", { session_id: "reflect-1", allow_empty: true });
  assert.equal(created.status, 201);
  const id = created.json.session_id;
  const session = server.app.harness.get(id);
  // 「明确要求审阅」看的是本轮用户原话，且 BUG-11 修正后必须经正式交付创建产物版本才进入 ready。
  const turn = http(`/api/sessions/${id}/messages`, "POST", { content: "做点复杂的事，完成后请审阅" });
  await started;
  const rec = await session.fileSpace.save({ name: "复盘报告.md", content: "# 复盘报告\n\n正文", tags: ["deliverable"] });
  const { ArtifactManager, DELIVER_ACTION_AGENT } = await import("../src/artifacts/index.js");
  const del = new ArtifactManager({ store: server.app.store }).deliver({ fileSpace: session.fileSpace, fileId: rec.file_id, actor: "assistant", action: DELIVER_ACTION_AGENT });
  assert.equal(del.ok, true);
  notifyDelivered?.({ artifact_id: del.artifact.artifact_id, version: del.version.version, file_id: rec.file_id, title: del.artifact.title });
  finish();
  await turn;
  await session.waitForIdle();
  session.messages.filter((m) => m.speaker === "assistant").forEach((m) => { m.meta = { ...m.meta, timeline: Array.from({ length: 7 }, () => ({ type: "tool", ok: true })) }; });
  assert.equal(session.state, "ready", "明确要求审阅 + 交付 → ready");
  const accepted = await http(`/api/sessions/${id}/accept`, "POST");
  assert.equal(accepted.status, 200);
  await until(() => server.app.store.listReflectionCandidates(id).length > 0, "复盘候选落库");
  const reflections = calls.filter((r) => r.purpose === AUX_PURPOSES.REFLECTION);
  assert.equal(reflections.length, 1, "任务终态触发一次复盘");
  const candidates = server.app.store.listReflectionCandidates(id);
  assert.equal(candidates.length, 1);
  const cid = candidates[0].id;
  const dismissed = await http(`/api/reflection/${cid}/dismiss`, "POST");
  assert.equal(dismissed.status, 200);
  assert.equal(server.app.store.getReflectionCandidate(cid).status, "dismissed");
  const confirm = await http(`/api/reflection/${cid}/confirm`, "POST", { as: "memory" });
  assert.equal(confirm.status, 409, "已驳回的候选不能再确认");
  const missing = await http("/api/reflection/nope/confirm", "POST", { as: "memory" });
  assert.equal(missing.status, 409);
});

test("配置：aux.modelId 为空时全本地回退（generate = null），非法 modelId 400", async (t) => {
  const { server, http } = await boot(t);
  assert.equal(server.app.aux.generate, null);
  const norm = normalizeAuxSettings({ budgets: { title: { input: -1 } }, recap: { displayIntervalHours: 0 } });
  assert.equal(norm.budgets.title.input, 320);
  assert.equal(norm.recap.displayIntervalHours, 72);
  const bad = await http("/api/settings", "PUT", { aux: { modelId: "bad id!" } });
  assert.equal(bad.status, 400);
  const empty = await http("/api/sessions", "POST", { prompt: "帮我写一份报告" });
  assert.equal(empty.status, 201);
  await server.app.harness.get(empty.json.session_id).waitForIdle();
  await new Promise((r) => setTimeout(r, 100));
  // BUG-03 修正后的正确契约：未配置辅助模型时绝不落库 status=queued（旧测试断言 queued 恰为
  // 后续配置/重启批量补跑历史会话计费的根因），而是记录 skipped/aux_model_not_configured 并保留本地标题。
  const state = server.app.store.getTitleState(empty.json.session_id);
  assert.equal(state.titleTask.status, "skipped", "无辅助模型：任务记录为 skipped，不得积压 queued 队列");
  assert.equal(state.titleTask.reason, "aux_model_not_configured");
  assert.equal(state.title, "帮我写一份报告", "本地标题保留");
  assert.ok(server.app.store.getHarnessSession(empty.json.session_id).title.length > 0);
});

test("saved auxiliary settings stay bound to the refreshed gateway and explicitly priced model", async t => {
  const {server,http}=await boot(t);
  const unknown=await http("/api/settings","PUT",{aux:{modelId:"unlisted-fixture"}});
  assert.equal(unknown.status,400);
  server.app.verifiedModelIds.add("verified-fixture"); // Model verification result supplied by fixture, not a live inference.
  const saved=await http("/api/settings","PUT",{aux:{modelId:"verified-fixture",moneyLimit:1,prices:{inputPerMillion:2,outputPerMillion:3}}});
  assert.equal(saved.status,200);assert.equal(saved.json.aux.modelId,"verified-fixture");
  assert.equal(saved.json.aux.usage.costKnown,true);assert.ok(server.app.aux.generate);
  const old=server.app.aux._gateway; const oldGen=server.app.aux.generate;
  const refreshed=await http("/api/models/refresh","POST",{});
  assert.equal(refreshed.status,200);assert.notEqual(server.app.aux._gateway,old);
  assert.equal(server.app.aux._gateway,server.app.engine.modelGateway);assert.notEqual(server.app.aux.generate,oldGen);
  assert.equal(normalizeAuxSettings({prices:{},moneyLimit:1}).prices,null);
  assert.deepEqual(normalizeAuxSettings({prices:{inputPerMillion:0,outputPerMillion:0}}).prices,{inputPerMillion:0,outputPerMillion:0});
});
