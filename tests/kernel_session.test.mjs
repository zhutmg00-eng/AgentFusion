import "./_helpers/env.mjs";
import { TEST_DATA_ROOT, onCleanup, testPath } from "./_helpers/env.mjs";
import { test } from "node:test";
import assert from "node:assert/strict";
import fs from "node:fs";
import { SessionStore, KernelSession } from "../src/kernel/session/index.js";
import { COMPACTION_SUMMARY_PREFIX, ENTRY_KINDS } from "../src/kernel/contracts.js";

/** Every test gets its own sqlite file under TEST_DATA_ROOT. */
let dbCounter = 0;
function dbPathFor(name) {
  dbCounter += 1;
  return testPath(`kernel-session-${name}-${dbCounter}.sqlite`);
}

/** Open a store whose handle is closed by the file-level teardown. */
function openStore(name) {
  const store = new SessionStore({ dbPath: dbPathFor(name) });
  onCleanup(() => store.close());
  return store;
}

const userMsg = (text, timestamp = 1_000) => ({ role: "user", content: [{ type: "text", text }], timestamp });
const assistantMsg = (text, stopReason = "stop", timestamp = 2_000) => ({
  role: "assistant",
  content: [{ type: "text", text }],
  stopReason,
  timestamp,
});
const sleep = (ms) => new Promise((resolve) => setTimeout(resolve, ms));

/* ------------------------------------------------------- store: 建表 / 选项 */

test("kernel-session: 数据库落在 TEST_DATA_ROOT 下，建表与索引幂等", () => {
  const dbPath = dbPathFor("schema");
  const store = new SessionStore({ dbPath });
  onCleanup(() => store.close());

  assert.equal(store.dbPath, dbPath);
  assert.ok(store.dbPath.startsWith(TEST_DATA_ROOT), "sqlite 文件必须在 TEST_DATA_ROOT 下");
  assert.ok(fs.existsSync(dbPath), "sqlite 文件应真实落盘");

  const tables = store.db
    .prepare("SELECT name FROM sqlite_master WHERE type = 'table'")
    .all()
    .map((row) => row.name);
  assert.ok(tables.includes("kernel_sessions"));
  assert.ok(tables.includes("kernel_entries"));

  const indexes = store.db
    .prepare("SELECT name, sql FROM sqlite_master WHERE type = 'index' AND tbl_name = 'kernel_entries'")
    .all();
  const indexSql = indexes.map((row) => row.sql || "").join("\n");
  assert.match(indexSql, /kernel_entries\(session_id, seq\)/);
  assert.match(indexSql, /kernel_entries\(session_id, parent_id\)/);

  // 幂等：在同一文件上再开一个 store 不应报错，已有数据可见。
  const again = new SessionStore({ dbPath });
  onCleanup(() => again.close());
  assert.deepEqual(again.listSessions(), []);
});

test("kernel-session: 构造需要 dbPath 或 db，缺少时抛错", () => {
  assert.throws(() => new SessionStore(), /dbPath/);
  assert.throws(() => new SessionStore({}), /dbPath/);
  assert.throws(() => new SessionStore({ dbPath: "" }), /dbPath/);
});

test("kernel-session: 可以复用外部 DatabaseSync，close 不会关闭它", () => {
  const owner = openStore("shared-db");
  const borrower = new SessionStore({ db: owner.db });
  borrower.createSession({ id: "shared-1", cwd: "D:/AgentFusion" });

  borrower.close();
  // 外部句柄仍然可用
  assert.equal(owner.getSession("shared-1").cwd, "D:/AgentFusion");
  assert.equal(borrower.dbPath, null);
});

/* ----------------------------------------------------------- store: session */

test("kernel-session: createSession/getSession/listSessions/updateSession/deleteSession", async () => {
  const store = openStore("sessions");
  assert.equal(store.getSession("nope"), null);
  assert.equal(store.getSession(), null);

  const record = store.createSession({ id: "s1", cwd: "D:/AgentFusion", modelId: "m1", metadata: { title: "一号" } });
  assert.equal(record.id, "s1");
  assert.equal(record.cwd, "D:/AgentFusion");
  assert.equal(record.modelId, "m1");
  assert.equal(record.leafEntryId, null);
  assert.deepEqual(record.metadata, { title: "一号" });
  assert.ok(record.createdAt);
  assert.ok(record.updatedAt);

  // id 缺省走 newId("ks")
  const auto = store.createSession();
  assert.match(auto.id, /^ks_/);
  assert.equal(auto.cwd, "");
  assert.equal(auto.modelId, "");
  assert.deepEqual(auto.metadata, {});

  await sleep(5);
  // metadata 合并，其它字段保持不变
  const patched = store.updateSession("s1", { metadata: { pinned: true }, modelId: "m2" });
  assert.equal(patched.modelId, "m2");
  assert.equal(patched.cwd, "D:/AgentFusion");
  assert.deepEqual(patched.metadata, { title: "一号", pinned: true });
  assert.equal(patched.createdAt, record.createdAt);
  assert.ok(patched.updatedAt >= record.updatedAt);

  // listSessions 按 updated_at 降序：刚被更新的 s1 排在自动创建的那个前面
  const listed = store.listSessions();
  assert.deepEqual(listed.map((s) => s.id), ["s1", auto.id]);

  // 更新不存在的 session 返回 null（不是异常）
  assert.equal(store.updateSession("ghost", { cwd: "x" }), null);

  assert.equal(store.deleteSession("s1"), true);
  assert.equal(store.getSession("s1"), null);
  assert.equal(store.deleteSession("s1"), false);
});

/* ----------------------------------------------------------- store: entries */

test("kernel-session: appendEntry 推进 leaf、维护 parent 链、拒绝不可序列化 payload", () => {
  const store = openStore("entries");
  const session = store.createSession({ id: "s1" });

  const e1 = store.appendEntry("s1", ENTRY_KINDS.MESSAGE, { message: userMsg("一") }, { createdAt: "2026-01-01T00:00:00.000Z" });
  assert.equal(e1.sessionId, "s1");
  assert.equal(e1.parentId, null, "首个条目的 parent 为空（leaf 还是 null）");
  assert.equal(e1.kind, "message");
  assert.deepEqual(e1.payload, { message: userMsg("一") });
  assert.equal(e1.createdAt, "2026-01-01T00:00:00.000Z");
  assert.match(e1.entryId, /^e_/);
  assert.ok(e1.seq > 0);
  assert.equal(store.getSession("s1").leafEntryId, e1.entryId);

  const e2 = store.appendEntry("s1", ENTRY_KINDS.MESSAGE, { message: assistantMsg("二") });
  assert.equal(e2.parentId, e1.entryId, "parentId 缺省取当前 leaf");
  assert.ok(e2.seq > e1.seq);
  assert.equal(store.getSession("s1").leafEntryId, e2.entryId);

  // 显式 entryId / 显式 parentId: null（回到根）
  const e3 = store.appendEntry("s1", ENTRY_KINDS.LABEL, { text: "根" }, { parentId: null, entryId: "custom-1" });
  assert.equal(e3.entryId, "custom-1");
  assert.equal(e3.parentId, null);
  assert.equal(store.getSession("s1").leafEntryId, "custom-1");

  // 追加不会改写 session 的其它字段
  assert.equal(store.getSession("s1").id, session.id);
  assert.deepEqual(store.getEntry("s1", "custom-1"), e3);
  assert.equal(store.getEntry("s1", "没这个"), null);
  assert.equal(store.getEntry("s1"), null);

  // 非法输入
  assert.throws(() => store.appendEntry("missing", "message", {}), /会话不存在/);
  assert.throws(() => store.appendEntry("s1", "", {}), /kind/);
  assert.throws(() => store.appendEntry("s1", "message"), /JSON 序列化/);
  const circular = {};
  circular.self = circular;
  assert.throws(() => store.appendEntry("s1", "message", circular), /JSON 序列化/);
  assert.throws(() => store.appendEntry("s1", "message", { n: 1n }), /JSON 序列化/);
  // 父条目必须属于同一个 session
  const other = store.createSession({ id: "s2" });
  const foreign = store.appendEntry(other.id, "message", { message: userMsg("别的会话") });
  assert.throws(() => store.appendEntry("s1", "message", { message: userMsg("x") }, { parentId: foreign.entryId }), /父条目不存在/);
});

/* --------------------------------------------------- branch / fork / setLeaf */

test("kernel-session: getBranch 返回根到叶的线性链，叶非法时抛错", () => {
  const store = openStore("branch");
  const session = KernelSession.create(store, { id: "s-branch", cwd: "/w" });
  assert.deepEqual(session.getBranch(), [], "空会话的分支为空数组");

  const e1 = session.appendMessage(userMsg("一"));
  const e2 = session.appendMessage(assistantMsg("二"));
  const e3 = session.appendMessage(userMsg("三"));

  assert.deepEqual(session.getBranch().map((e) => e.entryId), [e1.entryId, e2.entryId, e3.entryId]);
  assert.deepEqual(session.getBranch(e2.entryId).map((e) => e.entryId), [e1.entryId, e2.entryId]);
  assert.equal(session.getBranch()[0].parentId, null);
  assert.equal(session.getBranch()[2].parentId, e2.entryId);

  assert.throws(() => session.getBranch("没这个条目"), /分支叶条目不存在/);
  assert.throws(() => store.getBranch("missing-session"), /会话不存在/);
  // 另一个会话的条目不能当成本会话的叶
  const other = KernelSession.create(store, { id: "s-other" });
  const foreign = other.appendMessage(userMsg("外部"));
  assert.throws(() => session.getBranch(foreign.entryId), /分支叶条目不存在/);
});

test("kernel-session: setLeaf 校验条目归属并通知 leaf_changed", () => {
  const store = openStore("setleaf");
  const session = KernelSession.create(store, { id: "s-leaf" });
  const other = KernelSession.create(store, { id: "s-leaf-other" });

  const e1 = session.appendMessage(userMsg("一"));
  const e2 = session.appendMessage(userMsg("二"));
  const foreign = other.appendMessage(userMsg("别人的"));

  const events = [];
  const off = session.subscribe((event) => events.push(event));

  const before = session.record.updatedAt;
  session.setLeaf(e1.entryId);
  assert.equal(session.leafEntryId, e1.entryId);
  assert.equal(session.record.leafEntryId, e1.entryId);
  assert.ok(session.record.updatedAt >= before);
  assert.deepEqual(session.getBranch().map((e) => e.entryId), [e1.entryId]);
  assert.deepEqual(events, [{ type: "leaf_changed", leafEntryId: e1.entryId }]);

  // 校验：不存在的条目 / 别的会话的条目 / 空值
  assert.throws(() => session.setLeaf("没这个"), /条目不存在或不属于该会话/);
  assert.throws(() => session.setLeaf(foreign.entryId), /条目不存在或不属于该会话/);
  assert.throws(() => session.setLeaf(null), /entryId/);
  assert.throws(() => store.setLeaf("missing-session", e1.entryId), /会话不存在/);

  // 失败的 setLeaf 不动 leaf、不发事件
  assert.equal(session.leafEntryId, e1.entryId);
  assert.equal(events.length, 1);

  session.setLeaf(e2.entryId);
  assert.deepEqual(session.getBranch().map((e) => e.entryId), [e1.entryId, e2.entryId]);
  off();
});

test("kernel-session: 从旧叶 fork 后两条分支互不影响", () => {
  const store = openStore("fork");
  const session = KernelSession.create(store, { id: "s-fork" });

  const root = session.appendMessage(userMsg("起点"));
  const shared = session.appendMessage(assistantMsg("共享"));

  // A 线：root → shared → A-1 → A-2（a2 用显式 parentId 追加）
  const a1 = session.appendMessage(userMsg("A-1"));
  const a2 = session.append("message", { message: assistantMsg("A-2") }, { parentId: a1.entryId });
  assert.equal(a2.parentId, a1.entryId);

  // 回到 shared 再分出 B 线：b1 与 a1 是同一父节点下的兄弟
  session.setLeaf(shared.entryId);
  const b1 = session.appendMessage(userMsg("B-1"));
  assert.equal(b1.parentId, shared.entryId);

  assert.deepEqual(
    session.getBranch(a2.entryId).map((e) => e.entryId),
    [root.entryId, shared.entryId, a1.entryId, a2.entryId],
  );
  assert.deepEqual(session.getBranch(b1.entryId).map((e) => e.entryId), [root.entryId, shared.entryId, b1.entryId]);
  // B 线里看不到 A 线的条目，反之亦然
  assert.ok(session.getBranch(b1.entryId).every((e) => e.entryId !== a1.entryId));
  assert.ok(session.getBranch(b1.entryId).every((e) => e.entryId !== a2.entryId));
  assert.ok(session.getBranch(a2.entryId).every((e) => e.entryId !== b1.entryId));

  // 两条分支的 messagesForModel 各自独立
  session.setLeaf(a2.entryId);
  assert.deepEqual(session.messagesForModel().map((m) => m.content[0].text), ["起点", "共享", "A-1", "A-2"]);
  session.setLeaf(b1.entryId);
  assert.deepEqual(session.messagesForModel().map((m) => m.content[0].text), ["起点", "共享", "B-1"]);

  // 再次重开仍然分叉完整
  const reopened = new SessionStore({ dbPath: store.dbPath });
  onCleanup(() => reopened.close());
  const again = new KernelSession({ store: reopened, id: "s-fork" });
  assert.equal(again.leafEntryId, b1.entryId);
  assert.deepEqual(
    again.getBranch(a2.entryId).map((e) => e.entryId),
    [root.entryId, shared.entryId, a1.entryId, a2.entryId],
  );
});

/* ------------------------------------------------------------- 重开持久化 */

test("kernel-session: 关闭后重开，session/entries/metadata 全部还在", () => {
  const dbPath = dbPathFor("reopen");
  const store = new SessionStore({ dbPath });
  const session = KernelSession.create(store, {
    id: "s-reopen",
    cwd: "D:/AgentFusion",
    modelId: "model-x",
    metadata: { title: "重开" },
  });
  const e1 = session.appendMessage(userMsg("你好"));
  const e2 = session.appendMessage(assistantMsg("在的"));
  const e3 = session.append(ENTRY_KINDS.COMPACTION, { summary: "聊过天" });
  store.close();

  const reopened = new SessionStore({ dbPath });
  onCleanup(() => reopened.close());

  const record = reopened.getSession("s-reopen");
  assert.equal(record.cwd, "D:/AgentFusion");
  assert.equal(record.modelId, "model-x");
  assert.equal(record.leafEntryId, e3.entryId);
  assert.deepEqual(record.metadata, { title: "重开" });
  assert.deepEqual(reopened.getBranch("s-reopen").map((e) => e.entryId), [e1.entryId, e2.entryId, e3.entryId]);

  const again = new KernelSession({ store: reopened, id: "s-reopen" });
  assert.equal(again.id, "s-reopen");
  assert.equal(again.sessionId, "s-reopen");
  assert.equal(again.cwd, "D:/AgentFusion");
  assert.equal(again.modelId, "model-x");
  assert.equal(again.leafEntryId, e3.entryId);
  assert.equal(again.record.id, "s-reopen");
  assert.deepEqual(again.messagesForModel(), [
    {
      role: "user",
      content: [{ type: "text", text: `${COMPACTION_SUMMARY_PREFIX}\n聊过天` }],
      synthetic: true,
      timestamp: Date.parse(e3.createdAt),
    },
  ]);

  // 重开后继续追加，链继续往下长
  const e4 = again.appendMessage(userMsg("继续"));
  assert.equal(e4.parentId, e3.entryId);
  assert.equal(reopened.getSession("s-reopen").leafEntryId, e4.entryId);
});

/* ---------------------------------------------------------- messagesForModel */

test("kernel-session: messagesForModel 无压缩时按顺序返回全部 message（跳过非 message 条目）", () => {
  const store = openStore("mf-none");
  const session = KernelSession.create(store, { id: "s-none" });

  const m1 = userMsg("一");
  const m2 = assistantMsg("二");
  const m3 = { role: "user", content: [{ type: "text", text: "带图" }, { type: "image", data: "QUJD", mimeType: "image/png" }], timestamp: 3 };

  session.appendMessage(m1);
  session.appendMessage(m2);
  session.setModelId("model-y");
  session.appendMessage(m3);

  const messages = session.messagesForModel();
  assert.deepEqual(messages, [m1, m2, m3], "消息原样往返，内容块不裁剪");
  assert.equal(session.modelId, "model-y");
});

test("kernel-session: messagesForModel 有压缩（无 keepFromEntryId）时摘要 + 压缩后的消息", () => {
  const store = openStore("mf-plain");
  const session = KernelSession.create(store, { id: "s-plain" });

  session.appendMessage(userMsg("旧一"));
  session.appendMessage(assistantMsg("旧二"));
  const compaction = session.append(ENTRY_KINDS.COMPACTION, { summary: "之前聊了旧一旧二" });
  const kept = assistantMsg("新一");
  session.appendMessage(kept);

  const messages = session.messagesForModel();
  assert.equal(messages.length, 2);
  assert.deepEqual(messages[0], {
    role: "user",
    content: [{ type: "text", text: `${COMPACTION_SUMMARY_PREFIX}\n之前聊了旧一旧二` }],
    synthetic: true,
    timestamp: Date.parse(compaction.createdAt),
  });
  assert.deepEqual(messages[1], kept);

  // 压缩条目本身不进入消息列表
  assert.ok(messages.every((m) => !JSON.stringify(m).includes("compaction")));
});

test("kernel-session: messagesForModel 有 keepFromEntryId 时从该条目起保留", () => {
  const store = openStore("mf-keep");
  const session = KernelSession.create(store, { id: "s-keep" });

  const m1 = userMsg("一");
  const m2 = assistantMsg("二");
  const m3 = { role: "user", content: [{ type: "text", text: "三" }, { type: "text", text: "三-补充" }], timestamp: 3 };
  const m4 = assistantMsg("四");

  session.appendMessage(m1);
  const e2 = session.appendMessage(m2);
  session.appendMessage(m3);
  const compaction = session.append(ENTRY_KINDS.COMPACTION, { summary: "只留二三", keepFromEntryId: e2.entryId });
  session.appendMessage(m4);

  const messages = session.messagesForModel();
  assert.equal(messages.length, 4, "摘要 + 保留的 m2/m3 + 压缩后的 m4");
  assert.equal(messages[0].synthetic, true);
  assert.equal(messages[0].content[0].text, `${COMPACTION_SUMMARY_PREFIX}\n只留二三`);
  assert.equal(messages[0].timestamp, Date.parse(compaction.createdAt));
  assert.deepEqual(messages.slice(1), [m2, m3, m4], "保留的消息逐字一致（多内容块不裁剪）");
});

test("kernel-session: 多次压缩时以最后一次为准", () => {
  const store = openStore("mf-multi");
  const session = KernelSession.create(store, { id: "s-multi" });

  const m1 = userMsg("一");
  const m2 = assistantMsg("二");
  const m3 = userMsg("三");
  const m4 = assistantMsg("四");

  session.appendMessage(m1);
  session.append(ENTRY_KINDS.COMPACTION, { summary: "第一次摘要" });
  const e2 = session.appendMessage(m2);
  session.append(ENTRY_KINDS.COMPACTION, { summary: "第二次摘要", keepFromEntryId: e2.entryId });
  session.appendMessage(m3);
  session.appendMessage(m4);

  const messages = session.messagesForModel();
  assert.equal(messages.length, 4);
  assert.equal(messages[0].content[0].text, `${COMPACTION_SUMMARY_PREFIX}\n第二次摘要`);
  assert.deepEqual(messages.slice(1), [m2, m3, m4]);

  // 再压一次，仍然只看最后一个
  session.append(ENTRY_KINDS.COMPACTION, { summary: "第三次摘要" });
  const m5 = userMsg("五");
  session.appendMessage(m5);
  const latest = session.messagesForModel();
  assert.equal(latest.length, 2);
  assert.equal(latest[0].content[0].text, `${COMPACTION_SUMMARY_PREFIX}\n第三次摘要`);
  assert.deepEqual(latest[1], m5);
});

test("kernel-session: 非法 keepFromEntryId / summary 抛错", () => {
  const store = openStore("mf-bad");
  const session = KernelSession.create(store, { id: "s-bad" });

  session.appendMessage(userMsg("一"));
  const e2 = session.appendMessage(assistantMsg("二"));

  // 1) keepFromEntryId 指向不存在的条目
  session.append(ENTRY_KINDS.COMPACTION, { summary: "摘要", keepFromEntryId: "e_ghost" });
  assert.throws(() => session.messagesForModel(), /keepFromEntryId 不在当前分支上/);

  // 2) keepFromEntryId 指向压缩条目自身（不早于压缩）
  session.append(ENTRY_KINDS.COMPACTION, { summary: "摘要2", keepFromEntryId: "c-self" }, { entryId: "c-self" });
  assert.throws(() => session.messagesForModel(), /keepFromEntryId 必须位于最后一次压缩之前/);

  // 3) keepFromEntryId 指向压缩之后才追加的条目（预置 entryId 才能构造出这种坏数据）
  session.append(ENTRY_KINDS.COMPACTION, { summary: "摘要3", keepFromEntryId: "future-1" });
  session.append(ENTRY_KINDS.MESSAGE, { message: userMsg("四") }, { entryId: "future-1" });
  assert.throws(() => session.messagesForModel(), /keepFromEntryId 必须位于最后一次压缩之前/);

  // 4) summary 不是字符串
  session.append(ENTRY_KINDS.COMPACTION, { summary: 123 });
  assert.throws(() => session.messagesForModel(), /字符串 summary/);

  // 5) 恢复成合法压缩后又能正常出消息
  session.append(ENTRY_KINDS.COMPACTION, { summary: "好的", keepFromEntryId: e2.entryId });
  const messages = session.messagesForModel();
  assert.equal(messages[0].content[0].text, `${COMPACTION_SUMMARY_PREFIX}\n好的`);
  assert.deepEqual(messages.slice(1), [assistantMsg("二"), userMsg("四")]);
});

test("kernel-session: 压缩挂在分支上，fork 出去的另一条分支不受影响", () => {
  const store = openStore("mf-fork");
  const session = KernelSession.create(store, { id: "s-mf-fork" });

  const m1 = userMsg("一");
  const e1 = session.appendMessage(m1);
  session.append(ENTRY_KINDS.COMPACTION, { summary: "只留一", keepFromEntryId: e1.entryId });

  const messages = session.messagesForModel();
  assert.equal(messages[0].synthetic, true);
  assert.deepEqual(messages[1], m1);

  // 从 e1 fork 一条不带压缩的新分支
  session.setLeaf(e1.entryId);
  const m2 = userMsg("分支二");
  session.appendMessage(m2);
  assert.deepEqual(session.messagesForModel(), [m1, m2], "新分支上没有压缩条目");
});

/* ------------------------------------------------------- KernelSession API */

test("kernel-session: subscribe 收到 entry_appended / leaf_changed，可取消，坏监听不影响写入", () => {
  const store = openStore("events");
  const session = KernelSession.create(store, { id: "s-events" });
  assert.throws(() => session.subscribe(null), /listener/);

  const events = [];
  const off = session.subscribe((event) => events.push(event));
  // 抛错的监听器必须被吞掉
  const broken = session.subscribe(() => {
    throw new Error("监听器炸了");
  });

  const entry = session.appendMessage(userMsg("一"));
  assert.deepEqual(events, [{ type: "entry_appended", entry }]);
  assert.equal(events[0].entry.entryId, entry.entryId);

  const compaction = session.append(ENTRY_KINDS.COMPACTION, { summary: "摘要" });
  assert.equal(events.length, 2);
  assert.deepEqual(events[1], { type: "entry_appended", entry: compaction });

  session.setLeaf(entry.entryId);
  assert.deepEqual(events[2], { type: "leaf_changed", leafEntryId: entry.entryId });

  // setModelId 更新记录 + 追加 model_change 条目
  const modelEntry = session.setModelId("model-z");
  assert.equal(modelEntry.kind, ENTRY_KINDS.MODEL_CHANGE);
  assert.deepEqual(modelEntry.payload, { modelId: "model-z" });
  assert.equal(modelEntry.parentId, entry.entryId);
  assert.equal(session.modelId, "model-z");
  assert.equal(session.record.modelId, "model-z");
  assert.deepEqual(events[3], { type: "entry_appended", entry: modelEntry });

  off();
  broken();
  const before = events.length;
  session.appendMessage(userMsg("二"));
  assert.equal(events.length, before, "取消订阅后不再收到事件");

  // dispose 清空全部订阅者，且不关闭共享 store
  session.dispose();
  session.appendMessage(userMsg("三"));
  assert.equal(events.length, before);
  assert.ok(store.getSession("s-events"), "dispose 不影响共享 store");
});

test("kernel-session: KernelSession 构造校验与静态 create", () => {
  const store = openStore("ctor");
  assert.throws(() => new KernelSession({ id: "x" }), /SessionStore/);
  assert.throws(() => new KernelSession({ store }), /session id/);
  assert.throws(() => new KernelSession({ store, id: "missing" }), /会话不存在/);

  const session = KernelSession.create(store, { cwd: "/tmp", modelId: "m", metadata: { a: 1 } });
  assert.match(session.id, /^ks_/);
  assert.equal(session.cwd, "/tmp");
  assert.equal(session.modelId, "m");
  assert.equal(session.leafEntryId, null);
  assert.deepEqual(session.record.metadata, { a: 1 });
  assert.deepEqual(session.messagesForModel(), [], "空会话没有消息");

  // 多个 KernelSession 共享 store 时，属性读取是实时的
  const other = new KernelSession({ store, id: session.id });
  other.appendMessage(userMsg("一"));
  assert.ok(session.leafEntryId, "另一个句柄追加后本句柄能看到新的 leaf");
  assert.equal(session.messagesForModel().length, 1);
});

test("kernel-session: fork 后另一分支上的更新压缩不截断本分支的 contextOnly", () => {
  const store = openStore("ctx-fork");
  const session = KernelSession.create(store, { id: "s-ctx-fork" });

  // 主干：e1 → e2 → 压缩 C1(keepFrom=e2) → e3
  const e1 = session.appendMessage(userMsg("一"));
  const e2 = session.appendMessage(assistantMsg("二"));
  session.append(ENTRY_KINDS.COMPACTION, { summary: "主干摘要", keepFromEntryId: e2.entryId });
  const e3 = session.appendMessage(userMsg("三"));

  // 从 e2 fork 一条带更新压缩 C2 的兄弟分支（C2 的 seq 比 C1 大）
  session.setLeaf(e2.entryId);
  const b1 = session.appendMessage(userMsg("B-1"));
  session.append(ENTRY_KINDS.COMPACTION, { summary: "兄弟分支摘要", keepFromEntryId: b1.entryId });
  session.appendMessage(userMsg("B-2"));

  // 主干叶的 contextOnly 截断必须以链上的 C1 为准，忽略 seq 更大的 C2
  const context = store.getBranch("s-ctx-fork", e3.entryId, { contextOnly: true });
  assert.deepEqual(
    context.map((entry) => entry.kind),
    ["message", "compaction", "message"],
    "contextOnly 只保留 [keepFrom(e2), C1, e3]，seq 更大的 C2 与 B 线不得出现",
  );
  assert.deepEqual(
    context.map((entry) => entry.payload?.message?.content?.[0]?.text ?? entry.payload?.summary),
    ["二", "主干摘要", "三"],
  );

  // 回到主干叶后 messagesForModel 同样以 C1 截断
  session.setLeaf(e3.entryId);
  const messages = session.messagesForModel();
  assert.equal(messages.length, 3);
  assert.ok(String(messages[0].content[0].text).includes("主干摘要"));
  assert.deepEqual(messages.slice(1).map((m) => m.content?.[0]?.text), ["二", "三"]);
  // 全量分支不含 B 线
  assert.ok(session.getBranch().every((entry) => entry.entryId !== b1.entryId));
});

test("kernel-session: 压缩点之后的链断裂不阻断 contextOnly（截断语义），全量读取仍抛错", () => {
  const store = openStore("ctx-break");
  const session = KernelSession.create(store, { id: "s-ctx-break" });

  const e1 = session.appendMessage(userMsg("根"));
  const e2 = session.appendMessage(userMsg("二"));
  session.append(ENTRY_KINDS.COMPACTION, { summary: "只留二", keepFromEntryId: e2.entryId });
  session.appendMessage(userMsg("三"));

  // 直接删除压缩点之上的祖先：contextOnly 在 stopAt 停步不应触碰它；
  // 全量走查必须像旧实现一样报「条目链断裂」。
  store.db.prepare("DELETE FROM kernel_entries WHERE session_id = ? AND entry_id = ?").run("s-ctx-break", e1.entryId);

  const context = store.getBranch("s-ctx-break", undefined, { contextOnly: true });
  assert.deepEqual(context.map((entry) => entry.entryId === e2.entryId ? "keep" : entry.kind), ["keep", "compaction", "message"]);
  const breakMessages = session.messagesForModel();
  assert.equal(breakMessages.length, 3);
  assert.deepEqual(breakMessages.slice(1).map((m) => m.content?.[0]?.text), ["二", "三"]);
  assert.throws(() => store.getBranch("s-ctx-break"), /条目链断裂/);
});

test("kernel-session: 环与跨会话叶的错误保持不变（批量实现下）", () => {
  const store = openStore("ctx-cycle");
  const session = KernelSession.create(store, { id: "s-cycle" });
  const e1 = session.appendMessage(userMsg("一"));
  const e2 = session.appendMessage(userMsg("二"));
  // 原生 SQL 制造 parent 环：e1 的 parent 指回 e2
  store.db
    .prepare("UPDATE kernel_entries SET parent_id = ? WHERE session_id = ? AND entry_id = ?")
    .run(e2.entryId, "s-cycle", e1.entryId);
  assert.throws(() => store.getBranch("s-cycle"), /条目链存在环/);
  assert.throws(() => store.getBranch("s-cycle", undefined, { contextOnly: true }), /条目链存在环/);
  const other = KernelSession.create(store, { id: "s-cycle-other" });
  const foreign = other.appendMessage(userMsg("外部"));
  assert.throws(() => store.getBranch("s-cycle", foreign.entryId), /分支叶条目不存在/);
  assert.throws(() => store.getBranch("s-cycle", foreign.entryId, { contextOnly: true }), /分支叶条目不存在/);
});

test("kernel-session: appendEntries 单事务批写，事件顺序与回滚语义", () => {
  const store = openStore("batch");
  const session = KernelSession.create(store, { id: "s-batch" });
  const e1 = session.appendMessage(userMsg("起点"));

  const events = [];
  session.subscribe((event) => events.push(event));

  const batch = [
    { role: "user", content: [{ type: "text", text: "甲" }], timestamp: 1 },
    { role: "assistant", content: [{ type: "text", text: "乙" }], timestamp: 2 },
    { role: "tool", toolCallId: "t1", toolName: "read", content: [{ type: "text", text: "结果" }], isError: false, timestamp: 3 },
  ];
  const appended = session.appendMessages(batch);

  // 链式 parent + leaf 落在最后一条
  assert.equal(appended.length, 3);
  assert.equal(appended[0].parentId, e1.entryId);
  assert.equal(appended[1].parentId, appended[0].entryId);
  assert.equal(appended[2].parentId, appended[1].entryId);
  assert.equal(store.getSession("s-batch").leafEntryId, appended[2].entryId);
  // 返回值与 DB 回读一致
  assert.deepEqual(store.getEntry("s-batch", appended[1].entryId), appended[1]);
  assert.deepEqual(session.getBranch().map((entry) => entry.entryId), [e1.entryId, ...appended.map((entry) => entry.entryId)]);
  // 事件：按追加顺序逐条 entry_appended
  assert.deepEqual(events, appended.map((entry) => ({ type: "entry_appended", entry })));

  // 空批不动库
  assert.deepEqual(session.appendMessages([]), []);

  // 批中一条非法（跨会话 parent）→ 整批回滚，leaf 与事件不变
  const other = KernelSession.create(store, { id: "s-batch-other" });
  const foreign = other.appendMessage(userMsg("别人的"));
  const eventsBefore = events.length;
  const leafBefore = store.getSession("s-batch").leafEntryId;
  const branchBefore = session.getBranch().length;
  const items = [
    { kind: ENTRY_KINDS.MESSAGE, payload: { message: { role: "user", content: [{ type: "text", text: "好" }] } } },
    { kind: ENTRY_KINDS.MESSAGE, payload: { message: { role: "user", content: [{ type: "text", text: "坏" }] } }, parentId: foreign.entryId },
  ];
  assert.throws(() => store.appendEntries("s-batch", items), /父条目不存在/);
  assert.equal(store.getSession("s-batch").leafEntryId, leafBefore, "回滚后 leaf 不动");
  assert.equal(events.length, eventsBefore, "回滚后不发射事件");
  assert.equal(session.getBranch().length, branchBefore, "批内首条也被回滚");
  // tx 后会话缓存仍与 DB 一致，可继续追加
  const after = session.appendMessage(userMsg("继续"));
  assert.equal(after.parentId, leafBefore);
});

test("kernel-session: appendEntry 热路径只花 2 条语句；进程重启（缓存为空）后回退 DB 路径", () => {
  const dbPath = dbPathFor("hotpath");
  const store = new SessionStore({ dbPath });
  const session = KernelSession.create(store, { id: "s-hot" });
  session.appendMessage(userMsg("一"));
  session.appendMessage(userMsg("二"));

  const original = store.prepare.bind(store);
  let executions = 0;
  store.prepare = (sql) => {
    const stmt = original(sql);
    return {
      run: (...args) => { executions += 1; return stmt.run(...args); },
      get: (...args) => { executions += 1; return stmt.get(...args); },
      all: (...args) => { executions += 1; return stmt.all(...args); },
    };
  };
  const appended = session.appendMessage(userMsg("三"));
  store.prepare = original;
  assert.equal(executions, 2, "INSERT + leaf UPDATE，session/parent/回读全部免 SQL");
  assert.deepEqual(store.getEntry("s-hot", appended.entryId), appended);
  onCleanup(() => store.close());

  // “崩溃恢复”：同文件重开一个全新 store（内存缓存为空）→ 全部从 DB 读
  const reopened = new SessionStore({ dbPath });
  onCleanup(() => reopened.close());
  const record = reopened.getSession("s-hot");
  assert.equal(record.leafEntryId, appended.entryId);
  assert.deepEqual(reopened.getBranch("s-hot").map((entry) => entry.payload?.message?.content?.[0]?.text), ["一", "二", "三"]);
  const next = reopened.appendEntry("s-hot", "message", { message: userMsg("四") });
  assert.equal(next.parentId, appended.entryId, "重开后首条 append 走 DB 读 leaf");
  assert.equal(reopened.getSession("s-hot").leafEntryId, next.entryId);
});

test("kernel-session: 关闭两次是安全的（onCleanup 与显式 close 共存）", () => {
  const dbPath = dbPathFor("double-close");
  const store = new SessionStore({ dbPath });
  store.createSession({ id: "s" });
  store.close();
  store.close();
  onCleanup(() => store.close());
  assert.ok(fs.existsSync(dbPath));
});
