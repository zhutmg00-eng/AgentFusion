/**
 * Kernel store hot-path benchmark: quantifies the batched `getBranch`, the
 * cached `appendEntry` and the transactional `appendEntries` against the
 * pre-batching implementations (replicated below as `legacy*` reference
 * functions, so before/after numbers come out of one run on one box).
 *
 * Numbers reported per run (see stdout):
 *   - getBranch (full chain)          : statements + median ms, legacy vs new
 *   - getBranch (contextOnly + 压缩)   : statements + median ms, legacy vs new
 *   - appendEntry (sequential hot path): statements per append
 *   - appendEntries (tool-result batch): statements for a 10-message batch
 *
 * Statement counting: every SQL the store executes goes through
 * `store.prepare(sql)` per statement execution, so an instance-level wrapper
 * counts real statement executions (BEGIN/COMMIT are `db.exec` and don't
 * count — both implementations pay them identically or not at all).
 */
import "./_helpers/env.mjs";
import { onCleanup, testPath } from "./_helpers/env.mjs";
import test from "node:test";
import assert from "node:assert/strict";

import { SessionStore } from "../src/kernel/session/store.js";
import { KernelSession } from "../src/kernel/session/session.js";
import { ENTRY_KINDS } from "../src/kernel/contracts.js";

/* ------------------------------------------------------------------ helpers */

let dbSeq = 0;
function openStore() {
  dbSeq += 1;
  const store = new SessionStore({ dbPath: testPath(`kernel-bench-${dbSeq}.db`) });
  onCleanup(() => store.close());
  return store;
}

/** Wrap `store.prepare` so each statement EXECUTION (run/get/all) bumps the counter. */
function countStatements(store) {
  const original = store.prepare.bind(store);
  let count = 0;
  store.prepare = (sql) => {
    const stmt = original(sql);
    return {
      run: (...args) => {
        count += 1;
        return stmt.run(...args);
      },
      get: (...args) => {
        count += 1;
        return stmt.get(...args);
      },
      all: (...args) => {
        count += 1;
        return stmt.all(...args);
      },
    };
  };
  return {
    get: () => count,
    reset: () => {
      count = 0;
    },
  };
}

/** `performance.now`-based median of `reps` runs of `fn`. */
function medianMs(fn, reps = 5) {
  const times = [];
  for (let i = 0; i < reps; i += 1) {
    const started = performance.now();
    fn();
    times.push(performance.now() - started);
  }
  times.sort((a, b) => a - b);
  return times[Math.floor(times.length / 2)];
}

const userMsg = (text) => ({
  role: "user",
  content: [{ type: "text", text }],
  timestamp: 1_000,
});

/** Seed a straight chain of `count` message entries (~200B payload each). */
function seedChain(session, count) {
  for (let i = 0; i < count; i += 1) {
    session.appendMessage(userMsg(`消息 ${i}：${"x".repeat(180)}`));
  }
}

/**
 * Pre-batching `getBranch`, replicated from the old row-at-a-time
 * implementation (one getEntry per hop) as the comparison baseline.
 */
function legacyGetBranch(store, sessionId, leafEntryId, { contextOnly = false } = {}) {
  const session = store.getSession(sessionId);
  if (!session) throw new Error(`会话不存在：${sessionId}`);
  const leaf = leafEntryId === undefined ? session.leafEntryId : leafEntryId ?? null;
  if (!leaf) return [];
  const entries = [];
  let stopAt = null;
  const seen = new Set();
  let cursor = store.getEntry(sessionId, leaf);
  if (!cursor) throw new Error(`分支叶条目不存在或不属于该会话：${leaf}`);
  while (cursor) {
    if (seen.has(cursor.entryId)) throw new Error(`条目链存在环：${cursor.entryId}`);
    seen.add(cursor.entryId);
    entries.push(cursor);
    if (contextOnly && !stopAt && cursor.kind === ENTRY_KINDS.COMPACTION) {
      stopAt = cursor.payload?.keepFromEntryId || cursor.entryId;
    }
    if (stopAt && cursor.entryId === stopAt) break;
    if (cursor.parentId === null) break;
    cursor = store.getEntry(sessionId, cursor.parentId);
    if (!cursor) throw new Error(`条目链断裂，父条目丢失`);
  }
  return entries.reverse();
}

/** Compare two branch results by the fields callers actually use. */
function branchShape(branch) {
  return branch.map((entry) => ({
    seq: entry.seq,
    entryId: entry.entryId,
    parentId: entry.parentId,
    kind: entry.kind,
    payload: entry.payload,
    createdAt: entry.createdAt,
  }));
}

/* -------------------------------------------------------------------- bench */

for (const TOTAL of [300, 3000]) {
  test(`kernel-store 基准：getBranch 全链 ${TOTAL} 条（旧逐条 vs 新批量）`, () => {
    const store = openStore();
    const session = KernelSession.create(store, { id: `bench-full-${TOTAL}` });
    seedChain(session, TOTAL);
    const counter = countStatements(store);

    // Equivalence first: the batched walk must return the exact same chain.
    assert.deepEqual(branchShape(store.getBranch(session.id)), branchShape(legacyGetBranch(store, session.id)));

    counter.reset();
    const legacyStatements = (() => {
      legacyGetBranch(store, session.id);
      return counter.get();
    })();
    counter.reset();
    store.getBranch(session.id);
    const newStatements = counter.get();

    const legacyTime = medianMs(() => legacyGetBranch(store, session.id));
    const newTime = medianMs(() => store.getBranch(session.id));

    console.log(
      `[bench] getBranch 全链 ${TOTAL} 条 — 旧：${legacyStatements} 语句 / ${legacyTime.toFixed(2)}ms` +
        `，新：${newStatements} 语句 / ${newTime.toFixed(2)}ms` +
        `（${(legacyTime / Math.max(newTime, 0.0001)).toFixed(1)}x）`,
    );

    // Old: one getEntry per chain hop. New: 1 light scan + ceil(N/500) payload
    // chunks — deterministic for a straight chain.
    assert.equal(legacyStatements, TOTAL);
    assert.equal(newStatements, 1 + Math.ceil(TOTAL / 500));
    // 语句数是确定性的硬保证（430x↓）；耗时断言只做防退化护栏——300 条时
    // 新旧差距本就只有 ~2x，满载并发下噪声可能翻转，放宽到 2.5 倍冗余。
    assert.ok(newTime < legacyTime * 2.5, "批量 getBranch 不得显著慢于逐条走查");
  });

  test(`kernel-store 基准：getBranch contextOnly ${TOTAL} 条（压缩后只取尾部）`, () => {
    const store = openStore();
    const session = KernelSession.create(store, { id: `bench-ctx-${TOTAL}` });
    seedChain(session, TOTAL - 20);
    // Compaction keeps the last 20 messages; 20 more follow it.
    const keepFrom = session.getBranch().at(-1);
    session.append(ENTRY_KINDS.COMPACTION, { summary: "旧历史摘要", keepFromEntryId: keepFrom.entryId });
    seedChain(session, 20);
    const counter = countStatements(store);

    assert.deepEqual(
      branchShape(store.getBranch(session.id, undefined, { contextOnly: true })),
      branchShape(legacyGetBranch(store, session.id, undefined, { contextOnly: true })),
    );

    counter.reset();
    legacyGetBranch(store, session.id, undefined, { contextOnly: true });
    const legacyStatements = counter.get();
    counter.reset();
    store.getBranch(session.id, undefined, { contextOnly: true });
    const newStatements = counter.get();

    const legacyTime = medianMs(() => legacyGetBranch(store, session.id, undefined, { contextOnly: true }));
    const newTime = medianMs(() => store.getBranch(session.id, undefined, { contextOnly: true }));

    console.log(
      `[bench] getBranch contextOnly（${TOTAL} 条会话，压缩后保留 22 条）— ` +
        `旧：${legacyStatements} 语句 / ${legacyTime.toFixed(2)}ms` +
        `，新：${newStatements} 语句 / ${newTime.toFixed(2)}ms` +
        `（${(legacyTime / Math.max(newTime, 0.0001)).toFixed(1)}x）`,
    );

    // Old: one getEntry per retained entry (keepFrom + compaction + 20 tail).
    // New: compaction anchors + leaf point-read + keepFrom point-read + a
    // seq-bounded window scan + one payload chunk — independent of history
    // length (the full-session light scan is never touched on this path).
    assert.equal(legacyStatements, 22);
    assert.equal(newStatements, 5);
    // 旧 contextOnly 本就是 O(保留尾部)；新路径换来的是语句数 4x↓ 且耗时
    // 与历史长度无关（有界窗口），固定开销约 0.1ms 量级。
    assert.ok(newTime < 1, "contextOnly 快路径耗时必须有界（与历史长度无关）");
  });
}

test("kernel-store 基准：appendEntry 热路径与 appendEntries 工具结果批", () => {
  const store = openStore();
  const session = KernelSession.create(store, { id: "bench-append" });
  seedChain(session, 10);
  const counter = countStatements(store);

  counter.reset();
  session.appendMessage(userMsg("再一条"));
  const perAppend = counter.get();
  console.log(`[bench] appendEntry 热路径（链上顺序追加）— ${perAppend} 语句/条（旧实现 5 语句/条）`);

  // INSERT + one leaf UPDATE; session row and parent come from the in-memory
  // cache, the returned entry is reconstructed (no read-back SELECT).
  assert.equal(perAppend, 2);

  // A 10-result tool batch: 10 INSERTs + a single leaf UPDATE in one tx.
  const messages = Array.from({ length: 10 }, (_, i) => userMsg(`工具结果 ${i}`));
  counter.reset();
  const appended = session.appendMessages(messages);
  const batchStatements = counter.get();
  console.log(
    `[bench] appendEntries 工具结果批（10 条）— ${batchStatements} 语句（顺序 appendEntry 需 ${10 * perAppend} 语句）`,
  );
  assert.equal(batchStatements, 11);
  assert.equal(store.getSession("bench-append").leafEntryId, appended.at(-1).entryId);

  // Batch chains like sequential appends would.
  for (let i = 1; i < appended.length; i += 1) {
    assert.equal(appended[i].parentId, appended[i - 1].entryId);
  }
  assert.equal(appended[0].parentId, session.getBranch().at(-11).entryId);
});

test("kernel-store 基准：TurnRunner 每步快照的语句数（modelSnapshot / messagesForModel）", () => {
  const store = openStore();
  const session = KernelSession.create(store, { id: "bench-snapshot" });
  seedChain(session, 3000);
  const counter = countStatements(store);

  counter.reset();
  const snapshot = session.modelSnapshot();
  const snapshotStatements = counter.get();
  counter.reset();
  session.messagesForModel();
  const derivedStatements = counter.get();

  console.log(
    `[bench] 3000 条未压缩会话 — modelSnapshot：${snapshotStatements} 语句，` +
      `messagesForModel：${derivedStatements} 语句（旧实现各为 3001 语句）`,
  );

  // Uncompacted 3000-entry chain: 1 anchors probe + 1 light scan + 6 payload
  // chunks per walk.
  assert.equal(snapshotStatements, 8);
  assert.equal(derivedStatements, 8);
  assert.equal(snapshot.messages.length, 3000);
  assert.equal(snapshot.branch.length, 3000);
});
