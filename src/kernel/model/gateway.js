/**
 * AgentFusion Kernel v1 — ModelGateway (contract §B).
 *
 * A provider-agnostic wrapper around a transport adapter. The gateway owns the
 * *end* semantics of a stream so every consumer (TurnRunner in particular) can
 * rely on exactly one terminal event — either `finish` (carrying the
 * authoritative `KernelAssistantMessage`) or `error` — and nothing after it.
 *
 * Input validation failures (`request.messages` not an array, missing
 * `adapter.stream`) are programming errors and throw. Everything that can go
 * wrong at runtime (adapter throws, abort, a stream that ends without a
 * terminal event) is reported as an `error` event instead.
 *
 * H-17 `purpose`: every request may carry `purpose` ("main" | "summary" |
 * "title" | …). The gateway normalises it, forwards it to the adapter, stamps
 * it on every usage record it emits and reports it through `onUsage`.
 *
 * @typedef {import("../contracts.js").ModelRequest} ModelRequest
 * @typedef {import("../contracts.js").ModelStreamEvent} ModelStreamEvent
 */

/** Terminal error event for an aborted request. */
function abortedEvent() {
  return { type: "error", message: "aborted", retryable: false, code: "aborted" };
}

/** Purpose of a request when the caller does not say (the main conversation loop). @type {string} */
export const DEFAULT_PURPOSE = "main";

/**
 * Normalise the `purpose` tag of a request (H-17): free-form, trimmed, lower-
 * case snake_case ("main", "summary", "title", "compaction", "skill_select" …).
 * Non-strings and blanks fall back to DEFAULT_PURPOSE.
 * @param {any} purpose
 * @returns {string}
 */
export function normalizePurpose(purpose) {
  if (typeof purpose !== "string") return DEFAULT_PURPOSE;
  const text = purpose.trim().toLowerCase().replace(/[\s.-]+/g, "_");
  return text ? text.slice(0, 40) : DEFAULT_PURPOSE;
}

/**
 * Stamp `purpose` onto a usage record (H-17).
 *
 * The gateway's contract (tests/kernel_model.test.mjs) is that `usage`
 * events and `finish.message` reach the caller as the *same objects* the
 * adapter produced, so the tag is written in place instead of cloning.
 * Provider usage objects are per-request parses, never shared; a frozen or
 * otherwise immutable record is returned untouched. `sumUsage()` ignores
 * unknown keys, so the tag never leaks into turn totals.
 * @param {any} usage
 * @param {string} purpose
 * @returns {any} the same object (or the input when it is not an object)
 */
function tagUsage(usage, purpose) {
  if (!usage || typeof usage !== "object") return usage;
  try {
    if (usage.purpose !== purpose) usage.purpose = purpose;
  } catch {
    /* frozen / getter-only record: leave it alone */
  }
  return usage;
}

/**
 * Turn a thrown adapter error into a terminal error event. Abort-flavoured
 * throws are reported as aborts; any other error keeps its message and counts
 * as retryable unless the error itself says `retryable === false`.
 * @param {any} err
 * @param {AbortSignal|undefined} signal
 * @returns {ModelStreamEvent}
 */
function errorEventFrom(err, signal) {
  if (err?.name === "AbortError" || signal?.aborted) return abortedEvent();
  const message = typeof err?.message === "string" && err.message ? err.message : String(err ?? "model stream failed");
  return { type: "error", message, retryable: err?.retryable !== false };
}

/**
 * Accept any iterable the adapter hands back (async generators, arrays, custom
 * streams) and normalize it to an async iterator we can also close early.
 * @param {any} stream
 */
function toAsyncIterator(stream) {
  if (stream && typeof stream[Symbol.asyncIterator] === "function") return stream[Symbol.asyncIterator]();
  if (stream && typeof stream[Symbol.iterator] === "function") {
    const it = stream[Symbol.iterator]();
    return {
      next: async () => it.next(),
      return: typeof it.return === "function" ? async () => it.return() : undefined,
    };
  }
  throw new TypeError("adapter.stream(request) 必须返回 async iterable");
}

// Some transports ignore cancellation while waiting for another chunk.
// Release the consumer on abort and observe late rejections from the transport.
async function interruptible(operation, signal) {
  if (!signal) return operation;
  let onAbort;
  const cancelled = new Promise((resolve) => {
    onAbort = () => resolve({ done: true });
    if (signal.aborted) onAbort();
    else signal.addEventListener("abort", onAbort, { once: true });
  });
  try {
    return await Promise.race([operation, cancelled]);
  } finally {
    signal.removeEventListener("abort", onAbort);
  }
}

export class ModelGateway {
  /**
   * @param {Object} [options]
   * @param {{ stream: (request: ModelRequest) => AsyncIterable<ModelStreamEvent>|Iterable<ModelStreamEvent> }} [options.adapter]
   * @param {string} [options.defaultModelId] Used when a request carries no `modelId`.
   * @param {((record: { purpose: string, model: string|null, usage: any, request: ModelRequest }) => void)} [options.onUsage]
   *   Usage-record sink (H-17): called once per finished request with the
   *   request's `purpose`, the resolved model id and the provider usage.
   *   Exceptions in the sink are swallowed.
   */
  constructor({ adapter, defaultModelId = "", onUsage = null } = {}) {
    this.adapter = adapter;
    this.defaultModelId = defaultModelId || "";
    this.onUsage = typeof onUsage === "function" ? onUsage : null;
  }

  /**
   * Stream model events for one request. Always ends with a single `finish` or
   * a single `error` event; never throws for runtime failures.
   *
   * H-17: `request.purpose` (default "main") tags the call. It is forwarded to
   * the adapter as `request.purpose`, written onto the usage record of every
   * `usage` event and of `finish.message.usage` (the same objects the adapter
   * produced, tagged in place), and handed to the `onUsage` sink with the last
   * usage seen.
   * @param {ModelRequest} request
   * @returns {AsyncGenerator<ModelStreamEvent, void, void>}
   */
  async *stream(request) {
    if (!request || typeof request !== "object") throw new TypeError("ModelRequest 必须是对象");
    if (!Array.isArray(request.messages)) throw new TypeError("request.messages 必须是数组");
    if (!this.adapter || typeof this.adapter.stream !== "function") throw new TypeError("adapter.stream 必须存在");

    const signal = request.signal;
    if (signal?.aborted) {
      yield abortedEvent();
      return;
    }

    const purpose = normalizePurpose(request.purpose);

    // The adapter always sees a resolved model id and purpose; the caller's request is left untouched.
    const forwarded = { ...request, modelId: request.modelId || this.defaultModelId, purpose };
    const resolvedModel = forwarded.modelId || null;

    /** @type {Iterator<any>|AsyncIterator<any>|null} */
    let iterator = null;
    let terminated = false;
    /** @type {any} */
    let failure = null;
    /** Last usage seen on the wire (usage events or the finish message). */
    let lastUsage = null;
    const recordUsage = () => {
      if (!this.onUsage) return;
      try {
        this.onUsage({ purpose, model: resolvedModel, usage: lastUsage, request });
      } catch {
        /* usage sinks are best-effort */
      }
    };

    try {
      iterator = toAsyncIterator(this.adapter.stream(forwarded));
      while (true) {
        // An abort between two adapter events still produces the contract's terminal error.
        if (signal?.aborted) break;
        const step = await interruptible(iterator.next(), signal);
        if (step?.done) break;
        // An abort can land while we wait for the next adapter event: drop whatever
        // arrived after it and report the abort instead.
        if (signal?.aborted) break;
        const event = step?.value;
        if (!event || typeof event !== "object" || typeof event.type !== "string") continue;
        if (event.type === "usage") {
          if (event.usage && typeof event.usage === "object") {
            lastUsage = tagUsage(event.usage, purpose);
          }
          yield event;
          continue;
        }
        if (event.type === "finish" || event.type === "error") {
          terminated = true;
          if (event.type === "finish") {
            const message = event.message;
            // The message keeps its identity (it is the authoritative object); only
            // its usage record gains the purpose tag.
            if (message && typeof message === "object" && typeof message.usage === "object") {
              lastUsage = tagUsage(message.usage, purpose);
            } else if (message && typeof message === "object" && lastUsage && typeof lastUsage === "object") {
              message.usage = tagUsage(lastUsage, purpose);
            }
            recordUsage();
          }
          yield event;
          // Anything the adapter emits afterwards is deliberately ignored.
          break;
        }
        yield event;
      }
    } catch (err) {
      failure = err;
    } finally {
      if (iterator && typeof iterator.return === "function") {
        try {
          await interruptible(iterator.return(), signal);
        } catch {
          /* the adapter stream is being discarded anyway */
        }
      }
    }

    if (terminated) return;
    if (failure) {
      yield errorEventFrom(failure, signal);
      return;
    }
    if (signal?.aborted) {
      yield abortedEvent();
      return;
    }
    yield { type: "error", message: "model stream ended without finish", retryable: true };
  }

  /**
   * `stream()` with the purpose passed positionally — for callers whose
   * request object is built elsewhere (e.g. a compactor summarizer that
   * reuses a cached request shape): `gateway.streamFor("summary", request)`.
   * An explicit `request.purpose` wins over the positional one.
   * @param {string} purpose
   * @param {ModelRequest} request
   * @returns {AsyncGenerator<ModelStreamEvent, void, void>}
   */
  streamFor(purpose, request) {
    if (!request || typeof request !== "object") throw new TypeError("ModelRequest 必须是对象");
    const explicit = typeof request.purpose === "string" && request.purpose.trim();
    return this.stream(explicit ? request : { ...request, purpose });
  }
}
