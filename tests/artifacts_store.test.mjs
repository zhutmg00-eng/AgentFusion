/**
 * Artifacts 存储层（src/store.js 的 artifacts / artifact_versions / artifact_events）。
 *
 * SQLite 往返 + 一次事务写入（版本 + 切换当前版 + 计数）+ 幂等键：
 *   - (session_id, file_id) 唯一：不同会话的同名文件互不混淆。
 *   - 版本行只插入不更新：同版本号重复写入整体回滚。
 *   - 事件键先查后写：重复事件不写任何行；被移除成果的事件重放不再自动展示。
 */
import "./_helpers/env.mjs";
import { test } from "node:test";
import assert from "node:assert/strict";
import path from "node:path";
import { TEST_DATA_ROOT, TEST_DB_DIR, onCleanup, testPath } from "./_helpers/env.mjs";
import { Store } from "../src/store.js";

function openStore(name) {
  const store = new Store(path.join(TEST_DB_DIR, `artifacts_${name}.db`));
  onCleanup(() => store.close());
  return store;
}

const artifactRow = (over = {}) => ({
  artifact_id: "art_001",
  project_id: "proj_1",
  session_id: "sess_1",
  file_id: "ab12cd34",
  path: "报告.md",
  title: "报告.md",
  type: "text",
  status: "active",
  source: "agent",
  description: "调研报告",
  current_version: 1,
  version_count: 1,
  ...over,
});

const versionRow = (over = {}) => ({
  artifact_id: "art_001",
  version: 1,
  turn_id: null,
  message_seq: null,
  storage_path: "art_001/v1.md",
  file_id: "ab12cd34",
  path: "报告.md",
  content_hash: "hash_v1",
  size: 100,
  note: "",
  ...over,
});

test("store: artifacts 表随库自动建表（老库升级同路径）", () => {
  const store = openStore("schema");
  const tables = store.db.prepare("SELECT name FROM sqlite_master WHERE type='table'").all().map((r) => r.name);
  for (const name of ["artifacts", "artifact_versions", "artifact_events"]) {
    assert.ok(tables.includes(name), `缺表 ${name}`);
  }
  const indexes = store.db.prepare("SELECT name FROM sqlite_master WHERE type='index'").all().map((r) => r.name);
  // BUG-06 修正后的唯一索引：按 (session_id, file_id, COALESCE(project_id, '')) 隔离跨项目交付，
  // 取代原先会导致同一会话切项目后跨项目篡改产物的 (session_id, file_id) 唯一索引。
  assert.ok(indexes.includes("idx_artifacts_session_file_project"), "(session_id, file_id, project_id) 唯一索引");
  assert.ok(indexes.includes("idx_artifacts_session_file_lookup"), "(session_id, file_id) 查寻索引");
  assert.ok(indexes.includes("idx_artifacts_project"), "项目 + 交付时间索引");
});

test("store: getArtifact / getArtifactBySessionFile / listActiveArtifacts 往返", () => {
  const store = openStore("roundtrip");
  store.upsertHarnessSession({ session_id: "sess_1", title: "任务一" });
  store.createProject({ id: "proj_1", name: "产品研发", root_path: testPath("ws-a") });
  store.createProject({ id: "proj_2", name: "文档站点", root_path: testPath("ws-b") });

  assert.equal(store.getArtifact("art_001"), null);
  store.commitArtifactDelivery({ artifact: artifactRow(), version: versionRow(), eventKey: "evt-1" });
  const fetched = store.getArtifact("art_001");
  assert.equal(fetched.title, "报告.md");
  assert.equal(fetched.current_version, 1);
  assert.equal(fetched.version_count, 1);
  assert.equal(fetched.status, "active");

  // 会话 ID + 文件 ID 组合查找。
  assert.equal(store.getArtifactBySessionFile("sess_1", "ab12cd34").artifact_id, "art_001");
  assert.equal(store.getArtifactBySessionFile("sess_1", "nope"), null);
  assert.equal(store.getArtifactBySessionFile("sess_2", "ab12cd34"), null, "别的会话查不到");

  // 第二份成果 + 未归属成果。
  store.commitArtifactDelivery({
    artifact: artifactRow({ artifact_id: "art_002", file_id: "ff000002", path: "slides.pptx", title: "slides.pptx", project_id: "proj_2" }),
    version: versionRow({ artifact_id: "art_002", version: 1, file_id: "ff000002", storage_path: "art_002/v1.pptx", path: "slides.pptx" }),
  });
  store.commitArtifactDelivery({
    artifact: artifactRow({ artifact_id: "art_003", file_id: "ff000003", path: "临时.md", project_id: null }),
    version: versionRow({ artifact_id: "art_003", version: 1, file_id: "ff000003", storage_path: "art_003/v1.md" }),
  });

  const active = store.listActiveArtifacts();
  assert.equal(active.length, 3);
  assert.ok(active.every((a) => a.project_name !== undefined || a.project_id === null), "JOIN 出项目名");
  assert.equal(active.find((a) => a.artifact_id === "art_001").project_name, "产品研发");

  // 项目过滤（含 null=未归属过滤）。
  assert.equal(store.listActiveArtifacts({ projectId: "proj_1" }).length, 1);
  assert.deepEqual(
    store.listActiveArtifacts({ projectId: null }).map((a) => a.artifact_id),
    ["art_003"],
  );
  // 会话过滤。
  assert.equal(store.listActiveArtifacts({ sessionId: "sess_1" }).length, 3);

  // listArtifacts 含已移除。
  store.removeArtifact("art_001");
  assert.equal(store.listActiveArtifacts().length, 2);
  assert.equal(store.listArtifacts({ includeRemoved: true }).length, 3);
  assert.equal(store.listArtifacts({ includeRemoved: false }).length, 2);
  assert.equal(store.getArtifact("art_001").status, "removed");
});

test("store: commitArtifactDelivery 一次事务切换当前版并更新计数", () => {
  const store = openStore("transaction");
  store.commitArtifactDelivery({ artifact: artifactRow(), version: versionRow(), eventKey: "evt-a" });
  store.commitArtifactDelivery({
    artifact: artifactRow({ current_version: 2, version_count: 2 }),
    version: versionRow({ version: 2, storage_path: "art_001/v2.md", content_hash: "hash_v2", size: 200 }),
    eventKey: "evt-b",
  });
  const after = store.getArtifact("art_001");
  assert.equal(after.current_version, 2);
  assert.equal(after.version_count, 2);
  assert.equal(after.last_delivered_at >= after.created_at, true, "交付时间不早于创建时间");

  const versions = store.listArtifactVersions("art_001");
  assert.deepEqual(versions.map((v) => v.version), [1, 2]);
  assert.equal(versions[0].content_hash, "hash_v1");
  assert.equal(store.getArtifactVersion("art_001", 2).content_hash, "hash_v2");
  assert.equal(store.getArtifactVersion("art_001", 9), null);

  // 新交付把被移除的成果拉回 active；已归入的项目不被覆盖为空。
  store.removeArtifact("art_001");
  store.commitArtifactDelivery({
    artifact: artifactRow({ current_version: 3, version_count: 3, project_id: null }),
    version: versionRow({ version: 3, storage_path: "art_001/v3.md", content_hash: "hash_v3" }),
    eventKey: "evt-c",
  });
  const revived = store.getArtifact("art_001");
  assert.equal(revived.status, "active", "新的明确交付动作重新收录");
  assert.equal(revived.project_id, "proj_1", "已归属不被会话当前项目覆盖");
  assert.equal(revived.version_count, 3);
});

test("store: 版本行只插入不更新 —— 同版本号重复写入整体回滚", () => {
  const store = openStore("immutable");
  store.commitArtifactDelivery({ artifact: artifactRow(), version: versionRow() });
  assert.throws(
    () => store.commitArtifactDelivery({
      artifact: artifactRow({ current_version: 1 }),
      version: versionRow({ version: 1, content_hash: "tampered" }),
    }),
    /UNIQUE|PRIMARY/i,
  );
  // 回滚后当前版与旧版保持可用。
  const kept = store.getArtifact("art_001");
  assert.equal(kept.current_version, 1);
  assert.equal(kept.version_count, 1);
  assert.equal(store.getArtifactVersion("art_001", 1).content_hash, "hash_v1", "版本内容未被篡改");
});

test("store: 事件幂等键 —— 事务内重复事件不写任何行", () => {
  const store = openStore("events");
  store.commitArtifactDelivery({ artifact: artifactRow(), version: versionRow(), eventKey: "evt-1" });
  assert.equal(store.hasArtifactEvent("evt-1"), true);
  assert.equal(store.hasArtifactEvent("evt-2"), false);

  const duplicate = store.commitArtifactDelivery({
    artifact: artifactRow({ current_version: 2, version_count: 2 }),
    version: versionRow({ version: 2, content_hash: "hash_v2" }),
    eventKey: "evt-1",
  });
  assert.equal(duplicate.duplicate, true);
  assert.equal(duplicate.version, null);
  assert.equal(store.getArtifact("art_001").current_version, 1, "重复事件不加版");
  assert.equal(store.listArtifactVersions("art_001").length, 1);

  // 幂等记录本身也是幂等的。
  assert.deepEqual(store.recordArtifactEvent("evt-1", "art_001"), { recorded: false });
  assert.deepEqual(store.recordArtifactEvent("evt-9", "art_001"), { recorded: true });
});

test("store: claimArtifact 归入项目 / removeArtifact 只标记不移除行", () => {
  const store = openStore("claim_remove");
  store.commitArtifactDelivery({
    artifact: artifactRow({ project_id: null }),
    version: versionRow(),
  });
  const claimed = store.claimArtifact("art_001", "proj_9");
  assert.equal(claimed.project_id, "proj_9");
  const unclaimed = store.claimArtifact("art_001", null);
  assert.equal(unclaimed.project_id, null);

  store.removeArtifact("art_001");
  assert.equal(store.getArtifact("art_001").status, "removed");
  assert.equal(store.listArtifactVersions("art_001").length, 1, "历史版本完整保留");
});

test("store: updateArtifactMirror 重命名只改镜像，不动版本", () => {
  const store = openStore("mirror");
  store.upsertHarnessSession({session_id:"sess_1",project_id:"proj_1",title:"项目内重命名"});
  store.commitArtifactDelivery({artifact:artifactRow({artifact_id:"other-project",project_id:"other"}), version:versionRow({artifact_id:"other-project"})});
  store.commitArtifactDelivery({ artifact: artifactRow(), version: versionRow() });
  const mirrored = store.updateArtifactMirror("sess_1", "ab12cd34", { path: "改名报告.md", title: "改名报告.md" });
  assert.equal(mirrored.path, "改名报告.md");
  assert.equal(store.getArtifact("other-project").path,"报告.md","不改其他项目的同源历史成果");
  assert.equal(mirrored.current_version, 1, "重命名不加版");
  assert.equal(store.getArtifactVersion("art_001", 1).path, "报告.md", "版本快照引用不变");
  assert.equal(store.updateArtifactMirror("sess_1", "ab12cd34", {}), null, "无可更新字段");
});
