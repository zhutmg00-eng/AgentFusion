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
 * 03-aux-model aux purposes: `title` / `session_summary` / `reflection` name
 * the background calls of the aux services. The gateway normalises them like
 * any other purpose (usage stays separately billable) and additionally
 * enforces their isolation contract — a request with an aux purpose is ALWAYS
 * forwarded with an empty `tools` list, so an aux call can never gain a tool
 * surface no matter what the caller passed. `generateOnce()` drains a stream
 * into a single result object for these one-shot callers.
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
 * Canonical aux purposes (docs/product-update/03-aux-model.md §03/04). The
 * gateway treats these as "background, tool-less, one-shot" traffic:
 * `title` (auto session titles), `session_summary` (session recaps) and
 * `reflection` (task retrospectives). Values are stable identifiers — usage
 * accounting and settings filtering key off them.
 * @type {Readonly<{TITLE: string, SESSION_SUMMARY: string, REFLECTION: string}>}
 */
export const AUX_PURPOSES = Object.freeze({
  TITLE: "title",
  SESSION_SUMMARY: "session_summary",
  REFLECTION: "reflection",
});

/** Normalised aux purposes, for the hot path. @type {Set<string>} */
const AUX_PURPOSE_SET = new Set(Object.values(AUX_PURPOSES));

/**
 * True when `purpose` (after normalisation) is one of the canonical aux
 * purposes of 03-aux-model. Such requests are forwarded without a tool
 * surface, whatever the caller passed.
 * @param {any} purpose
 * @returns {boolean}
 */
export function isAuxPurpose(purpose) {
  return AUX_PURPOSE_SET.has(normalizePurpose(purpose));
}

/**
 * Plain text of an assistant message's content (string or text blocks).
 * Thinking/tool blocks contribute nothing. Used by `generateOnce()` to
 * recover the text of a `finish` whose deltas were not streamed.
 * @param {any} message
 * @returns {string}
 */
function messageText(message) {
  const content = message?.content;
  if (typeof content === "string") return content;
  if (!Array.isArray(content)) return "";
  const parts = [];
  for (const block of content) {
    if (block?.type === "text" && typeof block.text === "string") parts.push(block.text);
  }
  return parts.join("");
}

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
    if (AUX_PURPOSE_SET.has(purpose)) {
      // 03-aux-model isolation: aux requests (title / session_summary /
      // reflection) never carry a tool surface, even when a caller passes one
      // by mistake. An empty list is the explicit "no tools" wire shape.
      forwarded.tools = [];
    }
    const resolvedModel = forwarded.modelId || null;

    /** @type {Iterator<any>|AsyncIterator<any>|null} */
    let iterator = null;
    let terminated = false;
    /** @type {any} */
    let failure = null;
    /** Last usage seen on the wire (usage events or the finish message). */
    let lastUsage = null;
    let usageReported = false;
    const recordUsage = () => {
      if (usageReported || !this.onUsage) return;
      usageReported = true;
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
          } else if (lastUsage && typeof lastUsage === "object") {
            // 错误事件前若已收到真实用量，必须上报一次防止逃账。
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
    if (lastUsage && typeof lastUsage === "object") {
      recordUsage();
    }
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

  /**
   * One-shot generation for the aux callers of 03-aux-model (titles, session
   * recaps, reflections): drains `stream()` and resolves with a single result
   * object instead of forcing every aux service to iterate events.
   *
   * The request keeps the normal `stream()` contract (same validation, same
   * purpose handling, same isolation for aux purposes). Programming errors
   * (non-array messages, missing adapter) still throw; every runtime failure
   * resolves as `{ ok: false, error, … }` so aux callers can fall back to
   * local behaviour without try/catch plumbing.
   *
   * @param {ModelRequest} request  `request.purpose` tags the call ("title",
   *   "session_summary", "reflection" for aux traffic).
   * @returns {Promise<{ok: boolean, text?: string, stopReason?: string|null, usage?: any|null, model?: string|null, error?: string, retryable?: boolean, code?: string|number|null}>}
   *   `ok: true` → `{ text, stopReason, usage, model }` (text trimmed, may be
   *   ""); `ok: false` → `{ error, retryable, code, usage }`.
   */
  async generateOnce(request) {
    let text = "";
    let usage = null;
    let model = null;
    for await (const event of this.stream(request)) {
      if (!event || typeof event !== "object") continue;
      if (event.type === "text_delta") {
        if (typeof event.delta === "string") text += event.delta;
      } else if (event.type === "usage") {
        if (event.usage && typeof event.usage === "object") usage = event.usage;
      } else if (event.type === "start") {
        if (event.model !== undefined && event.model !== null) model = event.model;
      } else if (event.type === "finish") {
        const stopReason = event.message?.stopReason || event.reason || null;
        if (!text.trim() && event.message) text = messageText(event.message);
        if (event.message?.usage && typeof event.message.usage === "object") usage = event.message.usage;
        return { ok: true, text: text.trim(), stopReason, usage, model };
      } else if (event.type === "error") {
        return {
          ok: false,
          error: typeof event.message === "string" && event.message ? event.message : "model call failed",
          retryable: event.retryable !== false,
          code: event.code ?? null,
          usage,
        };
      }
    }
    // `stream()` always terminates with finish|error, so this is unreachable
    // in practice; kept as a defensive contract for exotic adapters.
    return { ok: false, error: "model stream ended without finish", retryable: true, code: null, usage };
  }
}
