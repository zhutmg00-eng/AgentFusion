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
 * @typedef {import("../contracts.js").ModelRequest} ModelRequest
 * @typedef {import("../contracts.js").ModelStreamEvent} ModelStreamEvent
 */

/** Terminal error event for an aborted request. */
function abortedEvent() {
  return { type: "error", message: "aborted", retryable: false, code: "aborted" };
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
   */
  constructor({ adapter, defaultModelId = "" } = {}) {
    this.adapter = adapter;
    this.defaultModelId = defaultModelId || "";
  }

  /**
   * Stream model events for one request. Always ends with a single `finish` or
   * a single `error` event; never throws for runtime failures.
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

    // The adapter always sees a resolved model id; the caller's request is left untouched.
    const forwarded = { ...request, modelId: request.modelId || this.defaultModelId };

    /** @type {Iterator<any>|AsyncIterator<any>|null} */
    let iterator = null;
    let terminated = false;
    /** @type {any} */
    let failure = null;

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
        if (event.type === "finish" || event.type === "error") {
          terminated = true;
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
}
