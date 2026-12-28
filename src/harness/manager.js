/**
 * HarnessManager — owns live HarnessSession instances and restores them from SQLite.
 *
 * There is no room/chief/DM split anymore: every task or chat is a harness session.
 */
import crypto from "node:crypto";
import { createLogger } from "../log.js";
import { HarnessSession } from "./session.js";
import { DEFAULT_PRESET_KEY, getPreset } from "./presets.js";

const log = createLogger("harness.manager");
const BUSY_STATES = new Set(["queued", "running"]);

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
    const record = {
      session_id: sessionId,
      title: String(input.title || "").slice(0, 120),
      preset: preset.key,
      project_id: input.project_id ? String(input.project_id) : null,
      status: "active",
      state: "idle",
      error: null,
      model: null,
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

  summaries() {
    return this.list().map((session) => session.summary())
      .sort((a, b) => String(b.last_message_at || b.updated_at || b.created_at || "").localeCompare(String(a.last_message_at || a.updated_at || a.created_at || "")));
  }

  snapshots() {
    return this.list().map((session) => session.snapshot());
  }

  delete(sessionId) {
    const id = String(sessionId);
    const session = this.sessions.get(id);
    if (session) {
      try {
        session.dispose();
      } catch (err) {
        log.warn("session dispose failed:", err?.message || err);
      }
      this.sessions.delete(id);
    }
    try {
      this.store?.deleteHarnessSession?.(id);
    } catch (err) {
      log.warn("deleteHarnessSession failed:", err?.message || err);
    }
    void this.events?.publish?.({
      topic: `session.${id}.deleted`,
      sender: "server",
      payload: { session_id: id },
      thread_id: `session:${id}`,
    });
    return { ok: true, session_id: id };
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
  }
}

export function createHarnessManager(deps) {
  return new HarnessManager(deps);
}

export default HarnessManager;
