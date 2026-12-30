/**
 * A model step owns stream assembly and transient retries. It never mutates
 * session history or executes a tool. Only a finish message can authorize the
 * next transition in TurnRunner.
 *
 * H-15: retries are classified before any sleep (`classifyError`) and the
 * stream is watched by an inactivity watchdog — a model connection that goes
 * silent (no event for `inactivityTimeoutMs`) is aborted instead of hanging
 * the turn forever.
 */
import { emptyUsage, STOP_REASONS, sumUsage } from "../contracts.js";
import { classifyError, createInactivityWatchdog } from "./retry_policy.js";

function isPlainObject(value) {
  return Boolean(value) && typeof value === "object" && !Array.isArray(value);
}

/**
 * Normalise a `finish` event's assistant message into a KernelAssistantMessage.
 * @param {any} raw
 * @param {{ reason?: string|null, model?: string|null, now: () => number }} opts
 * @returns {Record<string, any>}
 */
function normalizeAssistantMessage(raw, { reason, model, now }) {
  const source = isPlainObject(raw) ? raw : {};
  let content = source.content;
  if (typeof content === "string") content = content ? [{ type: "text", text: content }] : [];
  if (!Array.isArray(content)) content = [];
  const message = {
    ...source,
    role: "assistant",
    content,
    stopReason: source.stopReason || reason || STOP_REASONS.UNKNOWN,
  };
  if (!message.model && model) message.model = model;
  if (message.timestamp === undefined || message.timestamp === null) message.timestamp = now();
  return message;
}

/**
 * Shape a transport failure for `classifyError`. An `error` stream event
 * carries `{ message, retryable, code }` where a numeric `code` is the HTTP
 * status (see the adapters' `errorEventFromStatus`); surfaced as `status` so
 * the classifier reads it directly. A thrown value is passed through as is
 * (Error instances already expose `name` / `code` / `message`).
 * @param {any} failure
 * @returns {any}
 */
export function failureForClassification(failure) {
  if (!isPlainObject(failure)) return failure;
  const numeric = Number(failure.code ?? failure.status);
  const status = Number.isFinite(numeric) && numeric >= 100 && numeric <= 599 ? numeric : undefined;
  const retryAfterMs = Number(failure.retryAfterMs);
  const retryAfter = failure.retryAfter ?? failure.retry_after ?? (
    isPlainObject(failure.headers) ? failure.headers["retry-after"] ?? failure.headers["Retry-After"] : undefined
  );
  return {
    ...failure,
    ...(status !== undefined ? { status } : {}),
    ...(Number.isFinite(retryAfterMs) ? { retryAfterMs } : {}),
    ...(retryAfter !== undefined ? { retryAfter } : {}),
  };
}

/**
 * @param {object} options
 * @param {any} options.gateway
 * @param {any} options.request
 * @param {number} options.maxRetries
 * @param {number} options.retryDelayMs
 * @param {() => number} options.now
 * @param {(ms: number, signal?: AbortSignal) => Promise<void>} options.sleep
 * @param {(event: any) => void} options.emit
 * @param {string[]} options.textDeltas
 * @param {number} [options.inactivityTimeoutMs] H-15: no stream event for this long → abort via `request.signal`'s controller.
 * @param {{ sample(): number }} [options.lagMonitor] H-15: local event-loop lag, sampled at the error.
 * @param {(reason: string) => void} [options.onInactivity] H-15: called when the watchdog fires (defaults to aborting through `request.signal` is not possible — a controller is required, see TurnRunner).
 */
export async function runModelStep({
  gateway, request, maxRetries, retryDelayMs, sleep, now, emit, textDeltas,
  inactivityTimeoutMs = 0, lagMonitor = null, onInactivity = null,
}) {
  const { signal, modelId: model } = request;
  for (let attempt = 0; !signal.aborted; attempt++) {
    let produced = false;
    let usage = emptyUsage();
    let raw = null;
    let failure;
    // H-15 (b): one watchdog per attempt. Armed on the first touch (the
    // connection may take a while to open), re-armed by every stream event,
    // and always disposed when the attempt settles.
    const watchdog = inactivityTimeoutMs > 0 && typeof onInactivity === "function"
      ? createInactivityWatchdog({ timeoutMs: inactivityTimeoutMs, onInactivity })
      : null;
    let onAbort = null;
    try {
      // H-15 (b): drive the iterator by hand so a SILENT stream can still be
      // interrupted — `for await` only observes the abort signal when the
      // iterator next yields, which is exactly what a hung stream never does.
      const iterator = gateway.stream(request)[Symbol.asyncIterator]();
      const aborted = new Promise((resolve) => {
        onAbort = () => resolve({ __aborted: true });
        if (signal.aborted) onAbort();
        else signal.addEventListener("abort", onAbort, { once: true });
      });
      let next;
      // Close the generator on every exit (as `for await` would on break /
      // return / throw), so its `finally` runs.
      const close = async () => {
        try {
          await Promise.race([iterator.return?.(), new Promise((r) => setTimeout(r, 50))]);
        } catch {
          /* the generator may reject on return; the step's outcome wins */
        }
      };
      while (true) {
        watchdog?.touch();
        next = await Promise.race([iterator.next(), aborted]);
        if (next?.__aborted) {
          await close();
          return { aborted: true };
        }
        if (next.done) break;
        const event = next.value;
        if (signal.aborted) {
          await close();
          return { aborted: true };
        }
        if (!isPlainObject(event)) continue;
        if (event.type === "finish") {
          const message = normalizeAssistantMessage(event.message, { reason: event.reason, model, now });
          const usageRaw = message.usage ?? raw ?? usage;
          message.usage ??= usage;
          await close();
          return { message, usageRaw };
        }
        switch (event.type) {
          case "text_delta":
          case "thinking_delta": {
            const delta = String(event.delta ?? "");
            if (!delta) break;
            produced = true;
            if (event.type === "text_delta") textDeltas.push(delta);
            emit({ type: event.type, delta });
            break;
          }
          case "tool_call_start":
          case "tool_call_end": {
            produced = true;
            const tool = String(event.name ?? "");
            const update = event.type === "tool_call_start"
              ? { partial: { name: tool } }
              : { args: isPlainObject(event.args) ? event.args : {} };
            emit({ type: "tool_update", tool, toolCallId: event.id ?? null, ...update });
            break;
          }
          case "tool_call_delta":
            produced = true;
            break;
          case "usage":
            raw = event.usage ?? raw;
            usage = sumUsage(usage, event.usage);
            break;
          case "error":
            failure = event;
            break;
        }
        if (failure) break;
      }
      await close();
    } catch (err) {
      // A thrown stream, or a generator that rejects on close, ends the attempt.
      if (signal.aborted) return { aborted: true };
      return { error: "模型流中断：" + (err?.message || err) };
    } finally {
      if (onAbort) signal.removeEventListener("abort", onAbort);
      watchdog?.dispose();
    }
    if (signal.aborted || failure?.code === "aborted") return { aborted: true };
    failure ??= { message: "模型流在 finish 之前结束", retryable: true };
    const error = String(failure.message || "模型流错误");
    if (produced || !failure.retryable || attempt >= maxRetries) return { error };
    // H-15 (a): classify BEFORE sleeping. The adapter's `retryable` flag said
    // "worth another try"; the classifier decides whether that is true and
    // how long to wait.
    const verdict = classifyError(failureForClassification(failure), { lagMs: lagMonitor?.sample?.() ?? 0 });
    if (verdict.kind === "fatal" || verdict.kind === "too_long_retry_after") {
      emit({ type: "retry_skipped", attempt: attempt + 1, kind: verdict.kind, reason: verdict.reason, error });
      return { error };
    }
    const waitMs = verdict.kind === "rate_limited"
      ? (verdict.retryAfterMs ?? retryDelayMs * (attempt + 1))
      : retryDelayMs * (attempt + 1);
    // Same `retry` event as before (shape is asserted byte-for-byte in
    // kernel_turn.test.mjs); the classification travels on its own event.
    emit({ type: "retry", attempt: attempt + 1, maxAttempts: maxRetries, error });
    emit({ type: "retry_classified", attempt: attempt + 1, kind: verdict.kind, reason: verdict.reason, waitMs });
    await sleep(waitMs, signal);
  }
  return { aborted: true };
}
