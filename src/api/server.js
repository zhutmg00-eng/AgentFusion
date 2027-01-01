/**
 * AgentFusion HTTP API — REST + SSE, built on node:http only.
 *
 * Single-harness surface (see docs/HARNESS_ARCH.md and docs/API.md):
 *   - /api/sessions*   one task = one HarnessSession (main agent + native subagents)
 *   - /api/presets     task presets that configure that single harness
 *   - /api/agents      subagent profiles (built-in + user/project markdown files)
 *   - /api/thread/:id/events, /api/events (SSE), /api/context, /api/stats, /api/health
 *   - kept infrastructure: settings, models, projects, skills, hooks, approvals,
 *     memory, mcp, plugins, automation, perf, diagnostics, update, cdrive audit
 *
 * SSE frames carry JSON payloads; persisted events include `id: <seq>` and live
 * ephemeral `turn_event` frames omit it. `: keepalive` comments are sent every 15 s.
 */
import http from "node:http";
import fs from "node:fs";
import fsp from "node:fs/promises";
import path from "node:path";
import crypto from "node:crypto";

import {
  ROOT,
  DIRS,
  DATA_ROOT,
  GATEWAY_URL,
  PORT_DEFAULT,
  HOST,
  DEFAULT_MODEL,
  ensureDirs,
  assertNotC,
  getCDriveAuditReport,
} from "../config.js";
import { KERNEL_VERSION } from "../kernel/contracts.js";
import { createLogger, readTail } from "../log.js";
import { EventBus } from "../events.js";
import { PerfMonitor } from "../perf_monitor.js";
import { createUpdateChecker } from "../update_status.js";
import { normalizeProviderSettings } from "../engine/provider_config.js";
import { acceptableModelId, verifyProviderCompletion } from "../engine/provider_verify.js";
import { checkedApiKey, createProviderVault } from "../provider_credentials.js";
import { validateTaskEffort } from "../engine/task_effort.js";
import { HarnessManager } from "../harness/manager.js";
import { HarnessSession } from "../harness/session.js";
import { listPresets, getPreset, parseModeCommands, DEFAULT_PRESET_KEY } from "../harness/presets.js";
import { listAgents, agentSummary } from "../harness/agents.js";
import { MAX_PAGED_READ_BYTES, resolveSessionFilePath, FileSpace } from "../harness/files.js";
import { validateUserImages, modelSupportsVision } from "../harness/images.js";
import { searchReferenceCandidates, resolveSingleReference, resolveMessageReferences } from "../harness/references.js";
import { summarizeTurnChangeRecord } from "../harness/turn_changes.js";
import { inferModelMeta } from "../engine/runtime.js";
import { ArtifactManager, DELIVER_ACTION_USER } from "../artifacts/index.js";
import { CONTEXT_EVENT_LIMIT, roomContextReport } from "../harness/context_monitor.js";
import { bearerToken, isValidToken, tokensMatch } from "../desktop/protocol.js";
import { AUX_BUDGET_DEFAULTS, AUX_DAILY_COUNTS, AUX_MANAGED_REQUEST, RecapService, ReflectionService, TitleService, createAuxGenerate } from "../auxmodel/index.js";
import { AUX_PURPOSES, isAuxPurpose } from "../kernel/model/gateway.js";
import { AuxScheduler } from "../auxmodel/scheduler.js";
import { AuxBudget, normalizeAuxPrices } from "../auxmodel/budget.js";

function readChatEffort(body) {
  try { return validateTaskEffort(body.thinking_level); }
  catch (err) { throw Object.assign(err, { status: 400 }); }
}
import {
  validateProjectDir,
  createWorkspaceDirectory,
  detectGitBranch,
  browseDirectory,
  listProjectTree,
  readProjectFilePreview,
} from "../projects.js";
import { setExtraWorkspaceRoots } from "../approval.js";
import { getMcpManager, handleMcpRoute } from "../mcp/index.js";
import { getPluginManager, handlePluginRoute, BUILTIN_PLUGINS_DIR } from "../plugins/index.js";

const log = createLogger("api");

const MAX_BODY_BYTES = 10 * 1024 * 1024;
const MAX_FILE_PREVIEW_BYTES = 200_000;
const MAX_ASK_ANSWER_CHARS = 16_000;
const SSE_HEARTBEAT_MS = 15_000;
/** Backpressure guard: drop an SSE client whose pending write buffer exceeds this. */
const SSE_MAX_BUFFER_BYTES = 4 * 1024 * 1024;
const MAX_PORT_RETRIES = 10;
const COMPACT_THRESHOLD_RATIO = 0.75;

/**
 * MCP/plugin 变更会改变会话的工具表面。各 KernelBackend 的 registry 缓存
 * （kernel_backend.js _registryCache）没有订阅这些变更的现成事件，这里在
 * 管理路由的写操作后主动失效，下一条 prompt 会重建注册表。
 */
function invalidateHarnessRegistries(app) {
  for (const session of app.harness?.list?.() || []) {
    try {
      session._runner?.session?.invalidateRegistryCache?.();
    } catch {
      /* session may be mid-dispose; the cache dies with the backend anyway */
    }
  }
}

const MIME = {
  ".html": "text/html; charset=utf-8",
  ".htm": "text/html; charset=utf-8",
  ".css": "text/css; charset=utf-8",
  ".js": "text/javascript; charset=utf-8",
  ".mjs": "text/javascript; charset=utf-8",
  ".json": "application/json; charset=utf-8",
  ".map": "application/json; charset=utf-8",
  ".svg": "image/svg+xml",
  ".png": "image/png",
  ".jpg": "image/jpeg",
  ".jpeg": "image/jpeg",
  ".gif": "image/gif",
  ".webp": "image/webp",
  ".ico": "image/x-icon",
  ".woff": "font/woff",
  ".woff2": "font/woff2",
  ".ttf": "font/ttf",
  ".wasm": "application/wasm",
  ".txt": "text/plain; charset=utf-8",
  ".md": "text/markdown; charset=utf-8",
  ".pdf": "application/pdf",
  ".docx": "application/vnd.openxmlformats-officedocument.wordprocessingml.document",
  ".pptx": "application/vnd.openxmlformats-officedocument.presentationml.presentation",
  ".xlsx": "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet",
  ".bmp": "image/bmp",
  ".avif": "image/avif",
  ".mp3": "audio/mpeg",
  ".wav": "audio/wav",
  ".ogg": "audio/ogg",
  ".m4a": "audio/mp4",
  ".flac": "audio/flac",
  ".aac": "audio/aac",
  ".mp4": "video/mp4",
  ".m4v": "video/mp4",
  ".webm": "video/webm",
  ".mov": "video/quicktime",
  ".ogv": "video/ogg",
};

/** Text extensions accepted for a plain-text preview. */
const TEXT_FILE_EXTS = new Set([
  ".md", ".txt", ".json", ".py", ".js", ".mjs", ".ts", ".tsx", ".jsx",
  ".html", ".css", ".yml", ".yaml", ".csv", ".log", ".sh", ".ps1",
  ".toml", ".ini", ".cfg", ".xml", ".svg",
]);

/* ------------------------------------------------------------------ basics */

function readJsonQuiet(file) {
  try {
    return JSON.parse(fs.readFileSync(file, "utf8"));
  } catch {
    return null;
  }
}

const PKG = readJsonQuiet(path.join(ROOT, "package.json")) || {};
const APP_VERSION = String(PKG.version || "0.1.0");

/** Version of the self-owned AgentFusion Kernel (`src/kernel/`). */
function kernelVersion() {
  return KERNEL_VERSION;
}

/** Human-readable kernel label shown by the UI / health endpoints. */
function kernelLabel() {
  return `AgentFusion Kernel ${kernelVersion()}`;
}

function isoNow() {
  return new Date().toISOString();
}

function delay(ms) {
  return new Promise((resolve) => setTimeout(resolve, ms));
}

function safeDecode(value) {
  const raw = String(value ?? "");
  try {
    return decodeURIComponent(raw);
  } catch {
    return raw;
  }
}

function safeJsonParse(text, fallback) {
  if (typeof text !== "string") return fallback;
  try {
    return JSON.parse(text);
  } catch {
    return fallback;
  }
}

function toInt(value, fallback = 0) {
  const n = typeof value === "number" ? value : Number(value);
  return Number.isFinite(n) ? Math.trunc(n) : fallback;
}

function toFloat(value, fallback = 0) {
  const n = typeof value === "number" ? value : Number(value);
  return Number.isFinite(n) ? n : fallback;
}

function clamp(value, min, max) {
  return Math.min(max, Math.max(min, value));
}

/** quiet `?int=` reader with clamping. */
function qInt(url, name, fallback) {
  const raw = url.searchParams.get(name);
  if (raw === null || raw === "") return fallback;
  const n = Number(raw);
  return Number.isFinite(n) ? Math.trunc(n) : fallback;
}

function errorMessage(err) {
  if (!err) return "internal error";
  if (typeof err === "string") return err;
  return String(err.message || err);
}

function statusForError(err, fallback = 500) {
  const explicit = Number(err?.status || err?.statusCode);
  if (explicit >= 400 && explicit < 600) return explicit;
  const message = errorMessage(err);
  if (
    /unknown|not found|invalid|must |required|duplicate|already exists|at least|outside/i.test(message)
  ) {
    return 400;
  }
  return fallback;
}

function jsonReplacer(_key, value) {
  if (typeof value === "bigint") return Number(value);
  if (value instanceof Error) return errorMessage(value);
  if (value instanceof Set) return [...value];
  if (value instanceof Map) return Object.fromEntries(value);
  if (typeof value === "function" || typeof value === "undefined") return undefined;
  return value;
}

function isEmptyObject(value) {
  return Boolean(value) && typeof value === "object" && Object.keys(value).length === 0;
}

/* --------------------------------------------------------------- responses */

function sendJson(res, status, data) {
  if (res.writableEnded || res.headersSent) return;
  let body;
  try {
    body = Buffer.from(JSON.stringify(data, jsonReplacer), "utf8");
  } catch (err) {
    status = 500;
    body = Buffer.from(JSON.stringify({ error: `serialization failed: ${errorMessage(err)}` }), "utf8");
  }
  try {
    res.writeHead(status, {
      "Content-Type": "application/json; charset=utf-8",
      "Content-Length": body.length,
      "Cache-Control": "no-store",
    });
    if (res.req?.method === "HEAD") res.end();
    else res.end(body);
  } catch {
    try {
      res.destroy();
    } catch {
      /* already gone */
    }
  }
}

function sendBuffer(res, status, payload, { contentType = "application/octet-stream", cacheControl = "no-cache" } = {}) {
  if (res.writableEnded || res.headersSent) return;
  try {
    res.writeHead(status, {
      "Content-Type": contentType,
      "Content-Length": payload.length,
      "Cache-Control": cacheControl,
    });
    res.end(payload);
  } catch {
    try {
      res.destroy();
    } catch {
      /* ignore */
    }
  }
}

function sendOptions(res) {
  res.writeHead(204, {
    "Content-Length": 0,
  });
  res.end();
}

function notFound(res, message = "not found") {
  return sendJson(res, 404, { error: message });
}

/* ------------------------------------------------------------- body input */

function readBody(req, limit = MAX_BODY_BYTES) {
  return new Promise((resolve, reject) => {
    const chunks = [];
    let size = 0;
    let settled = false;
    const finish = (err, value) => {
      if (settled) return;
      settled = true;
      if (err) reject(err);
      else resolve(value);
    };
    let overflowed = false;
    req.on("data", (chunk) => {
      if (overflowed) return;
      size += chunk.length;
      if (size > limit) {
        // 不立刻销毁连接：让调用方能回 413；剩余数据丢弃，过久未结束再断开。
        overflowed = true;
        chunks.length = 0;
        const err = new Error("request body too large");
        err.status = 413;
        finish(err);
        const timer = setTimeout(() => {
          try {
            req.destroy();
          } catch {
            /* ignore */
          }
        }, 5000);
        timer.unref?.();
        req.once("end", () => clearTimeout(timer));
        req.once("close", () => clearTimeout(timer));
        return;
      }
      chunks.push(chunk);
    });
    req.on("end", () => finish(null, Buffer.concat(chunks)));
    req.on("error", (err) => finish(err));
    req.on("aborted", () => finish(Object.assign(new Error("request aborted"), { status: 400 })));
  });
}

/**
 * Parsed JSON body. Returns {} for an empty body. Throws 400 for malformed or
 * non-object payloads.
 */
async function readJson(req) {
  const buf = await readBody(req);
  if (!buf.length) return {};
  const text = buf.toString("utf8").trim();
  if (!text) return {};
  let value;
  try {
    value = JSON.parse(text);
  } catch {
    const err = new Error("payload must be valid JSON");
    err.status = 400;
    throw err;
  }
  if (value === null || typeof value !== "object" || Array.isArray(value)) {
    const err = new Error("payload must be a JSON object");
    err.status = 400;
    throw err;
  }
  return value;
}

/* -------------------------------------------------------------- app wiring */

async function tryImportModule(specifier, label, app) {
  try {
    const mod = await import(specifier);
    app.wiring[label] = "ok";
    return mod;
  } catch (err) {
    app.wiring[label] = `unavailable: ${errorMessage(err)}`;
    app.errors[label] = errorMessage(err);
    log.warn(`optional module ${specifier} unavailable:`, errorMessage(err));
    return null;
  }
}

function pickFunction(mod, names) {
  if (!mod) return null;
  for (const name of names) {
    if (typeof mod[name] === "function") return mod[name].bind(mod);
  }
  if (typeof mod === "function") return mod;
  return null;
}

/**
 * Build the app: store → event bus → engine → skills → hooks → archetypes →
 * harness → automation/extensions. Every module is optional at startup: a failure
 * is recorded in `app.errors` and the HTTP server still boots (/api/health).
 */
export async function createApp(options = {}) {
  ensureDirs();
  const app = {
    desktop: normalizeDesktopOptions(options.desktop),
    startedAt: Date.now(),
    version: APP_VERSION,
    updateChecker: createUpdateChecker({ currentVersion: APP_VERSION, fetchImpl: options.updateFetch }),
    host: options.host || HOST,
    port: null,
    store: null,
    events: null,
    engine: null,
    harness: null,
    skills: null,
    hooksModule: null,
    wiring: {},
    errors: {},
    kernel: kernelLabel(),
    kernel_version: kernelVersion(),
    ownsStore: false,
    stats: { requests: 0 },
    sse: new Set(),
    closing: false,
  };

  /* store */
  app.store = options.store || null;
  if (!app.store) {
    const storeMod = await tryImportModule("../store.js", "store", app);
    const StoreClass = storeMod?.Store || storeMod?.default?.Store || storeMod?.default;
    if (typeof StoreClass === "function") {
      try {
        app.store = new StoreClass(DIRS.dbFile);
        app.ownsStore = true;
      } catch (err) {
        app.errors.store = errorMessage(err);
        app.wiring.store = `failed: ${errorMessage(err)}`;
        log.error("store init failed:", errorMessage(err));
      }
    }
  } else {
    app.wiring.store = "injected";
  }

  const envKey = process.env.FUSION_API_KEY;
  delete process.env.FUSION_API_KEY; // Never pass provider keys to spawned tools.
  let envConnection;
  const envProvider = process.env.FUSION_PROVIDER;
  const envGateway = process.env.FUSION_GATEWAY;
  if (envProvider || envGateway) {
    try {
      envConnection = normalizeProviderSettings({ provider: envProvider, gatewayUrl: envGateway, apiKey: envKey ? checkedApiKey(envKey) : "" });
    } catch { /* ignore malformed overrides without logging secrets */ }
  }
  const startupSettings = readStoredSettings(app);
  try {
    app.providerConnection = startupSettings.gateway_url || startupSettings.provider
      ? normalizeProviderSettings({ provider: startupSettings.provider, gatewayUrl: startupSettings.gateway_url })
      : envConnection || normalizeProviderSettings({ gatewayUrl: GATEWAY_URL });
  } catch {
    app.providerConnection = normalizeProviderSettings({ provider: "custom", gatewayUrl: "http://127.0.0.1:3425/v1" });
  }
  app.providerConnection = { ...app.providerConnection, apiKey: undefined };
  app.providerVault = createProviderVault({ store: app.store, crypto: options.providerCrypto, environment: envConnection });
  await app.providerVault.load(app.providerConnection);
  app.providerFetch = options.providerFetch;
  app.providerQueue = Promise.resolve();
  app.verifiedModelIds = new Set();

  /* event bus */
  app.events = options.events || new EventBus(app.store || null);
  app.wiring.events = options.events ? "injected" : "ok";

  /* Model runtime and gateway catalogue */
  app.engine = options.engine || null;
  if (!app.engine) {
    const runtimeMod = await tryImportModule("../engine/runtime.js", "engine", app);
    const createEngine = pickFunction(runtimeMod, ["createEngine"]);
    if (createEngine) {
      try {
        const storedInitSettings = readStoredSettings(app);
        app.engine = await createEngine({
          modelBridge: app.desktop ? options.modelBridge : null,
          store: app.store,
          events: app.events,
          gatewayUrl: app.providerConnection.gatewayUrl,
          provider: app.providerConnection.provider,
          apiKey: app.providerVault.key(app.providerConnection),
          ...(app.providerFetch ? { fetchImpl: app.providerFetch } : {}),
          defaultModel: storedInitSettings.model || undefined,
          ...(storedInitSettings.manual_model_verified && providerKey(app) && acceptableModelId(storedInitSettings.model)
            ? { model: storedInitSettings.model } : {}),
          skipGateway: options.skipGateway === true,
        });
        app.wiring.engine = "ok";
      } catch (err) {
        app.errors.engine = errorMessage(err);
        app.wiring.engine = `failed: ${errorMessage(err)}`;
        log.error("engine init failed:", errorMessage(err));
      }
    }
  } else {
    app.wiring.engine = "injected";
  }

  /* skills */
  app.skills = options.skills || null;
  {
    const skillsMod = await tryImportModule("../skills.js", "skills", app);
    app.skillsModule = skillsMod;
    if (!app.skills) {
      const createSkills = pickFunction(skillsMod, ["createSkills", "loadSkills"]);
      if (createSkills) {
        try {
          app.skills = await createSkills();
          app.wiring.skills = "ok";
        } catch (err) {
          app.errors.skills = errorMessage(err);
          app.wiring.skills = `failed: ${errorMessage(err)}`;
          log.warn("skills init failed:", errorMessage(err));
        }
      }
    } else {
      app.wiring.skills = "injected";
    }
  }

  /* hooks */
  app.hooksModule = options.hooks || null;
  if (!app.hooksModule) {
    const hooksMod = await tryImportModule("../hooks.js", "hooks", app);
    app.hooksModule = hooksMod;
    if (hooksMod) {
      const loadHooks = pickFunction(hooksMod, ["loadHooks"]);
      if (loadHooks) {
        try {
          await loadHooks();
        } catch (err) {
          app.errors.hooks = errorMessage(err);
          log.warn("hooks load failed:", errorMessage(err));
        }
      }
    }
  } else {
    app.wiring.hooks = "injected";
  }

  /* 审批、技能遥测、技能策展与持久记忆使用进程级实例 */
  app.approval = options.approval || null;
  if (!app.approval) {
    const approvalMod = await tryImportModule("../approval.js", "approval", app);
    const createApproval = pickFunction(approvalMod, ["createApproval"]);
    if (createApproval && app.store) {
      try {
        app.approval = createApproval({ store: app.store });
        app.wiring.approval = "ok";
      } catch (err) {
        app.errors.approval = errorMessage(err);
        app.wiring.approval = `failed: ${errorMessage(err)}`;
        log.warn("approval init failed:", errorMessage(err));
      }
    }
  } else {
    app.wiring.approval = "injected";
  }

  app.telemetry = options.telemetry || null;
  if (!app.telemetry && app.store) {
    const telemetryMod = await tryImportModule("../skills/telemetry.js", "telemetry", app);
    const createSkillTelemetry = pickFunction(telemetryMod, ["createSkillTelemetry"]);
    if (createSkillTelemetry) {
      try {
        app.telemetry = createSkillTelemetry({ store: app.store });
        app.wiring.telemetry = "ok";
      } catch (err) {
        app.errors.telemetry = errorMessage(err);
        app.wiring.telemetry = `failed: ${errorMessage(err)}`;
      }
    }
  } else if (app.telemetry) {
    app.wiring.telemetry = "injected";
  }

  app.curator = options.curator || null;
  if (!app.curator && app.store) {
    const curatorMod = await tryImportModule("../skills/curator.js", "curator", app);
    const createCurator = pickFunction(curatorMod, ["createCurator"]);
    if (createCurator) {
      try {
        app.curator = createCurator({ store: app.store, telemetry: app.telemetry, skillsDir: DIRS.skills });
        app.wiring.curator = "ok";
      } catch (err) {
        app.errors.curator = errorMessage(err);
        app.wiring.curator = `failed: ${errorMessage(err)}`;
      }
    }
  } else if (app.curator) {
    app.wiring.curator = "injected";
  }

  app.memory = options.memory || null;
  if (!app.memory && app.store) {
    const memoryMod = await tryImportModule("../memory.js", "memory", app);
    const createMemory = pickFunction(memoryMod, ["createMemory"]);
    if (createMemory) {
      try {
        app.memory = createMemory({ store: app.store });
        app.wiring.memory = "ok";
      } catch (err) {
        app.errors.memory = errorMessage(err);
        app.wiring.memory = `failed: ${errorMessage(err)}`;
      }
    }
  } else if (app.memory) {
    app.wiring.memory = "injected";
  }

  /* 自动化操控引擎：Browser Use (Playwright) & Computer Use (OS Native / CUA Bridge) */
  app.automation = options.automation || null;
  if (!app.automation) {
    const browserMod = await tryImportModule("../automation/browser.js", "automation_browser", app);
    const computerMod = await tryImportModule("../automation/computer.js", "automation_computer", app);
    const BrowserManager = browserMod?.BrowserManager || browserMod?.default;
    const ComputerDriver = computerMod?.ComputerDriver || computerMod?.default;
    if (typeof BrowserManager === "function" || typeof ComputerDriver === "function") {
      try {
        app.automation = {
          browser: typeof BrowserManager === "function" ? new BrowserManager() : null,
          computer: typeof ComputerDriver === "function" ? new ComputerDriver() : null,
        };
        app.wiring.automation = "ok";
      } catch (err) {
        app.errors.automation = errorMessage(err);
        app.wiring.automation = `failed: ${errorMessage(err)}`;
        log.warn("automation init failed:", errorMessage(err));
      }
    }
  } else {
    app.wiring.automation = "injected";
  }

  /* Projects: seed default workspace project if none exists & sync approval roots */
  seedDefaultProject(app);
  syncProjectWorkspaceRoots(app);

  /* Native MCP manager & Plugin registry (initialized BEFORE RoomManager & DirectChatManager so DI works) */
  const projDir = activeProjectDir(app);
  try {
    app.mcp = options.mcp || getMcpManager({ dataRoot: DATA_ROOT });
    app.mcp.loadConfig({ projectDir: projDir });
    app.wiring.mcp = "ok";
  } catch (err) {
    app.wiring.mcp = "error";
    app.errors.mcp = errorMessage(err);
    log.warn("mcp manager init degraded:", errorMessage(err));
  }

  try {
    app.plugins =
      options.plugins ||
      getPluginManager({
        dataRoot: DATA_ROOT,
        mcpManager: app.mcp || null,
        extraDirs: [BUILTIN_PLUGINS_DIR],
      });
    if (typeof app.plugins.setMcpManager === "function") {
      app.plugins.setMcpManager(app.mcp || null);
    }
    await app.plugins.loadAll({
      projectDir: projDir,
      extraDirs: [BUILTIN_PLUGINS_DIR],
      autoConnectMcp: false,
    });
    app.wiring.plugins = "ok";
  } catch (err) {
    app.wiring.plugins = "error";
    app.errors.plugins = errorMessage(err);
    log.warn("plugin manager init degraded:", errorMessage(err));
  }

  /* Performance monitor (live memory % + token processing speed ring buffer) */
  app.perfMonitor = options.perfMonitor || new PerfMonitor();
  if (typeof app.perfMonitor.start === "function" && options.startPerfTimer !== false) {
    app.perfMonitor.start();
  }
  if (app.events?.subscribe) {
    app._unsubPerfEvents = app.events.subscribe((evt) => {
      const topic = String(evt?.topic || "");
      const m = topic.match(/^harness\.([^.]+)\.(turn_started|turn_completed|cache_checked|tool_accuracy)$/);
      if (!m) return;
      const [, botId, kind] = m;
      const p = evt.payload || {};
      if (kind === "turn_started") {
        app.perfMonitor?.beginTurn?.();
      } else if (kind === "turn_completed") {
        app.perfMonitor?.endTurn?.();
        const tel = p.telemetry || {};
        const usage = p.usage || {};
        if (tel.tps || tel.ttft_ms || usage.input || usage.output || usage.cacheRead) {
          app.perfMonitor?.recordTurnTelemetry?.({
            tps: tel.tps || 0,
            ttft_ms: tel.ttft_ms || 0,
            input_tokens: usage.input || 0,
            output_tokens: usage.output || 0,
            cache_read_tokens: usage.cacheRead || tel.cache_read_tokens || 0,
            cache_write_tokens: usage.cacheWrite || tel.cache_write_tokens || 0,
            bot_id: botId,
          });
        }
      } else if (kind === "cache_checked") {
        app.perfMonitor?.recordCacheCheck?.(p);
      } else if (kind === "tool_accuracy") {
        app.perfMonitor?.recordToolMetric?.(p);
      }
    });
  }

  /* Single harness manager (replaces rooms / chief / private chat) */
  app.harness = options.harness || null;
  if (!app.harness) {
    try {
      const harnessDeps = {
        store: app.store,
        events: app.events,
        engine: app.engine,
        hooks: app.hooksModule,
        skills: app.skills,
        approval: app.approval,
        memory: app.memory,
        telemetry: app.telemetry,
        automation: app.automation,
        mcpManager: app.mcp || null,
        pluginManager: app.plugins || null,
      };
      app.harness = typeof options.harnessFactory === "function"
        ? options.harnessFactory(harnessDeps)
        : new HarnessManager(harnessDeps);
      app.wiring.harness = "ok";
      createAuxServices(app, options);
      if (typeof app.harness.restore === "function") await app.harness.restore();
    } catch (err) {
      app.harness = null;
      app.errors.harness = errorMessage(err);
      app.wiring.harness = `failed: ${errorMessage(err)}`;
      log.error("harness manager init failed:", errorMessage(err));
    }
  } else {
    app.wiring.harness = "injected";
  }

  return app;
}

/* -------------------------------------------- 03-aux-model: 辅助服务接线 */

function auxModelKnown(app, modelId) {
  const models = Array.isArray(app.engine?.models) ? app.engine.models : [];
  if (models.some(m => m.id === modelId) || app.verifiedModelIds?.has(modelId)) return true;
  const proof = readStoredSettings(app).aux_manual_verification;
  return Boolean(proof && proof.id === modelId && proof.provider === app.providerConnection?.provider &&
    proof.gatewayUrl === app.providerConnection?.gatewayUrl);
}

function auxAuthOf(app, config = app.aux?.config) {
  return {
    modelId: String(config?.modelId || ""),
    provider: String(app.providerConnection?.provider || app.engine?.provider || ""),
    gatewayUrl: String(app.providerConnection?.gatewayUrl || app.engine?.gatewayUrl || ""),
  };
}

/** 把配置应用到运行中的服务：生成适配器（空 = 本地回退）、预算、回顾时间参数。 */
function applyAuxSettings(app, config = readAuxSettings(app)) {
  const aux = app.aux;
  if (!aux) return config;
  const prevAuth = aux._appliedAuth || null;
  aux.config = config;
  const model = String(config.modelId || "");
  const nextAuth = auxAuthOf(app, config);
  // 不得静默用主模型或未选择的服务商：modelId 为空或不在当前服务商模型列表 → generate = null → 全本地回退。
  aux.generate = model && auxModelKnown(app, model) ? createAuxGenerate({ gateway: app.engine?.modelGateway, modelId: model }) : null;
  aux.title.generate = aux.recap.generate = aux.reflection.generate = aux.generate;
  aux.budget.purposes = { ...config.budgets };
  aux.budget.dailyCounts = { ...config.dailyCounts };
  aux.budget.prices = config.prices ? { ...config.prices } : null;
  aux.budget.moneyLimit = config.moneyLimit;
  aux.recap.config = { ...aux.recap.config, ...config.recap };
  aux._appliedAuth = nextAuth;
  // 禁用辅助模型、切换模型或切换服务商时，立即取消待执行/在途任务并使旧配置积压队列失效（BUG-03）。
  const authChanged = prevAuth && (
    prevAuth.modelId !== nextAuth.modelId
    || prevAuth.provider !== nextAuth.provider
    || prevAuth.gatewayUrl !== nextAuth.gatewayUrl
  );
  if (authChanged || !aux.generate) {
    const sessionIds = (app.store?.listHarnessSessions?.() || []).map((s) => s.session_id);
    aux.title.invalidatePending({
      reason: aux.generate ? "aux_config_changed" : "aux_model_not_configured",
      sessionIds,
    });
  }
  if (!config.recapEnabled || !aux.generate) {
    aux.scheduler.cancelByPurpose?.(AUX_PURPOSES.SESSION_SUMMARY, { abortRunning: true });
  }
  if (!config.reflectionEnabled || !aux.generate) {
    aux.scheduler.cancelByPurpose?.(AUX_PURPOSES.REFLECTION, { abortRunning: true });
  }
  hookAuxGateway(app);
  return config;
}

/**
 * 网关 onUsage 已带 purpose：
 * - 由 aux 服务（经 createAuxGenerate）发起的调用由服务侧 `budget.reserve()/settle()` 单一负责结算（含并发预留、缺失 usage 保守估价与持久化）；
 * - 直接通过网关发起的其他 aux 用途调用在此兜底记账（AuxBudget 内部按 WeakSet 去重，绝不重复计费且无内存泄漏）。
 * 最近一次用量留在 app.aux.lastUsage。引擎每次 publish() 都会换新的 ModelGateway，所以按引用比对重新挂。
 */
function hookAuxGateway(app) {
  const aux = app.aux;
  const gateway = app.engine?.modelGateway;
  if (!aux || !gateway || aux._gateway === gateway) return;
  aux._gateway = gateway;
  const previous = gateway.onUsage;
  gateway.onUsage = (record) => {
    try { previous?.(record); } catch { /* previous sink is best-effort */ }
    if (!isAuxPurpose(record?.purpose)) return;
    aux.lastUsage = { purpose: record.purpose, model: record.model || null, usage: record.usage ?? null, at: Date.now() };
    if (record.request?.[AUX_MANAGED_REQUEST]) return;
    aux.budget.record(record.purpose, record.usage ?? null);
  };
}

/** 复盘证据：工具调用 / 成功次数 / 步骤 / 产物（Lane A 产物表 + 会话交付文件）。 */
function taskEvidenceOf(app, session) {
  let toolCalls = 0;
  let toolSuccess = 0;
  let steps = 0;
  for (const message of session.messages) {
    if (message.speaker !== "assistant") continue;
    steps += Number(message.meta?.steps) || 0;
    for (const item of message.meta?.timeline || []) {
      if (item.type !== "tool" && item.type !== "subagent_call") continue;
      toolCalls += 1;
      if (item.ok === true) toolSuccess += 1;
    }
  }
  const artifacts = app.store?.listActiveArtifacts ? app.store.listActiveArtifacts({ sessionId: session.session_id }) : [];
  const delivered = session.fileSpace.list().filter((f) => !(f.tags || []).includes("input")).map((f) => f.file_id);
  const deliverables = new Set([...artifacts.map((a) => a.file_id), ...delivered]).size;
  return { toolCalls, steps, deliverables, evidence: { toolSuccess, artifacts, verifications: 0 } };
}

function taskTranscriptOf(session) {
  return session.messages.slice(-30).map((m) => "[" + m.speaker + "] " + String(m.content || "").slice(0, 300)).join("\n");
}

/**
 * 建立三个辅助服务 + 调度器 + 预算，并把编排对象挂到 harness manager（HarnessSession 的通知入口）。
 * store 适配器全部走 app.store（真实 SQLite）。
 */
function createAuxServices(app, options = {}) {
  const store = app.store;
  if (!store || typeof store.compareAndSaveTitle !== "function") return null;
  const scheduler = new AuxScheduler();
  // 日预算账本持久化在 SQLite kv（aux_budget_ledger_v1），重启后不归零、跨 UTC 日界自动清零；
  // 去重由 AuxBudget 内部 WeakSet 完成，去掉原先会导致 0 记账与内存泄漏的 Proxy + Set。
  const budget = new AuxBudget({
    storage: {
      load: () => store.getKV("aux_budget_ledger_v1", null),
      save: (snap) => store.setKV("aux_budget_ledger_v1", snap),
    },
    ...(options.now ? { now: options.now } : {}),
  });
  const liveSession = (id) => getSessionObject(app, id);
  const titleStore = {
    getTitleState: (id) => store.getTitleState(id),
    // CAS 成功后同步内存中的会话标题并广播 updated（不经过 _persistState，排序字段不动）。
    compareAndSaveTitle: (id, patch) => {
      const outcome = store.compareAndSaveTitle(id, patch);
      if (outcome?.ok && outcome.state && outcome.state.title !== undefined) {
        const session = liveSession(id);
        if (session && session.title !== outcome.state.title) {
          session.title = outcome.state.title;
          void session._publish("updated", session.summary(), "server");
        }
      }
      return outcome;
    },
  };
  const recapStore = {
    getRecapView: (id) => {
      const rec = store.getHarnessSession(id);
      const state = store.getRecapState(id);
      if (!rec || !state) return null;
      const session = liveSession(id);
      const artifacts = store.listActiveArtifacts ? store.listActiveArtifacts({ sessionId: id }) : [];
      const recapEnabled = app.aux?.config?.recapEnabled ?? readAuxSettings(app).recapEnabled;
      return {
        exists: true,
        busy: Boolean(session?.busy),
        waitingApproval: session?.state === "ready",
        lastActivityAt: rec.last_message_at ? Date.parse(rec.last_message_at) : null,
        // BUG-05：严格读取 SQLite 真实 MAX(seq)，长会话截断或未驻留内存时绝不用 messages.length 代替。
        lastMessageSeq: store.lastHarnessMessageSeq ? store.lastHarnessMessageSeq(id) : (session?.messages?.at(-1)?.seq || 0),
        recap: state.recap,
        lastOpenedAt: state.lastOpenedAt,
        lastAutoShownRecapId: state.lastAutoShownRecapId,
        recapEnabled,
        artifacts: artifacts.map((a) => ({ id: a.artifact_id, name: a.title || a.artifact_id, version: a.current_version })),
      };
    },
    saveRecap: (id, recap) => store.saveRecap(id, recap),
    noteSessionOpened: (id, at) => store.noteSessionOpened(id, at),
    markRecapAutoShown: (id, recapId) => store.markRecapAutoShown(id, recapId),
    loadTranscript: (id) => {
      const messages = store.listHarnessMessages(id, { limit: 5000 });
      const lastSeq = store.lastHarnessMessageSeq
        ? store.lastHarnessMessageSeq(id)
        : (messages.length ? Number(messages.at(-1).seq) || 0 : 0);
      return {
        lastSeq,
        messages: messages.map((m) => ({
          seq: m.seq,
          role: m.speaker === "user" ? "user" : (m.speaker === "assistant" ? "assistant" : (m.kind === "tool" || m.speaker === "tool") ? "tool" : "system"),
          text: m.content,
          at: m.ts,
          toolOk: m.meta?.toolOk ?? undefined,
          delivery: Boolean((m.meta?.timeline || []).some((e) => e.type === "tool" && e.ok)),
          attention: Boolean(m.meta?.error),
          aborted: Boolean(m.meta?.aborted),
        })),
      };
    },
  };
  const reflectionStore = {
    getTaskReflection: (id, taskId) => store.getTaskReflection(id, taskId),
    saveTaskReflection: (id, taskId, patch) => store.saveTaskReflection(id, taskId, patch),
    getReflectionCandidate: (cid) => store.getReflectionCandidate(cid),
    saveReflectionCandidate: (c) => store.saveReflectionCandidate(c),
  };
  const proposals = {
    async submit({ kind, title, content, evidence, sourceTaskId, sessionId }) {
      if (kind === "skill") {
        if (!app.curator) throw new Error("skill curator not available");
        return app.curator.propose({ title, body: content, evidence: [evidence].filter(Boolean), roomId: sessionId || null, botId: null });
      }
      if (!app.memory) throw new Error("memory layer not available");
      const entry = app.memory.save({ scope: sessionId ? "room" : "global", roomId: sessionId || null, content, tags: ["reflection", sourceTaskId].filter(Boolean), source: "reflection" });
      return { id: entry.id };
    },
  };
  const config = readAuxSettings(app);
  const title = new TitleService({
    store: titleStore,
    scheduler,
    budget,
    getAuth: () => auxAuthOf(app),
  });
  const recap = new RecapService({ store: recapStore, scheduler, budget, config: config.recap });
  const reflection = new ReflectionService({ store: reflectionStore, proposals, scheduler, budget, enabled: () => Boolean(app.aux?.config?.reflectionEnabled) });
  const aux = { title, recap, reflection, scheduler, budget, lastUsage: null, generate: null, config, _gateway: null, _appliedAuth: null };
  app.aux = aux;
  if (options.now) { title.now = options.now; recap.now = options.now; reflection.now = options.now; }
  applyAuxSettings(app, config);
  const auxHooks = {
    // HarnessSession._notifyAux 以 (session, turn) 两个参数调用（fire-and-forget）。
    async onUserMessageSaved(session, turn) {
      if (!session?.session_id) return;
      await title.onUserMessageSaved({ sessionId: session.session_id, turn });
      await recap.onUserMessageArrived({ sessionId: session.session_id });
    },
    onTurnStarted(session) { scheduler.setMainBusy(session.session_id, true); },
    async onTurnEnded(session) {
      scheduler.setMainBusy(session.session_id, false);
      await recap.onTurnEnded({ sessionId: session.session_id });
    },
    async onTaskEnded(session, status) {
      await reflection.onTaskEnded({
        sessionId: session.session_id,
        taskId: session.session_id,
        task: { ended: true, status, ...taskEvidenceOf(app, session) },
        transcript: taskTranscriptOf(session),
      });
    },
    onTitleLocked(session) {
      if (!session?.session_id) return;
      scheduler.cancel("title:" + session.session_id, { abortRunning: true });
    },
    onSessionGone(id) {
      recap.onSessionGone({ sessionId: id });
      scheduler.cancel("title:" + id, { abortRunning: true });
    },
    onRestored(sessions) {
      for (const session of sessions) {
        title.settleInterrupted(session.session_id);
        title.resumePending(session.session_id);
      }
    },
  };
  if (app.harness) app.harness.aux = auxHooks;
  return aux;
}

function activeProjectDir(app) {
  try {
    const activeId = app.store?.getActiveProjectId?.();
    if (!activeId) return null;
    const proj = app.store?.getProject?.(activeId);
    return proj?.root_path || null;
  } catch {
    return null;
  }
}

function cdriveSummaryQuiet() {
  try {
    const r = getCDriveAuditReport();
    return {
      ok: Boolean(r?.ok),
      score: Number(r?.score ?? 0),
      violationCount: Number(r?.violationCount ?? 0),
    };
  } catch {
    return { ok: false, score: 0, violationCount: 1 };
  }
}

function seedDefaultProject(app) {
  if (!app.store?.listProjects) return;
  try {
    const existing = app.store.listProjects();
    if (existing.length) {
      if (!app.store.getActiveProjectId()) {
        app.store.setActiveProjectId(existing[0].id);
      }
      return;
    }
    const created = app.store.createProject({
      id: "default-workspace",
      name: "默认工作区",
      root_path: DIRS.workspace,
      description: "AgentFusion 默认工作目录",
    });
    if (created?.id) app.store.setActiveProjectId(created.id);
  } catch (err) {
    log.warn("seedDefaultProject failed:", errorMessage(err));
  }
}

function syncProjectWorkspaceRoots(app) {
  if (!app.store?.listProjects) return;
  try {
    const roots = app.store.listProjects().map((p) => p.root_path).filter(Boolean);
    setExtraWorkspaceRoots(roots);
  } catch (err) {
    log.debug("syncProjectWorkspaceRoots failed:", errorMessage(err));
  }
}

async function disposeApp(app) {
  try {
    app._unsubPerfEvents?.();
  } catch {
    /* ignore */
  }
  try {
    app.perfMonitor?.dispose?.();
  } catch (err) {
    log.debug("perfMonitor.dispose failed:", errorMessage(err));
  }
  try {
    app.harness?.dispose?.();
  } catch (err) {
    log.debug("harness.dispose failed:", errorMessage(err));
  }
  try {
    await app.plugins?.dispose?.();
  } catch (err) {
    log.debug("plugins.dispose failed:", errorMessage(err));
  }
  try {
    await app.mcp?.dispose?.();
  } catch (err) {
    log.debug("mcp.dispose failed:", errorMessage(err));
  }
  try {
    await app.automation?.browser?.killAll?.();
  } catch (err) {
    log.debug("automation.browser.killAll failed:", errorMessage(err));
  }
  try {
    await app.engine?.dispose?.();
  } catch (err) {
    log.debug("engine.dispose failed:", errorMessage(err));
  }
  if (app.ownsStore) {
    try {
      app.store?.close?.();
    } catch (err) {
      log.debug("store.close failed:", errorMessage(err));
    }
  }
}

/* ------------------------------------------------------------------ models */

function mayUseLegacyModelFallback(app) {
  const connection = app.providerConnection;
  return !connection || (connection.provider === "custom" && connection.loopback && !providerKey(app, connection));
}

function currentModel(app) {
  const engine = app.engine;
  if (engine?.defaultModelId) return String(engine.defaultModelId);
  const fromEngine = engine?.defaultModel;
  if (typeof fromEngine === "string" && fromEngine.trim()) return fromEngine.trim();
  if (fromEngine && typeof fromEngine === "object" && fromEngine.id) return String(fromEngine.id);
  if (!mayUseLegacyModelFallback(app)) return "";
  const stored = readStoredSettings(app);
  if (stored?.model) return String(stored.model);
  return DEFAULT_MODEL;
}

function modelCatalog(app) {
  const models = app.engine?.models;
  if (Array.isArray(models)) {
    const status = app.engine?.gatewayStatus || {};
    return { models, isFallback: !status.ok || Boolean(status.isFallback) };
  }
  if (!mayUseLegacyModelFallback(app)) return { models: [], isFallback: true };
  const modelsJson = readJsonQuiet(path.join(DIRS.sharedAgent, "models.json"));
  const providers = modelsJson?.providers;
  if (providers && typeof providers === "object") {
    const out = [];
    for (const [providerId, provider] of Object.entries(providers)) {
      const list = Array.isArray(provider?.models) ? provider.models : [];
      for (const model of list) {
        const id = String(model?.id || "");
        const inferred = inferModelMeta(id, model);
        out.push({
          id,
          display_name: String(model?.name || id),
          owned_by: providerId,
          context_length: toInt(model?.contextWindow ?? model?.context_length, 0) || null,
          max_output_tokens: toInt(model?.maxTokens ?? model?.max_output_tokens, 0) || null,
          input: Array.isArray(model?.input) && model.input.length ? model.input : inferred.input,
          tool_call: true,
          reasoning: Boolean(model?.reasoning),
        });
      }
    }
    if (out.length) return { models: out, isFallback: true };
  }
  return {
    models: [
      {
        id: DEFAULT_MODEL,
        display_name: "DeepSeek V4.1 Flash",
        owned_by: "magpie",
        context_length: 1000000,
        max_output_tokens: 128000,
        input: inferModelMeta(DEFAULT_MODEL).input,
        tool_call: true,
        reasoning: true,
      },
      {
        id: "auto/hy3",
        display_name: "Hy3",
        owned_by: "magpie",
        context_length: 192000,
        max_output_tokens: 64000,
        input: inferModelMeta("auto/hy3").input,
        tool_call: true,
        reasoning: true,
      },
    ],
    isFallback: true,
  };
}

function findCatalogModel(app, modelId) {
  const target = String(modelId || "").trim();
  if (!target) return null;
  const catalog = modelCatalog(app).models || [];
  return catalog.find((m) => m && String(m.id) === target) || null;
}

/** 请求体里的 `model`：缺省为 null；非字符串、超长、含控制字符或不在模型目录内 → 400。 */
const MAX_MODEL_ID_CHARS = 256;
function requestedModelInput(app, raw) {
  if (raw === undefined || raw === null) return { model: null };
  if (typeof raw !== "string") return { error: "model 须为字符串。" };
  const id = raw.trim();
  if (!id) return { model: null };
  if (id.length > MAX_MODEL_ID_CHARS || !acceptableModelId(id)) return { error: "模型 ID 无效。" };
  if (findCatalogModel(app, id) || id === currentModel(app)) return { model: id };
  return { error: "模型不在当前模型目录内，请刷新模型列表后重选。", code: "UNKNOWN_MODEL" };
}

function listVisionModels(app) {
  const catalog = modelCatalog(app).models || [];
  return catalog
    .filter((m) => modelSupportsVision(m) === true)
    .map((m) => ({
      id: String(m.id),
      display_name: String(m.display_name || m.name || m.id),
      input: Array.isArray(m.input) ? m.input : ["text", "image"],
    }));
}

function checkImageModelPolicy(app, { session = null, requestedModel = null, images = [], imagePolicy = "require_vision" } = {}) {
  const policy = imagePolicy === undefined || imagePolicy === null || imagePolicy === ""
    ? "require_vision"
    : String(imagePolicy);
  if (policy !== "require_vision" && policy !== "strip_images") {
    return { status: 400, body: { error: "image_policy 须为 require_vision 或 strip_images" } };
  }
  if (!images.length || policy === "strip_images") return null;
  const targetId = String(requestedModel || session?.model || currentModel(app) || "").trim();
  const entry = findCatalogModel(app, targetId);
  let supports = modelSupportsVision(entry);
  if (supports === null && targetId) {
    // Fallback to engine runtime registry if catalog doesn't list the model yet
    try {
      const resolved = app.engine?.resolveModel?.(targetId);
      supports = modelSupportsVision(resolved);
    } catch { /* ignore */ }
  }
  if (supports === false) {
    return {
      status: 409,
      body: {
        error: "当前模型不支持图片输入，请切换到支持视觉的模型、仅发送文字或取消。",
        code: "VISION_MODEL_REQUIRED",
        model: targetId,
        vision_models: listVisionModels(app),
      },
    };
  }
  return null;
}

function modelCapacity(app, modelId) {
  const { models } = modelCatalog(app);
  const hit = models.find((m) => m.id === modelId) || models[0];
  return {
    context: toInt(hit?.context_length ?? hit?.contextWindow, 0) || 1_000_000,
    output: toInt(hit?.max_output_tokens ?? hit?.maxTokens, 0) || null,
  };
}

/* ------------------------------------------------------------------ settings */

function readKV(app, key, fallback = null) {
  try {
    return app.store?.getKV?.(key, fallback) ?? fallback;
  } catch (err) {
    log.debug(`getKV(${key}) failed:`, errorMessage(err));
    return fallback;
  }
}

function writeKV(app, key, value) {
  try {
    app.store?.setKV?.(key, value);
  } catch (err) {
    const e = new Error(`failed to persist ${key}: ${errorMessage(err)}`);
    e.status = 500;
    throw e;
  }
  return value;
}

function readStoredSettings(app) {
  const raw = readKV(app, "settings", null);
  const parsed = typeof raw === "string" ? safeJsonParse(raw, {}) : raw;
  if (!parsed || typeof parsed !== "object") return {};
  const result = {};
  for (const key of ["model", "gateway_url", "provider", "theme", "archetype_model_overrides", "manual_model_verified", "aux_manual_verification", "max_parallel", "max_subtasks", "max_iterations", "timeout_seconds", "watchdog_timeout", "aux"]) {
    if (Object.hasOwn(parsed, key)) result[key] = parsed[key];
  }
  return result;
}

function providerKey(app, connection = app.providerConnection) {
  return app.providerVault?.key(connection) || "";
}

function serializeProvider(app, action) {
  const next = (app.providerQueue || Promise.resolve()).then(action);
  app.providerQueue = next.catch(() => {});
  return next;
}

function badProviderSetting(message) {
  const err = new Error(message);
  err.status = 400;
  return err;
}

const SETTINGS_NUMERIC = {
  max_parallel: { kind: "int", min: 1, fallback: 2 },
  max_subtasks: { kind: "int", min: 1, fallback: 8 },
  max_iterations: { kind: "int", min: 1, fallback: 30 },
  timeout_seconds: { kind: "float", min: 1, fallback: 120 },
  watchdog_timeout: { kind: "float", min: 1, fallback: 60 },
};

/** 03-aux-model 试用值（含提示词）：每用途单次上限 / 日次数 / 回顾时间参数。 */
const AUX_DEFAULTS = Object.freeze({
  modelId: "",
  recapEnabled: true,
  reflectionEnabled: false,
  budgets: {
    [AUX_PURPOSES.TITLE]: { ...AUX_BUDGET_DEFAULTS[AUX_PURPOSES.TITLE] },
    [AUX_PURPOSES.SESSION_SUMMARY]: { ...AUX_BUDGET_DEFAULTS[AUX_PURPOSES.SESSION_SUMMARY] },
    [AUX_PURPOSES.REFLECTION]: { ...AUX_BUDGET_DEFAULTS[AUX_PURPOSES.REFLECTION] },
  },
  dailyCounts: { ...AUX_DAILY_COUNTS },
  prices: null,
  moneyLimit: null,
  recap: { idleDelayMs: 10 * 60 * 1000, displayIntervalHours: 72 },
});

/** Normalised live aux config from the stored settings (never throws; illegal values fall back to defaults). */
export function normalizeAuxSettings(raw) {
  const src = raw && typeof raw === "object" ? raw : {};
  const rawModel = typeof src.modelId === "string" ? src.modelId : (typeof src.model === "string" ? src.model : "");
  const rawRecapEnabled = src.recapEnabled !== undefined ? src.recapEnabled : src.recap_enabled;
  const rawReflectionEnabled = src.reflectionEnabled !== undefined ? src.reflectionEnabled : src.reflection_enabled;
  const out = {
    modelId: rawModel.trim(),
    recapEnabled: rawRecapEnabled === undefined ? AUX_DEFAULTS.recapEnabled : Boolean(rawRecapEnabled),
    reflectionEnabled: rawReflectionEnabled === undefined ? AUX_DEFAULTS.reflectionEnabled : Boolean(rawReflectionEnabled),
    budgets: {},
    dailyCounts: {},
    prices: null,
    moneyLimit: null,
    recap: { ...AUX_DEFAULTS.recap },
  };
  const snakeDaily = {
    [AUX_PURPOSES.TITLE]: src.daily_titles,
    [AUX_PURPOSES.SESSION_SUMMARY]: src.daily_summaries,
    [AUX_PURPOSES.REFLECTION]: src.daily_reflections,
  };
  for (const purpose of Object.values(AUX_PURPOSES)) {
    const caps = src.budgets?.[purpose];
    const input = Number(caps?.input);
    const output = Number(caps?.output);
    out.budgets[purpose] = {
      input: Number.isFinite(input) && input > 0 ? Math.trunc(input) : AUX_DEFAULTS.budgets[purpose].input,
      output: Number.isFinite(output) && output > 0 ? Math.trunc(output) : AUX_DEFAULTS.budgets[purpose].output,
    };
    const rawCount = src.dailyCounts?.[purpose] !== undefined ? src.dailyCounts[purpose] : snakeDaily[purpose];
    const count = Number(rawCount);
    out.dailyCounts[purpose] = rawCount !== undefined && rawCount !== null && Number.isFinite(count) && count >= 0
      ? Math.trunc(count)
      : AUX_DEFAULTS.dailyCounts[purpose];
  }
  out.prices = normalizeAuxPrices(src.prices);
  const rawLimit = src.moneyLimit !== undefined ? src.moneyLimit : src.money_limit;
  const limit = Number(rawLimit);
  out.moneyLimit = rawLimit === null || rawLimit === undefined || rawLimit === ""
    ? null
    : (Number.isFinite(limit) && limit >= 0 ? limit : null);
  const idleMs = src.recap?.idleDelayMs !== undefined
    ? Number(src.recap.idleDelayMs)
    : (src.idle_delay_minutes !== undefined ? Number(src.idle_delay_minutes) * 60 * 1000 : NaN);
  const hours = src.recap?.displayIntervalHours !== undefined
    ? Number(src.recap.displayIntervalHours)
    : (src.display_interval_hours !== undefined ? Number(src.display_interval_hours) : NaN);
  if (Number.isFinite(idleMs) && idleMs > 0) out.recap.idleDelayMs = Math.trunc(idleMs);
  if (Number.isFinite(hours) && hours > 0) out.recap.displayIntervalHours = hours;
  return out;
}

function readAuxSettings(app) {
  return normalizeAuxSettings(readKV(app, "settings", null)?.aux);
}

/** E04 — contract keys with AgentFusion defaults. */
function settingsView(app) {
  const stored = readStoredSettings(app);
  const out = {
    model: currentModel(app),
    gateway_url: GATEWAY_URL,
    workspace_root: DIRS.workspace,
    data_root: DATA_ROOT,
    max_parallel: 2,
    max_subtasks: 8,
    max_iterations: 30,
    timeout_seconds: 120,
    watchdog_timeout: 60,
    archetype_model_overrides: {},
    kernel: kernelLabel(),
    kernel_version: kernelVersion(),
    version: APP_VERSION,
    theme: "light",
  };
  for (const [key, value] of Object.entries(stored)) {
    if (value !== undefined) out[key] = value;
  }
  delete out.manual_model_verified;
  delete out.aux_manual_verification;
  out.model = currentModel(app) || (mayUseLegacyModelFallback(app) ? (out.model || "") : "");
  out.provider = app.providerConnection?.provider || "custom";
  out.gateway_url = app.providerConnection?.gatewayUrl || out.gateway_url || GATEWAY_URL;
  Object.assign(out, app.providerVault?.state(app.providerConnection) || { api_key_configured: false, credential_persistence: "none" });
  out.workspace_root = DIRS.workspace;
  out.data_root = DATA_ROOT;
  out.kernel = kernelLabel();
  out.version = APP_VERSION;
  // 03-aux-model：辅助模型配置 + 当日预算快照（预留 vs 实际消耗；缺价格时费用为 null）。
  out.aux = { ...readAuxSettings(app), usage: app.aux?.budget?.snapshot?.() || null };
  return out;
}

/** E05 — accept only documented fields; ints/floats coerced like Python. */
async function updateSettings(app, body) {
  const stored = readStoredSettings(app);
  const next = { ...stored };
  const applyNumeric = (key) => {
    if (body[key] === undefined || body[key] === null) return;
    const spec = SETTINGS_NUMERIC[key];
    const raw = body[key];
    const value = spec.kind === "int" ? Number(raw) : Number(raw);
    if (!Number.isFinite(value)) {
      const err = new Error(
        spec.kind === "int" ? `invalid literal for int() with base 10: '${raw}'` : `could not convert string to float: '${raw}'`,
      );
      err.status = 400;
      throw err;
    }
    next[key] = spec.kind === "int" ? Math.max(spec.min, Math.trunc(value)) : Math.max(spec.min, value);
  };
  const has = (key) => Object.hasOwn(body, key);
  if (has("model") && !acceptableModelId(body.model)) throw badProviderSetting("模型 ID 无效。");
  if (has("provider") && typeof body.provider !== "string") throw badProviderSetting("服务商无效。");
  if (has("gateway_url") && typeof body.gateway_url !== "string") throw badProviderSetting("接口地址无效。");
  const current = app.providerConnection;
  const routeInput = has("provider") || has("gateway_url");
  let connection = current;
  if (routeInput) {
    try {
      connection = normalizeProviderSettings({
        provider: has("provider") ? body.provider : undefined,
        gatewayUrl: has("gateway_url") ? body.gateway_url : (body.provider === current.provider ? current.gatewayUrl : undefined),
      });
    } catch (err) {
      throw badProviderSetting(err?.message || "接口配置无效。");
    }
  }
  const routeChanged = connection.provider !== current.provider || connection.gatewayUrl !== current.gatewayUrl;
  if (routeChanged || has("api_key")) {
    delete next.model;
    delete next.manual_model_verified;
    delete next.aux_manual_verification;
  }
  if (routeInput) {
    next.gateway_url = connection.gatewayUrl;
    next.provider = connection.provider;
  }
  if (has("api_key")) checkedApiKey(body.api_key);
  if (typeof body.theme === "string" && body.theme.trim()) next.theme = body.theme.trim();
  if (has("aux")) {
    if (!body.aux || typeof body.aux !== "object" || Array.isArray(body.aux)) throw badProviderSetting("辅助模型设置无效。");
    const rawAuxModel = body.aux.modelId !== undefined ? body.aux.modelId : body.aux.model;
    if (rawAuxModel !== undefined && rawAuxModel !== "" && !acceptableModelId(rawAuxModel)) {
      throw badProviderSetting("辅助模型 ID 无效。");
    }
    // 合并已有 aux 配置（保留未在本次表单中修改的 budgets / dailyCounts / prices），
    // 同时让本次显式传入的字段（含 moneyLimit: null 清空上限）权威覆盖。
    const prevAux = stored.aux && typeof stored.aux === "object" ? stored.aux : {};
    const mergedAux = {
      ...prevAux,
      ...body.aux,
      ...(prevAux.recap || body.aux.recap ? { recap: { ...(prevAux.recap || {}), ...(body.aux.recap || {}) } } : {}),
    };
    if (Object.hasOwn(body.aux, "modelId")) delete mergedAux.model;
    if (Object.hasOwn(body.aux, "model")) delete mergedAux.modelId;
    if (Object.hasOwn(body.aux, "recapEnabled")) delete mergedAux.recap_enabled;
    if (Object.hasOwn(body.aux, "recap_enabled")) delete mergedAux.recapEnabled;
    if (Object.hasOwn(body.aux, "reflectionEnabled")) delete mergedAux.reflection_enabled;
    if (Object.hasOwn(body.aux, "reflection_enabled")) delete mergedAux.reflectionEnabled;
    if (Object.hasOwn(body.aux, "moneyLimit")) delete mergedAux.money_limit;
    if (Object.hasOwn(body.aux, "money_limit")) delete mergedAux.moneyLimit;
    const prevModelId = String(prevAux.modelId ?? prevAux.model ?? "").trim();
    const nextModelId = String(mergedAux.modelId ?? mergedAux.model ?? "").trim();
    if (prevModelId && nextModelId !== prevModelId && !Object.hasOwn(body.aux, "prices")) {
      mergedAux.prices = null;
    }
    // 只接受合法键；预算与时间参数按 normalizeAuxSettings 收敛（非法值回落默认）。
    if (Object.hasOwn(body.aux, "prices") && body.aux.prices !== null && !normalizeAuxPrices(body.aux.prices)) {
      throw badProviderSetting("请分别填写有效的输入和输出单价；免费模型请明确填 0。");
    }
    next.aux = normalizeAuxSettings(mergedAux);
    if (nextModelId && (routeChanged || has("api_key"))) throw badProviderSetting("请先保存模型连接，再选择该连接上的辅助模型。");
    if (nextModelId && !auxModelKnown(app, nextModelId)) throw badProviderSetting("请先选择目录中的模型或完成本连接的模型验证。");
    if (nextModelId && app.verifiedModelIds?.has(nextModelId)) {
      next.aux_manual_verification = { id: nextModelId, provider: connection.provider, gatewayUrl: connection.gatewayUrl };
    } else if (next.aux_manual_verification?.id !== nextModelId) {
      delete next.aux_manual_verification;
    }
  }
  for (const key of Object.keys(SETTINGS_NUMERIC)) applyNumeric(key);
  if (body.archetype_model_overrides && typeof body.archetype_model_overrides === "object") {
    const overrides = {};
    for (const [key, value] of Object.entries(body.archetype_model_overrides)) {
      if (typeof value === "string") overrides[String(key)] = value;
    }
    next.archetype_model_overrides = { ...(stored.archetype_model_overrides || {}), ...overrides };
  }
  if (has("api_key")) await app.providerVault.save(connection, body.api_key);
  else if (routeChanged) await app.providerVault.load(connection);
  app.providerConnection = { ...connection, apiKey: undefined };
  if (routeChanged || has("api_key")) {
    app.verifiedModelIds.clear();
    try {
      await app.engine?.reloadModels?.({
        provider: connection.provider, gatewayUrl: connection.gatewayUrl, apiKey: providerKey(app, connection),
      });
      app.providerSyncError = "";
    } catch {
      app.providerSyncError = "模型连接未能更新，请检查设置后重试。";
    }
  }
  if (has("model")) {
    const found = app.engine?.models?.find((m) => m.id === body.model);
    const manual = !found || found.source === "manual";
    if (!connection.loopback && manual && !app.verifiedModelIds.has(body.model) &&
        !(stored.manual_model_verified && stored.model === body.model && !routeChanged && !has("api_key"))) {
      if (routeChanged || has("api_key")) writeKV(app, "settings", next);
      throw badProviderSetting("该模型不在账号返回的列表中，请先通过推理验证再设为默认。");
    }
    try {
      if (manual && !found && !connection.loopback) {
        await app.engine?.reloadModels?.({
          provider: connection.provider, gatewayUrl: connection.gatewayUrl, apiKey: providerKey(app, connection), model: body.model,
        });
      }
      const result = await app.engine?.setDefaultModel?.(body.model);
      if (!connection.loopback && !result) throw new Error("model unavailable");
    } catch {
      if (routeChanged || has("api_key")) writeKV(app, "settings", next);
      throw badProviderSetting("无法设置该模型，请确认服务商和模型 ID。");
    }
    next.model = body.model;
    next.manual_model_verified = !connection.loopback && manual;
  }
  writeKV(app, "settings", next);
  if (has("aux") || has("model") || routeChanged || has("api_key")) {
    applyAuxSettings(app, next.aux || readAuxSettings(app));
  }
  return settingsView(app);
}

/* ----------------------------------------------------------------- skills */

function normalizeSkill(app, skill) {
  if (!skill || typeof skill !== "object") {
    return { name: String(skill || ""), description: "", when_to_use: "", source: "builtin" };
  }
  const name = String(skill.name || skill.id || "");
  const rawSource = String(skill.source || "");
  let source;
  if (skill.builtin === true) source = "builtin";
  else if (rawSource === "builtin" || rawSource === "workspace") source = rawSource;
  else {
    // skills.js reports the discovery directory; the seeded samples are the
    // built-in catalogue, everything else the user dropped in is workspace.
    const samples =
      app?.skillsModule?.SAMPLE_SKILLS && typeof app.skillsModule.SAMPLE_SKILLS === "object"
        ? Object.keys(app.skillsModule.SAMPLE_SKILLS)
        : [];
    source = samples.includes(name) ? "builtin" : "workspace";
  }
  return {
    ...skill,
    name,
    description: String(skill.description || ""),
    when_to_use: String(skill.when_to_use || skill.whenToUse || skill.when || ""),
    source,
    source_path: rawSource || null,
  };
}

function skillList(app) {
  const registry = app.skills;
  let raw = null;
  if (registry && typeof registry.list === "function") {
    try {
      raw = registry.list();
    } catch (err) {
      log.warn("skills.list failed:", errorMessage(err));
    }
  } else if (Array.isArray(registry)) {
    raw = registry;
  } else if (app.skillsModule && typeof app.skillsModule.list === "function") {
    try {
      raw = app.skillsModule.list();
    } catch (err) {
      log.debug("skills module list failed:", errorMessage(err));
    }
  }
  if (!Array.isArray(raw)) return [];
  return raw.map((skill) => normalizeSkill(app, skill)).filter((skill) => skill.name);
}

/* ------------------------------------------------------------------ hooks */

function hookRulesPrePost(doc) {
  const pre = [];
  const post = [];
  const push = (rule) => {
    if (!rule || typeof rule !== "object") return;
    const event = String(rule.event || rule.hook || rule.kind || "").toLowerCase();
    const isPost = event.includes("post");
    const mapped = {
      matcher: String(rule.match || rule.matcher || rule.pattern || rule.tool || "*"),
      action: String(rule.action || ""),
      reason: String(rule.reason || ""),
    };
    (isPost ? post : pre).push(mapped);
  };
  if (Array.isArray(doc)) doc.forEach(push);
  else if (Array.isArray(doc?.rules)) doc.rules.forEach(push);
  else if (Array.isArray(doc?.hooks)) doc.hooks.forEach(push);
  if (Array.isArray(doc?.postToolUse)) {
    for (const rule of doc.postToolUse) {
      post.push({
        matcher: String(rule?.match || rule?.matcher || "*"),
        action: String(rule?.action || ""),
        reason: String(rule?.reason || ""),
      });
    }
  }
  return { pre, post };
}

/** E15 — {config_path, exists, last_error, PreToolUse, PostToolUse}. */
function hooksView(app) {
  const mod = app.hooksModule;
  let doc = null;
  if (mod) {
    const documentFn = pickFunction(mod, ["hooksDocument"]);
    if (documentFn) {
      try {
        doc = documentFn();
      } catch (err) {
        log.debug("hooksDocument failed:", errorMessage(err));
      }
    }
    if (!doc) {
      const listFn = pickFunction(mod, ["listHooks"]);
      if (listFn) {
        try {
          doc = listFn();
        } catch (err) {
          log.debug("listHooks failed:", errorMessage(err));
        }
      }
    }
  }
  const configPath = String(doc?.file || doc?.config_path || DIRS.hooksFile);
  const { pre, post } = hookRulesPrePost(doc);
  let exists = false;
  try {
    exists = fs.existsSync(configPath);
  } catch {
    exists = false;
  }
  return {
    config_path: configPath,
    exists,
    last_error: doc?.lastError || doc?.last_error || null,
    PreToolUse: pre,
    PostToolUse: post,
    // extra diagnostics used by the AgentFusion settings page
    enabled: doc?.enabled ?? true,
    count: pre.length + post.length || toInt(doc?.count, 0),
  };
}

/* --------------------------------------------------------- events / stats */

function normalizeEvent(row) {
  if (!row || typeof row !== "object") return row;
  let payload = row.payload;
  if (typeof payload === "string") payload = safeJsonParse(payload, {});
  if (payload === null || typeof payload !== "object") payload = { value: payload };
  return {
    seq: toInt(row.seq, 0),
    ts: typeof row.ts === "string" ? toFloat(row.ts, 0) : toFloat(row.ts, 0),
    topic: String(row.topic || ""),
    sender: String(row.sender || "system"),
    payload,
    thread_id: row.thread_id ?? null,
  };
}

function listEvents(app, { threadId, afterSeq = 0, limit = 500 } = {}) {
  const store = app.store;
  if (!store || typeof store.listEvents !== "function") return [];
  const call = (args) => {
    try {
      const value = store.listEvents(args);
      if (Array.isArray(value)) return value;
      if (Array.isArray(value?.events)) return value.events;
      return [];
    } catch {
      return null;
    }
  };
  let rows = call({ thread_id: threadId ?? null, after_seq: afterSeq, limit });
  if (rows === null) {
    try {
      const value = store.listEvents(threadId ?? null, afterSeq, limit);
      rows = Array.isArray(value) ? value : [];
    } catch (err) {
      log.warn("listEvents failed:", errorMessage(err));
      return [];
    }
  }
  return rows.map(normalizeEvent);
}

function usageTotals(app) {
  let summary = null;
  try {
    summary = app.store?.usageSummary?.() ?? null;
  } catch (err) {
    log.debug("usageSummary failed:", errorMessage(err));
  }
  const rows = Array.isArray(summary) ? summary : Array.isArray(summary?.by_bot) ? summary.by_bot : [];
  const pick = (...keys) => {
    for (const key of keys) {
      const value = summary?.[key];
      if (typeof value === "number" && Number.isFinite(value)) return Math.max(0, Math.trunc(value));
    }
    return 0;
  };
  let prompt = pick("prompt", "prompt_tokens", "input_tokens", "input");
  let completion = pick("completion", "completion_tokens", "output_tokens", "output");
  if (!prompt && !completion && rows.length) {
    for (const row of rows) {
      prompt += toInt(row.input_tokens ?? row.prompt_tokens, 0);
      completion += toInt(row.output_tokens ?? row.completion_tokens, 0);
    }
  }
  return {
    prompt,
    completion,
    cache_read: pick("cache_read", "cache_read_tokens"),
    cache_write: pick("cache_write", "cache_write_tokens"),
    rows,
  };
}

function estimateDistribution(messages) {
  const distribution = { system: 0, user: 0, assistant: 0, tool: 0 };
  for (const message of messages) {
    const tokens = Math.round(String(message.content || "").length / 3);
    if (message.speaker === "user") distribution.user += tokens;
    else distribution.assistant += tokens;
    if (message.kind === "tool") distribution.tool += tokens;
  }
  return distribution;
}

function contextPayload(app, threadId = null) {
  const model = currentModel(app);
  const capacity = modelCapacity(app, model);
  const usage = usageTotals(app);
  const maxContext = capacity.context || 1_000_000;
  const compactThreshold = Math.round(maxContext * COMPACT_THRESHOLD_RATIO);

  const sessionId = threadId
    ? (String(threadId).startsWith("session:") ? String(threadId).slice(8) : (getSessionObject(app, threadId) ? String(threadId) : null))
    : null;
  let messages = [];
  if (sessionId) {
    messages = getSessionObject(app, sessionId)?.messages || [];
  } else if (!threadId) {
    for (const session of app.harness?.list?.() || []) {
      messages = messages.concat(session.messages.slice(-300));
      if (messages.length > 1500) break;
    }
  }
  const distribution = estimateDistribution(messages);
  const activeTokens = distribution.system + distribution.user + distribution.assistant + distribution.tool;
  const cacheHitRate =
    usage.cache_read + usage.prompt > 0
      ? Number((usage.cache_read / (usage.prompt + usage.cache_read)).toFixed(4))
      : 0;
  const workers = (usage.rows || [])
    .map((row) => ({
      bot_id: String(row.bot_id || row.botId || ""),
      tokens: toInt(row.input_tokens ?? row.prompt_tokens, 0) + toInt(row.output_tokens ?? row.completion_tokens, 0),
      messages_count: toInt(row.calls ?? row.messages_count, 0),
    }))
    .filter((row) => row.bot_id);
  return {
    thread_id: threadId,
    session_id: sessionId,
    model,
    max_context_tokens: maxContext,
    compact_threshold_tokens: compactThreshold,
    active_tokens: activeTokens,
    usage_percentage: maxContext > 0 ? Number(((activeTokens / maxContext) * 100).toFixed(4)) : 0,
    distribution,
    tokens_total: {
      prompt: usage.prompt,
      completion: usage.completion,
      cache_read: usage.cache_read,
      cache_write: usage.cache_write,
      cache_hit_rate: cacheHitRate,
    },
    cache_hit_rate: cacheHitRate,
    compaction: { count: 0, needed: activeTokens >= compactThreshold },
    workers,
    estimated: true,
    messages: messages.length,
  };
}

function statsPayload(app) {
  const usage = usageTotals(app);
  const sessions = app.harness?.summaries?.() || [];
  const sessionsByState = {};
  for (const item of sessions) {
    const state = String(item.state || "unknown");
    sessionsByState[state] = (sessionsByState[state] || 0) + 1;
  }
  return {
    tokens: {
      prompt: usage.prompt,
      completion: usage.completion,
      cache_read: usage.cache_read,
      cache_write: usage.cache_write,
    },
    counts: {
      sessions: sessions.length,
      sessions_by_state: sessionsByState,
      subruns: sessions.reduce((n, item) => n + (Number(item.subrun_count) || 0), 0),
      agents: listAgents({ projectDir: activeProjectDir(app) }).length,
    },
    context: contextPayload(app, null),
  };
}

/* File responses for API downloads and previews. */

/** Async twin of the old statSync probe: a regular file's stat, or null. */
async function statFile(file) {
  try {
    const stat = await fsp.stat(file);
    return stat.isFile() ? stat : null;
  } catch {
    return null;
  }
}

function sendFile(res, file, stat, downloadName = null, options = {}) {
  const ext = path.extname(file).toLowerCase();
  const inline = Boolean(options.inline);
  const encodedName = downloadName && encodeURIComponent(downloadName).replace(/['()*]/g, (char) =>
    `%${char.charCodeAt(0).toString(16).toUpperCase()}`);
  res.writeHead(200, {
    "Content-Type": inline ? MIME[ext] || "application/octet-stream" : "application/octet-stream",
    "Content-Length": stat.size,
    "Cache-Control": "no-store",
    "X-Content-Type-Options": "nosniff",
    ...(inline ? { "Content-Disposition": "inline" } : {}),
    ...(encodedName ? { "Content-Disposition": `attachment; filename*=UTF-8''${encodedName}` } : {}),
  });
  const stream = fs.createReadStream(file);
  stream.on("error", (err) => {
    log.warn("file stream failed:", file, errorMessage(err));
    try {
      res.destroy();
    } catch {
      /* ignore */
    }
  });
  res.once("close", () => stream.destroy());
  stream.pipe(res);
}

/* --------------------------------------------------------------------- SSE */

function handleSse(app, req, res, url) {
  res.writeHead(200, {
    "Content-Type": "text/event-stream",
    "Cache-Control": "no-cache",
    Connection: "keep-alive",
  });
  res.flushHeaders?.();
  try {
    res.socket?.setNoDelay?.(true);
    res.socket?.setKeepAlive?.(true);
  } catch {
    /* best effort */
  }

  const latestSeq = Number.isSafeInteger(app.events.lastSeq) ? app.events.lastSeq : 0;
  const cursor = req.headers["last-event-id"];
  const resumed = typeof cursor === "string" && /^\d+$/.test(cursor) && Number.isSafeInteger(Number(cursor));
  const requested = resumed ? Number(cursor) : Math.max(0, qInt(url, "after_seq", 0));
  const replayLimit = 2000;
  // A fresh connection starts at the live edge. A reconnect catches up over a
  // bounded window, and a cursor from a replaced database resets to the live edge.
  let lastSeq = resumed || requested > 0
    ? clamp(requested, Math.max(0, latestSeq - replayLimit), latestSeq)
    : latestSeq;

  // Optional server-side thread filter: `?thread=<id>` keeps this connection to
  // that thread's events plus global (thread-less) events. A bare session id is
  // mapped to its canonical `session:<id>` thread id (harness events publish
  // `thread_id: "session:<id>"`, topic `session.<id>.<kind>`); an already-prefixed
  // id (`session:…` / `room:…`) is matched as-is. Absent / empty param = no
  // filtering, byte-identical to the legacy behavior (Go client sends nothing).
  const threadParam = url.searchParams.get("thread");
  const threadRaw = threadParam ? threadParam.trim() : "";
  const threadWanted = threadRaw
    ? new Set(threadRaw.includes(":") ? [threadRaw] : [threadRaw, `session:${threadRaw}`])
    : null;
  const matchesThread = (event) => {
    if (!threadWanted) return true;
    const threadId = event.thread_id;
    if (threadId === undefined || threadId === null || threadId === "") return true; // global event
    return threadWanted.has(String(threadId));
  };

  const client = {
    res,
    end() {
      try {
        res.end();
      } catch {
        /* ignore */
      }
    },
  };
  app.sse.add(client);

  let closed = false;
  let heartbeat = null;
  const cleanup = () => {
    if (closed) return;
    closed = true;
    if (heartbeat) clearInterval(heartbeat);
    unsubscribe();
    app.sse.delete(client);
    try {
      res.end();
    } catch {
      /* ignore */
    }
  };
  const writeEvent = (event) => {
    if (closed) return;
    if (!matchesThread(event)) return;
    const sequenced = Number.isSafeInteger(event.seq);
    if (sequenced && event.seq <= lastSeq) return;
    // Backpressure guard: a stalled client that stopped draining its socket
    // must not grow the server-side write buffer without bound — disconnect it
    // instead (clients auto-reconnect with Last-Event-ID and bounded replay).
    // `end()` alone only queues behind the stuck buffer, so destroy the socket
    // to reclaim it immediately.
    if (res.writableLength > SSE_MAX_BUFFER_BYTES) {
      cleanup();
      try {
        res.destroy();
      } catch {
        /* already gone */
      }
      return;
    }
    try {
      const data = JSON.stringify({ topic: event.topic, sender: event.sender, payload: event.payload });
      res.write(`${sequenced ? `id: ${event.seq}\n` : ""}data: ${data}\n\n`);
      if (sequenced) lastSeq = event.seq;
    } catch {
      cleanup();
    }
  };
  const unsubscribe = app.events.subscribe(writeEvent);
  if (lastSeq < latestSeq) {
    for (const event of listEvents(app, { afterSeq: lastSeq, limit: replayLimit })) writeEvent(event);
  }
  if (closed) return;
  lastSeq = Math.max(lastSeq, latestSeq);
  // An id-only frame gives EventSource a reconnect cursor even on a quiet stream.
  res.write(`id: ${lastSeq}\n\n`);
  heartbeat = setInterval(() => {
    if (closed) return;
    try {
      res.write(": keepalive\n\n");
    } catch {
      cleanup();
    }
  }, SSE_HEARTBEAT_MS);
  heartbeat.unref?.();

  req.on("close", cleanup);
  req.on("error", cleanup);
  res.on("close", cleanup);
  res.on("error", cleanup);
}

/* ----------------------------------------------------------- harness actions */

function getSessionObject(app, sessionId) {
  try {
    return app.harness?.get?.(sessionId) || null;
  } catch {
    return null;
  }
}

async function resolveTaskArtifact(sessionId, relPath) {
  try {
    const abs = resolveSessionFilePath(sessionId, relPath);
    if (!abs) return null;
    const root = await fsp.realpath(path.join(DIRS.harness, "files", String(sessionId)));
    const real = await fsp.realpath(abs);
    const relative = path.relative(root, real);
    return relative && !path.isAbsolute(relative) && relative.split(path.sep)[0] !== ".." ? real : null;
  } catch {
    return null;
  }
}

/** Look up one task file (by file_id) inside its own session file space. */
async function resolveArtifactRequest(app, sessionId, fileId) {
  const session = badPathId(sessionId) || badPathId(fileId) ? null : getSessionObject(app, sessionId);
  if (!session) return null;
  const entry = session.fileSpace.list().find((file) => file.file_id === fileId);
  const file = entry ? await resolveTaskArtifact(sessionId, entry.path) : null;
  const stat = file ? await statFile(file) : null;
  return stat ? { file, stat } : null;
}

/* A·Artifacts 产物系统（docs/product-update/02-artifacts.md）：产物管理器懒建一个，
 * 与会话无关（快照根固定 <DATA>/harness/artifacts），端点只做查询与明确动作。 */
function getArtifactsManager(app) {
  if (!app.store) return null;
  if (!app._artifactManager) app._artifactManager = new ArtifactManager({ store: app.store });
  return app._artifactManager;
}

/** 事务成功后刷新界面：SSE 广播一条产物更新（尽力而为）。 */
async function publishArtifactsUpdated(app, payload) {
  try {
    await app.events?.publish?.({ topic: "harness.artifacts.updated", sender: "server", payload });
  } catch {
    /* SSE 刷新失败不影响产物事务 */
  }
}

async function sessionFilePreview(app, sessionId, fileId) {
  const session = getSessionObject(app, sessionId);
  const entry = session?.fileSpace.list().find((f) => f.file_id === fileId);
  if (!entry) return { status: 404, body: { error: "file not found" } };
  const abs = await resolveTaskArtifact(sessionId, entry.path);
  if (!abs) return { status: 404, body: { error: "file is outside the task file space or missing" } };
  let stat;
  try {
    stat = await fsp.stat(abs);
  } catch {
    return { status: 404, body: { error: "file is outside the task file space or missing" } };
  }
  if (!stat.isFile()) return { status: 404, body: { error: "file is outside the task file space or missing" } };
  const ext = path.extname(abs).toLowerCase();
  const isBinary = !TEXT_FILE_EXTS.has(ext);
  let content = "";
  let truncated = false;
  if (!isBinary) {
    try {
      const handle = await fsp.open(abs, "r");
      try {
        const length = Math.min(stat.size, MAX_FILE_PREVIEW_BYTES);
        const buf = Buffer.alloc(length);
        if (length > 0) await handle.read(buf, 0, length, 0);
        content = buf.toString("utf8");
        truncated = stat.size > MAX_FILE_PREVIEW_BYTES;
      } finally {
        await handle.close();
      }
    } catch (err) {
      return { status: 500, body: { error: `read failed: ${errorMessage(err)}` } };
    }
  }
  return {
    status: 200,
    body: {
      session_id: sessionId,
      file_id: entry.file_id,
      path: entry.path,
      name: path.posix.basename(entry.path),
      description: entry.description || "",
      tags: Array.isArray(entry.tags) ? entry.tags : [],
      updated_at: entry.updated_at || null,
      size: stat.size,
      binary: isBinary,
      truncated,
      content,
    },
  };
}

// Long drafts use a separate slot so a full set of reference files still fits.
// The client supplies the exact source text, never a file path.
function invalidMarkdownInput(text) {
  return text !== undefined && (typeof text !== "string" || !text.trim() ||
    Buffer.byteLength(text, "utf8") > MAX_PAGED_READ_BYTES);
}

/**
 * 统一解析 read_only 请求契约（创建 / 追问 / PATCH 共用）：
 *  - undefined / null：省略，保持既有策略（provided=false）；
 *  - false / "off"：明确关闭可关闭的会话只读（provided=true, value=false）；
 *  - "session"：会话只读（provided=true, value="session"）；
 *  - "turn"：本轮只读（仅允许随首轮或追问消息提交；PATCH 拒绝 400）；
 *  - 其它任何未知值一律 400 拒绝，无法保证只读时绝不按可写继续执行。
 */
function parseReadOnlyInput(raw, { allowTurn = true } = {}) {
  if (raw === undefined || raw === null) return { provided: false, value: undefined };
  if (raw === false || raw === "off") return { provided: true, value: false };
  if (raw === "session") return { provided: true, value: "session" };
  if (raw === "turn") {
    if (!allowTurn) {
      throw Object.assign(new Error("会话设置不支持 turn，仅支持 session、false 或 off"), { status: 400 });
    }
    return { provided: true, value: "turn" };
  }
  throw Object.assign(
    new Error(allowTurn ? "read_only 须为 turn、session、false 或 off" : "read_only 须为 session、false 或 off"),
    { status: 400 },
  );
}

function parseTaskFileWriteInput(raw) {
  if (raw === undefined || raw === null) return { provided: false, value: undefined };
  if (typeof raw === "boolean") return { provided: true, value: raw };
  throw Object.assign(new Error("task_file_write 须为布尔值"), { status: 400 });
}

async function createHarnessSession(app, body = {}) {
  const modes = parseModeCommands(typeof body.prompt === "string" ? body.prompt : "");
  const prompt = modes.text;
  const markdown = body.markdown_input;
  const imagePolicy = body.image_policy === undefined || body.image_policy === null || body.image_policy === ""
    ? "require_vision"
    : String(body.image_policy);
  if (imagePolicy !== "require_vision" && imagePolicy !== "strip_images") {
    return { status: 400, body: { error: "image_policy 须为 require_vision 或 strip_images" } };
  }
  let validatedImages = [];
  if (body.images !== undefined && body.images !== null && imagePolicy !== "strip_images") {
    try {
      validatedImages = validateUserImages(body.images);
    } catch (err) {
      return { status: statusForError(err, 400), body: { error: errorMessage(err), ...(err?.code ? { code: err.code } : {}) } };
    }
  }
  const modelInput = requestedModelInput(app, body.model);
  if (modelInput.error) return { status: 400, body: { error: modelInput.error, ...(modelInput.code ? { code: modelInput.code } : {}) } };
  const requestedModel = modelInput.model;
  const hasRawRefs = Array.isArray(body.references) && body.references.length > 0;
  if ((modes.plan || modes.goal) && !prompt && !markdown && !validatedImages.length && !hasRawRefs) {
    return { status: 400, body: { error: "请在命令后输入任务内容。" } };
  }
  if (invalidMarkdownInput(markdown)) return { status: 400, body: { error: "长文本须为非空文本，最多 2 MB" } };
  for (const key of ["allow_browser", "plan_mode", "goal_mode"]) {
    if (body.settings?.[key] !== undefined && typeof body.settings[key] !== "boolean") {
      return { status: 400, body: { error: `settings.${key} 须为布尔值` } };
    }
  }
  const presetOmitted = body.preset === undefined || body.preset === null || body.preset === "";
  const presetKey = presetOmitted ? DEFAULT_PRESET_KEY : String(body.preset);
  const preset = getPreset(presetKey);
  if (!preset) return { status: 400, body: { error: "请选择有效的任务方式" } };
  let topReadOnly;
  let settingsReadOnly;
  let topTaskFileWrite;
  let settingsTaskFileWrite;
  try {
    topReadOnly = parseReadOnlyInput(body.read_only, { allowTurn: true });
    settingsReadOnly = parseReadOnlyInput(body.settings?.read_only, { allowTurn: true });
    topTaskFileWrite = parseTaskFileWriteInput(body.task_file_write);
    settingsTaskFileWrite = parseTaskFileWriteInput(body.settings?.task_file_write);
  } catch (err) {
    return { status: 400, body: { error: errorMessage(err) } };
  }
  if (topReadOnly.provided && settingsReadOnly.provided && topReadOnly.value !== settingsReadOnly.value) {
    return { status: 400, body: { error: "read_only 与 settings.read_only 冲突" } };
  }
  if (topTaskFileWrite.provided && settingsTaskFileWrite.provided && topTaskFileWrite.value !== settingsTaskFileWrite.value) {
    return { status: 400, body: { error: "task_file_write 与 settings.task_file_write 冲突" } };
  }
  const effectiveReadOnly = topReadOnly.provided ? topReadOnly.value : (settingsReadOnly.provided ? settingsReadOnly.value : undefined);
  const effectiveTaskFileWrite = topTaskFileWrite.provided ? topTaskFileWrite.value : (settingsTaskFileWrite.provided ? settingsTaskFileWrite.value : undefined);
  const inputs = body.inputs ?? [];
  if (!Array.isArray(inputs) || inputs.length > 3 || inputs.some((file) =>
    typeof file?.name !== "string" || file.name.length > 180 || /[\\/\u0000-\u001f]/.test(file.name) ||
    !/\.(txt|md|csv|json|ya?ml|log)$/i.test(file.name) || typeof file.content !== "string" ||
    Buffer.byteLength(file.content, "utf8") > 100 * 1024)) {
    return { status: 400, body: { error: "资料仅接受 TXT、Markdown、CSV、JSON、YAML 或 LOG，最多 3 份，每份限 100 KB" } };
  }
  if (!prompt && !markdown && !inputs.length && !validatedImages.length && !hasRawRefs && body.allow_empty !== true) {
    return { status: 400, body: { error: "任务描述须为 1 至 16000 字符" } };
  }
  if (prompt.length > 16000) return { status: 400, body: { error: "任务描述须为 1 至 16000 字符" } };
  const visionBlock = checkImageModelPolicy(app, { requestedModel, images: validatedImages, imagePolicy });
  if (visionBlock) return visionBlock;
  let thinkingLevel;
  try {
    thinkingLevel = readChatEffort(body);
  } catch (err) {
    return { status: 400, body: { error: errorMessage(err) } };
  }
  const requestId = body.request_id === undefined || body.request_id === null || body.request_id === ""
    ? null
    : String(body.request_id);
  if (requestId !== null && !/^[0-9a-f]{32}$/.test(requestId)) {
    return { status: 400, body: { error: "无效的任务请求标识" } };
  }
  const projectId = body.project_id === undefined
    ? (app.store?.getActiveProjectId?.() || null)
    : (body.project_id === null || body.project_id === "" ? null : String(body.project_id));
  const boundProject = projectId != null ? app.store?.getProject?.(projectId) : null;
  if (projectId != null && !boundProject) {
    return { status: 400, body: { error: "找不到指定的项目" } };
  }
  let resolvedReferences = null;
  if (body.references !== undefined && body.references !== null) {
    try {
      resolvedReferences = resolveMessageReferences(body.references, {
        project: boundProject,
        session: null,
        artifactManager: getArtifactsManager(app),
        confirmStale: body.confirm_stale === true,
      });
    } catch (err) {
      return {
        status: statusForError(err, 400),
        body: {
          error: errorMessage(err),
          ...(err?.code ? { code: err.code } : {}),
          ...(err?.stale_references ? { stale_references: err.stale_references } : {}),
        },
      };
    }
  }
  if (!app.harness?.create || !app.store) return { status: 503, body: { error: "任务执行服务尚未就绪" } };
  const sessionId = requestId
    ? `task-${requestId}`
    : (typeof body.session_id === "string" && /^[A-Za-z0-9_-]{1,80}$/.test(body.session_id) ? body.session_id : null);
  const existing = sessionId && getSessionObject(app, sessionId);
  // A file write may have failed after the session was created. Retry the
  // original request only if no turn was ever accepted.
  if (existing && requestId && markdown && !existing.messages.length) {
    if (existing.state !== "attention" || existing.busy) {
      return { status: 409, body: { error: "长文本正在提交，请稍后重试" } };
    }
    existing._persistState("idle", null);
  } else if (existing) {
    return { status: 200, body: existing.snapshot() };
  }
  const titleSource = prompt || markdown?.trim().slice(0, 256) || "";
  const firstLine = titleSource.split(/\r?\n|[。！？!?]|\.(?=\s|$)/, 1)[0].trim();
  const fallbackAttachmentTitle = !titleSource
    ? (inputs.length ? `已添加 ${inputs.length} 份资料` : (validatedImages.length ? `图片提问（${validatedImages.length} 张）` : ""))
    : "";
  const title = (typeof body.title === "string" && body.title.trim())
    ? body.title.trim().slice(0, 80)
    : (fallbackAttachmentTitle || Array.from(firstLine || titleSource.replace(/\s+/g, " ") || preset.label).slice(0, 44).join(""));
  let session;
  try {
    const settings = { ...(body.settings && typeof body.settings === "object" ? body.settings : {}) };
    if (modes.plan) settings.plan_mode = true;
    if (modes.goal) settings.goal_mode = true;
    // turn 只读属于首轮，不得持久化到 settings.read_only；session 只读持久化。
    delete settings.read_only;
    if (effectiveReadOnly === "session") settings.read_only = "session";
    else if (effectiveReadOnly === false) settings.read_only = false;
    if (settingsTaskFileWrite.provided) settings.task_file_write = settingsTaskFileWrite.value;
    else if (topTaskFileWrite.provided && effectiveReadOnly !== "turn") settings.task_file_write = topTaskFileWrite.value;
    session = existing || app.harness.create({
      session_id: sessionId || undefined,
      title,
      preset: preset.key,
      project_id: projectId,
      model: requestedModel,
      settings,
      // 新客户端省略 preset：不注入默认任务话术（01-natural-dialog §03 迁移原则，旧会话不批量改写）。
      promptless: presetOmitted,
      // 显式 title 才锁定；首句截取的占位留给自动命名覆盖。
      titleLocked: typeof body.title === "string" && Boolean(body.title.trim()),
    });
  } catch (err) {
    return { status: statusForError(err, 400), body: { error: errorMessage(err) } };
  }
  // API 指定标题 → 立即锁定（手动改名 / 自动命名都不再覆盖）；无 title 时保留首句截取的 auto 占位。
  if (typeof body.title === "string" && body.title.trim() && app.aux) {
    await app.aux.title.setName({ sessionId: session.session_id, title: body.title.trim(), source: "api" });
  }
  try {
    for (const [index, file] of inputs.entries()) {
      await session.saveInputFile(file, index);
    }
  } catch (err) {
    session._persistState("attention", `保存输入资料失败：${errorMessage(err)}`);
    return { status: 500, body: { error: errorMessage(err) } };
  }
  if (prompt || markdown || validatedImages.length || resolvedReferences?.metaReferences?.length) {
    try {
      await session.say({
        speaker: "user",
        content: prompt,
        markdown,
        images: validatedImages,
        imagePolicy,
        resolvedReferences,
        ...(requestedModel ? { model: requestedModel } : {}),
        thinkingLevel,
        ...(effectiveReadOnly === "turn" ? { readOnly: "turn" } : {}),
        ...(topTaskFileWrite.provided && effectiveReadOnly === "turn" ? { taskFileWrite: topTaskFileWrite.value } : {}),
      });
    } catch (err) {
      if ((markdown || validatedImages.length) && !session.busy && !session.messages.length) session._persistState("attention", errorMessage(err));
      return { status: statusForError(err, 400), body: { error: errorMessage(err), ...(err?.code ? { code: err.code } : {}), ...(err?.stale_references ? { stale_references: err.stale_references } : {}) } };
    }
  } else if (inputs.length && !session.messages.length && app.aux) {
    // 纯附件首轮：不伪造用户文本，只用本地占位「已添加 N 份资料」命名（零模型调用）。
    await app.aux.title.onUserMessageSaved({
      sessionId: session.session_id,
      turn: { seq: 0, text: "", attachmentNames: inputs.map((file) => path.basename(file.name)) },
    });
  }
  return { status: 201, body: session.snapshot() };
}

/**
 * GET /api/sessions/:id/messages — backwards history pages (`?before=<seq>&limit=<n>`)
 * for the frontend to page through very long transcripts without loading them
 * whole. Pages return oldest-first (same order as every other message surface)
 * plus `has_more` / `next_before` for the next-older fetch. Additive endpoint:
 * nothing existing consumes it yet and no existing endpoint changed.
 */
function sessionMessagePage(app, session, url) {
  const sessionId = session.session_id;
  const rawBefore = url.searchParams.get("before");
  let before = null;
  if (rawBefore !== null && rawBefore !== "") {
    if (!/^\d+$/.test(rawBefore) || !Number.isSafeInteger(Number(rawBefore))) {
      return { status: 400, body: { error: "before 必须是消息序号（正整数）" } };
    }
    before = Number(rawBefore);
  }
  const rawLimit = url.searchParams.get("limit");
  if (rawLimit !== null && rawLimit !== "" && !/^\d+$/.test(rawLimit)) {
    return { status: 400, body: { error: "limit 必须是正整数" } };
  }
  const limit = clamp(qInt(url, "limit", 200), 1, 500);
  const store = app.store;
  let messages;
  let hasMore;
  if (store && typeof store.listHarnessMessagesBefore === "function") {
    messages = store.listHarnessMessagesBefore(sessionId, { before, limit });
    const oldest = messages.length ? messages[0].seq : null;
    hasMore = oldest !== null && store.hasHarnessMessagesBefore
      ? Boolean(store.hasHarnessMessagesBefore(sessionId, oldest))
      : false;
  } else {
    // Defensive fallback for injected stores without the page method.
    const all = [...session.messages].sort((a, b) => a.seq - b.seq);
    const filtered = before === null ? all : all.filter((m) => Number(m.seq) < before);
    messages = filtered.slice(-limit);
    hasMore = filtered.length > messages.length;
  }
  const oldest = messages.length ? messages[0].seq : null;
  return {
    status: 200,
    body: {
      session_id: sessionId,
      before,
      limit,
      messages,
      has_more: Boolean(hasMore),
      next_before: hasMore && oldest !== null ? oldest : null,
    },
  };
}

/* --------------------------------------------------------------- dispatcher */

const ROUTES = {
  session: /^\/api\/sessions\/([^/]+)$/,
  sessionMessages: /^\/api\/sessions\/([^/]+)\/messages$/,
  sessionSteer: /^\/api\/sessions\/([^/]+)\/steer$/,
  sessionAbort: /^\/api\/sessions\/([^/]+)\/abort$/,
  sessionAskAnswer: /^\/api\/sessions\/([^/]+)\/asks\/([^/]+)\/answer$/,
  sessionAccept: /^\/api\/sessions\/([^/]+)\/accept$/,
  sessionFiles: /^\/api\/sessions\/([^/]+)\/files$/,
  sessionChanges: /^\/api\/sessions\/([^/]+)\/changes$/,
  sessionTurnChanges: /^\/api\/sessions\/([^/]+)\/changes\/([^/]+)$/,
  sessionTurnChangeDiff: /^\/api\/sessions\/([^/]+)\/changes\/([^/]+)\/diff$/,
  sessionGoal: /^\/api\/sessions\/([^/]+)\/goal$/,
  sessionGoalCriteria: /^\/api\/sessions\/([^/]+)\/goal\/criteria$/,
  sessionGoalCriterion: /^\/api\/sessions\/([^/]+)\/goal\/criteria\/([^/]+)$/,
  sessionGoalCriterionRevalidate: /^\/api\/sessions\/([^/]+)\/goal\/criteria\/([^/]+)\/revalidate$/,
  sessionContext: /^\/api\/sessions\/([^/]+)\/context$/,
  sessionRecap: /^\/api\/sessions\/([^/]+)\/recap$/,
  sessionRecapAck: /^\/api\/sessions\/([^/]+)\/recap\/ack$/,
  reflectionConfirm: /^\/api\/reflection\/([^/]+)\/confirm$/,
  reflectionDismiss: /^\/api\/reflection\/([^/]+)\/dismiss$/,
  sessionFile: /^\/api\/sessions\/([^/]+)\/files\/([^/]+)$/,
  sessionArtifact: /^\/api\/sessions\/([^/]+)\/artifacts\/([^/]+)\/download$/,
  sessionArtifactRaw: /^\/api\/sessions\/([^/]+)\/artifacts\/([^/]+)\/raw$/,
  sessionArtifacts: /^\/api\/sessions\/([^/]+)\/artifacts$/,
  artifactsHome: /^\/api\/artifacts$/,
  artifactsProject: /^\/api\/artifacts\/project\/([^/]+)$/,
  artifactsVersions: /^\/api\/artifacts\/([^/]+)\/versions$/,
  artifactsPreview: /^\/api\/artifacts\/([^/]+)\/preview$/,
  artifactsRaw: /^\/api\/artifacts\/([^/]+)\/raw$/,
  artifactsRestore: /^\/api\/artifacts\/([^/]+)\/restore$/,
  artifactsClaim: /^\/api\/artifacts\/([^/]+)\/claim$/,
  artifact: /^\/api\/artifacts\/([^/]+)$/,
  referencesSearch: /^\/api\/references\/search$/,
  referencesResolve: /^\/api\/references\/resolve$/,
  threadEvents: /^\/api\/thread\/([^/]+)\/events$/,
  approvalResolve: /^\/api\/approvals\/([^/]+)$/,
  skillProposalReview: /^\/api\/skills\/proposals\/([^/]+)\/review$/,
  skillProposalAdopt: /^\/api\/skills\/proposals\/([^/]+)\/adopt$/,
  memoryEntry: /^\/api\/memory\/([^/]+)$/,
  automationArtifact: /^\/api\/automation\/artifacts\/([^/]+)$/,
  projectActivate: /^\/api\/projects\/([^/]+)\/activate$/,
  projectTree: /^\/api\/projects\/([^/]+)\/tree$/,
  projectFile: /^\/api\/projects\/([^/]+)\/file$/,
  project: /^\/api\/projects\/([^/]+)$/,
};

function badPathId(decoded) {
  return !decoded || decoded.includes("/");
}

async function handleApi(app, req, res, url) {
  const method = req.method || "GET";
  const pathname = url.pathname;

  if (pathname === "/api/update/preferences" && (method === "GET" || method === "PUT")) {
    if (!app.store?.getKV || !app.store?.setKV) return sendJson(res, 503, { error: "更新偏好暂时不可用。" });
    let previous = {};
    try { previous = JSON.parse(app.store.getKV("update_preferences_v1") || "{}") || {}; } catch { /* old or invalid data */ }
    const validDismissal = value => typeof value === "string" && /^(?:0|[1-9][0-9]{0,7})\.(?:0|[1-9][0-9]{0,7})\.(?:0|[1-9][0-9]{0,7})$/.test(value);
    const prefs = { enabled: previous.enabled !== false, dismissed_version: validDismissal(previous.dismissed_version) ? previous.dismissed_version : null };
    if (method === "PUT") {
      const update = await readJson(req);
      if (!update || typeof update !== "object" || Array.isArray(update) ||
          (Object.hasOwn(update, "enabled") && typeof update.enabled !== "boolean") ||
          (Object.hasOwn(update, "dismissed_version") && update.dismissed_version !== null && !validDismissal(update.dismissed_version))) {
        return sendJson(res, 400, { error: "更新偏好无效。" });
      }
      if (Object.hasOwn(update, "enabled")) prefs.enabled = update.enabled;
      if (Object.hasOwn(update, "dismissed_version")) prefs.dismissed_version = update.dismissed_version;
      app.store.setKV("update_preferences_v1", JSON.stringify(prefs));
    }
    res.setHeader("Cache-Control", "no-store");
    return sendJson(res, 200, prefs);
  }

  if (method === "GET" && pathname === "/api/update/status") {
    if (!app.updateChecker) app.updateChecker = createUpdateChecker({ currentVersion: APP_VERSION });
    const status = await app.updateChecker.check({ refresh: url.searchParams.get("refresh") === "1" });
    res.setHeader("Cache-Control", "no-store");
    return sendJson(res, 200, status);
  }

  if (method === "GET" && pathname === "/api/presets") {
    return sendJson(res, 200, { presets: listPresets(), default_preset: DEFAULT_PRESET_KEY });
  }

  if (method === "GET" && pathname === "/api/agents") {
    const projectDir = activeProjectDir(app);
    return sendJson(res, 200, { agents: listAgents({ projectDir }).map(agentSummary) });
  }

  if (method === "GET" && pathname === "/api/sessions") {
    const projectId = url.searchParams.get("project_id");
    let list = app.harness?.summaries?.() || [];
    if (projectId) list = list.filter((item) => item.project_id === projectId);
    return sendJson(res, 200, { sessions: list, active_project_id: app.store?.getActiveProjectId?.() || null });
  }

  if (method === "POST" && pathname === "/api/sessions") {
    const result = await createHarnessSession(app, await readJson(req));
    return sendJson(res, result.status, result.body);
  }

  const sessionMatch = pathname.match(ROUTES.session);
  if (sessionMatch) {
    const sessionId = safeDecode(sessionMatch[1]);
    if (badPathId(sessionId)) return notFound(res, "session not found");
    const session = getSessionObject(app, sessionId);
    if (!session) return notFound(res, "session not found");
    if (method === "GET") return sendJson(res, 200, session.snapshot());
    if (method === "DELETE") {
      const body = await readJson(req).catch(() => ({}));
      const rawParam = url.searchParams.get("artifacts_mode") ?? body?.artifacts_mode;
      const explicitArtifactsMode = rawParam !== undefined && rawParam !== null && rawParam !== "";
      const artifactsMode = String(explicitArtifactsMode ? rawParam : "detach").trim().toLowerCase();
      if (artifactsMode !== "detach" && artifactsMode !== "delete") {
        return sendJson(res, 400, { error: "artifacts_mode 须为 detach 或 delete" });
      }
      let result;
      try {
        result = app.harness.delete(sessionId, {
          artifactsMode,
          artifactManager: getArtifactsManager(app),
          explicitArtifactsMode,
        });
      } catch (err) {
        return sendJson(res, statusForError(err, 500), { error: errorMessage(err) });
      }
      if (artifactsMode === "delete" && result.deleted_artifacts > 0) {
        await publishArtifactsUpdated(app, { session_id: sessionId, deleted_artifacts: result.deleted_artifacts });
      }
      return sendJson(res, 200, result);
    }
    if (method === "PATCH" || method === "PUT") {
      const body = await readJson(req);
      let topRO;
      let settingsRO;
      let topTFW;
      let settingsTFW;
      try {
        topRO = parseReadOnlyInput(body.read_only, { allowTurn: false });
        settingsRO = parseReadOnlyInput(body.settings?.read_only, { allowTurn: false });
        topTFW = parseTaskFileWriteInput(body.task_file_write);
        settingsTFW = parseTaskFileWriteInput(body.settings?.task_file_write);
      } catch (err) {
        return sendJson(res, 400, { error: errorMessage(err) });
      }
      if (topRO.provided && settingsRO.provided && topRO.value !== settingsRO.value) {
        return sendJson(res, 400, { error: "read_only 与 settings.read_only 冲突" });
      }
      if (topTFW.provided && settingsTFW.provided && topTFW.value !== settingsTFW.value) {
        return sendJson(res, 400, { error: "task_file_write 与 settings.task_file_write 冲突" });
      }
      if (session.busy && body.settings && Object.hasOwn(body.settings, "allow_browser")) {
        return sendJson(res, 409, { error: "本轮仍在运行，结束后再修改浏览器授权。" });
      }
      if (body.settings?.allow_browser !== undefined && typeof body.settings.allow_browser !== "boolean") {
        return sendJson(res, 400, { error: "settings.allow_browser 须为布尔值" });
      }
      if (typeof body.title === "string") session.setTitle(body.title);
      if (body.project_id !== undefined) {
        try { await session.setProject(body.project_id); }
        catch (err) { return sendJson(res, statusForError(err, 400), { error: errorMessage(err) }); }
      }
      const nextRO = topRO.provided ? topRO.value : (settingsRO.provided ? settingsRO.value : undefined);
      const nextTFW = topTFW.provided ? topTFW.value : (settingsTFW.provided ? settingsTFW.value : undefined);
      let settingsMutated = false;
      if (body.settings && typeof body.settings === "object") {
        for (const key of ["allow_browser", "allow_computer", "thinking_level", "subagents_enabled", "disabled_toolsets"]) {
          if (Object.hasOwn(body.settings, key)) {
            session.settings[key] = body.settings[key];
            settingsMutated = true;
          }
        }
      }
      if (nextRO !== undefined || nextTFW !== undefined) {
        try {
          session.setReadOnly(nextRO, { allowTaskFileWrite: nextTFW });
        } catch (err) {
          return sendJson(res, statusForError(err, 400), { error: errorMessage(err) });
        }
      }
      if (settingsMutated) {
        app.store?.patchHarnessSession?.(sessionId, { settings: session.settings });
        session._runner?.dispose?.();
        session._runner = null;
        void session._publish("updated", session.summary(), "server");
      }
      return sendJson(res, 200, session.snapshot());
    }
    return sendJson(res, 405, { error: "method not allowed" });
  }

  const sessionMessagesMatch = pathname.match(ROUTES.sessionMessages);
  if (sessionMessagesMatch && (method === "POST" || method === "GET")) {
    const sessionId = safeDecode(sessionMessagesMatch[1]);
    const session = badPathId(sessionId) ? null : getSessionObject(app, sessionId);
    if (!session) return notFound(res, "session not found");
    if (method === "GET") {
      // Backwards (`before`) history pages for the UI — pure addition, the
      // existing POST behaviour on this path is untouched.
      const result = sessionMessagePage(app, session, url);
      return sendJson(res, result.status, result.body);
    }
    const body = await readJson(req);
    let thinkingLevel;
    let readOnlyInput;
    let taskFileWriteInput;
    try {
      thinkingLevel = readChatEffort(body);
      readOnlyInput = parseReadOnlyInput(body.read_only, { allowTurn: true });
      taskFileWriteInput = parseTaskFileWriteInput(body.task_file_write);
    } catch (err) {
      return sendJson(res, 400, { error: errorMessage(err) });
    }
    try {
      if (invalidMarkdownInput(body.markdown_input)) return sendJson(res, 400, { error: "长文本须为非空文本，最多 2 MB" });
      const imagePolicy = body.image_policy === undefined || body.image_policy === null || body.image_policy === ""
        ? "require_vision"
        : String(body.image_policy);
      if (imagePolicy !== "require_vision" && imagePolicy !== "strip_images") {
        return sendJson(res, 400, { error: "image_policy 须为 require_vision 或 strip_images" });
      }
      const validatedImages = body.images !== undefined && body.images !== null && imagePolicy !== "strip_images"
        ? validateUserImages(body.images)
        : [];
      const modelInput = requestedModelInput(app, body.model);
      if (modelInput.error) return sendJson(res, 400, { error: modelInput.error, ...(modelInput.code ? { code: modelInput.code } : {}) });
      const requestedModel = modelInput.model;
      const visionBlock = checkImageModelPolicy(app, { session, requestedModel, images: validatedImages, imagePolicy });
      if (visionBlock) return sendJson(res, visionBlock.status, visionBlock.body);
      const resolvedReferences = body.references !== undefined && body.references !== null
        ? resolveMessageReferences(body.references, {
            project: session.resolveProject(),
            session,
            artifactManager: getArtifactsManager(app),
            confirmStale: body.confirm_stale === true,
          })
        : null;
      const result = await session.say({
        speaker: "user",
        content: body.content,
        approvePlan: body.approve_plan,
        markdown: body.markdown_input,
        images: validatedImages,
        imagePolicy,
        resolvedReferences,
        ...(requestedModel ? { model: requestedModel } : {}),
        thinkingLevel,
        ...(readOnlyInput.provided ? { readOnly: readOnlyInput.value } : {}),
        ...(taskFileWriteInput.provided ? { taskFileWrite: taskFileWriteInput.value } : {}),
      });
      return sendJson(res, 202, { ...result, session: session.summary() });
    } catch (err) {
      return sendJson(res, statusForError(err, 400), {
        error: errorMessage(err),
        ...(err?.code ? { code: err.code } : {}),
        ...(err?.stale_references ? { stale_references: err.stale_references } : {}),
      });
    }
  }

  const steerMatch = pathname.match(ROUTES.sessionSteer);
  if (steerMatch && method === "POST") {
    const id = safeDecode(steerMatch[1]);
    const session = badPathId(id) ? null : getSessionObject(app, id);
    if (!session) return notFound(res, "session not found");
    try {
      const body = await readJson(req);
      return sendJson(res, 202, session.steer(body.turn_id, body.content));
    } catch (err) {
      return sendJson(res, statusForError(err, 400), { error: errorMessage(err) });
    }
  }

  const sessionAbortMatch = pathname.match(ROUTES.sessionAbort);
  if (sessionAbortMatch && method === "POST") {
    const sessionId = safeDecode(sessionAbortMatch[1]);
    const session = badPathId(sessionId) ? null : getSessionObject(app, sessionId);
    if (!session) return notFound(res, "session not found");
    const body = await readJson(req).catch(() => ({}));
    const requestedTurn = body.turn_id ?? body.round_id ?? null;
    const matchesTurn = requestedTurn == null || requestedTurn === session.last_round_id;
    const aborted = Boolean(session.busy && matchesTurn && session.abort("已手动停止"));
    return sendJson(res, 200, { ok: true, session_id: sessionId, aborted });
  }

  /* ask_user 回答（06-interactive-paradigms.md §1）：把答案注入挂起的回合。 */
  const sessionAskAnswerMatch = pathname.match(ROUTES.sessionAskAnswer);
  if (sessionAskAnswerMatch && method === "POST") {
    const sessionId = safeDecode(sessionAskAnswerMatch[1]);
    const askId = safeDecode(sessionAskAnswerMatch[2]);
    const session = badPathId(sessionId) ? null : getSessionObject(app, sessionId);
    if (!session) return notFound(res, "session not found");
    let body;
    try {
      body = await readJson(req);
    } catch (err) {
      // 体积超限必须如实返回 413，不能当成空回答吞掉。
      if (err?.status === 413) return sendJson(res, 413, { error: "请求体过大。" });
      body = {};
    }
    const text = typeof body?.text === "string" ? body.text.trim() : "";
    if (!text) return sendJson(res, 400, { error: "回答不能为空。" });
    // 每个码点最多两个 UTF-16 码元，超大正文无需展开成数百万个数组元素。
    if (text.length > 2 * MAX_ASK_ANSWER_CHARS ||
        (text.length > MAX_ASK_ANSWER_CHARS && [...text].length > MAX_ASK_ANSWER_CHARS)) {
      return sendJson(res, 400, { error: `回答最多 ${MAX_ASK_ANSWER_CHARS} 个字符。`, code: "ANSWER_TOO_LONG" });
    }
    const answered = session.answerAsk(askId, text);
    if (!answered) return sendJson(res, 409, { error: "该提问不存在、已回答或已超时。" });
    return sendJson(res, 200, { ok: true, ask: answered, session_id: sessionId });
  }

  const sessionAcceptMatch = pathname.match(ROUTES.sessionAccept);
  if (sessionAcceptMatch && method === "POST") {
    const sessionId = safeDecode(sessionAcceptMatch[1]);
    const session = badPathId(sessionId) ? null : getSessionObject(app, sessionId);
    if (!session) return notFound(res, "session not found");
    const body = await readJson(req).catch(() => ({}));
    try {
      if (body.expected_no_artifact === true && session.settings?.workbench?.pending_review?.artifact_id) return sendJson(res,409,{error:"交付版本已变化，请刷新后重新审阅。"});
      return sendJson(res, 200, session.accept({
        artifactId: body?.artifact_id ?? null,
        version: body?.version ?? null,
      }));
    } catch (err) {
      return sendJson(res, statusForError(err, 409), { error: errorMessage(err) });
    }
  }

  /* 03-aux-model：原生侧「打开会话」= 这个 GET（支持 ?defer_ack=1 延迟到客户端渲染成功后再 POST /recap/ack 确认，以及 ?manual=1 手动展开）。 */
  const sessionRecapMatch = pathname.match(ROUTES.sessionRecap);
  if (sessionRecapMatch && method === "GET") {
    const sessionId = safeDecode(sessionRecapMatch[1]);
    if (badPathId(sessionId) || !app.store?.getHarnessSession?.(sessionId)) return notFound(res, "session not found");
    const aux = app.aux;
    if (!aux) return sendJson(res, 200, { show: false, reason: "disabled", recap: null, stale: false, fallback: "last_reply", nextStepDraft: "" });
    const deferAck = url.searchParams.get("defer_ack") === "1" || url.searchParams.get("defer_ack") === "true";
    const manual = url.searchParams.get("manual") === "1" || url.searchParams.get("manual") === "true";
    const result = await aux.recap.onSessionOpened({ sessionId, commit: !deferAck, manual });
    return sendJson(res, 200, {
      show: Boolean(result.show),
      reason: result.reason,
      recap: result.recap ?? null,
      stale: Boolean(result.stale),
      fallback: result.fallback ?? null,
      nextStepDraft: result.nextStepDraft ?? "",
    });
  }

  /* 03-aux-model (BUG-05)：客户端实际解码并渲染回顾后的幂等确认，才刷新 lastOpenedAt 与已自动展示版本。 */
  const sessionRecapAckMatch = pathname.match(ROUTES.sessionRecapAck);
  if (sessionRecapAckMatch && method === "POST") {
    const sessionId = safeDecode(sessionRecapAckMatch[1]);
    if (badPathId(sessionId) || !app.store?.getHarnessSession?.(sessionId)) return notFound(res, "session not found");
    const aux = app.aux;
    if (!aux) return sendJson(res, 200, { ok: true, sessionId });
    const body = await readJson(req).catch(() => ({}));
    const ack = aux.recap.ackSessionOpen({
      sessionId,
      recapId: typeof body?.recap_id === "string" ? body.recap_id : (typeof body?.recapId === "string" ? body.recapId : null),
      shown: Boolean(body?.shown),
      openedAt: body?.opened_at ?? body?.openedAt ?? null,
    });
    if (!ack.ok) return notFound(res, "session not found");
    return sendJson(res, 200, ack);
  }

  const reflectionConfirmMatch = pathname.match(ROUTES.reflectionConfirm);
  if (reflectionConfirmMatch && method === "POST") {
    if (!app.aux) return sendJson(res, 503, { error: "复盘服务未就绪" });
    const body = await readJson(req).catch(() => ({}));
    const as = body.as === "skill" ? "skill" : "memory";
    const result = await app.aux.reflection.confirmCandidate({ candidateId: safeDecode(reflectionConfirmMatch[1]), as });
    return sendJson(res, result.ok ? 200 : 409, result);
  }

  const reflectionDismissMatch = pathname.match(ROUTES.reflectionDismiss);
  if (reflectionDismissMatch && method === "POST") {
    if (!app.aux) return sendJson(res, 503, { error: "复盘服务未就绪" });
    const result = await app.aux.reflection.dismissCandidate({ candidateId: safeDecode(reflectionDismissMatch[1]) });
    return sendJson(res, result.ok ? 200 : 404, result);
  }

  const sessionContextMatch = pathname.match(ROUTES.sessionContext);
  if (sessionContextMatch && method === "GET") {
    const sessionId = safeDecode(sessionContextMatch[1]);
    const session = badPathId(sessionId) ? null : getSessionObject(app, sessionId);
    if (!session) return notFound(res, "session not found");
    const records = app.store?.listSessionContextEvents?.(sessionId, CONTEXT_EVENT_LIMIT + 1) || [];
    return sendJson(res, 200, { ...roomContextReport(sessionId, records), session_id: sessionId });
  }

  const sessionFilesMatch = pathname.match(ROUTES.sessionFiles);
  if (sessionFilesMatch && method === "GET") {
    const sessionId = safeDecode(sessionFilesMatch[1]);
    const session = badPathId(sessionId) ? null : getSessionObject(app, sessionId);
    if (!session) return notFound(res, "session not found");
    return sendJson(res, 200, { session_id: sessionId, files: session.filesView() });
  }

  const sessionChangesMatch = pathname.match(ROUTES.sessionChanges);
  if (sessionChangesMatch && method === "GET") {
    const sessionId = safeDecode(sessionChangesMatch[1]);
    const session = badPathId(sessionId) ? null : getSessionObject(app, sessionId);
    if (!session) return notFound(res, "session not found");
    const limit = clamp(qInt(url, "limit", 20), 1, 100);
    const turns = session.turnChangesView({ limit });
    return sendJson(res, 200, {
      session_id: sessionId,
      latest: turns[0] || null,
      turns,
    });
  }

  const sessionTurnChangeDiffMatch = pathname.match(ROUTES.sessionTurnChangeDiff);
  if (sessionTurnChangeDiffMatch && method === "GET") {
    const sessionId = safeDecode(sessionTurnChangeDiffMatch[1]);
    const turnId = safeDecode(sessionTurnChangeDiffMatch[2]);
    const session = badPathId(sessionId) ? null : getSessionObject(app, sessionId);
    if (!session) return notFound(res, "session not found");
    const record = app.store?.getHarnessTurnChanges?.(sessionId, turnId);
    if (!record) return notFound(res, "turn changes not found");
    const entryId = url.searchParams.get("entry_id") || "";
    const reqPath = url.searchParams.get("path") || "";
    const entry = (record.entries || []).find((e) => (
      (entryId && e.id === entryId) ||
      (reqPath && e.path === reqPath)
    ));
    if (!entry) return notFound(res, "change entry not found");
    return sendJson(res, 200, {
      session_id: sessionId,
      turn_id: turnId,
      capture_status: record.capture_status,
      summary_state: record.summary_state,
      warnings: record.warnings || [],
      entry,
    });
  }

  const sessionTurnChangesMatch = pathname.match(ROUTES.sessionTurnChanges);
  if (sessionTurnChangesMatch && method === "GET") {
    const sessionId = safeDecode(sessionTurnChangesMatch[1]);
    const turnId = safeDecode(sessionTurnChangesMatch[2]);
    const session = badPathId(sessionId) ? null : getSessionObject(app, sessionId);
    if (!session) return notFound(res, "session not found");
    const record = app.store?.getHarnessTurnChanges?.(sessionId, turnId);
    if (!record) return notFound(res, "turn changes not found");
    return sendJson(res, 200, summarizeTurnChangeRecord(record));
  }

  const sessionGoalMatch = pathname.match(ROUTES.sessionGoal);
  if (sessionGoalMatch && method === "GET") {
    const sessionId = safeDecode(sessionGoalMatch[1]);
    const session = badPathId(sessionId) ? null : getSessionObject(app, sessionId);
    if (!session) return notFound(res, "session not found");
    return sendJson(res, 200, {
      session_id: sessionId,
      goal_mode: Boolean(session.goalMode),
      plan_mode: Boolean(session.planMode),
      checklist: session.goalChecklistView(),
    });
  }

  const sessionGoalCriteriaMatch = pathname.match(ROUTES.sessionGoalCriteria);
  if (sessionGoalCriteriaMatch && method === "PUT") {
    const sessionId = safeDecode(sessionGoalCriteriaMatch[1]);
    const session = badPathId(sessionId) ? null : getSessionObject(app, sessionId);
    if (!session) return notFound(res, "session not found");
    const body = await readJson(req);
    try {
      const checklist = session.setGoalCriteria(body.criteria, { actor: "user" });
      return sendJson(res, 200, { session_id: sessionId, checklist, session: session.summary() });
    } catch (err) {
      return sendJson(res, statusForError(err, 400), { error: errorMessage(err), ...(err?.code ? { code: err.code } : {}) });
    }
  }

  const sessionGoalRevalidateMatch = pathname.match(ROUTES.sessionGoalCriterionRevalidate);
  if (sessionGoalRevalidateMatch && method === "POST") {
    const sessionId = safeDecode(sessionGoalRevalidateMatch[1]);
    const criterionId = safeDecode(sessionGoalRevalidateMatch[2]);
    const session = badPathId(sessionId) ? null : getSessionObject(app, sessionId);
    if (!session) return notFound(res, "session not found");
    const body = await readJson(req);
    try {
      const checklist = session.revalidateGoalCriterion(criterionId, { reason: body?.reason });
      return sendJson(res, 200, { session_id: sessionId, checklist, session: session.summary() });
    } catch (err) {
      return sendJson(res, statusForError(err, 400), { error: errorMessage(err), ...(err?.code ? { code: err.code } : {}) });
    }
  }

  const sessionGoalCriterionMatch = pathname.match(ROUTES.sessionGoalCriterion);
  if (sessionGoalCriterionMatch && method === "PATCH") {
    const sessionId = safeDecode(sessionGoalCriterionMatch[1]);
    const criterionId = safeDecode(sessionGoalCriterionMatch[2]);
    const session = badPathId(sessionId) ? null : getSessionObject(app, sessionId);
    if (!session) return notFound(res, "session not found");
    const body = await readJson(req);
    try {
      const checklist = session.updateGoalCriterion(criterionId, body, { actor: "user" });
      return sendJson(res, 200, { session_id: sessionId, checklist, session: session.summary() });
    } catch (err) {
      return sendJson(res, statusForError(err, 400), { error: errorMessage(err), ...(err?.code ? { code: err.code } : {}) });
    }
  }

  const sessionFileMatch = pathname.match(ROUTES.sessionFile);
  if (sessionFileMatch) {
    const sessionId = safeDecode(sessionFileMatch[1]);
    const fileId = safeDecode(sessionFileMatch[2]);
    const session = badPathId(sessionId) || badPathId(fileId) ? null : getSessionObject(app, sessionId);
    if (!session) return notFound(res, "session or file not found");
    if (method === "GET") {
      const result = await sessionFilePreview(app, sessionId, fileId);
      return sendJson(res, result.status, result.body);
    }
    if (method === "DELETE") {
      try {
        const rec = await session.deleteFile(fileId);
        return sendJson(res, 200, { ok: true, file_id: rec.file_id });
      } catch (err) {
        return sendJson(res, statusForError(err, 404), { error: errorMessage(err) });
      }
    }
    return sendJson(res, 405, { error: "method not allowed" });
  }

  const sessionArtifactMatch = pathname.match(ROUTES.sessionArtifact);
  if (sessionArtifactMatch && method === "GET") {
    const sessionId = safeDecode(sessionArtifactMatch[1]);
    const fileId = safeDecode(sessionArtifactMatch[2]);
    const artifact = await resolveArtifactRequest(app, sessionId, fileId);
    if (!artifact) return notFound(res, "交付物不存在");
    return sendFile(res, artifact.file, artifact.stat, path.basename(artifact.file));
  }

  // Raw inline bytes for in-app preview (pdf.js / docx / pptx / images / media).
  // Same session file space as the download route, but with the real MIME type
  // and no attachment disposition so the preview modal can fetch or embed it.
  const sessionArtifactRawMatch = pathname.match(ROUTES.sessionArtifactRaw);
  if (sessionArtifactRawMatch && method === "GET") {
    const sessionId = safeDecode(sessionArtifactRawMatch[1]);
    const fileId = safeDecode(sessionArtifactRawMatch[2]);
    const artifact = await resolveArtifactRequest(app, sessionId, fileId);
    if (!artifact) return notFound(res, "交付物不存在");
    return sendFile(res, artifact.file, artifact.stat, null, { inline: true });
  }

  /* A·Artifacts 产物系统（docs/product-update/02-artifacts.md）。
   * 浏览、切换、刷新、搜索全部只读 SQLite 与本地快照，零模型调用；
   * 收录三道判断与版本事务在 src/artifacts/{rules,manager}.js。 */
  const sessionArtifactsMatch = pathname.match(ROUTES.sessionArtifacts);
  if (sessionArtifactsMatch && (method === "GET" || method === "POST")) {
    const sessionId = safeDecode(sessionArtifactsMatch[1]);
    if (badPathId(sessionId)) return notFound(res, "session not found");
    const artManager = getArtifactsManager(app);
    if (!artManager) return sendJson(res, 503, { error: "产物索引暂时不可用" });
    if (method === "GET") {
      // 会话内产物列表（含已移除）：「归入项目」、文件丢失后的重新关联入口，以及删会话前产物盘点。
      const view = artManager.sessionView({ sessionId });
      const active = view.artifacts.filter((a) => a.status === "active");
      return sendJson(res, 200, {
        ...view,
        delete_preview: {
          active_count: active.length,
          project_bound_count: active.filter((a) => Boolean(a.project_id)).length,
          unassigned_count: active.filter((a) => !a.project_id).length,
        },
      });
    }
    const body = await readJson(req);
    const artFileId = String(body?.file_id || "");
    if (!artFileId) return sendJson(res, 400, { error: "file_id 不能为空" });
    if (body.project_id !== undefined && body.project_id !== null && typeof body.project_id !== "string") {
      return sendJson(res, 400, { error: "project_id 须为字符串" });
    }
    // 用户明确「加入项目产物」：三道判断里的交付动作 ①（user_added）；request_id 绑定 sessionId 隔离作用域。
    // Use the live owner's file space; do not construct an orphan directory
    // from an API request after a session has already been removed.
    const owner = getSessionObject(app, sessionId);
    if (!owner || owner._disposed || !app.store?.getHarnessSession?.(sessionId)) return notFound(res, "会话已关闭或不存在");
    const fileSpace = owner.fileSpace;
    const result = await artManager.deliver({
      fileSpace,
      fileId: artFileId,
      actor: "user",
      action: DELIVER_ACTION_USER,
      projectId: body.project_id === undefined ? undefined : (body.project_id ? String(body.project_id) : null),
      eventKey: body.event_key ? String(body.event_key)
        : (body.request_id ? `session_artifact_add:${sessionId}:${body.request_id}` : null),
      note: "用户在会话中加入项目产物",
    });
    if (result.ok) {
      if (result.created && result.artifact) {
        getSessionObject(app, sessionId)?.syncArtifactDelivery?.({
          artifact_id: result.artifact.artifact_id,
          version: result.version?.version ?? result.artifact.current_version,
          title: result.artifact.title,
        });
      }
      await publishArtifactsUpdated(app, {
        artifact_id: result.artifact?.artifact_id || null,
        session_id: sessionId,
        current_version: result.artifact?.current_version ?? null,
      });
    }
    return sendJson(res, result.ok ? 200 : (result.code || 200), result);
  }

  if (method === "GET" && pathname === "/api/artifacts") {
    const artManager = getArtifactsManager(app);
    if (!artManager) return sendJson(res, 503, { error: "产物索引暂时不可用" });
    // 首页只查有效成果元数据：每组项目名 + 有效成果总数 + 最近三份（02/04 验收）。
    return sendJson(res, 200, artManager.homeView({ latestPerProject: clamp(qInt(url, "latest", 3), 1, 10) }));
  }

  const artifactsProjectMatch = pathname.match(ROUTES.artifactsProject);
  if (artifactsProjectMatch && method === "GET") {
    const pid = safeDecode(artifactsProjectMatch[1]);
    const artManager = getArtifactsManager(app);
    if (!artManager) return sendJson(res, 503, { error: "产物索引暂时不可用" });
    const view = artManager.projectView({
      projectId: pid,
      offset: Math.max(0, qInt(url, "offset", 0)),
      limit: clamp(qInt(url, "limit", 50), 1, 200),
      q: url.searchParams.get("q") || "",
      type: url.searchParams.get("type") || "",
    });
    if (!view.ok) return notFound(res, view.reason);
    return sendJson(res, 200, view);
  }

  const artifactsVersionsMatch = pathname.match(ROUTES.artifactsVersions);
  if (artifactsVersionsMatch && method === "GET") {
    const artifactId = safeDecode(artifactsVersionsMatch[1]);
    const artManager = getArtifactsManager(app);
    const artifact = artManager ? app.store?.getArtifact?.(artifactId) : null;
    if (badPathId(artifactId) || !artifact) return notFound(res, "artifact not found");
    return sendJson(res, 200, {
      artifact: artManager.describeArtifact(artifact),
      versions: app.store.listArtifactVersions(artifactId),
    });
  }

  const artifactsPreviewMatch = pathname.match(ROUTES.artifactsPreview);
  if (artifactsPreviewMatch && method === "GET") {
    const artifactId = safeDecode(artifactsPreviewMatch[1]);
    const artManager = getArtifactsManager(app);
    if (!artManager) return sendJson(res, 503, { error: "产物索引暂时不可用" });
    const result = await artManager.previewArtifact({ artifactId, version: url.searchParams.get("version") });
    if (!result.ok) return sendJson(res, result.code, { error: result.reason, artifact: result.artifact || null });
    const ext = path.extname(result.version.path || result.artifact.path || "").toLowerCase();
    const isBinary = !TEXT_FILE_EXTS.has(ext);
    let content = "";
    let truncated = false;
    if (!isBinary) {
      content = result.bytes.subarray(0, MAX_FILE_PREVIEW_BYTES).toString("utf8");
      truncated = result.bytes.length > MAX_FILE_PREVIEW_BYTES;
      if (truncated) content += `\n\n…（已截断，完整文件 ${result.bytes.length} 字节）`;
    }
    const { artifact } = result;
    return sendJson(res, 200, {
      artifact_id: artifact.artifact_id,
      title: artifact.title,
      type: artifact.type,
      session_id: artifact.session_id,
      session_title: artifact.session_title,
      project_id: artifact.project_id,
      version: {
        version: result.version.version,
        size: result.bytes.length,
        content_hash: result.version.content_hash,
        note: result.version.note || "",
        created_at: result.version.created_at || null,
      },
      available_version: artifact.available_version,
      fallback: result.fallback,
      notice: result.notice,
      storage: result.storage,
      binary: isBinary,
      truncated,
      content,
      artifact,
    });
  }

  const artifactsRawMatch = pathname.match(ROUTES.artifactsRaw);
  if (artifactsRawMatch && method === "GET") {
    const artifactId = safeDecode(artifactsRawMatch[1]);
    const artManager = getArtifactsManager(app);
    if (!artManager) return sendJson(res, 503, { error: "产物索引暂时不可用" });
    const result = await artManager.artifactFileSource({ artifactId, version: url.searchParams.get("version") });
    if (!result.ok) return sendJson(res, result.code, { error: result.reason });
    if (!result.abs) return notFound(res, "成果文件不存在");
    let stat;
    try {
      stat = await statFile(result.abs);
    } catch {
      stat = null;
    }
    if (!stat || !stat.isFile()) return notFound(res, "成果文件不存在");
    return sendFile(res, result.abs, stat, null, { inline: true });
  }

  if (ROUTES.referencesSearch.test(pathname) && method === "GET") {
    const rawSessionId = url.searchParams.get("session_id") || "";
    const session = rawSessionId && !badPathId(rawSessionId) ? getSessionObject(app, rawSessionId) : null;
    if (rawSessionId && !session) return notFound(res, "session not found");
    const rawProjectId = url.searchParams.get("project_id");
    const projectId = rawProjectId !== null
      ? (rawProjectId.trim() || null)
      : (session ? session.project_id : null);
    const project = projectId ? app.store?.getProject?.(projectId) || null : null;
    const q = url.searchParams.get("q") || "";
    const limit = qInt(url, "limit", 30);
    const data = searchReferenceCandidates({
      project,
      session,
      artifactManager: getArtifactsManager(app),
      store: app.store,
      query: q,
      limit,
    });
    return sendJson(res, 200, data);
  }

  if (ROUTES.referencesResolve.test(pathname) && method === "POST") {
    const body = await readJson(req);
    const rawSessionId = typeof body.session_id === "string" ? body.session_id.trim() : "";
    const session = rawSessionId && !badPathId(rawSessionId) ? getSessionObject(app, rawSessionId) : null;
    if (rawSessionId && !session) return notFound(res, "session not found");
    const projectId = body.project_id !== undefined
      ? (body.project_id ? String(body.project_id).trim() : null)
      : (session ? session.project_id : null);
    const project = projectId ? app.store?.getProject?.(projectId) || null : null;
    const list = Array.isArray(body.references) ? body.references : (body.reference ? [body.reference] : []);
    if (!list.length) return sendJson(res, 400, { error: "请提供至少一个引用项" });
    try {
      const resolved = list.map((item) => {
        const resItem = resolveSingleReference(item, {
          project,
          session,
          artifactManager: getArtifactsManager(app),
        });
        if (resItem.stale && !resItem.record) {
          throw Object.assign(new Error(resItem.staleInfo?.message || "引用已失效"), {
            status: 409,
            code: "REFERENCE_STALE",
            stale_references: [resItem.staleInfo],
          });
        }
        return {
          ...resItem.record,
          preview: String(resItem.promptText || "").slice(0, 1200),
          stale: Boolean(resItem.stale),
          ...(resItem.staleInfo ? { stale_info: resItem.staleInfo } : {}),
        };
      });
      return sendJson(res, 200, { references: resolved });
    } catch (err) {
      return sendJson(res, statusForError(err, 400), {
        error: errorMessage(err),
        ...(err?.code ? { code: err.code } : {}),
        ...(err?.stale_references ? { stale_references: err.stale_references } : {}),
      });
    }
  }

  const artifactsRestoreMatch = pathname.match(ROUTES.artifactsRestore);
  if (artifactsRestoreMatch && method === "POST") {
    const artifactId = safeDecode(artifactsRestoreMatch[1]);
    const artManager = getArtifactsManager(app);
    if (!artManager) return sendJson(res, 503, { error: "产物索引暂时不可用" });
    const body = await readJson(req);
    const version = Number(body?.version);
    if (!Number.isSafeInteger(version) || version < 1) {
      return sendJson(res, 400, { error: "version 必须是正整数" });
    }
    const expectedVersion = body?.expected_version === undefined || body?.expected_version === null
      ? undefined
      : Number(body.expected_version);
    if (expectedVersion !== undefined && (!Number.isSafeInteger(expectedVersion) || expectedVersion < 1)) {
      return sendJson(res, 400, { error: "expected_version 必须是正整数" });
    }
    // 恢复 v1 创建 v4：新版本号 = 当前版 + 1，旧版本完整保留；校验快照哈希与预期版本冲突。
    const result = await artManager.restore({
      artifactId,
      version,
      expectedVersion,
      eventKey: body.event_key ? String(body.event_key) : null,
      note: body.note ? String(body.note) : "",
    });
    if (!result.ok) return sendJson(res, result.code || 400, { error: result.reason });
    await publishArtifactsUpdated(app, {
      artifact_id: artifactId,
      restored_from: version,
      current_version: result.artifact?.current_version ?? null,
    });
    return sendJson(res, 200, result);
  }

  const artifactsClaimMatch = pathname.match(ROUTES.artifactsClaim);
  if (artifactsClaimMatch && method === "POST") {
    const artifactId = safeDecode(artifactsClaimMatch[1]);
    const artManager = getArtifactsManager(app);
    if (!artManager) return sendJson(res, 503, { error: "产物索引暂时不可用" });
    const body = await readJson(req);
    // 归入项目：绑定稳定项目 ID；项目必须已存在（不自动创建「未分类」）。
    const result = await artManager.claim({ artifactId, projectId: body?.project_id === undefined ? null : String(body.project_id || "") || null });
    if (!result.ok) return sendJson(res, result.code || 400, { error: result.reason });
    await publishArtifactsUpdated(app, { artifact_id: artifactId, project_id: result.artifact?.project_id || null });
    return sendJson(res, 200, result);
  }

  const artifactEntryMatch = pathname.match(ROUTES.artifact);
  if (artifactEntryMatch) {
    const artifactId = safeDecode(artifactEntryMatch[1]);
    if (badPathId(artifactId)) return notFound(res, "artifact not found");
    const artManager = getArtifactsManager(app);
    const artifact = artManager ? app.store?.getArtifact?.(artifactId) : null;
    if (!artifact) return notFound(res, "artifact not found");
    if (method === "GET") {
      return sendJson(res, 200, {
        artifact: artManager.describeArtifact(artifact),
        versions: app.store.listArtifactVersions(artifactId),
      });
    }
    if (method === "DELETE") {
      const permanent = url.searchParams.get("permanent") === "1" || url.searchParams.get("permanent") === "true";
      if (permanent) {
        // 明确永久删除：彻底移除该产物元数据与独立快照（区分于默认「从项目产物移除」）。
        app.store.deleteArtifactPermanently(artifactId);
        const dir = artManager.snapshotAbs(artifactId);
        try { if (fs.existsSync(dir)) fs.rmSync(dir, { recursive: true, force: true }); } catch { /* best-effort */ }
        await publishArtifactsUpdated(app, { artifact_id: artifactId, deleted: true });
        return sendJson(res, 200, { ok: true, deleted: true, artifact_id: artifactId });
      }
      // 默认从项目产物移除：保留会话文件与全部历史版本；被移除版本的事件重放不再自动展示。
      const result = artManager.remove({ artifactId });
      await publishArtifactsUpdated(app, { artifact_id: artifactId, removed: true });
      return sendJson(res, 200, { ok: true, artifact: result.artifact });
    }
    return sendJson(res, 405, { error: "method not allowed" });
  }

  /* E01 health */
  if (method === "GET" && pathname === "/api/health") {
    const catalog = modelCatalog(app);
    const gatewayStatus = app.engine?.gatewayStatus || {};
    const sessions = app.harness?.summaries?.() || [];
    return sendJson(res, 200, {
      status: "ok",
      model: currentModel(app),
      workspace_root: DIRS.workspace,
      gateway_url: app.engine?.gatewayUrl || GATEWAY_URL,
      service: "AgentFusion",
      version: APP_VERSION,
      kernel: kernelLabel(),
      kernel_version: kernelVersion(),
      default_model: app.engine?.defaultModelId || currentModel(app),
      data_root: DATA_ROOT,
      gateway: {
        ok: Boolean(gatewayStatus.ok),
        model_transport: app.engine?.modelTransport || "node",
        url: app.engine?.gatewayUrl || GATEWAY_URL,
        models: catalog.models.length,
        error: gatewayStatus.error || null,
      },
      sessions: sessions.length,
      agents: listAgents({ projectDir: activeProjectDir(app) }).length,
      presets: listPresets().length,
      sse_clients: app.sse.size,
      requests: app.stats.requests,
      uptime_ms: Date.now() - app.startedAt,
      cdrive_isolation: cdriveSummaryQuiet(),
      wiring: app.wiring,
      errors: isEmptyObject(app.errors) ? undefined : app.errors,
    });
  }

  /* E02 stats */
  if (method === "GET" && pathname === "/api/stats") {
    return sendJson(res, 200, statsPayload(app));
  }

  /* System C: drive isolation audit report */
  if (method === "GET" && pathname === "/api/system/cdrive-audit") {
    return sendJson(res, 200, getCDriveAuditReport());
  }

  /* Native MCP & Plugin management APIs */
  if (pathname === "/api/mcp" || pathname.startsWith("/api/mcp/")) {
    const handled = await handleMcpRoute(req, res, pathname, {
      manager: app.mcp,
      projectDir: activeProjectDir(app),
    });
    // MCP 变更（重连/启停）会改变工具表面：失效各会话的 registry 缓存，下条 prompt 重建。
    if (handled && method !== "GET") invalidateHarnessRegistries(app);
    if (handled) return;
  }
  if (pathname === "/api/plugins" || pathname.startsWith("/api/plugins/")) {
    const handled = await handlePluginRoute(req, res, pathname, {
      manager: app.plugins,
      projectDir: activeProjectDir(app),
    });
    // 插件 reload 同理：失效 registry 缓存，保证工具表面即时生效。
    if (handled && method !== "GET") invalidateHarnessRegistries(app);
    if (handled) return;
  }

  /* Real-time system & token performance metrics (Recharts monitor) */
  if (method === "GET" && pathname === "/api/perf") {
    let storeUsage = null;
    try {
      storeUsage = app.store?.usageSummary?.({ allFields: true }) || null;
    } catch {
      storeUsage = null;
    }
    const snap = app.perfMonitor
      ? app.perfMonitor.snapshot({ storeUsage, uptimeMs: Date.now() - app.startedAt })
      : new PerfMonitor().snapshot({ storeUsage, uptimeMs: Date.now() - app.startedAt });
    return sendJson(res, 200, {
      ...snap,
      cdrive_isolation: cdriveSummaryQuiet(),
    });
  }

  /* E03 context */
  if (method === "GET" && pathname === "/api/context") {
    const sessionId = url.searchParams.get("session_id");
    const threadId = url.searchParams.get("thread_id") || (sessionId ? `session:${sessionId}` : null);
    return sendJson(res, 200, contextPayload(app, threadId));
  }

  /* E04 / E05 settings */
  if (pathname === "/api/settings" && method === "GET") {
    return sendJson(res, 200, settingsView(app));
  }
  if (pathname === "/api/settings" && method === "PUT") {
    const body = await readJson(req);
    let updated;
    try { updated = await serializeProvider(app, () => updateSettings(app, body)); }
    catch (err) {
      return sendJson(res, statusForError(err, 500), { error: errorMessage(err) });
    }
    try {
      await app.events?.publish?.({ topic: "harness.settings.updated", sender: "server", payload: updated });
    } catch (err) {
      log.debug("settings.updated publish failed:", errorMessage(err));
    }
    return sendJson(res, 200, updated);
  }

  if (method === "POST" && pathname === "/api/models/verify") {
    const body = await readJson(req);
    if (!acceptableModelId(body.model)) return sendJson(res, 400, { error: "模型 ID 无效。" });
    const conn = app.providerConnection;
    const apiKey = providerKey(app, conn);
    const active = app.engine;
    const modelApi = active?.provider === conn.provider && active.gatewayUrl === conn.gatewayUrl
      ? active.models?.find((entry) => entry.id === body.model && entry.source === "catalog")?.api
      : undefined;
    const answer = await verifyProviderCompletion({ ...conn, apiKey }, body.model, app.providerFetch, { modelApi });
    if (answer.ok && app.providerConnection === conn && providerKey(app, conn) === apiKey) {
      if (app.verifiedModelIds.size >= 128) app.verifiedModelIds.clear();
      app.verifiedModelIds.add(body.model);
    }
    return sendJson(res, 200, answer);
  }

  /* E06 models */
  if (
    (method === "GET" && pathname === "/api/models")
    || (method === "POST" && pathname === "/api/models/refresh")
  ) {
    const wantRefresh = method === "POST"
      || url.searchParams.get("refresh") === "1"
      || url.searchParams.get("refresh") === "true";
    if (wantRefresh && typeof app.engine?.reloadModels === "function") {
      try {
        await serializeProvider(app, async () => {
          const conn = app.providerConnection;
          await app.engine.reloadModels({ provider: conn.provider, gatewayUrl: conn.gatewayUrl, apiKey: providerKey(app, conn) });
          applyAuxSettings(app);
          app.providerSyncError = "";
        });
      } catch {
        app.providerSyncError = "无法刷新模型列表，请检查连接设置。";
      }
    }
    const catalog = modelCatalog(app);
    const gwStatus = app.engine?.gatewayStatus || {};
    return sendJson(res, 200, {
      object: "list",
      data: catalog.models,
      current_model: currentModel(app),
      provider: app.providerConnection.provider,
      gateway_url: app.providerConnection.gatewayUrl,
      gateway_ok: Boolean(gwStatus.ok) && !app.providerSyncError,
      gateway_error: app.providerSyncError || gwStatus.error || "",
      is_fallback: catalog.isFallback,
    });
  }

  /* E14 skills */
  if (method === "GET" && pathname === "/api/skills") {
    return sendJson(res, 200, { skills: skillList(app) });
  }

  /* E15 / E16 hooks */
  if (method === "GET" && pathname === "/api/hooks") {
    return sendJson(res, 200, hooksView(app));
  }
  if (method === "POST" && pathname === "/api/hooks/reload") {
    const reload = pickFunction(app.hooksModule, ["reloadHooks"]);
    if (!reload) return sendJson(res, 404, { error: "hook engine not available" });
    try {
      await reload();
    } catch (err) {
      return sendJson(res, 500, { error: errorMessage(err) });
    }
    return sendJson(res, 200, hooksView(app));
  }

  /* ---------------------------------------------------------------- Automation (Browser & Computer Use) */
  if (method === "GET" && pathname === "/api/automation/status") {
    const refresh = url.searchParams.get("refresh") === "1" || url.searchParams.get("refresh") === "true";
    const browser = app.automation?.browser
      ? await app.automation.browser.detect(refresh)
      : { available: false, driver: "playwright-cli", reason: "Browser Use 模块未初始化", activeSessions: 0, emergencyStopped: false };
    const computer = app.automation?.computer
      ? await app.automation.computer.detect(refresh)
      : { available: false, platform: process.platform, driver: "none", reason: "Computer Use 模块未初始化", emergencyStopped: false };
    return sendJson(res, 200, {
      browser,
      computer,
      emergency_stopped: Boolean(browser.emergencyStopped || computer.emergencyStopped),
    });
  }
  if (method === "POST" && pathname === "/api/automation/kill") {
    const body = await readJson(req).catch(() => ({}));
    const stopped = body.stopped === undefined ? true : Boolean(body.stopped);
    let closedSessions = 0;
    if (stopped) {
      const killRes = await app.automation?.browser?.killAll?.().catch(() => null);
      closedSessions = Number(killRes?.closedSessions || 0);
      app.automation?.computer?.setEmergencyStop?.(true);
    } else {
      app.automation?.browser?.setEmergencyStop?.(false);
      app.automation?.computer?.setEmergencyStop?.(false);
    }
    const browser = app.automation?.browser
      ? await app.automation.browser.detect(false)
      : { available: false, activeSessions: 0, emergencyStopped: stopped };
    const computer = app.automation?.computer
      ? await app.automation.computer.detect(false)
      : { available: false, emergencyStopped: stopped };
    const payload = {
      browser,
      computer,
      emergency_stopped: stopped,
      closed_sessions: closedSessions,
    };
    try {
      await app.events?.publish?.({ topic: "harness.automation.updated", sender: "server", payload });
    } catch {
      /* best effort */
    }
    return sendJson(res, 200, payload);
  }
  const artifactMatch = pathname.match(ROUTES.automationArtifact);
  if (artifactMatch && method === "GET") {
    const rawName = safeDecode(artifactMatch[1]);
    const safeName = path.basename(rawName);
    if (!safeName || safeName !== rawName || !/^[a-zA-Z0-9._-]+\.png$/i.test(safeName)) {
      return notFound(res, "artifact not found");
    }
    const dir = app.automation?.browser?.getArtifactsDir?.()
      || app.automation?.computer?.getArtifactsDir?.()
      || path.join(DIRS.dataRoot, "automation", "artifacts");
    const abs = path.resolve(dir, safeName);
    if (!abs.startsWith(path.resolve(dir) + path.sep)) return notFound(res, "artifact not found");
    let data;
    try {
      data = fs.readFileSync(abs);
    } catch {
      return notFound(res, "artifact not found");
    }
    return sendBuffer(res, 200, data, { contentType: "image/png", cacheControl: "public, max-age=3600" });
  }

  /* ---------------------------------------------------------------- Projects & Filesystem Browser */
  if (method === "GET" && pathname === "/api/fs/browse") {
    const raw = url.searchParams.get("path") || "";
    try {
      return sendJson(res, 200, browseDirectory(raw));
    } catch (err) {
      return sendJson(res, statusForError(err, 400), { error: errorMessage(err) });
    }
  }

  if (pathname === "/api/projects" && method === "GET") {
    const activeId = app.store?.getActiveProjectId?.() || null;
    const rows = (app.store?.listProjects?.() || []).map((p) => ({
      ...p,
      exists: fs.existsSync(p.root_path),
      git_branch: fs.existsSync(p.root_path) ? detectGitBranch(p.root_path) : null,
      active: p.id === activeId,
    }));
    return sendJson(res, 200, { projects: rows, active_project_id: activeId });
  }

  if (pathname === "/api/projects" && method === "POST") {
    const body = await readJson(req);
    try {
      const checked = body.mode === "create"
        ? createWorkspaceDirectory(body.name, body.parent_path)
        : validateProjectDir(body.root_path || body.path, { createIfMissing: body.create_if_missing === true });
      const existing = (app.store?.listProjects?.() || []).find((p) => path.relative(p.root_path, checked.root_path) === "");
      if (existing) {
        if (body.activate !== false) app.store.setActiveProjectId(existing.id);
        return sendJson(res, 200, {
          project: { ...existing, exists: true, git_branch: detectGitBranch(existing.root_path), active: body.activate !== false },
          active_project_id: app.store.getActiveProjectId(),
          existed: true,
        });
      }
      const created = app.store.createProject({
        name: String(body.name || "").trim() || checked.default_name,
        root_path: checked.root_path,
        description: String(body.description || "").trim(),
      });
      if (body.activate !== false) {
        app.store.setActiveProjectId(created.id);
      }
      syncProjectWorkspaceRoots(app);
      const enriched = {
        ...created,
        exists: true,
        git_branch: detectGitBranch(created.root_path),
        active: app.store.getActiveProjectId() === created.id,
      };
      try {
        await app.events?.publish?.({
          topic: "harness.projects.updated",
          sender: "server",
          payload: { active_project_id: app.store.getActiveProjectId(), project: enriched },
        });
      } catch {
        /* ignore */
      }
      return sendJson(res, 201, { project: enriched, active_project_id: app.store.getActiveProjectId() });
    } catch (err) {
      return sendJson(res, statusForError(err, 400), { error: errorMessage(err) });
    }
  }

  const projActivate = pathname.match(ROUTES.projectActivate);
  if (projActivate && method === "POST") {
    const pid = safeDecode(projActivate[1]);
    const proj = app.store?.getProject?.(pid);
    if (!proj) return notFound(res, "project not found");
    try { validateProjectDir(proj.root_path); }
    catch (err) { return sendJson(res, statusForError(err, 400), { error: errorMessage(err) }); }
    app.store.setActiveProjectId(pid);
    try {
      await app.events?.publish?.({
        topic: "harness.projects.updated",
        sender: "server",
        payload: { active_project_id: pid, project: proj },
      });
    } catch {
      /* ignore */
    }
    return sendJson(res, 200, { ok: true, active_project_id: pid, project: proj });
  }

  const projTree = pathname.match(ROUTES.projectTree);
  if (projTree && method === "GET") {
    const pid = safeDecode(projTree[1]);
    const proj = app.store?.getProject?.(pid);
    if (!proj) return notFound(res, "project not found");
    const subpath = url.searchParams.get("subpath") || "";
    try {
      return sendJson(res, 200, { project: proj, ...listProjectTree(proj.root_path, subpath) });
    } catch (err) {
      return sendJson(res, statusForError(err, 400), { error: errorMessage(err) });
    }
  }

  const projFile = pathname.match(ROUTES.projectFile);
  if (projFile && method === "GET") {
    const pid = safeDecode(projFile[1]);
    const proj = app.store?.getProject?.(pid);
    if (!proj) return notFound(res, "project not found");
    const rel = url.searchParams.get("path") || "";
    try {
      return sendJson(res, 200, { project_id: pid, ...readProjectFilePreview(proj.root_path, rel) });
    } catch (err) {
      return sendJson(res, statusForError(err, 400), { error: errorMessage(err) });
    }
  }

  const projMatch = pathname.match(ROUTES.project);
  if (projMatch) {
    const pid = safeDecode(projMatch[1]);
    if (badPathId(pid)) return notFound(res, "project not found");
    const existing = app.store?.getProject?.(pid);
    if (!existing) return notFound(res, "project not found");
    if (method === "GET") {
      return sendJson(res, 200, {
        ...existing,
        exists: fs.existsSync(existing.root_path),
        git_branch: fs.existsSync(existing.root_path) ? detectGitBranch(existing.root_path) : null,
        active: app.store.getActiveProjectId() === pid,
      });
    }
    if (method === "PUT") {
      const body = await readJson(req);
      try {
        const patch = {};
        if (typeof body.name === "string") patch.name = body.name.trim();
        if (typeof body.description === "string") patch.description = body.description.trim();
        if (typeof body.root_path === "string" && body.root_path.trim()) {
          const checked = validateProjectDir(body.root_path, { createIfMissing: Boolean(body.create_if_missing) });
          patch.root_path = checked.root_path;
        }
        const pathChanged = Boolean(patch.root_path) && path.resolve(patch.root_path) !== path.resolve(existing.root_path || "");
        if (pathChanged) {
          const busy = app.harness?.busySessionsForProject?.(pid) || [];
          if (busy.length > 0) {
            if (body.force === true) {
              for (const s of busy) s.abort("项目路径变更，已安全停止当前回合");
              await Promise.allSettled(busy.map((s) => s.waitForIdle()));
            } else {
              return sendJson(res, 409, {
                error: "该项目下有正在执行的会话，请先停止当前回合后再修改项目路径",
                busy_sessions: busy.map((s) => s.session_id),
              });
            }
          }
        }
        const updated = app.store.updateProject(pid, patch);
        syncProjectWorkspaceRoots(app);
        if (pathChanged) {
          app.harness?.invalidateProject?.(pid, { oldPath: existing.root_path, newPath: updated?.root_path });
        }
        try {
          await app.events?.publish?.({
            topic: "harness.projects.updated",
            sender: "server",
            payload: { active_project_id: app.store.getActiveProjectId(), project: updated },
          });
        } catch {
          /* ignore */
        }
        return sendJson(res, 200, { project: updated });
      } catch (err) {
        return sendJson(res, statusForError(err, 400), { error: errorMessage(err) });
      }
    }
    if (method === "DELETE") {
      const body = await readJson(req).catch(() => ({}));
      const force = body?.force === true || url.searchParams.get("force") === "1";
      const busy = app.harness?.busySessionsForProject?.(pid) || [];
      if (busy.length > 0) {
        if (force) {
          for (const s of busy) s.abort("项目已删除，已安全停止当前回合");
          await Promise.allSettled(busy.map((s) => s.waitForIdle()));
        } else {
          return sendJson(res, 409, {
            error: "该项目下有正在执行的会话，请先停止当前回合后再删除项目",
            busy_sessions: busy.map((s) => s.session_id),
          });
        }
      }
      app.store.deleteProject(pid);
      syncProjectWorkspaceRoots(app);
      app.harness?.invalidateProject?.(pid, { deleted: true, oldPath: existing.root_path });
      try {
        await app.events?.publish?.({
          topic: "harness.projects.updated",
          sender: "server",
          payload: { active_project_id: app.store.getActiveProjectId(), deleted_id: pid },
        });
      } catch {
        /* ignore */
      }
      return sendJson(res, 200, { ok: true, deleted_id: pid, active_project_id: app.store.getActiveProjectId() });
    }
    return sendJson(res, 405, { error: "method not allowed" });
  }

  /* ---------------------------------------------------------------- Hermes 吸收层 */
  /* 工具集清单：设置页展示「哪个身份拿到哪些面」，同时给调试用。 */
  if (method === "GET" && pathname === "/api/toolsets") {
    const mod = await tryImportModule("../toolsets.js", "toolsets", app);
    const listToolsets = pickFunction(mod, ["listToolsets"]);
    if (!listToolsets) return sendJson(res, 404, { error: "toolsets not available" });
    return sendJson(res, 200, { toolsets: listToolsets() });
  }

  /* E26 审批：挂起列表 / 审计 / 统计 / 模式 / 裁决 / 清理 */
  if (pathname.startsWith("/api/approval")) {
    const approval = app.approval;
    if (!approval) return sendJson(res, 404, { error: "approval layer not available" });
    const roomId = url.searchParams.get("session_id") || url.searchParams.get("room_id") || undefined;
    const botId = url.searchParams.get("bot_id") || undefined;

    if (method === "GET" && pathname === "/api/approvals") {
      const all = url.searchParams.get("status") === "all";
      const limit = clamp(qInt(url, "limit", 50), 1, 500);
      const approvals = all ? approval.list({ roomId, limit }) : approval.pending({ roomId, botId, limit });
      return sendJson(res, 200, {
        approvals,
        mode: approval.getMode(roomId || "global"),
        stats: approval.stats(),
      });
    }
    if (method === "GET" && pathname === "/api/approvals/audit") {
      return sendJson(res, 200, { audit: approval.audit({ roomId, limit: clamp(qInt(url, "limit", 100), 1, 1000) }) });
    }
    if (method === "GET" && pathname === "/api/approvals/stats") {
      return sendJson(res, 200, approval.stats());
    }
    if (pathname === "/api/approval/mode" && (method === "GET" || method === "PUT")) {
      if (method === "GET") return sendJson(res, 200, { mode: approval.getMode(roomId || "global") });
      const body = await readJson(req);
      const result = approval.setMode(body.mode, { scopeKey: body.session_id || body.room_id || roomId || "global", by: body.by || "user" });
      return sendJson(res, result.ok === false ? 400 : 200, result);
    }
    if (method === "POST" && pathname === "/api/approvals/clear") {
      const body = await readJson(req);
      return sendJson(res, 200, approval.clearSession({ roomId: body.session_id || body.room_id, botId: body.bot_id }));
    }
    const resolveMatch = pathname.match(ROUTES.approvalResolve);
    if (resolveMatch && method === "POST") {
      const body = await readJson(req);
      const result = approval.resolve(safeDecode(resolveMatch[1]), {
        decision: body.decision,
        scope: body.scope,
        by: body.by || "user",
        reason: body.reason || null,
      });
      return sendJson(res, result.ok ? 200 : 409, result);
    }
    return notFound(res, "approval endpoint not found");
  }

  /* E27 技能：用量遥测 / 守卫扫描 / 提案与策展 */
  if (pathname.startsWith("/api/skills/")) {
    const proposalReview = pathname.match(ROUTES.skillProposalReview);
    const proposalAdopt = pathname.match(ROUTES.skillProposalAdopt);
    const telemetry = app.telemetry;
    const curator = app.curator;

    if (method === "GET" && pathname === "/api/skills/usage") {
      if (!telemetry) return sendJson(res, 404, { error: "skill telemetry not available" });
      return sendJson(res, 200, { usage: telemetry.stats({ sinceDays: clamp(qInt(url, "days", 30), 1, 365) }) });
    }
    if (method === "POST" && pathname === "/api/skills/scan") {
      const mod = await tryImportModule("../skills/guard.js", "skills_guard", app);
      const scanSkillText = pickFunction(mod, ["scanSkillText"]);
      if (!scanSkillText) return sendJson(res, 404, { error: "skill guard not available" });
      const body = await readJson(req);
      const result = scanSkillText(String(body.text || ""), { name: body.name || "skill" });
      return sendJson(res, 200, result);
    }
    if (method === "GET" && pathname === "/api/skills/proposals") {
      if (!curator) return sendJson(res, 404, { error: "skill curator not available" });
      const status = url.searchParams.get("status") || null;
      return sendJson(res, 200, {
        proposals: curator.listProposals({ status, limit: clamp(qInt(url, "limit", 50), 1, 500) }),
        report: curator.report(),
      });
    }
    if (method === "POST" && pathname === "/api/skills/proposals") {
      if (!curator) return sendJson(res, 404, { error: "skill curator not available" });
      const body = await readJson(req);
      try {
        const result = curator.propose({
          title: body.title,
          body: body.body,
          evidence: body.evidence || [],
          roomId: body.room_id || null,
          botId: body.bot_id || null,
          tags: body.tags || [],
        });
        return sendJson(res, 201, result);
      } catch (err) {
        return sendJson(res, 400, { error: errorMessage(err) });
      }
    }
    if (method === "POST" && pathname === "/api/skills/curator/transitions") {
      if (!curator) return sendJson(res, 404, { error: "skill curator not available" });
      const body = await readJson(req).catch(() => ({}));
      return sendJson(res, 200, curator.transitions({
        staleDays: body.stale_days,
        archiveDays: body.archive_days,
      }));
    }
    if (proposalReview && method === "POST") {
      if (!curator) return sendJson(res, 404, { error: "skill curator not available" });
      const body = await readJson(req);
      const result = curator.review(safeDecode(proposalReview[1]), {
        decision: body.decision,
        reason: body.reason || null,
        by: body.by || "user",
      });
      return sendJson(res, result.ok ? 200 : 409, result);
    }
    if (proposalAdopt && method === "POST") {
      if (!curator) return sendJson(res, 404, { error: "skill curator not available" });
      const body = await readJson(req).catch(() => ({}));
      const result = curator.adopt(safeDecode(proposalAdopt[1]), { by: body.by || "user" });
      if (result.ok) {
        try {
          app.skills?.reload?.();
        } catch (err) {
          log.warn("skills reload after adopt failed:", errorMessage(err));
        }
      }
      return sendJson(res, result.ok ? 200 : 409, result);
    }
    return notFound(res, "skills endpoint not found");
  }

  /* E28 持久记忆 */
  if (pathname === "/api/memory" && (method === "GET" || method === "POST")) {
    const memory = app.memory;
    if (!memory) return sendJson(res, 404, { error: "memory layer not available" });
    if (method === "GET") {
      return sendJson(res, 200, {
        entries: memory.list({
          scope: url.searchParams.get("scope") || undefined,
          roomId: url.searchParams.get("session_id") || url.searchParams.get("room_id") || undefined,
          botId: url.searchParams.get("bot_id") || undefined,
          target: url.searchParams.get("target") || undefined,
          limit: clamp(qInt(url, "limit", 100), 1, 500),
        }),
        stats: memory.stats(),
      });
    }
    const body = await readJson(req);
    try {
      const entry = memory.save({
        scope: body.scope,
        roomId: body.session_id || body.room_id,
        botId: body.bot_id,
        target: body.target,
        content: body.content,
        tags: body.tags,
        pinned: body.pinned,
        source: body.source || "user",
      });
      return sendJson(res, 201, { entry });
    } catch (err) {
      return sendJson(res, 400, { error: errorMessage(err) });
    }
  }
  if (method === "GET" && pathname === "/api/memory/search") {
    const memory = app.memory;
    if (!memory) return sendJson(res, 404, { error: "memory layer not available" });
    return sendJson(res, 200, {
      results: memory.search({
        query: url.searchParams.get("q") || "",
        scope: url.searchParams.get("scope") || undefined,
        roomId: url.searchParams.get("session_id") || url.searchParams.get("room_id") || undefined,
        botId: url.searchParams.get("bot_id") || undefined,
        target: url.searchParams.get("target") || undefined,
        limit: clamp(qInt(url, "limit", 10), 1, 100),
      }),
    });
  }
  if (method === "GET" && pathname === "/api/memory/audit") {
    const memory = app.memory;
    if (!memory) return sendJson(res, 404, { error: "memory layer not available" });
    return sendJson(res, 200, { audit: memory.audit({ limit: clamp(qInt(url, "limit", 50), 1, 500) }) });
  }
  const memoryMatch = pathname.match(ROUTES.memoryEntry);
  if (memoryMatch && (method === "DELETE" || method === "PATCH" || method === "PUT")) {
    const memory = app.memory;
    if (!memory) return sendJson(res, 404, { error: "memory layer not available" });
    const id = safeDecode(memoryMatch[1]);
    if (method === "DELETE") {
      return sendJson(res, 200, memory.remove(id, { source: "user", reason: "用户删除" }));
    }
    const body = await readJson(req);
    try {
      const entry = memory.replace(id, {
        content: body.content === undefined ? undefined : String(body.content),
        tags: Array.isArray(body.tags) ? body.tags.map(String) : undefined,
        pinned: body.pinned === undefined ? undefined : Boolean(body.pinned),
        source: body.source || "user",
      });
      return sendJson(res, 200, { entry });
    } catch (err) {
      return sendJson(res, 400, { error: errorMessage(err) });
    }
  }

  /* E25 persisted event replay */
  const threadMatch = pathname.match(ROUTES.threadEvents);
  if (threadMatch && method === "GET") {
    const threadId = safeDecode(threadMatch[1]);
    if (!threadId || threadId.includes("/")) return notFound(res, "not found");
    const afterSeq = Math.max(0, qInt(url, "after_seq", 0));
    const limit = clamp(qInt(url, "limit", 500), 0, 5000);
    const events = listEvents(app, { threadId, afterSeq, limit });
    return sendJson(res, 200, { thread_id: threadId, events });
  }

  /* E26 SSE */
  if (method === "GET" && pathname === "/api/events") {
    return handleSse(app, req, res, url);
  }

  /* diagnostics (extra, AgentFusion-only) */
  if (method === "GET" && pathname === "/api/diagnostics") {
    return sendJson(res, 200, {
      wiring: app.wiring,
      errors: app.errors,
      uptime_ms: Date.now() - app.startedAt,
      requests: app.stats.requests,
      sse_clients: app.sse.size,
      data_root: DATA_ROOT,
      kernel: kernelLabel(),
      version: APP_VERSION,
      log_tail: readTail(80),
    });
  }

  return notFound(res, "not found");
}

/* -------------------------------------------------------------- http layer */

const LOCAL_HOSTS = new Set(["127.0.0.1", "localhost", "[::1]"]);

/**
 * Normalise the desktop gate option (docs/DESKTOP_PROTOCOL.md §4).
 * CLI and test servers omit the token gate but keep the origin checks.
 */
function normalizeDesktopOptions(desktop) {
  if (desktop === undefined || desktop === null || desktop === false) return null;
  const token = desktop?.token;
  if (!isValidToken(token)) {
    throw new Error("desktop mode requires a 64-character lowercase hex token");
  }
  return { token };
}

function createHandler(app) {
  // Desktop mode (spawned by the Go host) vs. CLI/test mode. Non-desktop
  // requests never reach the desktop gate below, so CLI behaviour is unchanged.
  const desktop = app.desktop || null;
  return (req, res) => {
    res.setHeader("X-Content-Type-Options", "nosniff");
    res.setHeader("X-Frame-Options", "DENY");
    res.setHeader("Referrer-Policy", "no-referrer");
    res.setHeader("Content-Security-Policy", [
      "default-src 'none'",
      "base-uri 'none'",
      "form-action 'none'",
      "frame-ancestors 'none'",
    ].join("; "));

    // Match the actual listening port and reject non-local names, including
    // requests routed to loopback through a DNS name controlled by a website.
    const authority = (req.headers.host || "").toLowerCase();
    const port = req.socket.localPort;
    const allowedAuthority = [...LOCAL_HOSTS].some((name) =>
      authority === `${name}:${port}` || (port === 80 && authority === name));
    if (!allowedAuthority) return sendJson(res, 403, { error: "local HTTP host required" });
    const base = new URL(`http://${authority}`);
    let url;
    try {
      url = new URL(req.url || "/", base);
    } catch {
      return sendJson(res, 400, { error: "invalid request URL" });
    }
    if (url.origin !== base.origin) return sendJson(res, 400, { error: "invalid request origin" });
    if ((req.headers.origin && req.headers.origin !== base.origin) ||
        ["cross-site", "same-site"].includes(req.headers["sec-fetch-site"])) {
      return sendJson(res, 403, { error: "same-origin access required" });
    }
    if (desktop) {
      // Desktop mode: the Go client never sends Origin, so any Origin is foreign,
      // and every route (health, SSE, raw bytes, downloads) needs the bearer token.
      if (req.headers.origin) return sendJson(res, 403, { error: "same-origin access required" });
      if (!tokensMatch(desktop.token, bearerToken(req.headers.authorization))) {
        return sendJson(res, 401, { error: "unauthorized" });
      }
    }
    app.stats.requests += 1;
    const method = req.method || "GET";

    if (method === "OPTIONS") {
      sendOptions(res);
      return;
    }

    const started = Date.now();
    const finish = (err) => {
      const ms = Date.now() - started;
      if (err) log.error(`http ${method} ${url.pathname} failed in ${ms}ms:`, errorMessage(err));
      else log.debug(`http ${method} ${url.pathname} ${res.statusCode} ${ms}ms`);
    };

    if (url.pathname.startsWith("/api/")) {
      handleApi(app, req, res, url)
        .then(() => finish(null))
        .catch((err) => {
          finish(err);
          if (!res.headersSent) sendJson(res, statusForError(err, 500), { error: errorMessage(err) });
          else {
            try {
              res.end();
            } catch {
              /* ignore */
            }
          }
        });
      return;
    }

    notFound(res, "not found");
    finish(null);
  };
}

function listenOnce(handler, host, port) {
  const server = http.createServer(handler);
  server.keepAliveTimeout = 30_000;
  server.headersTimeout = 35_000;
  server.on("clientError", (err, socket) => {
    log.debug("client error:", errorMessage(err));
    try {
      if (socket.writable) socket.end("HTTP/1.1 400 Bad Request\r\nConnection: close\r\n\r\n");
    } catch {
      /* ignore */
    }
  });
  return new Promise((resolve, reject) => {
    const onError = (err) => {
      server.removeListener("listening", onListening);
      reject(err);
    };
    const onListening = () => {
      server.removeListener("error", onError);
      resolve(server);
    };
    server.once("error", onError);
    server.once("listening", onListening);
    try {
      server.listen(port, host);
    } catch (err) {
      server.removeListener("error", onError);
      server.removeListener("listening", onListening);
      reject(err);
    }
  }).catch((err) => {
    try {
      server.close();
    } catch {
      /* ignore */
    }
    throw err;
  });
}

async function shutdownServer(app, server) {
  app.closing = true;
  for (const client of Array.from(app.sse)) {
    try {
      client.end();
    } catch {
      /* ignore */
    }
  }
  app.sse.clear();
  await new Promise((resolve) => {
    let settled = false;
    const finish = () => {
      if (settled) return;
      settled = true;
      clearTimeout(timer);
      resolve();
    };
    const timer = setTimeout(() => {
      try {
        server.closeAllConnections?.();
      } catch {
        /* ignore */
      }
      finish();
    }, 1500);
    timer.unref?.();
    try {
      server.close(() => finish());
    } catch {
      finish();
    }
    try {
      server.closeIdleConnections?.();
    } catch {
      /* ignore */
    }
  });
  await disposeApp(app);
}

/**
 * Start the HTTP API (booting the rest of the app unless dependencies are injected).
 *
 * @param {{port?:number, host?:string, app?:object, store?:any, events?:any,
 *          engine?:any, rooms?:any, skills?:any, hooks?:any}} options
 * @returns {Promise<{url:string, port:number, host:string, close:()=>Promise<void>, app:object, server:object}>}
 */
export async function startServer(options = {}) {
  const requestedPort = Number(options.port ?? PORT_DEFAULT);
  const host = options.host || HOST;
  const urlHost = host === "::1" ? "[::1]" : host;
  if (host === "[::1]" || !LOCAL_HOSTS.has(urlHost)) {
    throw new Error("AgentFusion only supports loopback binding (127.0.0.1, localhost, or ::1).");
  }
  if (!Number.isInteger(requestedPort) || requestedPort < 0 || requestedPort > 65535) {
    throw new Error("Invalid AgentFusion listening port.");
  }
  const app = options.app || (await createApp(options));
  app.host = host;
  const handler = createHandler(app);

  let server = null;
  let actualPort = requestedPort;
  let lastError = null;
  for (let attempt = 0; attempt < MAX_PORT_RETRIES && requestedPort + attempt <= 65535; attempt += 1) {
    const candidate = requestedPort + attempt;
    try {
      server = await listenOnce(handler, host, candidate);
      const bound = typeof server.address === "function" ? server.address() : null;
      actualPort = bound && typeof bound === "object" && bound.port ? bound.port : candidate;
      lastError = null;
      break;
    } catch (err) {
      lastError = err;
      const code = err?.code;
      if (code === "EADDRINUSE" || code === "EACCES" || code === "EADDRNOTAVAIL") {
        log.warn(`port ${candidate} unavailable (${code}); trying ${candidate + 1}`);
        continue;
      }
      if (!options.app) await disposeApp(app);
      throw err;
    }
  }
  if (!server) {
    if (!options.app) await disposeApp(app);
    throw lastError || new Error("could not bind an HTTP port");
  }

  app.port = actualPort;
  const url = `http://${urlHost}:${actualPort}`;
  app.url = url;

  let closed = false;
  const close = async () => {
    if (closed) return;
    closed = true;
    await shutdownServer(app, server);
    log.info(`server on ${url} closed`);
  };
  app.close = close;

  log.info(`listening on ${url}`);
  return { url, port: actualPort, host, close, app, server };
}

export default { startServer, createApp };
