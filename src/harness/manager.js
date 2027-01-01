/**
 * HarnessManager — owns live HarnessSession instances and restores them from SQLite.
 *
 * There is no room/chief/DM split anymore: every task or chat is a harness session.
 *
 * 千会话扩展性 (1000 sessions × tens of thousands of messages):
 *  - summaries() serves cached, frozen summary objects and only rebuilds the
 *    sessions that actually changed. Invalidation rides the event bus: every
 *    summary-relevant mutation inside HarnessSession / FileSpace publishes a
 *    `session.<id>.*` event (message, state_changed, updated, file_saved, …),
 *    so the manager's subscription is the natural dirty signal. A list refresh
 *    over 1000 idle sessions now costs 0 SQL instead of 1000×(message scan +
 *    file-list query). The payload shape and ordering are byte-identical to the
 *    uncached path — the cache stores exactly what session.summary() returned.
 *  - delete() cascades to kernel.db (kernel_sessions/kernel_entries rows of
 *    `kernel:<id>:<runnerKey>`) and drops the dead thread's event rows.
 */
import crypto from "node:crypto";
import fs from "node:fs";
import path from "node:path";
import { DIRS, assertNotC } from "../config.js";
import { createLogger } from "../log.js";
import { sanitizeSessionName } from "../automation/browser.js";
import { HarnessSession } from "./session.js";
import { DEFAULT_PRESET_KEY, getPreset } from "./presets.js";
import { kernelDbPath } from "./kernel_backend.js";
import { SessionStore } from "../kernel/session/store.js";
import { ArtifactManager } from "../artifacts/manager.js";

const log = createLogger("harness.manager");
const BUSY_STATES = new Set(["queued", "running"]);

/** Deferred one-time orphan purge after restore(): boot stays snappy. */
const ORPHAN_KERNEL_PURGE_DELAY_MS = 30_000;

function nowIso() {
  return new Date().toISOString();
}

function newSessionId(taken) {
  for (let i = 0; i < 20; i += 1) {
    const id = `s-${crypto.randomBytes(4).toString("hex")}`;
    if (!taken.has(id)) return id;
  }
  return `s-${Date.now().toString(36)}${Math.random().toString(36).slice(2, 6)}`;
}

/** Newest-first ordering of session summaries (unchanged from the uncached path). */
function summaryOrder(a, b) {
  return String(b.last_message_at || b.updated_at || b.created_at || "")
    .localeCompare(String(a.last_message_at || a.updated_at || a.created_at || ""));
}

/** Freeze a summary and its nested objects so cached copies cannot be mutated by consumers. */
function deepFreezeSummary(value) {
  if (!value || typeof value !== "object") return value;
  for (const child of Object.values(value)) {
    if (child && typeof child === "object" && !Object.isFrozen(child)) deepFreezeSummary(child);
  }
  return Object.freeze(value);
}

/** Duck-type the kernel SessionStore surface the cascade needs. */
function isKernelStore(store) {
  return Boolean(store) && Boolean(store.db) &&
    typeof store.listSessions === "function" &&
    typeof store.getSession === "function" &&
    typeof store.deleteSession === "function";
}

/** Escape a LIKE pattern body (%/_/\) for use with `ESCAPE '\'`. */
function escapeLike(text) {
  return String(text).replace(/[\\%_]/g, (ch) => `\\${ch}`);
}

/**
 * Delete every `kernel:<sessionId>:<runnerKey>` session row (and its entry tree)
 * through one SessionStore. Goes through the store API (not raw SQL) so the
 * store's in-memory session cache stays coherent — deleteSession evicts what it
 * deletes. Returns how many sessions/entries went away.
 */
function purgeKernelSessionsFor(store, sessionId) {
  const prefix = `kernel:${String(sessionId)}:`;
  const pattern = `${escapeLike(prefix)}%`;
  // store.prepare (not store.db.prepare) so the statements join the store's cache.
  const rows = store
    .prepare("SELECT session_id FROM kernel_sessions WHERE session_id LIKE ? ESCAPE '\\' ORDER BY session_id ASC")
    .all(pattern);
  const targets = rows
    .map((row) => String(row?.session_id || ""))
    .filter((kernelId) => kernelId.startsWith(prefix));
  let entries = 0;
  if (targets.length) {
    const countEntries = store.prepare("SELECT COUNT(*) AS n FROM kernel_entries WHERE session_id = ?");
    for (const kernelId of targets) entries += Number(countEntries.get(kernelId)?.n || 0);
    for (const kernelId of targets) store.deleteSession(kernelId);
  }
  return { sessions: targets.length, entries };
}

export class HarnessManager {
  constructor(deps = {}) {
    this.store = deps.store || null;
    this.events = deps.events || null;
    this.engine = deps.engine || null;
    this.hooks = deps.hooks ?? null;
    this.skills = deps.skills || null;
    this.approval = deps.approval || null;
    this.approvalTimeoutMs = deps.approvalTimeoutMs;
    this.memory = deps.memory || null;
    this.telemetry = deps.telemetry || null;
    this.automation = deps.automation || null;
    this.mcpManager = deps.mcpManager || null;
    this.pluginManager = deps.pluginManager || null;
    this._runnerFactory = typeof deps.runnerFactory === "function" ? deps.runnerFactory : null;
    /** @type {Map<string, HarnessSession>} */
    this.sessions = new Map();

    /* ---- summary cache (see file header) ---------------------------------- */
    /** @type {Map<string, object>} session_id → frozen summary */
    this._summaryCache = new Map();
    /** @type {Set<string>} session ids whose cached summary is stale */
    this._dirtySummaries = new Set();
    // Caching is only safe with the invalidation signal: every summary-relevant
    // mutation publishes a session.<id>.* event through this bus. Without a bus
    // (some tests / injected setups) we keep computing fresh summaries.
    this._summaryCacheEnabled = Boolean(this.events && typeof this.events.subscribe === "function");
    this._unsubscribeEvents = this._summaryCacheEnabled
      ? this.events.subscribe((evt) => this._onSessionEvent(evt))
      : null;

    /* ---- kernel-side cascade ---------------------------------------------- */
    /** Shared kernel SessionStore (kernel_backend's per-process singleton),
     *  captured opportunistically from any live runner backend. */
    this._kernelStoreRef = null;
    /** Manager-owned SessionStore for the no-backend fallback path only. */
    this._ownKernelStore = null;
    this._orphanPurgeDelayMs = deps.orphanPurgeDelayMs === undefined
      ? ORPHAN_KERNEL_PURGE_DELAY_MS
      : Math.max(0, Number(deps.orphanPurgeDelayMs) || 0);
    this._orphanPurgeScheduled = false;

    /**
     * 辅助服务钩子（03-aux-model，由 server.js 注入的 { title, recap, reflection, scheduler } 编排对象）：
     *   onUserMessageSaved(session, turn) / onTurnStarted(session) / onTurnEnded(session) /
     *   onTaskEnded(session, status) / onSessionGone(sessionId) / onRestored(sessions)
     * HarnessSession 只做 fire-and-forget 通知，所有策略都在 aux 服务里；未注入时零开销。
     * @type {any|null}
     */
    this.aux = deps.aux || null;
  }

  _sessionDeps() {
    return {
      store: this.store,
      events: this.events,
      engine: this.engine,
      hooks: this.hooks,
      skills: this.skills,
      approval: this.approval,
      approvalTimeoutMs: this.approvalTimeoutMs,
      memory: this.memory,
      telemetry: this.telemetry,
      automation: this.automation,
      mcpManager: this.mcpManager,
      pluginManager: this.pluginManager,
      runnerFactory: this._runnerFactory,
      manager: this,
    };
  }

  async restore() {
    let rows = [];
    try {
      rows = this.store?.listHarnessSessions?.() || [];
    } catch (err) {
      log.error("listHarnessSessions failed", err?.message || err);
      return this;
    }
    for (const row of rows) {
      try {
        const session = new HarnessSession({ record: row, ...this._sessionDeps() });
        if (BUSY_STATES.has(row.state)) {
          session._persistState("interrupted", "服务重启，上一回合被中断。可继续发送消息重新执行。");
        }
        this.sessions.set(session.session_id, session);
      } catch (err) {
        log.error("restore session failed", row?.session_id, err?.message || err);
      }
    }
    log.info(`restored ${this.sessions.size} harness session(s)`);
    this._scheduleOrphanKernelPurge();
    // 03-aux-model：启动时恢复辅助服务（标题：续跑 QUEUED、结算 RUNNING；其余服务自行订阅）。
    try {
      this.aux?.onRestored?.(this.list());
    } catch (err) {
      log.warn("aux restore failed:", err?.message || err);
    }
    return this;
  }

  /**
   * Create (and persist) a session.
   * @param {{ session_id?: string, request_id?: string, title?: string, preset?: string,
   *           project_id?: string|null, settings?: object }} input
   */
  create(input = {}) {
    const preset = getPreset(input.preset || DEFAULT_PRESET_KEY);
    if (!preset) throw Object.assign(new Error("请选择有效的任务方式"), { status: 400 });
    let sessionId = input.session_id ? String(input.session_id) : null;
    if (!sessionId && input.request_id) sessionId = `task-${String(input.request_id)}`;
    if (!sessionId) sessionId = newSessionId(new Set(this.sessions.keys()));
    if (this.sessions.has(sessionId)) return this.sessions.get(sessionId);
    if (this.store?.getHarnessSession?.(sessionId)) {
      const existing = this.store.getHarnessSession(sessionId);
      const restored = new HarnessSession({ record: existing, ...this._sessionDeps() });
      this.sessions.set(sessionId, restored);
      return restored;
    }
    const stamp = nowIso();
    const settings = {
      allow_browser: preset.allowBrowser,
      allow_computer: preset.allowComputer,
      thinking_level: "off",
      watchdog_timeout_ms: 120_000,
      ...(input.settings && typeof input.settings === "object" ? input.settings : {}),
    };
    // 审批与验收绑定只由服务端生成，创建请求不能预置批准状态。
    delete settings.workbench;
    if (input.promptless === true) settings.promptless = true;
    const record = {
      session_id: sessionId,
      title: String(input.title || "").slice(0, 120),
      // API 指定标题 → 立即锁定（title_source "api"），自动命名永不覆盖。
      // 注意：server 总会传首句截取的占位 title，所以以显式 titleLocked 区分，
      // 不能靠 title 是否非空来猜（否则占位被误锁，自动命名永远不触发）。
      title_source: input.titleLocked === true ? "api" : "auto",
      preset: preset.key,
      project_id: input.project_id ? String(input.project_id) : null,
      status: "active",
      state: "idle",
      error: null,
      model: input.model ? String(input.model) : null,
      settings,
      created_at: stamp,
      updated_at: stamp,
      last_message_at: null,
    };
    const saved = this.store.upsertHarnessSession(record);
    const session = new HarnessSession({ record: saved, ...this._sessionDeps() });
    this.sessions.set(sessionId, session);
    void this.events?.publish?.({
      topic: `session.${sessionId}.created`,
      sender: "server",
      payload: session.summary(),
      thread_id: `session:${sessionId}`,
    });
    return session;
  }

  get(sessionId) {
    return this.sessions.get(String(sessionId)) || null;
  }

  list() {
    return Array.from(this.sessions.values());
  }

  /** 返回当前绑定到指定项目且正在执行中的会话列表（H-01 运行中冲突检测）。 */
  busySessionsForProject(projectId) {
    const pid = String(projectId || "");
    if (!pid) return [];
    return this.list().filter((s) => s.project_id === pid && s.busy);
  }

  /** 使所有绑定到指定项目的会话失效其旧 Runner 与工具注册表上下文（H-01）。 */
  invalidateProject(projectId, opts = {}) {
    const pid = String(projectId || "");
    if (!pid) return 0;
    let count = 0;
    for (const session of this.sessions.values()) {
      if (session.project_id !== pid) continue;
      try {
        session.invalidateProjectBinding?.(opts);
        count += 1;
      } catch (err) {
        log.warn("invalidateProjectBinding failed:", session.session_id, err?.message || err);
      }
    }
    return count;
  }

  /**
   * Summaries of all live sessions, newest-first. With the event bus wired this
   * serves frozen cached summaries and rebuilds only the dirty sessions; the
   * objects, field shapes and ordering are identical to the always-fresh path.
   */
  summaries() {
    const sessions = this.list();
    if (!this._summaryCacheEnabled) {
      return sessions.map((session) => session.summary()).sort(summaryOrder);
    }
    for (const session of sessions) {
      const id = session.session_id;
      // Always clear the dirty flag (an `||` here would short-circuit the
      // delete on a cache miss and leave the session permanently dirty).
      const wasDirty = this._dirtySummaries.delete(id);
      if (wasDirty || !this._summaryCache.has(id)) {
        this._summaryCache.set(id, deepFreezeSummary(session.summary()));
      }
    }
    // Drop cache entries of sessions that vanished outside delete() (defensive).
    if (this._summaryCache.size !== sessions.length) {
      const live = new Set(sessions.map((session) => session.session_id));
      for (const id of Array.from(this._summaryCache.keys())) {
        if (!live.has(id)) this._summaryCache.delete(id);
      }
    }
    return sessions
      .map((session) => this._summaryCache.get(session.session_id))
      .sort(summaryOrder);
  }

  snapshots() {
    return this.list().map((session) => session.snapshot());
  }

  /**
   * Delete a session (BUG-10):
   *   1) 立即标记 disposed、中止在途回合与辅助任务、移出活跃表，阻止任何迟到写库/SSE 广播；
   *   2) 删除会话文件前先按 artifactsMode 处置产物：
   *      - "detach"（默认）：确保所有可恢复版本固化为 SHA-256 验真的独立快照副本后再删除会话文件；
   *      - "delete"：级联彻底删除本会话独占的产物记录与快照目录（绝不触碰用户项目原文件）；
   *   3) 删除 fusion 表、kernel 会话、线程事件，清理 <DATA>/harness/files/<sessionId> 目录；
   *   4) 广播最终 `session.<id>.deleted` 墓碑事件。
   */
  delete(sessionId, { artifactsMode = "detach", artifactManager = null, explicitArtifactsMode = false } = {}) {
    const id = String(sessionId);
    const mode = artifactsMode === "delete" ? "delete" : artifactsMode === "detach" ? "detach" : null;
    if (!mode) {
      throw Object.assign(new Error("artifacts_mode 须为 detach 或 delete"), { status: 400 });
    }
    const session = this.sessions.get(id);
    // Capture a kernel store handle BEFORE dispose nulls the runner's backend.
    const kernelStore = this._kernelStoreRef || this._probeKernelStore();
    const artMgr = artifactManager || (this.store ? new ArtifactManager({ store: this.store }) : null);
    const artifactReport = { artifacts_mode: mode, deleted_artifacts: 0, materialized_snapshots: 0 };
    if (mode === "detach" && artMgr) {
      const mat = artMgr.materializeIndependentSnapshots(id);
      artifactReport.materialized_snapshots = Number(mat?.materialized || 0);
    }

    let removedArtifacts = [];
    if (this.store?.deleteSessionMetadata) {
      removedArtifacts = this.store.deleteSessionMetadata(id, mode === "delete");
    } else {
      if (mode === "delete" && artMgr) throw new Error("此存储不能原子删除产物");
      this.store?.deleteHarnessSession?.(id);
    }
    // Only after the authoritative commit may we retire the in-memory session
    // and remove its owned files. Never convert a database error into success.
    if (session) {
      try {
        session.dispose();
      } catch (err) {
        log.warn("session dispose failed:", err?.message || err);
      }
      this.sessions.delete(id);
    }
    // 立即取消该会话的辅助任务（标题/回顾/复盘），防止删除过程中或删除后回写。
    try { this.aux?.onSessionGone?.(id); } catch (err) { log.warn("aux onSessionGone failed:", err?.message || err); }

    // 关闭该会话专属的浏览器会话（sessionKey 与 runner.js 挂载处的 `${sessionId}-main`
    // 一致；pwcli 进程无空闲回收，不关会一直活到服务关停）。只在删除时关——runner
    // 重建（PATCH 设置）不在此列，避免会话中途丢 cookies/登录态。
    try {
      const browser = this.automation?.browser;
      const name = sanitizeSessionName(`${id}-main`);
      if (browser && (session?.settings.allow_browser || browser.sessions?.has(name) || browser.opening?.has(name))) {
        void browser.close(name).catch(err => log.warn("close browser session failed:", err?.message || err));
      }
    } catch (err) { log.warn("close browser session on delete failed:", err?.message || err); }

    if (mode === "delete" && artMgr) {
      const del = artMgr.deleteSnapshotDirectories(removedArtifacts);
      artifactReport.deleted_artifacts = del.deleted_artifacts;
      artifactReport.deleted_artifact_ids = del.artifact_ids;
    }
    const kernelReport = this._deleteKernelSessions(id, kernelStore);
    if (kernelReport.sessions > 0) {
      log.info(`kernel cascade removed ${kernelReport.sessions} kernel session(s) for ${id}`);
    }
    try {
      this.store?.deleteThreadEvents?.(`session:${id}`);
    } catch (err) {
      log.warn("deleteThreadEvents failed:", err?.message || err);
    }

    // 清理会话专属文件空间（严格限定在 <DATA>/harness/files/<id> 内，绝不触碰用户项目目录）。
    try {
      const filesBase = path.resolve(assertNotC(path.join(DIRS.harness, "files"), "harness files root"));
      const sessionFilesDir = path.resolve(filesBase, id);
      if (sessionFilesDir.startsWith(filesBase + path.sep) && fs.existsSync(sessionFilesDir)) {
        fs.rmSync(sessionFilesDir, { recursive: true, force: true });
      }
    } catch (err) {
      log.warn("delete session files dir failed:", id, err?.message || err);
    }

    this._summaryCache.delete(id);
    this._dirtySummaries.delete(id);
    void this.events?.publish?.({
      topic: `session.${id}.deleted`,
      sender: "server",
      payload: { session_id: id, artifacts_mode: mode },
      thread_id: `session:${id}`,
    });
    const includeReport = explicitArtifactsMode || artifactReport.deleted_artifacts > 0 || artifactReport.materialized_snapshots > 0;
    return includeReport ? { ok: true, session_id: id, ...artifactReport } : { ok: true, session_id: id };
  }

  /* --------------------------------------------- summary cache invalidation */

  /**
   * Event-bus listener: any persisted or ephemeral `session.<id>.*` event marks
   * that session's cached summary dirty. Over-invalidation is free (the next
   * summaries() just recomputes); under-invalidation would serve stale data,
   * so the match is deliberately broad (topic prefix OR thread id).
   */
  _onSessionEvent(evt) {
    if (!evt) return;
    let id = null;
    const topic = String(evt.topic || "");
    if (topic.startsWith("session.")) {
      const rest = topic.slice("session.".length);
      const dot = rest.lastIndexOf(".");
      if (dot > 0) id = rest.slice(0, dot);
    }
    if (!id && evt.thread_id !== undefined && evt.thread_id !== null) {
      const thread = String(evt.thread_id);
      if (thread.startsWith("session:")) id = thread.slice("session:".length);
    }
    if (id && this.sessions.has(id)) {
      this._dirtySummaries.add(id);
      this._probeKernelStore();
    }
  }

  /* -------------------------------------------------- kernel-side cascade */

  /**
   * Find a live runner backend and return the SessionStore it shares. Backends
   * exist only while turns run, and every turn publishes session events, so the
   * probe in _onSessionEvent captures the shared instance as soon as any kernel
   * traffic happens. Cheap no-op once captured.
   */
  _probeKernelStore() {
    if (this._kernelStoreRef) return this._kernelStoreRef;
    for (const session of this.sessions.values()) {
      const store = session?._runner?.session?.store;
      if (isKernelStore(store)) {
        this._kernelStoreRef = store;
        return store;
      }
    }
    return null;
  }

  /**
   * The SessionStore to run kernel-side deletes through.
   *
   * Preference order:
   *   1. a live runner backend's store — kernel_backend keeps exactly ONE
   *      SessionStore per db file per process, so any live backend hands us
   *      that shared instance; deleting through it keeps its write-through
   *      session cache coherent (deleteSession evicts what it deletes).
   *   2. a remembered instance from an earlier probe/delete (kernel_backend
   *      never drops it before closeKernelStores, which only runs in tests or
   *      at shutdown).
   *   3. our own connection, opened only when kernel.db already exists. This
   *      is reached only while no kernel backend has ever been alive in this
   *      process (probes run on every session event), i.e. when no other
   *      SessionStore instance can hold cached rows for the ids we delete —
   *      so the fallback can never leave a stale record in another cache.
   */
  _kernelStoreForCascade() {
    const shared = this._kernelStoreRef || this._probeKernelStore();
    if (shared) return shared;
    if (!this._ownKernelStore) {
      let dbPath = null;
      try {
        dbPath = kernelDbPath();
      } catch {
        dbPath = null;
      }
      // No kernel.db → no kernel rows → nothing to cascade (and we must not
      // create the file just to delete from it).
      if (!dbPath || !fs.existsSync(dbPath)) return null;
      try {
        this._ownKernelStore = new SessionStore({ dbPath });
      } catch (err) {
        log.warn("open kernel store for cascade delete failed:", err?.message || err);
        return null;
      }
    }
    return this._ownKernelStore;
  }

  /** kernel.db cascade for one harness session: `kernel:<id>:<runnerKey>` rows + entries. */
  _deleteKernelSessions(sessionId, kernelStore) {
    let store = kernelStore || this._kernelStoreForCascade();
    if (!store) return { sessions: 0, entries: 0 };
    try {
      return purgeKernelSessionsFor(store, sessionId);
    } catch (err) {
      // The remembered instance went bad under us (tests call closeKernelStores
      // between phases). Drop our reference and retry once on a fresh store —
      // after closeKernelStores every SessionStore cache is empty, so a fresh
      // connection cannot leave stale records behind either.
      log.warn("kernel cascade delete failed, retrying on a fresh store:", err?.message || err);
      if (this._kernelStoreRef === store) this._kernelStoreRef = null;
      if (this._ownKernelStore === store) {
        this._ownKernelStore = null;
        try {
          store.close?.();
        } catch {
          /* already closed */
        }
      }
      store = this._kernelStoreForCascade();
      if (!store) return { sessions: 0, entries: 0, error: err?.message || String(err) };
      try {
        return purgeKernelSessionsFor(store, sessionId);
      } catch (err2) {
        log.warn("kernel cascade delete failed:", err2?.message || err2);
        return { sessions: 0, entries: 0, error: err2?.message || String(err2) };
      }
    }
  }

  /* ------------------------------------------------------ orphan cleanup */

  /**
   * One-time, idempotent cleanup for kernel data whose fusion session is gone —
   * the residue the pre-cascade delete path left behind in older databases:
   *   - kernel.db `kernel:<sid>:<runnerKey>` sessions (+ their entry trees)
   *   - fusion.db `session:<sid>` event threads
   * Sessions still present in fusion.db are kept untouched, as are task-side
   * kernel sessions (`task:<id>`), which belong to the task runtime. Safe to
   * call any time; restore() schedules one deferred run per process.
   *
   * @returns {{kernel_sessions:number, kernel_entries:number, events:number, checked:number}}
   */
  purgeOrphanKernelData() {
    const report = { kernel_sessions: 0, kernel_entries: 0, events: 0, checked: 0 };
    if (!this.store) return report;
    const kernelStore = this._kernelStoreForCascade();
    if (kernelStore) {
      const rows = kernelStore
        .prepare("SELECT session_id FROM kernel_sessions WHERE session_id LIKE 'kernel:%' ESCAPE '\\' ORDER BY session_id ASC")
        .all();
      const dead = [];
      for (const row of rows) {
        const kernelId = String(row?.session_id || "");
        // kernel:<sid>:<runnerKey> — harness session ids never contain ':'.
        const rest = kernelId.slice("kernel:".length);
        const cut = rest.lastIndexOf(":");
        const sid = cut > 0 ? rest.slice(0, cut) : null;
        report.checked += 1;
        if (!sid) continue;
        // An unreadable fusion store keeps the row (never delete on doubt).
        let exists = true;
        try {
          exists = Boolean(this.store.getHarnessSession(sid));
        } catch {
          exists = true;
        }
        if (!exists) dead.push(kernelId);
      }
      if (dead.length) {
        const countEntries = kernelStore.prepare("SELECT COUNT(*) AS n FROM kernel_entries WHERE session_id = ?");
        for (const kernelId of dead) {
          try {
            report.kernel_entries += Number(countEntries.get(kernelId)?.n || 0);
            kernelStore.deleteSession(kernelId);
            report.kernel_sessions += 1;
          } catch (err) {
            log.warn("orphan kernel session purge failed:", kernelId, err?.message || err);
          }
        }
      }
    }
    try {
      const threads = this.store
        .prepare("SELECT DISTINCT thread_id FROM events WHERE thread_id LIKE 'session:%' ORDER BY thread_id ASC")
        .all();
      for (const row of threads) {
        const threadId = String(row?.thread_id || "");
        const sid = threadId.slice("session:".length);
        if (!sid) continue;
        let exists = true;
        try {
          exists = Boolean(this.store.getHarnessSession(sid));
        } catch {
          exists = true;
        }
        if (!exists) report.events += this.store.deleteThreadEvents(threadId);
      }
    } catch (err) {
      log.warn("orphan event thread purge failed:", err?.message || err);
    }
    return report;
  }

  /** Deferred startup wiring for purgeOrphanKernelData (once per manager, unref'd). */
  _scheduleOrphanKernelPurge() {
    if (this._orphanPurgeScheduled || !this.store) return;
    this._orphanPurgeScheduled = true;
    const timer = setTimeout(() => {
      try {
        const report = this.purgeOrphanKernelData();
        if (report.kernel_sessions || report.events) {
          log.info(
            `orphan kernel purge: ${report.kernel_sessions} kernel session(s), ` +
            `${report.kernel_entries} entr(ies), ${report.events} event row(s) removed`,
          );
        }
      } catch (err) {
        log.warn("orphan kernel purge failed:", err?.message || err);
      }
    }, this._orphanPurgeDelayMs);
    timer.unref?.();
  }

  dispose() {
    for (const session of this.sessions.values()) {
      try {
        session.dispose();
      } catch {
        /* ignore */
      }
    }
    this.sessions.clear();
    this._summaryCache.clear();
    this._dirtySummaries.clear();
    try {
      this._unsubscribeEvents?.();
    } catch {
      /* ignore */
    }
    this._unsubscribeEvents = null;
    // Own fallback connection only; the shared instance belongs to kernel_backend.
    if (this._ownKernelStore) {
      try {
        this._ownKernelStore.close();
      } catch {
        /* ignore */
      }
      this._ownKernelStore = null;
    }
  }
}

export function createHarnessManager(deps) {
  return new HarnessManager(deps);
}

export default HarnessManager;
