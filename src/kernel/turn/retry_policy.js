/**
 * Turn (H-15) — retry classification, event-loop lag monitor, inactivity watchdog.
 *
 * Three independent, runner-agnostic pieces:
 *
 *   classifyError(err, { lag })   → `{ kind, retryAfterMs?, reason }`
 *       kind ∈ fatal | retryable | rate_limited | too_long_retry_after
 *   createEventLoopLagMonitor()   → `{ sample(): number, dispose() }` — how long the
 *       local process stalled recently (perf_hooks.monitorEventLoopDelay when
 *       available, Date.now() drift otherwise).
 *   createInactivityWatchdog({ timeoutMs, onInactivity }) → `{ touch(), dispose(), ... }`
 *       — pure timer: fires once when no `touch()` happened for `timeoutMs`.
 *
 * Classification rules (checked in order):
 *   0. abort-flavoured errors → fatal (the caller asked to stop; never retried)
 *   1. HTTP 429 with `Retry-After` > 60 s → too_long_retry_after (not retryable)
 *   2. HTTP 429 (with or without a short Retry-After) → rate_limited, retryAfterMs
 *      = header value or the backoff hint
 *   3. HTTP 4xx other than 408/429 → fatal (bad request / auth / not found …)
 *   4. time-out flavoured errors (ETIMEDOUT, ESOCKETTIMEDOUT, "timed out",
 *      AbortError from a local timeout, 408, 504) while the local event loop
 *      lagged more than `lagGraceMs` → retryable with reason "local_stall"
 *      (the machine stalled, not the remote — don't blame the provider)
 *   5. network errors (ECONNRESET, ECONNREFUSED, ENOTFOUND, EAI_AGAIN, EPIPE,
 *      EHOSTUNREACH, ENETUNREACH, socket hang up, fetch failed, network) and
 *      408 / 5xx → retryable
 *   6. anything else → fatal, unless the error itself says `retryable === true`.
 *
 * Error shapes understood: Error instances, plain objects with `status`,
 * `statusCode`, `code`, `name`, `message`, `retryable`, `retryAfterMs`
 * (milliseconds, used as-is), `retryAfter` (seconds / HTTP-date); HTTP
 * `Retry-After` headers as number (seconds), numeric string (seconds), or HTTP-date.
 */

import { monitorEventLoopDelay } from "node:perf_hooks";

/** Errors whose Retry-After exceeds this are not worth waiting for. @type {number} */
export const MAX_RETRY_AFTER_MS = 60_000;
/** Local stall longer than this excuses a timeout (Alma's lag grace window). @type {number} */
export const DEFAULT_LAG_GRACE_MS = 2_000;
/** Default inactivity timeout (no stream event for this long → watchdog). @type {number} */
export const DEFAULT_INACTIVITY_TIMEOUT_MS = 90_000;

/** @param {any} value */
function isObject(value) {
  return Boolean(value) && typeof value === "object";
}

/** Collect the textual signals of an error: name, code, message, cause chain. @param {any} err */
function errorText(err) {
  const parts = [];
  let current = err;
  for (let depth = 0; current && depth < 4; depth += 1) {
    if (typeof current === "string") {
      parts.push(current);
      break;
    }
    if (current.name) parts.push(String(current.name));
    if (current.code !== undefined && current.code !== null) parts.push(String(current.code));
    if (current.errno !== undefined && current.errno !== null) parts.push(String(current.errno));
    if (current.syscall) parts.push(String(current.syscall));
    if (current.message) parts.push(String(current.message));
    current = current.cause;
  }
  return parts.join(" ");
}

/** HTTP status from the usual places. @param {any} err */
function httpStatus(err) {
  const candidates = [err?.status, err?.statusCode, err?.httpStatus, isObject(err?.response) ? err.response.status : undefined];
  for (const value of candidates) {
    const numeric = Number(value);
    if (Number.isFinite(numeric) && numeric >= 100 && numeric <= 599) return numeric;
  }
  const text = errorText(err);
  const match = text.match(/\b(?:status|HTTP|error)\D{0,5}([1-5]\d{2})\b/i);
  return match ? Number(match[1]) : null;
}

/**
 * Parse a `Retry-After` value into milliseconds (or null).
 * Accepts seconds (number / numeric string) or an HTTP-date string.
 * @param {number|string|undefined|null} value
 * @returns {number|null}
 */
export function parseRetryAfterMs(value) {
  if (value === undefined || value === null || value === "") return null;
  const numeric = Number(value);
  if (Number.isFinite(numeric)) return numeric < 0 ? null : Math.round(numeric * 1000);
  const asText = String(value).trim();
  const numericText = Number(asText);
  if (Number.isFinite(numericText)) return numericText < 0 ? null : Math.round(numericText * 1000);
  const date = Date.parse(asText);
  if (Number.isFinite(date)) return Math.max(0, date - Date.now());
  return null;
}

/** Look for Retry-After on the error, its headers, or its response. @param {any} err */
function retryAfterMsOf(err) {
  if (!isObject(err)) return null;
  // `retryAfterMs` is already milliseconds; `retryAfter` / the header are seconds or an HTTP-date.
  if (err.retryAfterMs !== undefined && err.retryAfterMs !== null) {
    const direct = Number(err.retryAfterMs);
    if (Number.isFinite(direct) && direct >= 0) return direct;
  }
  const header = parseRetryAfterMs(err.retryAfter);
  if (header !== null) return header;
  const headers = isObject(err.headers) ? err.headers : isObject(err.response?.headers) ? err.response.headers : null;
  if (headers && typeof headers === "object") {
    const lower = {};
    for (const [key, item] of Object.entries(headers)) lower[key.toLowerCase()] = item;
    const fromHeaders = parseRetryAfterMs(lower["retry-after"]);
    if (fromHeaders !== null) return fromHeaders;
  }
  if (typeof err.response?.headers?.get === "function") {
    try {
      const fromGet = parseRetryAfterMs(err.response.headers.get("retry-after"));
      if (fromGet !== null) return fromGet;
    } catch {
      /* ignore malformed headers */
    }
  }
  return null;
}

/** Error names / codes that mean "the caller aborted". @param {any} err */
function isAbort(err) {
  if (!isObject(err)) return false;
  if (err.name === "AbortError" || err.name === "AbortSignal" || err.aborted === true) return true;
  const code = String(err.code ?? "").toUpperCase();
  return code === "ABORT_ERR" || code === "ABORTED";
}

/** Network-ish codes/messages. @param {string} text */
const NETWORK_RE = /\b(ECONNRESET|ECONNREFUSED|ENOTFOUND|EAI_AGAIN|EPIPE|EHOSTUNREACH|ENETUNREACH|ENETDOWN|ETIMEDOUT|ESOCKETTIMEDOUT|ECONNABORTED|UND_ERR_SOCKET|UND_ERR_CONNECT_TIMEOUT|fetch failed|socket hang up|network (?:error|request failed)|connection (?:reset|refused|closed)|getaddrinfo|timed out|timeout|TimeoutError)\b/i;

/** Timeout-ish signals (a subset of NETWORK_RE plus 408 / 504). @param {string} text @param {number|null} status */
function isTimeoutFlavoured(text, status) {
  if (status === 408 || status === 504) return true;
  if (/\b(ETIMEDOUT|ESOCKETTIMEDOUT|UND_ERR_CONNECT_TIMEOUT|UND_ERR_HEADERS_TIMEOUT|UND_ERR_BODY_TIMEOUT)\b/i.test(text)) return true;
  if (/TimeoutError|timed out|timeout/i.test(text)) return true;
  return false;
}

/**
 * Classify an error for retry purposes.
 *
 * @param {any} err
 * @param {{ lagMs?: number, lagGraceMs?: number, maxRetryAfterMs?: number }} [options]
 *   lagMs           measured local event-loop lag (ms) at the time of the error; when omitted
 *                   the caller is expected to pass its monitor's latest sample.
 *   lagGraceMs      lag longer than this excuses timeouts (default 2 000 ms).
 *   maxRetryAfterMs Retry-After longer than this is "too long" (default 60 000 ms).
 * @returns {{ kind: "fatal"|"retryable"|"rate_limited"|"too_long_retry_after", retryAfterMs?: number, reason: string }}
 */
export function classifyError(err, { lagMs = 0, lagGraceMs = DEFAULT_LAG_GRACE_MS, maxRetryAfterMs = MAX_RETRY_AFTER_MS } = {}) {
  if (err === undefined || err === null || err === "") {
    return { kind: "fatal", reason: "unknown" };
  }
  if (isAbort(err)) return { kind: "fatal", reason: "aborted" };

  const status = httpStatus(err);
  const text = errorText(err);
  const retryAfterMs = retryAfterMsOf(err);
  const lag = Number(lagMs) || 0;
  const grace = Number.isFinite(lagGraceMs) && lagGraceMs >= 0 ? lagGraceMs : DEFAULT_LAG_GRACE_MS;

  if (status === 429) {
    if (retryAfterMs !== null && retryAfterMs > maxRetryAfterMs) {
      return { kind: "too_long_retry_after", retryAfterMs, reason: `Retry-After ${Math.round(retryAfterMs / 1000)}s > ${Math.round(maxRetryAfterMs / 1000)}s` };
    }
    return { kind: "rate_limited", ...(retryAfterMs !== null ? { retryAfterMs } : {}), reason: "http_429" };
  }
  if (status !== null && status >= 400 && status < 500 && status !== 408) {
    return { kind: "fatal", reason: `http_${status}` };
  }
  if (isTimeoutFlavoured(text, status)) {
    if (lag > grace) {
      return { kind: "retryable", reason: `local_stall:${Math.round(lag)}ms` };
    }
    return { kind: "retryable", reason: status ? `http_${status}` : "timeout" };
  }
  if (status !== null && status >= 500) {
    return { kind: "retryable", reason: `http_${status}` };
  }
  if (NETWORK_RE.test(text)) {
    return { kind: "retryable", reason: "network" };
  }
  if (isObject(err) && err.retryable === true) {
    return { kind: "retryable", reason: "retryable_flag" };
  }
  return { kind: "fatal", reason: "unclassified" };
}

/** True when `kind` may be retried (rate_limited honours retryAfterMs). @param {{ kind: string }} verdict */
export function isRetryableKind(verdict) {
  return verdict?.kind === "retryable" || verdict?.kind === "rate_limited";
}

/**
 * Local stall measurement. Uses `perf_hooks.monitorEventLoopDelay` when it
 * exists (Node ≥ 11.10) and falls back to `Date.now()` drift of a 1 s
 * interval otherwise. `sample()` returns the recent maximum delay in ms.
 *
 * @param {{ resolutionMs?: number, now?: () => number, perf?: any }} [options]
 * @returns {{ sample(): number, dispose(): void }}
 */
export function createEventLoopLagMonitor({ resolutionMs = 20, now = Date.now, perf = null } = {}) {
  const hooks = perf ?? (typeof monitorEventLoopDelay === "function" ? { monitorEventLoopDelay } : null);
  if (hooks && typeof hooks.monitorEventLoopDelay === "function") {
    const histogram = hooks.monitorEventLoopDelay({ resolution: Math.max(1, resolutionMs) });
    histogram.enable();
    return {
      sample() {
        const max = Number(histogram.max / 1e6);
        histogram.reset();
        return Number.isFinite(max) ? max : 0;
      },
      dispose() {
        try {
          histogram.disable();
        } catch {
          /* already disabled */
        }
      },
    };
  }
  // Fallback: wall-clock drift of a fixed interval.
  let last = now();
  let max = 0;
  const interval = setInterval(() => {
    const current = now();
    const drift = current - last - 1000;
    if (drift > max) max = drift;
    last = current;
  }, 1000);
  if (typeof interval.unref === "function") interval.unref();
  return {
    sample() {
      const value = max;
      max = 0;
      return value;
    },
    dispose() {
      clearInterval(interval);
    },
  };
}

/**
 * Inactivity watchdog: a pure timer that calls `onInactivity()` once when
 * `timeoutMs` elapses without a `touch()`. `start()` is implicit on first
 * touch; `dispose()` cancels. Re-arming after a fire requires `start()`.
 *
 * @param {{ timeoutMs: number, onInactivity: () => void, setTimeout?: Function, clearTimeout?: Function }} options
 * @returns {{ touch(): void, start(): void, dispose(): void, readonly fired: boolean, readonly running: boolean, readonly idleMs: () => number }}
 */
export function createInactivityWatchdog({ timeoutMs, onInactivity, setTimeout: setTimer = setTimeout, clearTimeout: clearTimer = clearTimeout } = {}) {
  const limit = Number.isFinite(timeoutMs) && timeoutMs > 0 ? Math.floor(timeoutMs) : DEFAULT_INACTIVITY_TIMEOUT_MS;
  if (typeof onInactivity !== "function") throw new TypeError("createInactivityWatchdog 需要 onInactivity 回调");
  /** @type {any} */
  let timer = null;
  let lastTouch = 0;
  let fired = false;

  const clear = () => {
    if (timer !== null) {
      clearTimer(timer);
      timer = null;
    }
  };
  const arm = () => {
    clear();
    lastTouch = Date.now();
    timer = setTimer(() => {
      timer = null;
      fired = true;
      try {
        onInactivity();
      } catch {
        /* the consumer's handler must not break the timer */
      }
    }, limit);
    if (timer && typeof timer.unref === "function") timer.unref();
  };

  return {
    /** Signal progress (a stream event, a tool result). Re-arms the timer. */
    touch() {
      if (fired) return;
      arm();
    },
    /** (Re)start monitoring after a fire or before the first touch. */
    start() {
      fired = false;
      arm();
    },
    dispose() {
      clear();
    },
    get fired() {
      return fired;
    },
    get running() {
      return timer !== null;
    },
    idleMs() {
      return lastTouch ? Date.now() - lastTouch : 0;
    },
  };
}

export default { classifyError, isRetryableKind, parseRetryAfterMs, createEventLoopLagMonitor, createInactivityWatchdog, MAX_RETRY_AFTER_MS, DEFAULT_LAG_GRACE_MS, DEFAULT_INACTIVITY_TIMEOUT_MS };
