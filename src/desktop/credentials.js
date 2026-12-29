/**
 * Desktop credential bridge — the Node half of the DPAPI request/response
 * channel defined in [docs/DESKTOP_PROTOCOL.md](../../docs/DESKTOP_PROTOCOL.md) §8.
 *
 * Desktop mode has no Electron `safeStorage`, so `src/provider_credentials.js`
 * gets its `crypto` adapter from here: every `encrypt`/`decrypt` becomes a
 * `crypto_request` frame on the stdout control channel and the answer comes back
 * as a `crypto_response` frame on stdin (written by the Go host).
 *
 *   node → host  {"type":"crypto_request","id":1,"op":"encrypt","data":"<base64>"}
 *   host → node  {"type":"crypto_response","id":1,"ok":true,"data":"<base64>"}
 *   host → node  {"type":"crypto_response","id":1,"ok":false,"error":"unavailable"}
 *
 * Rules honoured here (§8):
 *   - `id` starts at 1 and increases monotonically per process; several requests
 *     may be in flight at once and responses are matched by id, in any order.
 *   - 5 s without a response is a failure. The rejection is what makes the vault
 *     fall back to session-only storage — plaintext never goes to disk.
 *   - Error messages only ever name the operation and the host error code, never
 *     the plaintext and never the ciphertext.
 *
 * Kept dependency-free (node builtins only) so it can be unit tested without
 * spawning anything.
 */

/** Node → host frame type for a protection request. */
export const CRYPTO_REQUEST_TYPE = "crypto_request";

/** Host → node frame type carrying the answer. */
export const CRYPTO_RESPONSE_TYPE = "crypto_response";

/** §8.1: a request unanswered after 5 s is treated as failed. */
export const DEFAULT_CRYPTO_TIMEOUT_MS = 5_000;

/** §8.2: the decoded `data` payload may not exceed 64 KiB. */
export const MAX_CRYPTO_BYTES = 64 * 1024;

/** Host error codes from §8. */
export const CRYPTO_ERROR_CODES = Object.freeze(["unavailable", "invalid", "failed"]);

function describeCode(code) {
  if (typeof code === "string" && CRYPTO_ERROR_CODES.includes(code)) return code;
  return "invalid";
}

/**
 * Build the credential bridge.
 *
 * @param {{ send: (frame: object) => (void | Promise<void>), timeoutMs?: number }} options
 *   `send` writes one control frame to stdout (usually `writer.write` from
 *   `src/desktop/protocol.js`); it may return a promise.
 * @returns {{
 *   providerCrypto: { encrypt: (text: string) => Promise<string>, decrypt: (stored: string) => Promise<string> },
 *   handleFrame: (frame: object) => boolean,
 *   dispose: (err?: unknown) => void,
 *   pending: number,
 * }}
 */
export function createCryptoBridge({ send, timeoutMs = DEFAULT_CRYPTO_TIMEOUT_MS } = {}) {
  if (typeof send !== "function") {
    throw new TypeError("createCryptoBridge requires a send(frame) function");
  }
  const timeout = Number.isFinite(timeoutMs) && timeoutMs > 0 ? timeoutMs : DEFAULT_CRYPTO_TIMEOUT_MS;

  let nextId = 1;
  /** First dispose reason; once set every new request fails immediately. */
  let disposed = null;
  /** id → { op, resolve, reject, timer } for requests still awaiting a response. */
  const pending = new Map();

  function fail(id, error) {
    const entry = pending.get(id);
    if (!entry) return;
    pending.delete(id);
    clearTimeout(entry.timer);
    entry.reject(error);
  }

  function request(op, data) {
    if (disposed) return Promise.reject(disposed);
    const id = nextId;
    nextId += 1;
    return new Promise((resolve, reject) => {
      const timer = setTimeout(() => {
        fail(id, new Error(`crypto bridge: ${op} timed out after ${timeout}ms`));
      }, timeout);
      timer.unref?.();
      pending.set(id, { op, resolve, reject, timer });
      try {
        const written = send({ type: CRYPTO_REQUEST_TYPE, id, op, data });
        if (written && typeof written.then === "function") {
          written.then(undefined, () => {
            fail(id, new Error(`crypto bridge: could not send ${op} request`));
          });
        }
      } catch {
        fail(id, new Error(`crypto bridge: could not send ${op} request`));
      }
    });
  }

  /** `providerCrypto`: the adapter `src/provider_credentials.js` expects. */
  const providerCrypto = {
    /**
     * Protect `text`. Resolves with the host's `data` string (base64 ciphertext)
     * unchanged — the vault stores that string verbatim.
     */
    async encrypt(text) {
      if (typeof text !== "string") {
        throw new TypeError("crypto bridge: encrypt requires a string");
      }
      const raw = Buffer.from(text, "utf8");
      if (raw.length > MAX_CRYPTO_BYTES) {
        throw new Error(`crypto bridge: credential exceeds ${MAX_CRYPTO_BYTES} bytes`);
      }
      const sealed = await request("encrypt", raw.toString("base64"));
      if (typeof sealed !== "string" || !sealed) {
        throw new Error("crypto bridge: host returned an empty ciphertext");
      }
      return sealed;
    },
    /**
     * Unprotect the stored string. It is sent verbatim as `data`; the response
     * `data` is base64 decoded back to UTF-8 text.
     */
    async decrypt(stored) {
      if (typeof stored !== "string" || !stored) {
        throw new Error("crypto bridge: no stored credential to decrypt");
      }
      if (Buffer.from(stored, "base64").length > MAX_CRYPTO_BYTES) {
        throw new Error(`crypto bridge: stored credential exceeds ${MAX_CRYPTO_BYTES} bytes`);
      }
      const plain = await request("decrypt", stored);
      if (typeof plain !== "string") {
        throw new Error("crypto bridge: host returned a malformed decrypted payload");
      }
      return Buffer.from(plain, "base64").toString("utf8");
    },
  };

  /**
   * Dispatch one inbound frame. Only `crypto_response` is consumed; everything
   * else is left to the protocol layer (returns false). Unknown ids and
   * malformed responses are dropped without logging their payload.
   */
  function handleFrame(frame) {
    if (!frame || typeof frame !== "object" || frame.type !== CRYPTO_RESPONSE_TYPE) return false;
    const id = frame.id;
    if (typeof id !== "number" || !Number.isInteger(id)) return true;
    const entry = pending.get(id);
    if (!entry) return true;
    if (frame.ok === true && typeof frame.data === "string") {
      pending.delete(id);
      clearTimeout(entry.timer);
      entry.resolve(frame.data);
      return true;
    }
    fail(id, new Error(`crypto bridge: ${entry.op} failed (${describeCode(frame.error)})`));
    return true;
  }

  /**
   * Reject every in-flight request (shutdown) so a waiting vault call never
   * hangs, and fail all later requests with the same reason.
   */
  function dispose(err) {
    const error =
      err instanceof Error
        ? err
        : new Error(typeof err === "string" && err ? err : "crypto bridge: disposed");
    if (!disposed) disposed = error;
    for (const id of [...pending.keys()]) {
      fail(id, error);
    }
  }

  return {
    providerCrypto,
    handleFrame,
    dispose,
    /** Requests still waiting for a response (diagnostics and tests). */
    get pending() {
      return pending.size;
    },
  };
}

export default { createCryptoBridge };
