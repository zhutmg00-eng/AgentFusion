/**
 * Batch 2 回归测试：覆盖 BUG-06 / BUG-07 / BUG-09 / BUG-10 / BUG-11 完整调用链。
 * - BUG-06：会话切换绑定项目 A→B 后同文件交付不得跨项目篡改 A，切回 A 正常续版，并发版本冲突检测。
 * - BUG-07：重复 toolCallId（跨会话、同会话不同回合、同回合不同步骤）不得吞掉正式交付；同调用重放不得先覆写活文件。
 * - BUG-09：同长度损坏快照在预览/raw/恢复路径均被 SHA-256 + 长度校验拒绝，不得晋升新正式版，指定版本不得静默顶替；移动后活副本按 file_id 寻址。
 * - BUG-10：运行中删会话后迟到模型回复不得写库或广播 updated；支持 detach（独立快照验真保活）与 delete（级联彻底清理旧预览 404），绝不误删用户项目原文件。
 * - BUG-11：待验收（ready）严格绑定本轮正式交付的 (artifact_id, version)；更新 v1→v2 均能进待验收；草稿/普通审查资料不进待验收；accept(v1) 不能验收 v2。
 */
import "./_helpers/env.mjs";
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import { test } from "node:test";
import { TEST_DATA_ROOT } from "./_helpers/env.mjs";
import { startServer } from "../src/api/server.js";
import { taskFileTools } from "../src/harness/tools.js";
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

test("BUG-06: 同一会话从项目 A 切到项目 B 后交付同文件，必须隔离成独立产物，绝不篡改项目 A；切回 A 续版并支持并发冲突校验", async (t) => {
  const dirA = path.join(TEST_DATA_ROOT, "b2-bug06-A");
  const dirB = path.join(TEST_DATA_ROOT, "b2-bug06-B");
  fs.mkdirSync(dirA, { recursive: true });
  fs.mkdirSync(dirB, { recursive: true });
  const server = await startServer({ host: "127.0.0.1", port: 0, skipGateway: true });
  t.after(async () => { await server.close(); closeKernelStores(); });
  const http = httpClient(server);

  const projA = (await http("/api/projects", "POST", { name: "项目A", root_path: dirA })).json.project;
  const projB = (await http("/api/projects", "POST", { name: "项目B", root_path: dirB })).json.project;

  const created = await http("/api/sessions", "POST", { session_id: "b06-s1", project_id: projA.id, allow_empty: true });
  assert.equal(created.status, 201);
  const session = server.app.harness.get("b06-s1");
  const saveTool = taskFileTools({ fileSpace: session.fileSpace, actor: "assistant", allowWrite: true }).find((x) => x.name === "task_file_save");

  // 在项目 A 交付 report.md v1
  const rA1 = await saveTool.execute("c-a1", { name: "report.md", content: "项目 A 的正式内容 v1", deliver: true });
  const artA = rA1.details.artifact;
  assert.equal(artA.project_id, projA.id);
  assert.equal(artA.current_version, 1);

  // 将会话切换绑定到项目 B，并修改交付同一文件 report.md
  const sw = await http("/api/sessions/b06-s1", "PATCH", { project_id: projB.id });
  assert.equal(sw.status, 200);
  const rB1 = await saveTool.execute("c-b1", { name: "report.md", content: "项目 B 的全新正式内容", deliver: true });
  const artB = rB1.details.artifact;

  assert.notEqual(artB.artifact_id, artA.artifact_id, "切项目后交付同文件必须为项目 B 建立独立产物，不得改写项目 A 的产物");
  assert.equal(artB.project_id, projB.id, "新产物必须归属项目 B");
  assert.equal(artB.current_version, 1);

  // 项目 A 的产物版本、历史与预览必须毫发无损
  const previewA = (await http(`/api/artifacts/${artA.artifact_id}/preview`)).json;
  assert.equal(previewA.artifact.current_version, 1, "项目 A 产物版本号不得被项目 B 交付推进");
  assert.equal(previewA.content, "项目 A 的正式内容 v1", "项目 A 产物预览内容不得被篡改");

  const previewB = (await http(`/api/artifacts/${artB.artifact_id}/preview`)).json;
  assert.equal(previewB.content, "项目 B 的全新正式内容");

  // 切回项目 A 后继续交付：应续接项目 A 的产物（v2），不影响项目 B
  await http("/api/sessions/b06-s1", "PATCH", { project_id: projA.id });
  const rA2 = await saveTool.execute("c-a2", { name: "report.md", content: "项目 A 的正式内容 v2", deliver: true });
  assert.equal(rA2.details.artifact.artifact_id, artA.artifact_id);
  assert.equal(rA2.details.artifact.current_version, 2);
  assert.equal((await http(`/api/artifacts/${artB.artifact_id}/preview`)).json.content, "项目 B 的全新正式内容");

  // 并发版本冲突校验：restore 传入过期 expected_version 返回 409
  const staleRestore = await http(`/api/artifacts/${artA.artifact_id}/restore`, "POST", { version: 1, expected_version: 1 });
  assert.equal(staleRestore.status, 409, "过期 expected_version 恢复必须返回 409 冲突");
});

test("BUG-07: 不同会话、不同回合、不同步骤出现相同 toolCallId=call_0 均不得吞掉交付；重复重放不得先覆写活文件", async (t) => {
  const dir = path.join(TEST_DATA_ROOT, "b2-bug07");
  fs.mkdirSync(dir, { recursive: true });
  const server = await startServer({ host: "127.0.0.1", port: 0, skipGateway: true });
  t.after(async () => { await server.close(); closeKernelStores(); });
  const http = httpClient(server);
  const proj = (await http("/api/projects", "POST", { name: "P07", root_path: dir })).json.project;

  // 1) 两个不同会话都产生 toolCallId = "call_0"
  await http("/api/sessions", "POST", { session_id: "b07-s1", project_id: proj.id, allow_empty: true });
  await http("/api/sessions", "POST", { session_id: "b07-s2", project_id: proj.id, allow_empty: true });
  const s1 = server.app.harness.get("b07-s1");
  const s2 = server.app.harness.get("b07-s2");

  let ctx1 = { turnId: "turn-1", stepIndex: 1, messageSeq: 1 };
  let ctx2 = { turnId: "turn-1", stepIndex: 1, messageSeq: 1 };
  const tool1 = taskFileTools({ fileSpace: s1.fileSpace, actor: "assistant", allowWrite: true, getTurnContext: () => ctx1 }).find((x) => x.name === "task_file_save");
  const tool2 = taskFileTools({ fileSpace: s2.fileSpace, actor: "assistant", allowWrite: true, getTurnContext: () => ctx2 }).find((x) => x.name === "task_file_save");

  const d1 = await tool1.execute("call_0", { name: "doc1.md", content: "session 1 doc", deliver: true });
  const d2 = await tool2.execute("call_0", { name: "doc2.md", content: "session 2 doc", deliver: true });
  assert.ok(d1.details.artifact, "会话 1 的 call_0 应成功收录");
  assert.ok(d2.details.artifact, "会话 2 的同名 call_0 绝不能被会话 1 吞掉");
  assert.notEqual(d1.details.artifact.artifact_id, d2.details.artifact.artifact_id);

  // 2) 同会话不同回合再次出现 call_0 → 必须收录为 v2
  ctx1 = { turnId: "turn-2", stepIndex: 1, messageSeq: 3 };
  const d1v2 = await tool1.execute("call_0", { name: "doc1.md", content: "session 1 doc v2", deliver: true });
  assert.equal(d1v2.details.artifact.current_version, 2, "同会话新回合的 call_0 必须正常推进到 v2");

  // 3) 同回合不同步骤再次出现 call_0 → 必须收录为 v3
  ctx1 = { turnId: "turn-2", stepIndex: 2, messageSeq: 3 };
  const d1v3 = await tool1.execute("call_0", { name: "doc1.md", content: "session 1 doc v3", deliver: true });
  assert.equal(d1v3.details.artifact.current_version, 3, "同回合新步骤的 call_0 必须正常推进到 v3");

  // 4) 同一逻辑调用重放（同 session/turn/step/toolCallId/file）且尝试写入篡改内容：
  // 必须先判幂等跳过，绝不能把磁盘上的活文件覆写掉！
  const replay = await tool1.execute("call_0", { name: "doc1.md", content: "REPLAY TAMPERED CONTENT", deliver: true });
  assert.match(replay.content[0].text, /已收录过/);
  const liveAfterReplay = s1.fileSpace.read({ fileId: d1.details.file_id }).content;
  assert.equal(liveAfterReplay, "session 1 doc v3", "重复交付事件重放不得覆写磁盘上的活文件");
});

test("BUG-09: 同长度损坏快照必须在预览/raw/恢复路径全部被哈希校验拒绝，不得晋升新版本；文件移动后活副本按 file_id 寻址", async (t) => {
  const dir = path.join(TEST_DATA_ROOT, "b2-bug09");
  fs.mkdirSync(dir, { recursive: true });
  const server = await startServer({ host: "127.0.0.1", port: 0, skipGateway: true });
  t.after(async () => { await server.close(); closeKernelStores(); });
  const http = httpClient(server);
  const proj = (await http("/api/projects", "POST", { name: "P09", root_path: dir })).json.project;

  await http("/api/sessions", "POST", { session_id: "b09-s1", project_id: proj.id, allow_empty: true });
  const session = server.app.harness.get("b09-s1");
  const saveTool = taskFileTools({ fileSpace: session.fileSpace, actor: "assistant", allowWrite: true }).find((x) => x.name === "task_file_save");

  const r1 = await saveTool.execute("b09-1", { name: "spec.md", content: "VERSION_ONE_BODY", deliver: true });
  const artId = r1.details.artifact.artifact_id;
  await saveTool.execute("b09-2", { name: "spec.md", content: "VERSION_TWO_BODY", deliver: true });

  // 触发懒建管理器，定位 v1 快照并做【同字节长度】篡改！
  await http("/api/artifacts");
  const snapRoot = server.app._artifactManager.root;
  const v1Path = path.join(snapRoot, artId, "v1.md");
  assert.equal(fs.readFileSync(v1Path, "utf8").length, 16);
  fs.writeFileSync(v1Path, "CORRUPTED_XXXXXX", "utf8"); // 同长度 16 字节！

  // 1) 显式预览 ?version=1 必须拒绝（422），绝不能返回损坏内容或静默顶替 v2
  const prevV1 = await http(`/api/artifacts/${artId}/preview?version=1`);
  assert.ok(prevV1.status >= 400, `同长度损坏的 v1 预览必须报错拒绝，实际状态 ${prevV1.status}`);
  const rawV1 = await http(`/api/artifacts/${artId}/raw?version=1`);
  assert.ok(rawV1.status >= 400, `同长度损坏的 v1 raw 下载必须拒绝，实际状态 ${rawV1.status}`);

  // 2) 恢复损坏的 v1 必须被拒绝，版本号与 current_version 不得推进
  const restoreCorrupt = await http(`/api/artifacts/${artId}/restore`, "POST", { version: 1 });
  assert.ok(restoreCorrupt.status >= 400, `损坏快照恢复必须拒绝，实际状态 ${restoreCorrupt.status}`);
  assert.equal(server.app.store.getArtifact(artId).current_version, 2, "拒绝恢复后 current_version 不得推进");
  assert.equal(server.app.store.getArtifact(artId).version_count, 2, "拒绝恢复后不得写入新版本记录");

  // 3) 移动会话文件后破坏 v2 快照，应能通过稳定 file_id 从移动后的活副本找回并校验通过
  const fileId = r1.details.file_id;
  await session.fileSpace.move({ fileId, path: "archive/spec-moved.md" });
  const v2Path = path.join(snapRoot, artId, "v2.md");
  fs.writeFileSync(v2Path, "CORRUPTED_V2_XXX", "utf8"); // 同长度 16 字节损坏 v2 快照
  const prevMoved = await http(`/api/artifacts/${artId}/preview`);
  assert.equal(prevMoved.status, 200, "移动后的活副本通过 file_id 找回且哈希一致应可预览");
  assert.equal(prevMoved.json.content, "VERSION_TWO_BODY");
  assert.equal(prevMoved.json.storage, "live");
});

test("BUG-10: 运行中删会话拦截迟到回复写库与 SSE 广播；支持保留独立产物副本(detach)与级联彻底删除(delete)", async (t) => {
  const dir = path.join(TEST_DATA_ROOT, "b2-bug10");
  fs.mkdirSync(dir, { recursive: true });
  // 在用户项目目录放一个原生文件，验证删会话绝不触碰用户项目文件
  const userOrig = path.join(dir, "keep-me.txt");
  fs.writeFileSync(userOrig, "precious user file", "utf8");

  let releaseLateModel;
  const lateModelGate = new Promise((r) => { releaseLateModel = r; });
  let modelStarted;
  const modelStartedReady = new Promise((r) => { modelStarted = r; });
  t.after(() => releaseLateModel());

  const adapter = {
    async *stream() {
      modelStarted();
      // 故意忽略 abort 信号，模拟远端传输层在会话删除后仍迟到返回完整文本！
      await lateModelGate;
      yield { type: "text_delta", delta: "幽灵迟到回复" };
      yield {
        type: "finish",
        message: { role: "assistant", content: [{ type: "text", text: "幽灵迟到回复" }], stopReason: "stop", usage: { input: 10, output: 10, total: 20, cost: 0 } },
      };
    },
  };
  const model = { id: "late-m", provider: "fake", contextWindow: 128000, maxTokens: 4096, reasoning: false };
  const engine = {
    provider: "fake", defaultModelId: model.id, defaultModel: model, models: [model],
    modelGateway: new ModelGateway({ adapter, defaultModelId: model.id }),
    getModel: (id) => (id === model.id ? model : null),
    gatewayStatus: { ok: true, error: null },
  };

  const server = await startServer({ host: "127.0.0.1", port: 0, engine, skipGateway: true });
  t.after(async () => { await server.close(); closeKernelStores(); });
  const http = httpClient(server);
  const proj = (await http("/api/projects", "POST", { name: "P10", root_path: dir })).json.project;

  // 1) 运行中删会话：记录删除后的所有 session 事件
  const s1Res = await http("/api/sessions", "POST", { prompt: "长时间执行任务", project_id: proj.id });
  const sid1 = s1Res.json.session_id;
  await modelStartedReady;

  const eventsAfterDelete = [];
  let deletedSeen = false;
  const unsub = server.app.events.subscribe((evt) => {
    if (evt.topic === `session.${sid1}.deleted`) { deletedSeen = true; return; }
    if (deletedSeen && String(evt.topic || "").startsWith(`session.${sid1}.`)) {
      eventsAfterDelete.push(evt.topic);
    }
  });
  t.after(() => unsub());

  const del1 = await http(`/api/sessions/${sid1}`, "DELETE");
  assert.equal(del1.status, 200);
  // 放行迟到模型响应并等待异步收尾
  releaseLateModel();
  await new Promise((r) => setTimeout(r, 150));

  assert.equal(server.app.store.getHarnessSession(sid1), null, "会话记录不得复活");
  assert.equal(server.app.store.listHarnessMessages(sid1).length, 0, "删除后迟到回复绝不得写回孤儿消息到 harness_messages");
  assert.deepEqual(eventsAfterDelete, [], `删除后不得再广播会话事件，实际收到: ${eventsAfterDelete.join(",")}`);

  // 2) 删会话前交付产物：验证 detach（保留独立副本）vs delete（级联清理）
  await http("/api/sessions", "POST", { session_id: "b10-detach", project_id: proj.id, allow_empty: true });
  const sDetach = server.app.harness.get("b10-detach");
  const toolDetach = taskFileTools({ fileSpace: sDetach.fileSpace, actor: "assistant", allowWrite: true }).find((x) => x.name === "task_file_save");
  const dKeep = await toolDetach.execute("d-keep", { name: "keep.md", content: "必须独立存活的产物", deliver: true });
  const keepArtId = dKeep.details.artifact.artifact_id;
  // 故意删掉当前快照，测试 detach 会在删会话前先从活副本固化并校验独立快照！
  await http("/api/artifacts");
  fs.rmSync(path.join(server.app._artifactManager.root, keepArtId, "v1.md"));

  const delKeep = await http("/api/sessions/b10-detach?artifacts_mode=detach", "DELETE");
  assert.equal(delKeep.status, 200);
  const keepPreview = await http(`/api/artifacts/${keepArtId}/preview`);
  assert.equal(keepPreview.status, 200, "detach 删会话后独立产物副本必须完好可预览");
  assert.equal(keepPreview.json.content, "必须独立存活的产物");
  assert.equal(keepPreview.json.storage, "snapshot", "detach 必须已固化为独立快照而非依赖已删会话文件");

  // 3) 级联删除（artifacts_mode=delete）：彻底清理产物、快照与会话文件目录，且旧预览 404
  await http("/api/sessions", "POST", { session_id: "b10-cascade", project_id: proj.id, allow_empty: true });
  const sCascade = server.app.harness.get("b10-cascade");
  const toolCascade = taskFileTools({ fileSpace: sCascade.fileSpace, actor: "assistant", allowWrite: true }).find((x) => x.name === "task_file_save");
  const dDrop = await toolCascade.execute("d-drop", { name: "drop.md", content: "随会话一起销毁", deliver: true });
  const dropArtId = dDrop.details.artifact.artifact_id;
  const sessionFilesDir = sCascade.fileSpace.root;

  const delCascade = await http("/api/sessions/b10-cascade?artifacts_mode=delete", "DELETE");
  assert.equal(delCascade.status, 200);
  assert.equal((await http(`/api/artifacts/${dropArtId}/preview`)).status, 404, "级联删除后旧产物预览必须 404");
  assert.equal((await http(`/api/artifacts/${dropArtId}/raw`)).status, 404, "级联删除后旧产物下载必须 404");
  assert.equal(fs.existsSync(sessionFilesDir), false, "级联删除后会话文件目录应清理干净");
  assert.equal(fs.existsSync(userOrig), true, "删会话绝不得触碰用户项目目录原有文件");
  assert.equal(fs.readFileSync(userOrig, "utf8"), "precious user file");
});

test("BUG-11: 待验收绑定正式交付的 (artifact_id, version)；v1→v2 均可进待验收；草稿/普通审查资料不进待验收；accept(v1) 不能验收 v2", async (t) => {
  const dir = path.join(TEST_DATA_ROOT, "b2-bug11");
  fs.mkdirSync(dir, { recursive: true });

  // 构造按轮次脚本化的真实 ModelGateway：每轮执行指定 task_file_save 参数
  let scriptIndex = 0;
  const scripts = [
    // Turn 1: 用户说「请你帮我审查这份资料」→ 仅回复文本 / 写草稿（deliver=false），不得进 ready
    { tool: "task_file_save", args: { name: "review-draft.md", content: "过程草稿", deliver: false } },
    // Turn 2: 用户说「请生成方案，交付后等我验收」→ 正式交付 plan.md v1 → 进 ready 并绑定 v1
    { tool: "task_file_save", args: { name: "plan.md", content: "正式方案第一版", deliver: true } },
    // Turn 3: 用户说「按意见改一下，更新交付后等我审阅验收」→ 同一文件更新为 v2 → 必须再次进 ready 并绑定 v2！
    { tool: "task_file_save", args: { name: "plan.md", content: "正式方案第二版", deliver: true } },
  ];
  const adapter = {
    async *stream(req) {
      if (req.messages?.at(-1)?.role === "tool") {
        yield { type: "text_delta", delta: "已完成处理" };
        yield { type: "finish", message: { role: "assistant", content: [{ type: "text", text: "已完成处理" }], stopReason: "stop", usage: { input: 10, output: 5, total: 15, cost: 0 } } };
        return;
      }
      const step = scripts[scriptIndex++];
      const tc = { type: "tool_call", id: `b11-tc-${scriptIndex}`, name: step.tool, args: step.args };
      yield tc;
      yield { type: "finish", message: { role: "assistant", content: [tc], stopReason: "tool_calls", usage: { input: 10, output: 5, total: 15, cost: 0 } } };
    },
  };
  const model = { id: "b11-m", provider: "fake", contextWindow: 128000, maxTokens: 4096, reasoning: false };
  const engine = {
    provider: "fake", defaultModelId: model.id, defaultModel: model, models: [model],
    modelGateway: new ModelGateway({ adapter, defaultModelId: model.id }),
    getModel: (id) => (id === model.id ? model : null),
    gatewayStatus: { ok: true, error: null },
  };

  const server = await startServer({ host: "127.0.0.1", port: 0, engine, skipGateway: true });
  t.after(async () => { await server.close(); closeKernelStores(); });
  const http = httpClient(server);
  const proj = (await http("/api/projects", "POST", { name: "P11", root_path: dir })).json.project;

  // Turn 1: 普通「请你审查资料」+ 草稿保存 → 不得进 ready
  const s = await http("/api/sessions", "POST", { prompt: "请你帮我审查这份资料，写个草稿备忘", project_id: proj.id });
  const sid = s.json.session_id;
  await server.app.harness.get(sid).waitForIdle();
  assert.equal(server.app.harness.get(sid).state, "idle", "草稿与审查资料请求不得误入待验收 ready");

  // Turn 2: 明确要求交付验收 + 正式 deliver=true → 进入 ready 并绑定 (artifact_id, v1)
  await http(`/api/sessions/${sid}/messages`, "POST", { content: "请生成正式方案，交付后等我验收" });
  await server.app.harness.get(sid).waitForIdle();
  const snapV1 = (await http(`/api/sessions/${sid}`)).json;
  assert.equal(snapV1.state, "ready", "正式交付 v1 并要求验收应进入 ready");
  assert.ok(snapV1.pending_review?.artifact_id, "待验收必须绑定具体 artifact_id");
  assert.equal(snapV1.pending_review.version, 1, "待验收必须绑定版本 v1");
  const artId = snapV1.pending_review.artifact_id;

  // Turn 3: 同一文件更新交付 v2（复用同一 file_id）→ 必须再次进入 ready 并更新绑定为 v2！
  await http(`/api/sessions/${sid}/messages`, "POST", { content: "请修改方案，交付后等我审阅验收" });
  await server.app.harness.get(sid).waitForIdle();
  const snapV2 = (await http(`/api/sessions/${sid}`)).json;
  assert.equal(snapV2.state, "ready", "更新同一文件交付 v2 后必须进入 ready（旧 filesBefore 启发式会漏掉！）");
  assert.equal(snapV2.pending_review?.artifact_id, artId);
  assert.equal(snapV2.pending_review?.version, 2, "待验收绑定版本必须更新为 v2");

  // 试图验收旧版 v1 → 必须返回 409 拒绝，绝不能拿 v1 的验收去验收 v2！
  const staleAccept = await http(`/api/sessions/${sid}/accept`, "POST", { artifact_id: artId, version: 1 });
  assert.equal(staleAccept.status, 409, "验收旧版本 v1 必须返回 409 拒绝");
  assert.equal(server.app.harness.get(sid).state, "ready", "拒绝旧版验收后状态保持 ready");

  // 验收正确的当前版本 v2 → 成功并记录 accepted_review
  const okAccept = await http(`/api/sessions/${sid}/accept`, "POST", { artifact_id: artId, version: 2 });
  assert.equal(okAccept.status, 200);
  assert.equal(okAccept.json.state, "accepted");
  assert.equal(okAccept.json.accepted_review?.artifact_id, artId);
  assert.equal(okAccept.json.accepted_review?.version, 2);
});
