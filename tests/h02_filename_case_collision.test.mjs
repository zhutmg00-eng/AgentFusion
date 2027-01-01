/**
 * H-02 回归测试：Windows 文件名大小写冲突、同路径复用 file_id、仅改大小写重命名、
 * 跨目录同名、历史库已有冲突记录无损恢复、输入附件写保护及写盘/写库回滚一致性。
 */
import "./_helpers/env.mjs";
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import { test } from "node:test";
import { TEST_DATA_ROOT } from "./_helpers/env.mjs";
import { Store } from "../src/store.js";
import { createFileSpace } from "../src/harness/files.js";

function setupSpace(t, name) {
  const dir = path.join(TEST_DATA_ROOT, `h02-${name}-${Date.now()}-${Math.random().toString(36).slice(2, 6)}`);
  fs.mkdirSync(dir, { recursive: true });
  const store = new Store(path.join(dir, "fusion.db"));
  const sid = `s-${name}`;
  store.upsertHarnessSession({ session_id: sid, title: name, preset: "collaborate" });
  const filesRoot = path.join(dir, "files", sid);
  const space = createFileSpace({ sessionId: sid, root: filesRoot, store });
  t.after(() => store.close());
  return { dir, store, sid, filesRoot, space };
}

test("H-02: 同目录仅大小写不同（Report.md 与 report.md）必须复用同一 file_id，不产生孤立双行", async (t) => {
  const { space, filesRoot } = setupSpace(t, "same-case");
  const r1 = await space.save({ name: "Report.md", content: "version 1", description: "v1" });
  const r2 = await space.save({ name: "report.md", content: "version 2", description: "v2" });

  assert.equal(r2.file_id, r1.file_id, "大小写不同但同路径应复用同一个 file_id");
  assert.equal(space.list().length, 1, "只应存在一条文件记录，不得出现两行指向同一物理文件");
  assert.equal(space.read({ fileId: r1.file_id }).content, "version 2");
  // 验证磁盘实际文件名已更新或可读，且删除后不留残留行
  const actualNames = fs.readdirSync(filesRoot);
  assert.equal(actualNames.length, 1);
  assert.equal(actualNames[0], "report.md", "磁盘目录项大小写应同步为最新名称");

  // 不同目录下同名不同大小写必须允许并各自独立
  const a = await space.save({ name: "a/Report.md", content: "dir A" });
  const b = await space.save({ name: "b/report.md", content: "dir B" });
  assert.notEqual(a.file_id, b.file_id, "不同目录下的同名文件应拥有独立 file_id");
  assert.equal(space.read({ fileId: a.file_id }).content, "dir A");
  assert.equal(space.read({ fileId: b.file_id }).content, "dir B");
});

test("H-02: 仅修改大小写重命名（Report.md -> report.md）在 Windows 上必须成功且保留 file_id", async (t) => {
  const { space, filesRoot } = setupSpace(t, "case-rename");
  const r1 = await space.save({ name: "Report.md", content: "hello case" });
  const moved = await space.move({ fileId: r1.file_id, path: "report.md" });

  assert.equal(moved.file_id, r1.file_id);
  assert.equal(moved.path, "report.md");
  assert.equal(space.list().length, 1);
  assert.equal(space.read({ fileId: r1.file_id }).content, "hello case");
  const names = fs.readdirSync(filesRoot);
  assert.deepEqual(names, ["report.md"], "NTFS 两步重命名后磁盘真实文件名应为 report.md");
});

test("H-02: 历史库已存在大小写冲突记录时，不得静默覆盖或误删共享物理文件，支持无损迁移", async (t) => {
  const { store, sid, space, filesRoot } = setupSpace(t, "legacy-collision");
  fs.mkdirSync(filesRoot, { recursive: true });
  fs.writeFileSync(path.join(filesRoot, "Report.md"), "shared-disk-body", "utf8");
  // 在区分大小写的文件系统上，用硬链接模拟 NTFS 两种拼写指向同一个文件。
  const alias = path.join(filesRoot, "report.md");
  if (!fs.existsSync(alias)) fs.linkSync(path.join(filesRoot, "Report.md"), alias);
  // 模拟修复前旧库中已落盘的两条冲突记录
  store.upsertHarnessFile(sid, { file_id: "aaaa1111", path: "Report.md", description: "old 1", tags: [] });
  store.upsertHarnessFile(sid, { file_id: "bbbb2222", path: "report.md", description: "old 2", tags: [] });

  // 1) 对冲突路径直接 save 必须显式报错，不得静默覆盖其中一条并破坏另一条
  await assert.rejects(
    () => space.save({ name: "REPORT.md", content: "overwrite attempt" }),
    /冲突|collision/i,
    "历史冲突路径必须拒绝静默覆盖",
  );
  assert.equal(fs.readFileSync(path.join(filesRoot, "Report.md"), "utf8"), "shared-disk-body", "拒绝后磁盘内容不得被破坏");

  // 2) 将其中一条迁移到新路径，另一条对应物理文件必须仍完好可读
  const migrated = await space.move({ fileId: "bbbb2222", path: "report-migrated.md" });
  assert.equal(migrated.path, "report-migrated.md");
  assert.equal(space.read({ fileId: "aaaa1111" }).content, "shared-disk-body", "迁移冲突副本不得删掉兄弟记录的磁盘文件");
  assert.equal(space.read({ fileId: "bbbb2222" }).content, "shared-disk-body");

  // 3) 再次构造冲突场景，验证 remove 一条时不删共享物理文件
  store.upsertHarnessFile(sid, { file_id: "cccc3333", path: "report.md", description: "dup", tags: [] });
  space.remove({ fileId: "cccc3333" });
  assert.equal(space.get("cccc3333"), null);
  assert.equal(fs.readFileSync(alias, "utf8"), "shared-disk-body", "不得删除冲突路径的共享文件");
  assert.equal(space.read({ fileId: "aaaa1111" }).content, "shared-disk-body", "删除冲突记录之一时不得删掉共享物理文件");
});

test("H-02: Agent 不得借大小写变体覆盖用户输入附件；写库失败时写盘必须回滚保持一致", async (t) => {
  const { store, space, filesRoot } = setupSpace(t, "input-and-rollback");

  // 1) 用户上传输入文件后，assistant 不得以大小写变体覆盖
  const inp = await space.save({
    name: "inputs/Budget.csv",
    content: "item,amount\na,100",
    tags: ["input"],
    actor: "user",
  });
  await assert.rejects(
    () => space.save({ name: "inputs/budget.csv", content: "tampered", actor: "assistant" }),
    /输入|input|不允许覆盖|只读/i,
    "assistant 不得覆盖用户输入附件（含大小写变体）",
  );
  assert.equal(space.read({ fileId: inp.file_id }).content, "item,amount\na,100");

  // 2) 写盘成功但写库失败时，回滚磁盘到旧状态（新建则删、覆盖则还原）
  const orig = await space.save({ name: "Draft.md", content: "original content" });
  const realUpsert = store.upsertHarnessFile.bind(store);
  store.upsertHarnessFile = () => { throw new Error("simulated sqlite write failure"); };

  await assert.rejects(
    () => space.save({ name: "draft.md", content: "corrupted new content" }),
    /simulated sqlite write failure/,
  );
  // 还原后验证旧内容完好且无残留临时文件
  store.upsertHarnessFile = realUpsert;
  assert.equal(space.read({ fileId: orig.file_id }).content, "original content", "覆盖写库失败后磁盘必须回滚到原内容");
  const leftovers = fs.readdirSync(filesRoot).filter((n) => n.includes(".tmp"));
  assert.deepEqual(leftovers, [], "回滚后不得遗留临时文件");

  // 新建文件写库失败时，不得在磁盘留下孤儿文件
  store.upsertHarnessFile = () => { throw new Error("simulated new-file failure"); };
  await assert.rejects(
    () => space.save({ name: "BrandNew.md", content: "should not survive" }),
    /simulated new-file failure/,
  );
  store.upsertHarnessFile = realUpsert;
  assert.equal(fs.existsSync(path.join(filesRoot, "BrandNew.md")), false, "新建文件写库失败时磁盘不得留孤儿文件");
});
