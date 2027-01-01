#!/usr/bin/env node
/**
 * AgentFusion desktop controlled entry point — the Node side of
 * [docs/DESKTOP_PROTOCOL.md](../../docs/DESKTOP_PROTOCOL.md) v1.
 *
 *   <node> src/desktop/entry.js --data-root <absolute path>
 *
 * The Go host spawns this file and drives it over stdio:
 *
 *   stdin  {"type":"init","protocol":1,"token":"<64 hex>"}  → bootstrap → listen
 *   stdout {"type":"ready","protocol":1,"port":…,"instanceId":…,"version":…,"pid":…}
 *   stdin  {"type":"shutdown"} (or stdin EOF)               → close everything
 *   stdout {"type":"stopped","code":0}                      → exit 0
 *
 * stdout is EXCLUSIVELY the NDJSON control channel: every human/diagnostic log
 * goes to stderr (see the console redirect below, plus `FUSION_VERBOSE`).
 *
 * Provider credentials cross the same channel as `crypto_request` /
 * `crypto_response` frames (contract §8, `./credentials.js`), so `startServer`
 * receives a `providerCrypto` adapter backed by the host's DPAPI.
 *
 * Contract §7 requires that a process which never receives `init` must not
 * create the data directory and must not listen, so `config.js` is imported and
 * `bootstrapEnv()` runs only after `init` has been validated — nothing touches
 * the data root before that point.
 *
 * This file is imported dynamically by nothing: it is a standalone entry point.
 */
import process from "node:process";
import fs from "node:fs";
import path from "node:path";
import util from "node:util";
import { randomUUID } from "node:crypto";
import { fileURLToPath } from "node:url";

import {
  PROTOCOL_VERSION,
  isValidToken,
  createInboundFramer,
  createFrameWriter,
} from "./protocol.js";
import { createCryptoBridge } from "./credentials.js";
import { createModelBridge } from "./model_bridge.js";

const ENTRY_FILE = fileURLToPath(import.meta.url);
const PKG_FILE = path.resolve(path.dirname(ENTRY_FILE), "..", "..", "package.json");

/** `init` must arrive within 10 s of spawn (contract §2). */
const INIT_TIMEOUT_MS = 10_000;

/** Cleanup must finish within 6 s (contract §5.2); the host kills at 8 s. */
const SHUTDOWN_TIMEOUT_MS = 6_000;

/* --------------------------------------------------------------- stderr logs */

/** Log-safe stderr write: a closed stderr must never crash the process. */
function logErr(message) {
  try {
    process.stderr.write(`${message}\n`);
  } catch {
    /* stderr gone — nothing left to report to */
  }
}

/**
 * stdout carries control frames only, so the shared logger's `console.log/info/
 * debug` output (`src/log.js`) is redirected to stderr before any project module
 * is evaluated.
 */
function redirectConsoleToStderr() {
  const toStderr = (...args) => logErr(util.format(...args));
  for (const method of ["log", "info", "debug", "dir", "table", "trace"]) {
    console[method] = toStderr;
  }
}
redirectConsoleToStderr();

function errorMessage(err) {
  if (!err) return "unknown error";
  return String(err.message || err);
}

function errorDetail(err) {
  return String(err?.stack || err?.message || err);
}

function readPackageVersion() {
  try {
    const pkg = JSON.parse(fs.readFileSync(PKG_FILE, "utf8"));
    return String(pkg.version || "0.0.0");
  } catch {
    return "0.0.0";
  }
}

/* ----------------------------------------------------------------- protocol */

const writer = createFrameWriter(process.stdout, { capture: false });
let modelBridge = null;

/**
 * Credential bridge (contract §8). Requests go out on the same frame writer as
 * every other control frame, so stdout stays pure NDJSON and concurrent writes
 * are serialized; the host answers with `crypto_response` frames on stdin.
 */
const cryptoBridge = createCryptoBridge({ send: (frame) => writer.write(frame) });

/** "stopped" | "fatal" once a terminal frame has been written (max one, §2). */
let terminal = null;

/**
 * Write the single terminal frame (if any) and exit. The frame is flushed before
 * `process.exit()` so the host never sees a truncated line.
 */
async function finish(frame, exitCode) {
  if (terminal) return false;
  terminal = frame.type;
  try {
    await writer.write(frame);
  } catch (err) {
    logErr(`[desktop] could not write ${frame.type} frame: ${errorMessage(err)}`);
  }
  process.exit(exitCode);
  return true;
}

/** Emit `fatal{code,message}` (only if no terminal frame was written yet). */
async function fatal(code, message, exitCode) {
  logErr(`[desktop] fatal ${code}: ${message}`);
  if (terminal) return false;
  return finish({ type: "fatal", code, message: String(message) }, exitCode);
}

/* ------------------------------------------------------------------ options */

/**
 * Parse `--data-root <abs>` / `--data-root=<abs>`.
 *
 * Desktop mode pins host and port (contract §1), so port/host overrides and any
 * other unknown argument are rejected as `bad_args`.
 */
export function parseArgs(argv) {
  const args = argv.slice(2);
  let dataRoot = null;
  for (let i = 0; i < args.length; i += 1) {
    const arg = args[i];
    if (arg === "--data-root" || arg === "--data") {
      const value = args[i + 1];
      if (value === undefined || value.startsWith("--")) {
        throw new Error(`${arg} requires a path`);
      }
      dataRoot = value;
      i += 1;
    } else if (arg.startsWith("--data-root=")) {
      dataRoot = arg.slice("--data-root=".length);
      if (!dataRoot) throw new Error("--data-root requires a path");
    } else {
      throw new Error(`unknown argument: ${arg}`);
    }
  }
  if (!dataRoot) throw new Error("--data-root is required");
  if (!path.isAbsolute(dataRoot)) throw new Error(`--data-root must be an absolute path: ${dataRoot}`);
  return { dataRoot };
}

/* --------------------------------------------------------------- lifecycle */

let serverInfo = null;
let shuttingDown = false;
/** True while `init` is awaited; becomes false once the token is accepted. */
let awaitingInit = true;
/** Set when a `shutdown` frame arrives before the server finished starting. */
let deferredShutdown = null;

function disposeManagers() {
  return Promise.all([
    (async () => {
      try {
        const { getPluginManager } = await import("../plugins/index.js");
        await getPluginManager().dispose();
      } catch {
        /* plugin manager never started, or already disposed */
      }
    })(),
    (async () => {
      try {
        const { getMcpManager } = await import("../mcp/index.js");
        await getMcpManager().dispose();
      } catch {
        /* no MCP child processes to reap */
      }
    })(),
  ]);
}

/** Stop accepting connections, end SSE, close the server, reap plugins/MCP. */
async function stopServices() {
  let failed = null;
  if (serverInfo) {
    try {
      await serverInfo.close();
    } catch (err) {
      failed = err;
      logErr(`[desktop] server close failed: ${errorDetail(err)}`);
    }
  }
  await disposeManagers();
  return failed;
}

/**
 * Idempotent shutdown (contract §5): write `stopped` and exit 0 within 6 s.
 * A cleanup error or timeout exits 1 without writing `stopped`.
 */
async function shutdown(reason, exitCode = 0) {
  if (shuttingDown || terminal) return;
  shuttingDown = true;
  logErr(`[desktop] shutting down (${reason})`);
  // No host answer can arrive once we start closing: fail in-flight credential
  // requests so nothing waits on a dead channel (the vault falls back to
  // session-only storage instead of hanging).
  cryptoBridge.dispose(new Error("desktop entry shutting down"));
  modelBridge?.close();
  const timer = setTimeout(() => {
    logErr(`[desktop] cleanup exceeded ${SHUTDOWN_TIMEOUT_MS}ms; exiting`);
    process.exit(1);
  }, SHUTDOWN_TIMEOUT_MS);
  const failed = await stopServices();
  clearTimeout(timer);
  if (failed) process.exit(1);
  await finish({ type: "stopped", code: exitCode }, exitCode);
}

function handleSignal(signal) {
  void shutdown(signal, 0);
}

/* -------------------------------------------------------------------- main */

/** Resolves the `init` wait in `main()`; `null` means "rejected, fatal written". */
let initResolve = () => {};

function onFrame(frame) {
  if (awaitingInit) {
    // `init` must be the very first frame (contract §2/§3.3); anything else is
    // invalid, including a `shutdown` that arrives before the service exists.
    if (frame.type !== "init") {
      void initFailed(`expected init frame, received ${String(frame.type ?? "unknown")}`);
      return;
    }
    if (frame.protocol !== PROTOCOL_VERSION) {
      void initFailed(`unsupported protocol version: ${String(frame.protocol)}`);
      return;
    }
    if (!isValidToken(frame.token)) {
      void initFailed("init frame carries an invalid token");
      return;
    }
    if (frame.modelTransport !== undefined) {
      if (frame.modelTransport !== "go-v1") {
        void initFailed("unsupported desktop model transport");
        return;
      }
      modelBridge = createModelBridge((part) => writer.write(part));
    }
    awaitingInit = false;
    initResolve(frame.token);
    return;
  }
  if (cryptoBridge.handleFrame(frame)) return;
  if (modelBridge?.handleFrame(frame)) return;
  if (frame.type === "init") {
    // The token is accepted exactly once; a repeat is a protocol error (§2).
    void fatal("protocol_error", "duplicate init frame", 1);
    return;
  }
  if (frame.type === "shutdown") {
    if (serverInfo) void shutdown("shutdown frame", 0);
    else deferredShutdown = "shutdown frame";
    return;
  }
  // Unknown frame types are ignored so the protocol can grow (contract §2).
  logErr(`[desktop] ignoring unknown frame type: ${String(frame.type ?? "unknown")}`);
}

function initFailed(message) {
  const pending = fatal("bad_init", message, 2);
  initResolve(null);
  return pending;
}

function onProtocolError({ code, message }) {
  if (awaitingInit) {
    void fatal(code, message, 2).then(() => initResolve(null));
    return;
  }
  void fatal(code, message, 1);
}

async function main() {
  let dataRoot;
  try {
    ({ dataRoot } = parseArgs(process.argv));
  } catch (err) {
    await fatal("bad_args", errorMessage(err), 2);
    return;
  }

  // DATA_ROOT is read when `config.js` is evaluated, so this must be set first.
  process.env.FUSION_DATA_ROOT = dataRoot;
  logErr(`[desktop] starting (pid ${process.pid}, node ${process.version})`);
  logErr(`[desktop] data root: ${dataRoot}`);

  process.on("SIGINT", () => handleSignal("SIGINT"));
  process.on("SIGTERM", () => handleSignal("SIGTERM"));
  if (process.platform !== "win32") process.on("SIGHUP", () => handleSignal("SIGHUP")); // Windows closes the console instead
  process.on("uncaughtException", (err) => {
    if (err?.code === "EPIPE") return; // parent closed a pipe while we exit
    logErr(`[desktop] uncaughtException: ${errorDetail(err)}`);
    void fatal("internal_error", errorMessage(err), 1);
  });
  process.on("unhandledRejection", (reason) => {
    logErr(`[desktop] unhandledRejection: ${errorDetail(reason)}`);
    void fatal("internal_error", errorMessage(reason), 1);
  });
  process.stdout.on("error", (err) => {
    if (err?.code === "EPIPE") process.exit(1);
  });
  process.stderr.on("error", () => {
    /* nothing sensible left to do */
  });

  /* --- 1. read the init frame (stdin EOF is fatal here, contract §3.3) --- */
  const initPromise = new Promise((resolve) => {
    initResolve = resolve;
  });
  const framer = createInboundFramer({ onFrame, onError: onProtocolError });
  const initTimer = setTimeout(() => {
    if (!awaitingInit) return;
    void initFailed(`no init frame within ${INIT_TIMEOUT_MS}ms`);
  }, INIT_TIMEOUT_MS);

  const onStdinClosed = () => {
    if (awaitingInit) {
      void initFailed("stdin closed before init frame");
      return;
    }
    if (serverInfo) void shutdown("stdin EOF", 0);
    else deferredShutdown = "stdin EOF";
  };
  process.stdin.on("data", (chunk) => framer.push(chunk));
  process.stdin.on("end", onStdinClosed);
  process.stdin.on("close", onStdinClosed);
  process.stdin.on("error", (err) => logErr(`[desktop] stdin error: ${errorMessage(err)}`));
  process.stdin.resume();

  const token = await initPromise;
  clearTimeout(initTimer);
  if (!token) return; // a fatal frame is already being written

  /* --- 2. environment bootstrap, then start the loopback service --- */
  try {
    const config = await import("../config.js");
    config.bootstrapEnv();
  } catch (err) {
    await fatal("bootstrap_failed", errorMessage(err), 2);
    return;
  }

  let startServer;
  try {
    ({ startServer } = await import("../api/server.js"));
  } catch (err) {
    await fatal("internal_error", errorMessage(err), 1);
    return;
  }

  try {
    serverInfo = await startServer({
      host: "127.0.0.1",
      port: 0,
      desktop: { token },
      modelBridge,
      providerCrypto: cryptoBridge.providerCrypto,
    });
  } catch (err) {
    const code = err?.code === "EADDRINUSE" || err?.code === "EACCES" || err?.code === "EADDRNOTAVAIL"
      ? "listen_failed"
      : "internal_error";
    await fatal(code, errorMessage(err), 1);
    return;
  }

  /* --- 3. hand over the actual port/instance and keep reading frames --- */
  if (modelBridge && serverInfo.app?.engine?.modelTransport !== "go") {
    await fatal("internal_error", "desktop model transport unavailable", 1);
    return;
  }
  const port = Number(serverInfo.port);
  if (!Number.isInteger(port) || port < 1 || port > 65535) {
    await fatal("listen_failed", `invalid listening port: ${String(serverInfo.port)}`, 1);
    return;
  }
  await writer.write({
    type: "ready",
    protocol: PROTOCOL_VERSION,
    port,
    instanceId: randomUUID(),
    ...(modelBridge ? { modelTransport: "go-v1" } : {}),
    version: readPackageVersion(),
    pid: process.pid,
  });
  logErr(`[desktop] ready on 127.0.0.1:${port}`);

  if (deferredShutdown) {
    void shutdown(deferredShutdown, 0);
    return;
  }
  // Stay alive until a shutdown frame, stdin EOF or a signal arrives.
}

main().catch((err) => {
  logErr(`[desktop] fatal internal_error: ${errorDetail(err)}`);
  void fatal("internal_error", errorMessage(err), 1);
});

export { ENTRY_FILE };
