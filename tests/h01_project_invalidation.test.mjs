/**
 * H-01 回归测试：项目改路径、删除、目录失效/恢复、重启、多会话共享及运行中冲突保护。
 * 全部路径严格限定在测试隔离目录（D 盘 TEST_DATA_ROOT）内。
 */
import "./_helpers/env.mjs";
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import { test } from "node:test";
import { TEST_DATA_ROOT } from "./_helpers/env.mjs";
import { startServer } from "../src/api/server.js";
import { ModelGateway } from "../src/kernel/model/gateway.js";
import { closeKernelStores } from "../src/harness/kernel_backend.js";

function httpClient(server) {
  return async (urlPath, method = "GET", body) => {
    const res = await fetch(server.url + urlPath, {
      method,
      ...(body !== undefined ? { headers: { "Content-Type": "application/json" }, body: JSON.stringify(body) } : {}),
    });
    let json = null;
    try { json = await res.json(); } catch { /* non-JSON */ }
    return { status: res.status, json };
  };
}

/** Fake ModelGateway whose assistant writes a marker file using the real builtin `write` tool so we verify actual disk writes. */
function createWritingEngine(markerPrefix = "marker") {
  let seq = 0;
  const cwds = [];
  const adapter = {
    async *stream(req) {
      const hasTool = req.messages?.at(-1)?.role === "tool";
      // Extract cwd line from system prompt to cross-check runner's view too.
      const m = String(req.system || "").match(/工作区（cwd）：([^\n]+)/);
      if (!hasTool) {
        seq += 1;
        const filename = `${markerPrefix}-${seq}.txt`;
        cwds.push({ seq, cwd: m ? m[1].trim() : "", filename });
        const tc = { type: "tool_call", id: `w-${seq}`, name: "write", args: { path: filename, content: `turn-${seq}` } };
        yield tc;
        yield {
          type: "finish",
          message: { role: "assistant", content: [tc], stopReason: "tool_calls", usage: { input: 10, output: 5, total: 15, cost: 0 } },
        };
        return;
      }
      yield { type: "text_delta", delta: "written" };
      yield {
        type: "finish",
        message: { role: "assistant", content: [{ type: "text", text: "written" }], stopReason: "stop", usage: { input: 10, output: 5, total: 15, cost: 0 } },
      };
    },
  };
  const model = { id: "h01-model", provider: "test", contextWindow: 128000, maxTokens: 4096, reasoning: false };
  const engine = {
    provider: "test",
    defaultModelId: model.id,
    defaultModel: model,
    models: [model],
    modelGateway: new ModelGateway({ adapter, defaultModelId: model.id }),
    getModel: (id) => (id === model.id ? model : null),
    gatewayStatus: { ok: true, error: null },
  };
  return { engine, cwds };
}

test("H-01: 项目改路径 A→C 后，共享该项目的多个会话下一轮必须全部切到 C，不得继续写 A", async (t) => {
  const dirA = path.join(TEST_DATA_ROOT, "h01-move-A");
  const dirC = path.join(TEST_DATA_ROOT, "h01-move-C");
  fs.mkdirSync(dirA, { recursive: true });
  fs.mkdirSync(dirC, { recursive: true });

  const { engine } = createWritingEngine("move");
  const server = await startServer({ host: "127.0.0.1", port: 0, engine, skipGateway: true });
  t.after(async () => { await server.close(); closeKernelStores(); });
  const http = httpClient(server);

  const proj = await http("/api/projects", "POST", { name: "P-move", root_path: dirA });
  assert.equal(proj.status, 201);
  const pid = proj.json.project.id;

  // 两个会话共享同一个项目 P-move
  const s1 = await http("/api/sessions", "POST", { prompt: "s1 round 1", project_id: pid });
  const s2 = await http("/api/sessions", "POST", { prompt: "s2 round 1", project_id: pid });
  assert.equal(s1.status, 201);
  assert.equal(s2.status, 201);
  const sid1 = s1.json.session_id;
  const sid2 = s2.json.session_id;
  await server.app.harness.get(sid1).waitForIdle();
  await server.app.harness.get(sid2).waitForIdle();

  assert.equal(fs.existsSync(path.join(dirA, "move-1.txt")), true);
  assert.equal(fs.existsSync(path.join(dirA, "move-2.txt")), true);

  // 将项目根目录从 A 改为 C
  const upd = await http(`/api/projects/${pid}`, "PUT", { root_path: dirC });
  assert.equal(upd.status, 200);

  // 两个会话下一轮都必须写入 C，绝不能再写进 A
  await http(`/api/sessions/${sid1}/messages`, "POST", { content: "s1 round 2" });
  await server.app.harness.get(sid1).waitForIdle();
  await http(`/api/sessions/${sid2}/messages`, "POST", { content: "s2 round 2" });
  await server.app.harness.get(sid2).waitForIdle();

  assert.equal(fs.existsSync(path.join(dirA, "move-3.txt")), false, "s1 改路径后不得再写原目录 A");
  assert.equal(fs.existsSync(path.join(dirA, "move-4.txt")), false, "s2 改路径后不得再写原目录 A");
  assert.equal(fs.existsSync(path.join(dirC, "move-3.txt")), true, "s1 改路径后必须写入新目录 C");
  assert.equal(fs.existsSync(path.join(dirC, "move-4.txt")), true, "s2 改路径后必须写入新目录 C");
  assert.equal(path.resolve(server.app.harness.get(sid1).ensureRunner().cwd), path.resolve(dirC));
  assert.equal(path.resolve(server.app.harness.get(sid2).ensureRunner().cwd), path.resolve(dirC));
});

test("H-01: 删除项目后旧会话不得继续持有原目录 A，也不得隐式回退到默认项目；重启后同样保持隔离", async (t) => {
  const dirA = path.join(TEST_DATA_ROOT, "h01-del-A");
  fs.mkdirSync(dirA, { recursive: true });

  const { engine } = createWritingEngine("del");
  const server = await startServer({ host: "127.0.0.1", port: 0, engine, skipGateway: true });
  const http = httpClient(server);
  const defaultWorkspace = path.resolve(server.app.store.getProject("default-workspace")?.root_path || "");

  const proj = await http("/api/projects", "POST", { name: "P-del", root_path: dirA });
  assert.equal(proj.status, 201);
  const pid = proj.json.project.id;

  const s = await http("/api/sessions", "POST", { prompt: "first", project_id: pid });
  const sid = s.json.session_id;
  await server.app.harness.get(sid).waitForIdle();
  assert.equal(fs.existsSync(path.join(dirA, "del-1.txt")), true);

  // 删除项目
  const del = await http(`/api/projects/${pid}`, "DELETE");
  assert.equal(del.status, 200);

  // 下一轮不得写 A，也不得隐式回退到默认工作区根
  await http(`/api/sessions/${sid}/messages`, "POST", { content: "after delete" });
  await server.app.harness.get(sid).waitForIdle();

  assert.equal(fs.existsSync(path.join(dirA, "del-2.txt")), false, "删除项目后不得继续写入原目录 A");
  assert.equal(fs.existsSync(path.join(defaultWorkspace, "del-2.txt")), false, "不得隐式回退到默认项目根");
  const cwdAfterDel = path.resolve(server.app.harness.get(sid).ensureRunner().cwd);
  assert.notEqual(cwdAfterDel, path.resolve(dirA), "cwd 不得仍是原目录 A");
  assert.notEqual(cwdAfterDel, defaultWorkspace, "cwd 不得回退到默认项目");
  assert.ok(server.app.harness.get(sid).summary().project_unavailable, "删除后应明确标示项目不可用");

  await server.close();
  closeKernelStores();

  // 重启服务后再次验证
  const { engine: engine2 } = createWritingEngine("del-reboot");
  const server2 = await startServer({ host: "127.0.0.1", port: 0, engine: engine2, skipGateway: true });
  t.after(async () => { await server2.close(); closeKernelStores(); });
  const http2 = httpClient(server2);
  await http2(`/api/sessions/${sid}/messages`, "POST", { content: "after reboot" });
  await server2.app.harness.get(sid).waitForIdle();

  assert.equal(fs.existsSync(path.join(dirA, "del-reboot-1.txt")), false, "重启后仍不得写原目录 A");
  assert.equal(fs.existsSync(path.join(defaultWorkspace, "del-reboot-1.txt")), false, "重启后仍不得回退默认项目");
});

test("H-01: 目录失效后切换隔离工作区，恢复后自动重新生效；运行中改路径/删项目返回 409 冲突", async (t) => {
  const dirV = path.join(TEST_DATA_ROOT, "h01-vanish");
  const dirAlt = path.join(TEST_DATA_ROOT, "h01-alt");
  fs.mkdirSync(dirV, { recursive: true });
  fs.mkdirSync(dirAlt, { recursive: true });

  // 1) 目录失效与恢复
  const { engine } = createWritingEngine("vanish");
  const server = await startServer({ host: "127.0.0.1", port: 0, engine, skipGateway: true });
  t.after(async () => { await server.close(); closeKernelStores(); });
  const http = httpClient(server);

  const proj = await http("/api/projects", "POST", { name: "P-vanish", root_path: dirV });
  const pid = proj.json.project.id;
  const s = await http("/api/sessions", "POST", { prompt: "round 1", project_id: pid });
  const sid = s.json.session_id;
  await server.app.harness.get(sid).waitForIdle();
  assert.equal(fs.existsSync(path.join(dirV, "vanish-1.txt")), true);

  // 移除磁盘目录
  fs.rmSync(dirV, { recursive: true, force: true });
  await http(`/api/sessions/${sid}/messages`, "POST", { content: "round 2 missing" });
  await server.app.harness.get(sid).waitForIdle();
  assert.equal(fs.existsSync(dirV), false, "目录失效时不得私自重建原目录");
  assert.ok(server.app.harness.get(sid).summary().project_unavailable, "目录失效时应报告 project_unavailable");

  // 恢复磁盘目录
  fs.mkdirSync(dirV, { recursive: true });
  await http(`/api/sessions/${sid}/messages`, "POST", { content: "round 3 restored" });
  await server.app.harness.get(sid).waitForIdle();
  assert.equal(fs.existsSync(path.join(dirV, "vanish-3.txt")), true, "目录恢复后应重新写入项目目录");
  assert.equal(server.app.harness.get(sid).summary().project_unavailable, null, "恢复后应清除 project_unavailable");

  // 2) 运行中禁止静默改绑或删除项目（返回 409 冲突）
  const { promise: entered, resolve: markEntered } = Promise.withResolvers();
  const { promise: release, resolve: doRelease } = Promise.withResolvers();
  t.after(() => doRelease());
  const session = server.app.harness.get(sid);
  const realEnsure = session.ensureRunner.bind(session);
  session.ensureRunner = () => ({
    engine: session.engine,
    async run({ signal }) {
      markEntered();
      await Promise.race([release, new Promise((r) => signal.addEventListener("abort", r, { once: true }))]);
      return { text: "done", segments: ["done"], toolsUsed: [] };
    },
    dispose() {},
  });
  const pendingMsg = http(`/api/sessions/${sid}/messages`, "POST", { content: "busy turn" });
  await entered;

  const conflictPut = await http(`/api/projects/${pid}`, "PUT", { root_path: dirAlt });
  assert.equal(conflictPut.status, 409, "运行中修改项目路径必须返回 409 冲突");
  const conflictDel = await http(`/api/projects/${pid}`, "DELETE");
  assert.equal(conflictDel.status, 409, "运行中删除项目必须返回 409 冲突");
  const conflictRebind = await http(`/api/sessions/${sid}`, "PATCH", { project_id: null });
  assert.equal(conflictRebind.status, 409, "运行中切换会话绑定项目必须返回 409 冲突");

  doRelease();
  await pendingMsg;
  await session.waitForIdle();
  session.ensureRunner = realEnsure;
});
