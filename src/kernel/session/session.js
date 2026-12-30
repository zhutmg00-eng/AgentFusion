/**
 * KernelSession — the object the rest of the kernel talks to.
 *
 * Thin, stateful facade over a SessionStore record: appends entries, moves the
 * leaf, notifies subscribers, and — most importantly — rebuilds the exact
 * message list handed to the model, honouring the LAST compaction entry on the
 * branch (contract §A, `messagesForModel()`).
 *
 * `record` / `cwd` / `modelId` / `leafEntryId` are live getters: another writer
 * (or a second KernelSession on the same store) is immediately visible.
 */
import { COMPACTION_SUMMARY_PREFIX, ENTRY_KINDS } from "../contracts.js";

/** Turn an entry timestamp into the numeric timestamp messages carry. */
function timestampOf(iso) {
  const ms = typeof iso === "string" ? Date.parse(iso) : NaN;
  return Number.isFinite(ms) ? ms : Date.now();
}

/** A persisted payload counts as a message only when it looks like one. */
function isMessage(value) {
  return Boolean(value) && typeof value === "object";
}

/** Index of the LAST compaction entry on the branch, or -1. */
function lastCompactionIndex(branch) {
  for (let i = branch.length - 1; i >= 0; i--) {
    if (branch[i].kind === ENTRY_KINDS.COMPACTION) return i;
  }
  return -1;
}

export class KernelSession {
  /**
   * @param {{ store: import("./store.js").SessionStore, id: string }} options
   */
  constructor({ store, id } = {}) {
    if (!store) throw new Error("KernelSession 需要 SessionStore");
    if (!id) throw new Error("KernelSession 需要 session id");
    if (!store.getSession(id)) throw new Error(`会话不存在：${id}`);
    /** @type {import("./store.js").SessionStore} */
    this.store = store;
    this.id = String(id);
    /** @type {Set<Function>} */
    this._listeners = new Set();
  }

  /**
   * Create a brand-new session record and wrap it.
   * @param {import("./store.js").SessionStore} store
   * @param {{ id?: string, cwd?: string, modelId?: string, metadata?: Record<string, any> }} [options]
   * @returns {KernelSession}
   */
  static create(store, options = {}) {
    const record = store.createSession(options);
    return new KernelSession({ store, id: record.id });
  }

  /** Alias kept for callers that think in `sessionId` terms. */
  get sessionId() {
    return this.id;
  }

  /** The current persisted record (fresh read; null when deleted underneath us). */
  get record() {
    return this.store.getSession(this.id);
  }

  get cwd() {
    return this.record?.cwd ?? "";
  }

  get modelId() {
    return this.record?.modelId ?? "";
  }

  get leafEntryId() {
    return this.record?.leafEntryId ?? null;
  }

  /* --------------------------------------------------------------- writes */

  /**
   * Append an arbitrary entry and notify subscribers.
   * @param {string} kind
   * @param {any} payload
   * @param {{ parentId?: string|null, entryId?: string, createdAt?: string }} [opts]
   * @returns {import("../contracts.js").SessionEntry}
   */
  append(kind, payload, opts) {
    const entry = this.store.appendEntry(this.id, kind, payload, opts);
    this._emit({ type: "entry_appended", entry });
    return entry;
  }

  /**
   * Append a message entry (`kind: "message"`, payload `{ message }`).
   * @param {import("../contracts.js").KernelMessage} message
   */
  appendMessage(message) {
    if (!isMessage(message)) throw new Error("appendMessage 需要消息对象");
    return this.append(ENTRY_KINDS.MESSAGE, { message });
  }

  /**
   * Append several message entries in one store transaction (one leaf write
   * instead of one per message — the tool-result batch hot path). Behaves
   * exactly like sequential `appendMessage` calls: entries chain in order,
   * subscribers get one `entry_appended` per message in append order, and an
   * invalid message throws before anything is written.
   * @param {Array<import("../contracts.js").KernelMessage>} messages
   * @returns {Array<import("../contracts.js").SessionEntry>}
   */
  appendMessages(messages) {
    if (!Array.isArray(messages)) throw new Error("appendMessages 需要消息数组");
    for (const message of messages) {
      if (!isMessage(message)) throw new Error("appendMessages 需要消息对象");
    }
    const entries = this.store.appendEntries(
      this.id,
      messages.map((message) => ({ kind: ENTRY_KINDS.MESSAGE, payload: { message } })),
    );
    for (const entry of entries) this._emit({ type: "entry_appended", entry });
    return entries;
  }

  /**
   * Move the session leaf and notify subscribers.
   * @param {string} entryId
   */
  setLeaf(entryId) {
    this.store.setLeaf(this.id, entryId);
    this._emit({ type: "leaf_changed", leafEntryId: entryId });
    return this.record;
  }

  /**
   * Update the session's model and record the change as a `model_change` entry.
   * @param {string} modelId
   * @returns {import("../contracts.js").SessionEntry}
   */
  setModelId(modelId) {
    const value = String(modelId ?? "");
    this.store.updateSession(this.id, { modelId: value });
    return this.append(ENTRY_KINDS.MODEL_CHANGE, { modelId: value });
  }

  /* ----------------------------------------------------------------- read */

  /**
   * Root-to-leaf entries (defaults to the current leaf).
   * @param {string} [leafEntryId]
   * @returns {Array<import("../contracts.js").SessionEntry>}
   */
  getBranch(leafEntryId) {
    return this.store.getBranch(this.id, leafEntryId);
  }

  /**
   * Rebuild the message list for a model call (contract §A, exact semantics):
   * the LAST compaction entry on the branch replaces everything before it with
   * one synthetic user message, keeping messages from `keepFromEntryId`
   * (inclusive) or, when absent, everything after the compaction.
   * @returns {Array<import("../contracts.js").KernelMessage>}
   */
  messagesForModel() {
    return this.modelSnapshot().messages;
  }

  /** One branch read for the budget, compactor and gateway. */
  modelSnapshot() {
    const branch = this.store.getBranch(this.id, undefined, { contextOnly: true });
    const leafEntryId = branch.at(-1)?.entryId ?? null;
    // Keep the entry IDs aligned with the replayed suffix. A synthetic summary
    // has no message entry, and must never become the next keepFromEntryId.
    const snapshot = (entries, summary) => {
      const messageEntries = entries.filter((entry) =>
        entry.kind === ENTRY_KINDS.MESSAGE && isMessage(entry.payload?.message));
      const messages = messageEntries.map((entry) => entry.payload.message);
      if (summary) messages.unshift(summary);
      return { branch, leafEntryId, messages, messageEntries };
    };

    const compactionIdx = lastCompactionIndex(branch);
    if (compactionIdx < 0) return snapshot(branch);

    const compaction = branch[compactionIdx];
    const payload = compaction.payload && typeof compaction.payload === "object" ? compaction.payload : {};
    if (typeof payload.summary !== "string") {
      throw new Error(`压缩条目缺少字符串 summary：${compaction.entryId}`);
    }

    const keepFromEntryId = payload.keepFromEntryId || null;
    let keptEntries;
    if (keepFromEntryId) {
      const keepIdx = branch.findIndex((entry) => entry.entryId === keepFromEntryId);
      if (keepIdx < 0) {
        throw new Error(`keepFromEntryId 不在当前分支上：${keepFromEntryId}`);
      }
      if (keepIdx >= compactionIdx) {
        throw new Error(`keepFromEntryId 必须位于最后一次压缩之前：${keepFromEntryId}`);
      }
      keptEntries = branch.slice(keepIdx);
    } else {
      keptEntries = branch.slice(compactionIdx + 1);
    }

    const summaryMessage = {
      role: "user",
      content: [{ type: "text", text: `${COMPACTION_SUMMARY_PREFIX}\n${payload.summary}` }],
      synthetic: true,
      timestamp: timestampOf(compaction.createdAt),
    };
    return snapshot(keptEntries, summaryMessage);
  }

  /* ------------------------------------------------------------ observers */

  /**
   * Subscribe to session events.
   * Events: `{ type: "entry_appended", entry }`, `{ type: "leaf_changed", leafEntryId }`.
   * @param {(event: { type: string } & Record<string, any>) => void} listener
   * @returns {() => void} unsubscribe
   */
  subscribe(listener) {
    if (typeof listener !== "function") throw new Error("subscribe 需要 listener 函数");
    this._listeners.add(listener);
    let active = true;
    return () => {
      if (!active) return;
      active = false;
      this._listeners.delete(listener);
    };
  }

  /** Drop every subscriber (the shared store stays open). */
  dispose() {
    this._listeners.clear();
  }

  /** @param {{ type: string } & Record<string, any>} event */
  _emit(event) {
    for (const listener of [...this._listeners]) {
      try {
        listener(event);
      } catch {
        /* a broken subscriber must never break a session write */
      }
    }
  }
}
