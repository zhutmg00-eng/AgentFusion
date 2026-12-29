// Minimal NODE-side implementation of docs/DESKTOP_PROTOCOL.md used by the Go
// host tests. It is deliberately standalone: it imports nothing from src/ so
// the Go lane can be tested before/without the Node desktop entry lands.
//
// This file is ESM because the nearest package.json (the repository root) sets
// "type": "module".
import process from "node:process";

export const MAX_IN = 64 * 1024;
const TOKEN_RE = /^[0-9a-f]{64}$/;

export function writeFrame(frame) {
  process.stdout.write(JSON.stringify(frame) + "\n");
}

export function exitAfterFlush(code) {
  process.exitCode = code;
  // The callback of a write is queued behind every earlier write, so stdout is
  // drained before the process goes away.
  process.stdout.write("", () => process.exit(code));
}

export function fatal(code, message, exit = 1) {
  writeFrame({ type: "fatal", code, message });
  exitAfterFlush(exit);
}

export function stopped(code = 0) {
  writeFrame({ type: "stopped", code });
  exitAfterFlush(code);
}

// run() implements the §3 state machine: read init, then answer shutdown/EOF.
export function run({ onInit, onShutdown, onEof, rejectInit = false } = {}) {
  let buffer = "";
  let initialized = false;

  const handle = (frame) => {
    if (frame.type === "init") {
      if (initialized) return fatal("protocol_error", "重复的 init 帧", 2);
      if (rejectInit || frame.protocol !== 1 || !TOKEN_RE.test(String(frame.token ?? ""))) {
        return fatal("bad_init", "init 帧无效", 2);
      }
      initialized = true;
      if (onInit) onInit(frame);
      return;
    }
    if (frame.type === "shutdown") {
      if (onShutdown) onShutdown(frame);
      return;
    }
    // Unknown frame types are ignored (protocol §2).
  };

  process.stdin.setEncoding("utf8");
  process.stdin.on("data", (chunk) => {
    buffer += chunk;
    for (;;) {
      const idx = buffer.indexOf("\n");
      if (idx < 0) break;
      const line = buffer.slice(0, idx);
      buffer = buffer.slice(idx + 1);
      if (!line.trim()) continue;
      let frame;
      try {
        frame = JSON.parse(line);
      } catch {
        return fatal("protocol_error", "帧不是合法的 JSON", 2);
      }
      if (typeof frame?.type !== "string") return fatal("protocol_error", "帧缺少 type", 2);
      handle(frame);
    }
    if (buffer.length > MAX_IN) fatal("protocol_error", "帧超过 64 KiB", 2);
  });
  process.stdin.on("end", () => {
    if (onEof) return onEof();
    stopped(0);
  });
}

export function dataRootArgv() {
  const argv = process.argv.slice(2);
  const i = argv.indexOf("--data-root");
  return i >= 0 ? argv[i + 1] : "";
}
