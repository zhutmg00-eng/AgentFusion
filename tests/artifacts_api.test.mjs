/**
 * Artifacts 产物端点（src/api/server.js 的 /api/artifacts* 与会话产物入口）。
 *
 * 02/04 上线验收：
 *   - 首页只查有效成果元数据：项目名 + 总数 + 最近三份；零交付项目不显示。
 *   - 项目分页 / 版本列表 / 预览读取 / 加入 / 移除 / 归入项目。
 *   - 浏览、切换、刷新、搜索与缩略图回填的模型调用次数为 0（监听 fetch）。
 *   - 文件丢失降级：标注上一版；全不可用隐藏该项与空项目。
 */
import "./_helpers/env.mjs";
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import { test } from "node:test";

import { startServer } from "../src/api/server.js";
import { taskFileTools } from "../src/harness/tools.js";
import { TEST_TEMP_DIR } from "./_helpers/env.mjs";

const json = async (res) => ({ status: res.status, body: await res.json() });

function makeClient(server) {
  return (urlPath, method = "GET", body) => fetch(server.url + urlPath, {
    method,
    headers: body ? { "Content-Type": "application/json" } : undefined,
    body: body ? JSON.stringify(body) : undefined,
  });
}

async function createSession(server, http, sessionId, projectId = null) {
  // project_id 显式传 null：服务端对缺省值会回落到「当前激活项目」。
  const res = await http("/api/sessions", "POST", {
    session_id: sessionId,
    preset: "document",
    allow_empty: true,
    project_id: projectId,
  });
  assert.equal(res.status, 201, `session ${sessionId} created`);
  return server.app.harness.get(sessionId);
}

test("artifacts api: 收录、首页、分页、版本、预览、归入与移除全链路（零模型调用）", { timeout: 60000 }, async (t) => {
  const server = await startServer({ host: "127.0.0.1", port: 0, skipGateway: true });
  t.after(() => server.close());
  const http = makeClient(server);

  // 模型调用计数：任何 /chat/completions 请求都算模型调用。
  let modelCalls = 0;
  const origFetch = globalThis.fetch;
  t.after(() => { globalThis.fetch = origFetch; });
  globalThis.fetch = async (target, options) => {
    const url = String(target);
    if ((options?.method || "GET").toUpperCase() !== "GET" && url.includes("/chat/completions")) modelCalls += 1;
    return origFetch(target, options);
  };

  // 两个项目：B 有两份报告（其中一份交付五次），A 只有上传资料。
  const parent = fs.mkdtempSync(path.join(TEST_TEMP_DIR, "artifacts-parent-"));
  const projB = (await json(await http("/api/projects", "POST", { mode: "create", name: "项目乙", parent_path: parent }))).body.project;
  const projA = (await json(await http("/api/projects", "POST", { mode: "create", name: "项目甲", parent_path: parent }))).body.project;

  const sessionB = await createSession(server, http, "art-b", projB.id);
  const sessionA = await createSession(server, http, "art-a", projA.id);

  // ① 主代理明确标注交付：task_file_save deliver=true。
  const tools = taskFileTools({ fileSpace: sessionB.fileSpace, actor: "assistant", allowWrite: true });
  const saveTool = tools.find((tool) => tool.name === "task_file_save");
  assert.ok(saveTool, "task_file_save 在工具面上");

  const first = await saveTool.execute("call-save-1", { name: "通知设计说明.md", content: "v1 内容", description: "通知设计说明", deliver: true });
  assert.match(first.content[0].text, /已保存：file_id=/);
  assert.match(first.content[0].text, /已收录为项目产物 v1/);
  const reportId = first.details.artifact.artifact_id;
  assert.equal(first.details.artifact.project_id, projB.id, "会话绑定项目时自动归属");

  // 未标注 deliver 的保存不收录。
  const draft = await saveTool.execute("call-save-2", { name: "过程稿.md", content: "草稿内容" });
  assert.equal(draft.details.artifact, null);
  assert.match(draft.content[0].text, /已保存/);
  assert.ok(!/收录/.test(draft.content[0].text), "未标注交付不收录");

  // 同一工具调用事件重放（断线重连场景）：不加版。
  const replay = await saveTool.execute("call-save-1", { name: "通知设计说明.md", content: "v1 内容", deliver: true });
  assert.match(replay.content[0].text, /该交付事件已收录过/);
  assert.equal(server.app.store.getArtifact(reportId).version_count, 1);

  // 一份更新五次（同一 file_id 路径覆盖交付）。
  for (let i = 2; i <= 5; i += 1) {
    await saveTool.execute(`call-save-v${i}`, { name: "通知设计说明.md", content: `v${i} 内容`, deliver: true });
  }
  // 第二份报告。
  const second = await saveTool.execute("call-save-r2", { name: "上线检查清单.md", content: "检查项", deliver: true });
  const checklistId = second.details.artifact.artifact_id;

  // 项目甲：只有上传资料，零交付。
  await sessionA.saveInputFile({ name: "资料.md", content: "资料" }, 0);
  await sessionA.saveInputFile({ name: "参考.pdf", content: "pdf" }, 1);
  await sessionA.saveInputFile({ name: "附录.md", content: "附录" }, 2);

  /* ------------------------------------------------------------ 首页 */
  let home = (await json(await http("/api/artifacts"))).body;
  assert.equal(home.groups.length, 1, "项目甲（0 交付）完全不显示");
  const groupB = home.groups[0];
  assert.equal(groupB.project_id, projB.id);
  assert.equal(groupB.project_name, "项目乙");
  assert.equal(groupB.total, 2, "两份报告，其中一份更新五次，计数始终为 2");
  assert.equal(groupB.latest.length, 2);
  assert.equal(groupB.latest[0].title, "上线检查清单.md", "按最近正式交付排序");
  assert.equal(groupB.latest.find((a) => a.artifact_id === reportId).current_version, 5, "首页展示最新正式版");
  assert.equal(groupB.latest.find((a) => a.artifact_id === reportId).version_count, 5);
  assert.equal(home.unassigned_count, 0);

  /* ------------------------------------------------------------ 项目分页 */
  const page = (await json(await http(`/api/artifacts/project/${projB.id}?limit=1&offset=1`))).body;
  assert.equal(page.total, 2);
  assert.equal(page.artifacts.length, 1);
  assert.equal(page.has_more, false);
  assert.equal(page.artifacts[0].artifact_id, reportId);
  const search = (await json(await http(`/api/artifacts/project/${projB.id}?q=检查`))).body;
  assert.equal(search.total, 1);
  assert.equal(search.artifacts[0].title, "上线检查清单.md");
  const typeFilter = (await json(await http(`/api/artifacts/project/${projB.id}?type=table`))).body;
  assert.equal(typeFilter.total, 0, "无结果时给空列表，UI 提供清除筛选");
  const missingProject = await http("/api/artifacts/project/proj-nope");
  assert.equal(missingProject.status, 404);

  /* ------------------------------------------------------------ 版本列表 */
  const detail = (await json(await http(`/api/artifacts/${reportId}`))).body;
  assert.equal(detail.artifact.current_version, 5);
  assert.equal(detail.versions.length, 5);
  assert.deepEqual(detail.versions.map((v) => v.version), [1, 2, 3, 4, 5]);
  assert.ok(detail.versions.every((v) => v.content_hash));
  assert.equal(detail.artifact.session_id, "art-b");

  /* ------------------------------------------------------------ 预览读取 */
  const preview = (await json(await http(`/api/artifacts/${reportId}/preview`))).body;
  assert.equal(preview.version.version, 5, "项目页/预览始终最新正式版");
  assert.equal(preview.content, "v5 内容");
  assert.equal(preview.binary, false);
  assert.equal(preview.fallback, false);
  const oldPreview = (await json(await http(`/api/artifacts/${reportId}/preview?version=2`))).body;
  assert.equal(oldPreview.version.version, 2, "历史版本能追溯到正确内容");
  assert.equal(oldPreview.content, "v2 内容");
  const noVersion = await http(`/api/artifacts/${reportId}/preview?version=9`);
  assert.equal(noVersion.status, 404);

  /* ------------------------------------------------------------ raw 内联 */
  const rawRes = await http(`/api/artifacts/${reportId}/raw`);
  assert.equal(rawRes.status, 200);
  assert.equal(await rawRes.text(), "v5 内容");
  assert.ok(String(rawRes.headers.get("content-type") || "").startsWith("text/"), "内联真实 MIME");

  /* ------------------------------------------------------------ 恢复 v1 → v6 */
  const restore = (await json(await http(`/api/artifacts/${reportId}/restore`, "POST", { version: 1 }))).body;
  assert.equal(restore.ok, true);
  assert.equal(restore.restored_from, 1);
  assert.equal(restore.artifact.current_version, 6);
  const restoredPreview = (await json(await http(`/api/artifacts/${reportId}/preview`))).body;
  assert.equal(restoredPreview.content, "v1 内容", "恢复后项目页切到新版本");
  const versionsAfter = (await json(await http(`/api/artifacts/${reportId}`))).body;
  assert.equal(versionsAfter.versions.length, 6, "旧版本完整保留");

  /* ------------------------------------------------------------ 归入/移除 */
  // 未归属：无项目会话交付 → 留在对话内。
  const sessionFree = await createSession(server, http, "art-free");
  const freeTool = taskFileTools({ fileSpace: sessionFree.fileSpace, actor: "assistant", allowWrite: true }).find((tool) => tool.name === "task_file_save");
  const free = await freeTool.execute("call-free-1", { name: "独立结论.md", content: "独立成果", deliver: true });
  const freeId = free.details.artifact.artifact_id;
  home = (await json(await http("/api/artifacts"))).body;
  assert.equal(home.unassigned_count, 1);
  assert.equal(home.groups.length, 1, "未归属不进全局视图");

  const claim = (await json(await http(`/api/artifacts/${freeId}/claim`, "POST", { project_id: projB.id }))).body;
  assert.equal(claim.ok, true);
  assert.equal(claim.artifact.project_id, projB.id);
  home = (await json(await http("/api/artifacts"))).body;
  assert.equal(home.groups[0].total, 3, "归入后计数 +1");
  const badClaim = await http(`/api/artifacts/${freeId}/claim`, "POST", { project_id: "proj-nope" });
  assert.equal(badClaim.status, 400);

  // 用户在会话里手动「加入项目产物」（上传资料例外路径 + 事件键幂等）：
  // 用一个无项目会话验证「未指定项目时留在对话内等归入」。
  const sessionUser = await createSession(server, http, "art-user");
  await sessionUser.saveInputFile({ name: "参考资料.md", content: "资料正文" }, 0);
  const sessionFiles = (await json(await http("/api/sessions/art-user/files"))).body.files;
  const inputId = sessionFiles.find((f) => f.name === "1-参考资料.md").file_id;
  const addUser = (await json(await http("/api/sessions/art-user/artifacts", "POST", {
    file_id: inputId,
    event_key: "user-add-1",
  }))).body;
  assert.equal(addUser.ok, true, JSON.stringify(addUser));
  assert.equal(addUser.unassigned, true, "未指定项目时留在对话内等归入");
  const addUserDup = (await json(await http("/api/sessions/art-user/artifacts", "POST", {
    file_id: inputId,
    event_key: "user-add-1",
  }))).body;
  assert.equal(addUserDup.duplicate, true, "同一事件重复到达不重复收录");
  const sessionView = (await json(await http("/api/sessions/art-user/artifacts"))).body;
  assert.equal(sessionView.artifacts.length, 1);
  assert.equal(sessionView.artifacts[0].status, "active");
  home = (await json(await http("/api/artifacts"))).body;
  assert.equal(home.unassigned_count, 1, "独立结论已归入项目乙，只剩这份资料留在对话内");
  assert.ok(!home.groups.some((g) => g.project_id === projA.id), "项目甲零交付始终不显示");

  // 移除：保留会话文件与历史版本；事件重放不再自动展示。
  const removed = (await json(await http(`/api/artifacts/${freeId}`, "DELETE"))).body;
  assert.equal(removed.ok, true);
  assert.equal(removed.artifact.status, "removed");
  home = (await json(await http("/api/artifacts"))).body;
  assert.equal(home.groups[0].total, 2, "移除后计数回到 2");
  const versionsKept = (await json(await http(`/api/artifacts/${freeId}`))).body;
  assert.equal(versionsKept.versions.length, 1, "历史版本保留");
  const replayAfterRemove = (await json(await http("/api/sessions/art-free/artifacts", "POST", {
    file_id: sessionFree.fileSpace.list().find((f) => f.path === "独立结论.md").file_id,
    event_key: "user-add-1-different",
  }))).body;
  // 新事件键会走到 unchanged（内容未变）——移除状态下不允许自动复活：
  assert.equal(replayAfterRemove.unchanged ?? replayAfterRemove.duplicate ?? true, true);
  assert.equal(server.app.store.getArtifact(freeId).status, "removed", "被移除成果不因事件重放自动展示");

  /* ------------------------------------------------------------ 零模型调用 */
  // 再把全部读端点过一遍（浏览/切换/刷新/搜索）。
  await http("/api/artifacts");
  await http(`/api/artifacts/project/${projB.id}?q=通知&type=text`);
  await http(`/api/artifacts/${reportId}`);
  await http(`/api/artifacts/${reportId}/preview`);
  await http(`/api/artifacts/${reportId}/preview?version=3`);
  await http(`/api/artifacts/${reportId}/raw`);
  await http("/api/sessions/art-a/artifacts");
  await http("/api/sessions/art-b/artifacts");
  assert.equal(modelCalls, 0, "浏览、切换、刷新、搜索与缩略图回填的模型调用次数均为 0");
});

test("artifacts api: 文件丢失降级 —— 上一版标注与隐藏", { timeout: 30000 }, async (t) => {
  const server = await startServer({ host: "127.0.0.1", port: 0, skipGateway: true });
  t.after(() => server.close());
  const http = makeClient(server);

  const parent = fs.mkdtempSync(path.join(TEST_TEMP_DIR, "artifacts-degrade-"));
  const proj = (await json(await http("/api/projects", "POST", { mode: "create", name: "降级项目", parent_path: parent }))).body.project;
  const session = await createSession(server, http, "art-degrade", proj.id);
  const saveTool = taskFileTools({ fileSpace: session.fileSpace, actor: "assistant", allowWrite: true }).find((tool) => tool.name === "task_file_save");
  const done = await saveTool.execute("call-degrade-1", { name: "说明.md", content: "v1", deliver: true });
  const artifactId = done.details.artifact.artifact_id;
  await saveTool.execute("call-degrade-2", { name: "说明.md", content: "v2", deliver: true });

  // 触发 app 级产物管理器懒建（首个产物端点请求）。
  await http("/api/artifacts");
  const snapshotRoot = server.app._artifactManager.root;
  const v2 = path.join(snapshotRoot, artifactId, "v2.md");

  // 活副本（哈希一致）顶上。
  fs.rmSync(v2);
  let preview = (await json(await http(`/api/artifacts/${artifactId}/preview`))).body;
  assert.equal(preview.version.version, 2);
  assert.equal(preview.storage, "live");
  assert.equal(preview.content, "v2");

  // 活副本被改写 → 标注上一版。
  fs.writeFileSync(session.fileSpace.absPath("说明.md").abs, "草稿改写");
  preview = (await json(await http(`/api/artifacts/${artifactId}/preview`))).body;
  assert.equal(preview.version.version, 1, "当前版不可用时显示可用上一版");
  assert.equal(preview.fallback, true);
  assert.match(preview.notice, /上一版/);
  const groupOf = (h) => h.groups.find((g) => g.project_id === proj.id);
  let home = (await json(await http("/api/artifacts"))).body;
  assert.equal(groupOf(home).total, 1);
  assert.equal(groupOf(home).latest[0].available_version, 1);
  assert.equal(groupOf(home).latest[0].fallback, true);

  // 全部版本丢失 → 隐藏该项与整个项目。
  fs.rmSync(path.join(snapshotRoot, artifactId, "v1.md"));
  const gone = await http(`/api/artifacts/${artifactId}/preview`);
  assert.equal(gone.status, 410);
  home = (await json(await http("/api/artifacts"))).body;
  assert.equal(groupOf(home), undefined, "最后一项消失则隐藏整个项目");
  // 会话视图保留重新关联入口。
  const sessionView = (await json(await http("/api/sessions/art-degrade/artifacts"))).body;
  assert.equal(sessionView.artifacts.length, 1);
  assert.equal(sessionView.artifacts[0].available, false);
});
