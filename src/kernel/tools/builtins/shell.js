/**
 * Builtin `bash` / `powershell` tools (P6) — run a shell command as a child
 * process, merge stdout + stderr, cap the output and kill the process tree on
 * timeout or abort.
 *
 * Deliberately no approval logic here: approvals belong to the guard /
 * `ToolExecutor` pipeline, never to the tool itself.
 *
 * Contract: docs/KERNEL_P6_CONTRACT.md §M.
 *
 * @typedef {import("../../contracts.js").KernelToolDef} KernelToolDef
 * @typedef {import("../../contracts.js").KernelToolContext} KernelToolContext
 */
import { spawn } from "node:child_process";
import fs from "node:fs";
import path from "node:path";

import { LIMITS, abortedResult, argString, errorResult, isAborted, textResult } from "./shared.js";

const IS_WINDOWS = process.platform === "win32";

/* --------------------------------------------------------- exe resolution */

/**
 * Per-process resolution memo. `resolveBashShell` / `resolvePowerShell` are on
 * the hot path of every `bash` / `powershell` execute, and a single resolution
 * costs ~300 synchronous `statSync` calls on Windows (PATH dirs × PATHEXT
 * variants). `null` / `undefined` are meaningful cache states ("not resolved
 * yet"), so bash uses `null` and powershell uses `undefined` as its sentinel —
 * powershell's cached value may itself be `null` (non-Windows / not installed).
 */
let bashShellCache = null;
let powerShellCache;

/**
 * Look an executable up on PATH (tries the name as given plus PATHEXT on
 * Windows). Returns the absolute path or `null`.
 *
 * @param {string} name
 * @param {NodeJS.ProcessEnv} [env]
 * @returns {string|null}
 */
export function findExecutable(name, env = process.env) {
  if (!name) return null;
  if (path.isAbsolute(name)) return isFile(name) ? name : null;

  const dirs = String(env.PATH || env.Path || "")
    .split(path.delimiter)
    .filter(Boolean);
  /** @type {string[]} */
  const names = [name];
  if (IS_WINDOWS) {
    const exts = String(env.PATHEXT || ".EXE;.CMD;.BAT;.COM")
      .split(";")
      .map((ext) => ext.trim())
      .filter(Boolean);
    for (const ext of exts) names.push(`${name}${ext.toLowerCase()}`, `${name}${ext.toUpperCase()}`);
  }
  for (const dir of dirs) {
    for (const candidate of names) {
      const full = path.join(dir, candidate);
      if (isFile(full)) return full;
    }
  }
  return null;
}

function isFile(candidate) {
  try {
    return fs.statSync(candidate).isFile();
  } catch {
    return false;
  }
}

/** Candidate paths of a well-known executable (install locations first). */
function findFirstExecutable(candidates, pathName, env = process.env) {
  for (const candidate of candidates) {
    if (candidate && isFile(candidate)) return candidate;
  }
  return pathName ? findExecutable(pathName, env) : null;
}

/**
 * Resolve the shell used by the `bash` tool.
 *
 * Windows: `bash.exe` when one is installed (Git for Windows on PATH or in its
 * default install locations), otherwise `cmd.exe /d /s /c`.
 * POSIX: `$SHELL -c`, falling back to `/bin/sh -c`.
 *
 * Memoized per process: the resolution probes every PATH directory × every
 * name variant (~300 `statSync` calls on Windows), and the install layout does
 * not change while the process runs. Tests that mutate `PATH` between calls
 * must call {@link resetResolvedShells} first.
 *
 * @returns {{ file: string, args: string[], kind: "bash"|"cmd"|"sh" }}
 */
export function resolveBashShell() {
  if (bashShellCache) return bashShellCache;
  const resolved = computeBashShell();
  // Frozen because the object is shared by every subsequent caller.
  bashShellCache = Object.freeze({ ...resolved, args: Object.freeze([...resolved.args]) });
  return bashShellCache;
}

/** Drop the memoized shell resolutions so the next call re-probes (test hook). */
export function resetResolvedShells() {
  bashShellCache = null;
  powerShellCache = undefined;
}

/** @returns {{ file: string, args: string[], kind: "bash"|"cmd"|"sh" }} */
function computeBashShell() {
  if (IS_WINDOWS) {
    // P6: no hardcoded C: fallbacks (cdrive audit) — the standard install
    // locations are only probed when Windows actually reports them.
    const programFiles = process.env.ProgramFiles || "";
    const programFilesX86 = process.env["ProgramFiles(x86)"] || "";
    const localAppData = process.env.LOCALAPPDATA || "";
    // A custom Git install normally adds only its cmd directory to PATH.
    // System32/bash.exe and WindowsApps/bash.exe are WSL launchers.
    const git = findExecutable("git.exe");
    const gitBash = git ? path.resolve(path.dirname(git), "..", "bin", "bash.exe") : "";
    const bash = findFirstExecutable(
      [
        programFiles ? path.join(programFiles, "Git", "bin", "bash.exe") : "",
        programFiles ? path.join(programFiles, "Git", "usr", "bin", "bash.exe") : "",
        programFilesX86 ? path.join(programFilesX86, "Git", "bin", "bash.exe") : "",
        localAppData ? path.join(localAppData, "Programs", "Git", "bin", "bash.exe") : "",
        gitBash,
      ],
      "bash.exe",
    );
    if (bash && !["system32", "windowsapps"].includes(path.basename(path.dirname(bash)).toLowerCase())) {
      return { file: bash, args: ["-c"], kind: "bash" };
    }
    const comspec = process.env.ComSpec || "cmd.exe";
    return { file: comspec, args: ["/d", "/s", "/c"], kind: "cmd" };
  }
  const shell = process.env.SHELL && isFile(process.env.SHELL) ? process.env.SHELL : "/bin/sh";
  return { file: shell, args: ["-c"], kind: "sh" };
}

/**
 * Resolve the `powershell.exe` used by the `powershell` tool.
 * Memoized per process — see {@link resolveBashShell}.
 * @returns {string|null}
 */
export function resolvePowerShell() {
  if (powerShellCache !== undefined) return powerShellCache;
  powerShellCache = computePowerShell();
  return powerShellCache;
}

/** @returns {string|null} */
function computePowerShell() {
  if (!IS_WINDOWS) return null;
  const systemRoot = process.env.SystemRoot || process.env.SYSTEMROOT || "";
  return findFirstExecutable(
    [systemRoot ? path.join(systemRoot, "System32", "WindowsPowerShell", "v1.0", "powershell.exe") : ""],
    "powershell.exe",
  );
}

/* ------------------------------------------------------------- execution */

/**
 * Kill a child process and everything it spawned.
 *
 * On Windows `taskkill /T /F` runs BEFORE `child.kill()`: killing the shell
 * first would orphan its grandchildren (a still-running `node` keeps the stdio
 * pipes open and the caller would wait for it). `onDone` fires once the tree
 * is gone.
 *
 * @param {import("node:child_process").ChildProcess} child
 * @param {() => void} [onDone]
 */
function killTree(child, onDone) {
  let settled = false;
  const finish = () => {
    if (settled) return;
    settled = true;
    try {
      child.kill("SIGKILL");
    } catch {
      /* already gone */
    }
    onDone?.();
  };
  if (!child || child.exitCode !== null || child.signalCode !== null) {
    finish();
    return;
  }
  if (IS_WINDOWS && child.pid) {
    try {
      const taskkill = spawn("taskkill", ["/pid", String(child.pid), "/T", "/F"], {
        windowsHide: true,
        stdio: "ignore",
      });
      taskkill.on("error", finish);
      taskkill.on("close", finish);
      // Never leave the caller hanging on a taskkill that never reports back.
      const guard = setTimeout(finish, 5000);
      guard.unref?.();
      return;
    } catch {
      /* fall through to child.kill */
    }
  }
  finish();
}

/**
 * Run one command and resolve with everything the caller needs, never reject.
 *
 * @param {object} options
 * @param {string} options.file
 * @param {string[]} options.args
 * @param {string} options.command           Already-quoted-free command text.
 * @param {string} options.cwd
 * @param {number} options.timeoutMs         0 / negative = no timeout.
 * @param {AbortSignal|undefined} options.signal
 * @param {number} options.maxOutputChars
 * @returns {Promise<{ output: string, exitCode: number|null, signalName: string|null, timedOut: boolean, aborted: boolean, truncated: boolean, spawnError: string|null, durationMs: number }>}
 */
export function runShellCommand({ file, args, command, cwd, timeoutMs, signal, maxOutputChars }) {
  return new Promise((resolve) => {
    const started = Date.now();
    /** @type {import("node:child_process").ChildProcessWithoutNullStreams|undefined} */
    let child;
    let output = "";
    let truncated = false;
    let timedOut = false;
    let aborted = false;
    let settled = false;
    /** @type {NodeJS.Timeout|null} */
    let timer = null;

    const finish = (exitCode, signalName, spawnError = null) => {
      if (settled) return;
      settled = true;
      if (timer) clearTimeout(timer);
      signal?.removeEventListener("abort", onAbort);
      resolve({
        output,
        exitCode: typeof exitCode === "number" ? exitCode : null,
        signalName: signalName || null,
        timedOut,
        aborted,
        truncated,
        spawnError,
        durationMs: Date.now() - started,
      });
    };

    /**
     * Kill the tree and resolve shortly after, without waiting for a leaked
     * grandchild to release the stdio pipes.
     */
    const terminate = () => {
      killTree(child, () => {
        const grace = setTimeout(() => finish(child?.exitCode ?? null, child?.signalCode ?? null), 200);
        grace.unref?.();
      });
    };

    const onAbort = () => {
      aborted = true;
      terminate();
    };

    const append = (chunk) => {
      if (truncated) return;
      const room = maxOutputChars - output.length;
      if (room <= 0) {
        truncated = true;
        return;
      }
      if (chunk.length > room) {
        output += chunk.slice(0, room);
        truncated = true;
        return;
      }
      output += chunk;
    };

    try {
      child = spawn(file, [...args, command], {
        cwd,
        env: process.env,
        windowsHide: true,
        stdio: ["ignore", "pipe", "pipe"],
      });
    } catch (err) {
      finish(null, null, err?.message || String(err));
      return;
    }

    child.stdout?.setEncoding("utf8");
    child.stderr?.setEncoding("utf8");
    child.stdout?.on("data", append);
    child.stderr?.on("data", append);

    if (timeoutMs > 0) {
      timer = setTimeout(() => {
        timedOut = true;
        terminate();
      }, timeoutMs);
      timer.unref?.();
    }

    if (signal) {
      if (signal.aborted) {
        onAbort();
      } else {
        signal.addEventListener("abort", onAbort, { once: true });
      }
    }

    child.on("error", (err) => {
      append(`\n[无法执行命令：${err?.message || err}]`);
      finish(null, null, err?.message || String(err));
    });
    child.on("close", (code, signalName) => finish(code, signalName));
  });
}

/* ------------------------------------------------------------------ tools */

/**
 * @param {string} cwd
 * @param {{
 *   defaultTimeoutSeconds?: number,
 *   maxOutputChars?: number,
 *   bashPath?: string,
 *   powershellPath?: string,
 * }} [options]
 */
export function createBashTool(cwd, options = {}) {
  const defaultCwd = cwd || process.cwd();
  const maxOutputChars = options.maxOutputChars ?? LIMITS.shellOutputChars;
  const defaultTimeoutSeconds = options.defaultTimeoutSeconds ?? 0;

  return {
    name: "bash",
    label: "bash",
    description: `Run in the working directory (Windows uses Git Bash or cmd.exe). Returns combined output up to ${maxOutputChars} chars. Nonzero exit is an error.`,
    parameters: {
      type: "object",
      additionalProperties: false,
      properties: {
        command: { type: "string", pattern: "\\S", description: "Shell command to execute" },
        timeout: { type: "number", exclusiveMinimum: 0, description: "Seconds until process tree termination" },
      },
      required: ["command"],
    },
    readOnly: false,
    concurrency: "exclusive",
    source: "builtin",
    async execute(args, ctx) {
      const signal = ctx?.signal;
      if (isAborted(signal)) return abortedResult();

      const command = argString(args, "command");
      if (command === null || !command.trim()) return errorResult("bash 需要 command 参数（要执行的命令）。");

      const timeout = resolveTimeout(args, defaultTimeoutSeconds);
      if ("error" in timeout) return errorResult(timeout.error);

      const shell = options.bashPath
        ? { file: options.bashPath, args: ["-c"], kind: "bash" }
        : resolveBashShell();
      const workdir = resolveWorkdir(defaultCwd, ctx);
      if ("error" in workdir) return errorResult(workdir.error);

      const result = await runShellCommand({
        file: shell.file,
        args: shell.args,
        command,
        cwd: workdir.cwd,
        timeoutMs: timeout.seconds > 0 ? Math.round(timeout.seconds * 1000) : 0,
        signal,
        maxOutputChars,
      });

      return formatShellResult(result, {
        tool: "bash",
        timeoutSeconds: timeout.seconds,
        shell: path.basename(shell.file),
        cwd: workdir.cwd,
        maxOutputChars,
      });
    },
  };
}

/**
 * @param {string} cwd
 * @param {{
 *   defaultTimeoutSeconds?: number,
 *   maxOutputChars?: number,
 *   powershellPath?: string,
 * }} [options]
 */
export function createPowerShellTool(cwd, options = {}) {
  const defaultCwd = cwd || process.cwd();
  const maxOutputChars = options.maxOutputChars ?? LIMITS.shellOutputChars;
  const defaultTimeoutSeconds = options.defaultTimeoutSeconds ?? 0;

  return {
    name: "powershell",
    label: "powershell",
    description: `Run Windows PowerShell in the working directory. Returns combined output up to ${maxOutputChars} chars. Nonzero exit is an error.`,
    parameters: {
      type: "object",
      additionalProperties: false,
      properties: {
        command: { type: "string", pattern: "\\S", description: "PowerShell command to execute" },
        timeout: { type: "number", exclusiveMinimum: 0, description: "Seconds until process tree termination" },
      },
      required: ["command"],
    },
    readOnly: false,
    concurrency: "exclusive",
    source: "builtin",
    async execute(args, ctx) {
      const signal = ctx?.signal;
      if (isAborted(signal)) return abortedResult();

      if (!IS_WINDOWS) {
        return errorResult(`powershell 工具仅在 Windows 上可用（当前平台：${process.platform}）；请改用 bash。`);
      }

      const command = argString(args, "command");
      if (command === null || !command.trim()) return errorResult("powershell 需要 command 参数（要执行的命令）。");

      const timeout = resolveTimeout(args, defaultTimeoutSeconds);
      if ("error" in timeout) return errorResult(timeout.error);

      const exe = options.powershellPath || resolvePowerShell();
      if (!exe || !isFile(exe)) {
        return errorResult("未找到 powershell.exe（Windows PowerShell 未安装或不在 PATH 中）。");
      }

      const workdir = resolveWorkdir(defaultCwd, ctx);
      if ("error" in workdir) return errorResult(workdir.error);

      // Force UTF-8 on the redirected output stream so non-ASCII text survives.
      const wrapped = `$OutputEncoding = [System.Text.Encoding]::UTF8; try { [Console]::OutputEncoding = [System.Text.Encoding]::UTF8 } catch {}\n${command}`;
      const result = await runShellCommand({
        file: exe,
        args: ["-NoProfile", "-NonInteractive", "-Command"],
        command: wrapped,
        cwd: workdir.cwd,
        timeoutMs: timeout.seconds > 0 ? Math.round(timeout.seconds * 1000) : 0,
        signal,
        maxOutputChars,
      });

      return formatShellResult(result, {
        tool: "powershell",
        timeoutSeconds: timeout.seconds,
        shell: path.basename(exe),
        cwd: workdir.cwd,
        maxOutputChars,
      });
    },
  };
}

/* ---------------------------------------------------------------- helpers */

/** Validate the optional `timeout` argument (seconds). */
function resolveTimeout(args, fallbackSeconds) {
  const raw = args?.timeout;
  if (raw === undefined || raw === null || raw === "") return { seconds: Math.max(0, Number(fallbackSeconds) || 0) };
  const value = typeof raw === "number" ? raw : typeof raw === "string" ? Number(raw) : Number.NaN;
  if (!Number.isFinite(value) || value <= 0) {
    return { error: "timeout 必须是正数（单位：秒）。" };
  }
  return { seconds: value };
}

/** The working directory of a shell call; must exist. */
function resolveWorkdir(defaultCwd, ctx) {
  const ctxCwd = typeof ctx?.cwd === "string" && ctx.cwd.trim() ? ctx.cwd : "";
  const cwd = path.resolve(ctxCwd || defaultCwd || process.cwd());
  try {
    if (!fs.statSync(cwd).isDirectory()) return { error: `工作目录不是目录：${cwd}` };
  } catch {
    return { error: `工作目录不存在：${cwd}` };
  }
  return { cwd };
}

/**
 * Turn the raw process result into a {@link KernelToolReturn}.
 * Non-zero exit / timeout / abort -> `isError: true`, output always kept.
 */
function formatShellResult(result, { tool, timeoutSeconds, shell, cwd, maxOutputChars }) {
  let body = result.output;
  if (!body.trim()) body = "（无输出）";
  if (result.truncated) {
    body += `\n\n[输出被截断：仅保留前 ${maxOutputChars} 个字符]`;
  }
  if (result.spawnError) {
    return errorResult(`${tool} 无法启动 ${shell}：${result.spawnError}`, {
      details: { exitCode: null, truncated: result.truncated, shell, cwd },
    });
  }
  if (result.aborted) {
    return errorResult(`已中止\n${body}`, {
      details: { exitCode: result.exitCode, aborted: true, truncated: result.truncated, shell, cwd },
    });
  }
  if (result.timedOut) {
    const shown = timeoutSeconds > 0 ? `${timeoutSeconds} 秒` : "超时";
    return errorResult(`命令超时（${shown}），已终止进程树\n${body}`, {
      details: { exitCode: result.exitCode, timedOut: true, truncated: result.truncated, shell, cwd },
    });
  }
  if (result.exitCode !== 0) {
    const codeText = result.exitCode === null ? "未知" : String(result.exitCode);
    return errorResult(`${body}\n\n[退出码 ${codeText}]`, {
      details: {
        exitCode: result.exitCode,
        signal: result.signalName,
        truncated: result.truncated,
        durationMs: result.durationMs,
        shell,
        cwd,
      },
    });
  }
  return textResult(body, {
    details: { exitCode: 0, truncated: result.truncated, durationMs: result.durationMs, shell, cwd },
  });
}
