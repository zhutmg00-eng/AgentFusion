/**
 * A model step owns stream assembly and transient retries. It never mutates
 * session history or executes a tool. Only a finish message can authorize the
 * next transition in TurnRunner.
 */
import { emptyUsage, STOP_REASONS, sumUsage } from "../contracts.js";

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

export async function runModelStep({ gateway, request, maxRetries, retryDelayMs, sleep, now, emit, textDeltas }) {
  const { signal, modelId: model } = request;
  for (let attempt = 0; !signal.aborted; attempt++) {
    let produced = false;
    let usage = emptyUsage();
    let raw = null;
    let failure;
    try {
      for await (const event of gateway.stream(request)) {
        if (signal.aborted) return { aborted: true };
        if (!isPlainObject(event)) continue;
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
          case "finish": {
            const message = normalizeAssistantMessage(event.message, { reason: event.reason, model, now });
            const usageRaw = message.usage ?? raw ?? usage;
            message.usage ??= usage;
            return { message, usageRaw };
          }
          case "error":
            failure = event;
            break;
        }
        if (failure) break;
      }
    } catch (err) {
      return { error: "模型流中断：" + (err?.message || err) };
    }
    if (signal.aborted || failure?.code === "aborted") return { aborted: true };
    failure ??= { message: "模型流在 finish 之前结束", retryable: true };
    const error = String(failure.message || "模型流错误");
    if (produced || !failure.retryable || attempt >= maxRetries) return { error };
    emit({ type: "retry", attempt: attempt + 1, maxAttempts: maxRetries, error });
    await sleep(retryDelayMs * (attempt + 1), signal);
  }
  return { aborted: true };
}
