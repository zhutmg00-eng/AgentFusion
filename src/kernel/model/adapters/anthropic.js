/**
 * AgentFusion Kernel — Anthropic Messages protocol adapter (P6, contract §L1.3).
 *
 * Speaks `POST <origin>/v1/messages` with `x-api-key` authentication and SSE
 * `message_start` / `content_block_*` / `message_delta` / `message_stop` frames.
 * Yields kernel `ModelStreamEvent`s that end with exactly one `finish` (carrying
 * the authoritative `KernelAssistantMessage`) or one `error`.
 *
 * @typedef {import("../../contracts.js").ModelRequest} ModelRequest
 * @typedef {import("../../contracts.js").ModelStreamEvent} ModelStreamEvent
 * @typedef {import("../../contracts.js").KernelUsage} KernelUsage
 * @typedef {import("../../contracts.js").KernelAssistantMessage} KernelAssistantMessage
 */
import { STOP_REASONS, emptyUsage } from "../../contracts.js";
import { hasImage, inputMessages } from "../tool_images.js";
import { applyAnthropicCacheBreakpoints } from "../../../engine/cache_optimizer.js";

const ANTHROPIC_VERSION = "2023-06-01";
/** Anthropic cache_control breakpoints: system tail + last 2 message turns (<= 4 total). */
const ANTHROPIC_CACHE_HOSTS = Object.freeze(["api.anthropic.com"]);
const EMPTY_SCHEMA = Object.freeze({ type: "object", properties: Object.freeze({}) });
const SSE_FRAME_SEPARATOR = /\r\n\r\n|\n\n|\r\r/;
/** Thinking budgets per kernel thinking level (contract §L1.3). */
const THINKING_BUDGETS = Object.freeze({
  minimal: 1024,
  low: 1024,
  medium: 4096,
  high: 8192,
  xhigh: 16384,
  max: 16384,
  ultra: 16384,
  persistent: 16384,
});
/** Room that must remain for the answer next to the thinking budget. */
const ANSWER_HEADROOM = 1024;
const RETRYABLE_ANTHROPIC_ERRORS = new Set(["overloaded_error", "api_error", "rate_limit_error", "timeout_error"]);

/* ------------------------------------------------------------------ helpers */

function isPlainObject(value) {
  return !!value && typeof value === "object" && !Array.isArray(value);
}

function toNumber(value) {
  const n = Number(value);
  return Number.isFinite(n) ? n : 0;
}

function trimSlash(url) {
  return String(url || "").trim().replace(/\/+$/, "");
}

function redactSecret(text, apiKey) {
  let out = String(text ?? "");
  if (apiKey && apiKey.length >= 4) out = out.split(apiKey).join("***");
  out = out.replace(/\s+/g, " ").trim();
  return out.length > 300 ? `${out.slice(0, 300)}…` : out;
}

/** `<origin>/v1/messages` (the engine hands anthropic models a bare origin). */
function anthropicMessagesUrl(baseUrl) {
  const base = trimSlash(baseUrl);
  if (/\/v1$/.test(base)) return `${base}/messages`;
  return `${base}/v1/messages`;
}

/**
 * Whether the model endpoint accepts `cache_control` breakpoints.
 *
 * Marking is opt-in for proxies and gateways (`model.cacheControl === true`):
 * the production path sends every model through the local Magpie gateway, and a
 * gateway that does not understand `cache_control` answers 400 — the same reason
 * `openai_chat.js` restricts `prompt_cache_key` to OpenAI and loopback gateways.
 * Direct Anthropic endpoints are marked unless explicitly disabled.
 * @param {any} model
 * @returns {boolean}
 */
function supportsCacheControl(model) {
  if (!isPlainObject(model)) return false;
  if (model.cacheControl === true) return true;
  if (model.cacheControl === false) return false;
  try {
    return ANTHROPIC_CACHE_HOSTS.includes(new URL(String(model.baseUrl)).hostname.toLowerCase());
  } catch {
    return false;
  }
}

/* ---------------------------------------------------- request body building */

function textOf(content) {
  if (typeof content === "string") return content;
  if (!Array.isArray(content)) return "";
  let out = "";
  for (const block of content) {
    if (block && typeof block === "object" && block.type === "text") out += String(block.text ?? "");
  }
  return out;
}

/** kernel text/image blocks → anthropic content blocks. */
function toAnthropicBlocks(content) {
  if (typeof content === "string") return content ? [{ type: "text", text: content }] : [];
  if (!Array.isArray(content)) return [];
  const out = [];
  for (const block of content) {
    if (!block || typeof block !== "object") continue;
    if (block.type === "text") {
      const text = String(block.text ?? "");
      if (text) out.push({ type: "text", text });
    } else if (block.type === "image") {
      out.push({
        type: "image",
        source: {
          type: "base64",
          media_type: String(block.mimeType || "image/png"),
          data: String(block.data ?? ""),
        },
      });
    }
  }
  return out;
}

/** Append blocks to the trailing message of the same role (anthropic needs alternation). */
function pushBlocks(messages, role, blocks) {
  if (!blocks.length) return;
  const last = messages[messages.length - 1];
  if (last && last.role === role) {
    last.content.push(...blocks);
    return;
  }
  messages.push({ role, content: [...blocks] });
}

function toAnthropicMessages(request, model) {
  const messages = [];
  for (const message of inputMessages(request, model)) {
    if (message.role === "user") {
      pushBlocks(messages, "user", toAnthropicBlocks(message.content));
    } else if (message.role === "assistant") {
      const blocks = typeof message.content === "string" ? toAnthropicBlocks(message.content) : [];
      for (const block of Array.isArray(message.content) ? message.content : []) {
        if (!block || typeof block !== "object") continue;
        if (block.type === "text") {
          const text = String(block.text ?? "");
          if (text) blocks.push({ type: "text", text });
        } else if (block.type === "thinking" && block.signature && message.model === model.id) {
          // Extended thinking requires the original signed block before tool_use.
          blocks.push({ type: "thinking", thinking: block.text, signature: block.signature });
        } else if (block.type === "tool_call") {
          blocks.push({
            type: "tool_use",
            id: String(block.id ?? ""),
            name: String(block.name ?? ""),
            input: isPlainObject(block.args) ? block.args : {},
          });
        }
      }
      pushBlocks(messages, "assistant", blocks);
    } else if (message.role === "tool") {
      const result = {
        type: "tool_result",
        tool_use_id: String(message.toolCallId ?? ""),
        content: hasImage(message.content) ? toAnthropicBlocks(message.content) : textOf(message.content),
      };
      if (message.isError === true) result.is_error = true;
      pushBlocks(messages, "user", [result]);
    }
    // Kernel `system` messages are folded into the top-level `system` field by the caller.
  }
  if (messages.length && messages[0].role === "assistant") {
    messages.unshift({ role: "user", content: [{ type: "text", text: "(continue)" }] });
  }
  return messages;
}

function toAnthropicTools(tools) {
  if (!Array.isArray(tools)) return [];
  const out = [];
  for (const tool of tools) {
    if (!tool || typeof tool !== "object" || !tool.name) continue;
    out.push({
      name: String(tool.name),
      description: String(tool.description ?? ""),
      input_schema: isPlainObject(tool.parameters) ? tool.parameters : { ...EMPTY_SCHEMA },
    });
  }
  return out;
}

/** Build the `/v1/messages` request body for a kernel ModelRequest. */
function buildAnthropicBody(model, request) {
  const requestedMax = typeof request.maxOutputTokens === "number" && Number.isFinite(request.maxOutputTokens) && request.maxOutputTokens > 0
    ? request.maxOutputTokens
    : Math.min(Number(model?.maxTokens) > 0 ? Number(model.maxTokens) : 8192, 8192);
  let maxTokens = Math.max(1, requestedMax);

  const rawLevel = typeof request.thinkingLevel === "string" ? request.thinkingLevel : "";
  const level = rawLevel && rawLevel !== "off" ? rawLevel : "";
  const map = isPlainObject(model?.thinkingLevelMap) ? model.thinkingLevelMap : {};
  /** @type {{ type: string, budget_tokens?: number }|null} */
  let thinking = null;
  if (model?.reasoning) {
    if (level) {
      const mapped = map[level];
      const wanted = typeof mapped === "number" ? mapped : (THINKING_BUDGETS[level] ?? THINKING_BUDGETS.medium);
      const budget = Math.max(1024, wanted);
      // An explicit output reservation covers thinking AND the final answer.
      if (!request.maxOutputTokens) maxTokens = Math.max(maxTokens, budget + ANSWER_HEADROOM);
      if (maxTokens > 1024) {
        thinking = { type: "enabled", budget_tokens: Math.min(budget, Math.max(1024, maxTokens - ANSWER_HEADROOM)) };
      } else if (map.off !== null) {
        thinking = { type: "disabled" };
      }
    } else if (map.off !== null) {
      thinking = { type: "disabled" };
    }
  }

  const body = {
    model: String(model?.id ?? ""),
    max_tokens: maxTokens,
    stream: true,
    messages: toAnthropicMessages(request, model),
  };
  const system = [
    typeof request.system === "string" ? request.system : "",
    ...(Array.isArray(request.messages) ? request.messages : [])
      .filter((m) => m?.role === "system").map((m) => textOf(m.content)),
  ].filter(Boolean).join("\n\n");
  if (system) body.system = system;
  const tools = toAnthropicTools(request.tools);
  if (tools.length) body.tools = tools;
  if (thinking) body.thinking = thinking;
  // Last line of defence: every request is rebuilt from kernel messages (which
  // never carry cache_control), so re-marking here also keeps the breakpoints on
  // the newest tail at every step of a tool loop — no stale markers can persist.
  return supportsCacheControl(model)
    ? applyAnthropicCacheBreakpoints(body, { retention: "short" })
    : body;
}

/* ------------------------------------------------------------ usage mapping */

/** anthropic usage → kernel `KernelUsage` (input excludes the cache shares). */
function anthropicUsageToKernel(raw, previous) {
  const usage = previous ? { ...previous } : emptyUsage();
  if (!isPlainObject(raw)) return usage;
  if (raw.input_tokens !== undefined) usage.input = toNumber(raw.input_tokens);
  if (raw.cache_read_input_tokens !== undefined) usage.cacheRead = toNumber(raw.cache_read_input_tokens);
  if (raw.cache_creation_input_tokens !== undefined) usage.cacheWrite = toNumber(raw.cache_creation_input_tokens);
  if (raw.output_tokens !== undefined) usage.output = toNumber(raw.output_tokens);
  if (raw.output_tokens_details?.thinking_tokens !== undefined) usage.reasoning = toNumber(raw.output_tokens_details.thinking_tokens);
  usage.cacheMiss = usage.input;
  usage.totalPromptTokens = usage.input + usage.cacheRead + usage.cacheWrite;
  usage.total = usage.totalPromptTokens + usage.output;
  usage.cost = 0;
  usage.cacheHitRatePct = usage.totalPromptTokens > 0 ? (usage.cacheRead / usage.totalPromptTokens) * 100 : 0;
  return usage;
}

/* ------------------------------------------------------------- SSE plumbing */

async function* iterateBody(body) {
  if (!body) return;
  if (typeof body === "string" || body instanceof Uint8Array) {
    yield body;
    return;
  }
  if (typeof body[Symbol.asyncIterator] === "function") {
    for await (const chunk of body) yield chunk;
    return;
  }
  if (Array.isArray(body)) {
    for (const chunk of body) yield chunk;
    return;
  }
  if (typeof body.getReader === "function") {
    const reader = body.getReader();
    try {
      for (;;) {
        const { done, value } = await reader.read();
        if (done) break;
        if (value !== undefined) yield value;
      }
    } finally {
      try {
        await reader.cancel();
      } catch {
        /* the stream is already closed */
      }
    }
  }
}

async function* decodeBody(body) {
  const decoder = new TextDecoder();
  for await (const chunk of iterateBody(body)) {
    if (typeof chunk === "string") yield chunk;
    else if (chunk instanceof Uint8Array) yield decoder.decode(chunk, { stream: true });
    else if (typeof chunk === "number") continue;
  }
  const tail = decoder.decode();
  if (tail) yield tail;
}

function frameToEvent(frame) {
  let eventName = "";
  const dataLines = [];
  for (const line of frame.split(/\r\n|\r|\n/)) {
    if (!line || line.startsWith(":")) continue;
    const colon = line.indexOf(":");
    const field = colon === -1 ? line : line.slice(0, colon);
    let value = colon === -1 ? "" : line.slice(colon + 1);
    if (value.startsWith(" ")) value = value.slice(1);
    if (field === "event") eventName = value;
    else if (field === "data") dataLines.push(value);
  }
  if (!dataLines.length && !eventName) return null;
  return { event: eventName, data: dataLines.join("\n") };
}

async function* sseFrames(body) {
  let buffer = "";
  for await (const text of decodeBody(body)) {
    buffer += text;
    for (;;) {
      const match = SSE_FRAME_SEPARATOR.exec(buffer);
      if (!match) break;
      const frame = buffer.slice(0, match.index);
      buffer = buffer.slice(match.index + match[0].length);
      const event = frameToEvent(frame);
      if (event) yield event;
    }
  }
  if (buffer.trim()) {
    const event = frameToEvent(buffer);
    if (event) yield event;
  }
}

async function readBodyText(response) {
  try {
    if (typeof response?.text === "function") return await response.text();
  } catch {
    /* the body may already be consumed */
  }
  if (typeof response?.body === "string") return response.body;
  if (response?.body) {
    let out = "";
    try {
      for await (const text of decodeBody(response.body)) out += text;
    } catch {
      return out;
    }
    return out;
  }
  return "";
}

function contentTypeOf(response) {
  try {
    const headers = response?.headers;
    if (!headers) return "";
    if (typeof headers.get === "function") return String(headers.get("content-type") || "").toLowerCase();
    return String(headers["content-type"] || "").toLowerCase();
  } catch {
    return "";
  }
}

function abortedEvent() {
  return { type: "error", message: "aborted", retryable: false, code: "aborted" };
}

function parseToolInput(rawText) {
  const text = String(rawText ?? "").trim();
  if (!text) return { args: {}, argumentsError: undefined };
  try {
    const parsed = JSON.parse(text);
    if (isPlainObject(parsed)) return { args: parsed, argumentsError: undefined };
    return { args: {}, argumentsError: "工具参数不是 JSON 对象" };
  } catch (err) {
    return { args: {}, argumentsError: `工具参数不是合法 JSON：${err?.message || "解析失败"}` };
  }
}

function stopReasonFromAnthropic(reason) {
  switch (reason) {
    case "end_turn":
    case "stop_sequence":
    case "refusal":
      return STOP_REASONS.STOP;
    case "max_tokens":
    case "model_context_window_exceeded":
      return STOP_REASONS.LENGTH;
    case "tool_use":
      return STOP_REASONS.TOOL_CALLS;
    default:
      return STOP_REASONS.UNKNOWN;
  }
}

/* --------------------------------------------------------------- the adapter */

/**
 * Create the Anthropic Messages transport adapter.
 * @returns {{ api: string, stream: (input: { model: any, request: ModelRequest, apiKey?: string, fetchImpl?: Function, signal?: AbortSignal }) => AsyncGenerator<ModelStreamEvent, void, void> }}
 */
export function createAnthropicAdapter() {
  return {
    api: "anthropic-messages",

    /**
     * @param {{ model: any, request: ModelRequest, apiKey?: string, fetchImpl?: Function, signal?: AbortSignal }} input
     * @returns {AsyncGenerator<ModelStreamEvent, void, void>}
     */
    async *stream({ model, request, apiKey, fetchImpl, signal } = {}) {
      const safeModel = isPlainObject(model) ? model : {};
      const req = isPlainObject(request) ? request : { messages: [] };
      const key = typeof apiKey === "string" ? apiKey : "";
      const doFetch = typeof fetchImpl === "function" ? fetchImpl : (...args) => globalThis.fetch(...args);
      const url = anthropicMessagesUrl(safeModel.baseUrl);

      const headers = new Headers();
      headers.set("content-type", "application/json");
      headers.set("accept", "text/event-stream");
      headers.set("anthropic-version", ANTHROPIC_VERSION);
      if (key) headers.set("x-api-key", key);

      /** @type {Response|any} */
      let response;
      try {
        response = await doFetch(url, {
          method: "POST",
          headers,
          body: JSON.stringify(buildAnthropicBody(safeModel, req)),
          redirect: "error",
          ...(signal ? { signal } : {}),
        });
      } catch (err) {
        if (signal?.aborted || err?.name === "AbortError") {
          yield abortedEvent();
          return;
        }
        yield { type: "error", message: redactSecret(err?.message || "模型请求失败", key) || "模型请求失败", retryable: true };
        return;
      }

      if (!response || typeof response !== "object") {
        yield { type: "error", message: "模型请求失败：没有收到响应", retryable: true };
        return;
      }

      if (response.ok === false || (typeof response.status === "number" && (response.status < 200 || response.status >= 300))) {
        const status = toNumber(response.status);
        const detail = !response.body ? "" : redactSecret(await readBodyText(response), key);
        const retryable = status === 408 || status === 429 || status >= 500 || status === 529;
        yield {
          type: "error",
          message: detail ? `模型请求失败（HTTP ${status}）：${detail}` : `模型请求失败（HTTP ${status}）`,
          retryable,
          code: status,
        };
        return;
      }

      yield { type: "start", model: String(safeModel.id ?? "") };

      /** @type {KernelUsage} */
      let usage = emptyUsage();
      let stopReason = "";
      /** @type {Map<number, any>} */
      const blocks = new Map();

      const shadowBlock = (index) => {
        const block = blocks.get(index);
        return block || null;
      };

      const buildMessage = (finalStopReason, errorMessage) => {
        const ordered = [...blocks.entries()].sort((a, b) => a[0] - b[0]).map((entry) => entry[1]);
        /** @type {Array<any>} */
        const content = [];
        let hasToolCall = false;
        for (const block of ordered) {
          if (block.type === "text") {
            if (block.text) content.push({ type: "text", text: block.text });
          } else if (block.type === "thinking") {
            if (block.text || block.signature) content.push({
              type: "thinking", text: block.text, ...(block.signature ? { signature: block.signature } : {}),
            });
          } else if (block.type === "tool_use") {
            hasToolCall = true;
            const { args, argumentsError } = parseToolInput(block.inputJson);
            const toolCall = { type: "tool_call", id: block.id, name: block.name, args };
            if (argumentsError) toolCall.argumentsError = argumentsError;
            content.push(toolCall);
          }
        }
        /** @type {KernelAssistantMessage} */
        const message = {
          role: "assistant",
          content,
          stopReason: hasToolCall && finalStopReason === STOP_REASONS.UNKNOWN ? STOP_REASONS.TOOL_CALLS : finalStopReason,
          usage,
          model: String(safeModel.id ?? ""),
          timestamp: Date.now(),
        };
        if (errorMessage) message.errorMessage = errorMessage;
        return message;
      };

      // Some proxies ignore `stream: true` and answer with a plain JSON message.
      if (contentTypeOf(response).includes("json")) {
        let parsed = null;
        try {
          parsed = JSON.parse(await readBodyText(response));
        } catch {
          parsed = null;
        }
        if (!parsed || (!parsed.content && parsed.type !== "message")) {
          const detail = parsed?.error?.message ? redactSecret(parsed.error.message, key) : "";
          yield { type: "error", message: detail ? `模型请求失败：${detail}` : "模型响应格式无法解析", retryable: true };
          return;
        }
        usage = anthropicUsageToKernel(parsed.usage, usage);
        for (const [index, block] of (Array.isArray(parsed.content) ? parsed.content : []).entries()) {
          if (block?.type === "text") {
            blocks.set(index, { type: "text", text: String(block.text ?? "") });
            if (block.text) yield { type: "text_delta", delta: String(block.text) };
          } else if (block?.type === "thinking") {
            blocks.set(index, { type: "thinking", text: String(block.thinking ?? ""), signature: block.signature });
            if (block.thinking) yield { type: "thinking_delta", delta: String(block.thinking) };
          } else if (block?.type === "tool_use") {
            blocks.set(index, {
              type: "tool_use",
              id: String(block.id ?? ""),
              name: String(block.name ?? ""),
              inputJson: JSON.stringify(isPlainObject(block.input) ? block.input : {}),
            });
            yield { type: "tool_call_start", id: String(block.id ?? ""), name: String(block.name ?? "") };
            yield {
              type: "tool_call_end",
              id: String(block.id ?? ""),
              name: String(block.name ?? ""),
              args: isPlainObject(block.input) ? block.input : {},
            };
          }
        }
        const mapped = stopReasonFromAnthropic(parsed.stop_reason);
        const finalStopReason = mapped === STOP_REASONS.UNKNOWN
          ? ([...blocks.values()].some((b) => b.type === "tool_use") ? STOP_REASONS.TOOL_CALLS : STOP_REASONS.STOP)
          : mapped;
        const finalMessage = buildMessage(finalStopReason);
        yield { type: "usage", usage: finalMessage.usage };
        yield { type: "finish", reason: finalMessage.stopReason, message: finalMessage };
        return;
      }

      try {
        for await (const frame of sseFrames(response.body)) {
          if (signal?.aborted) {
            yield abortedEvent();
            return;
          }
          const data = String(frame.data ?? "").trim();
          if (!data) continue;
          let payload;
          try {
            payload = JSON.parse(data);
          } catch {
            continue;
          }
          if (!isPlainObject(payload)) continue;
          const type = typeof payload.type === "string" && payload.type ? payload.type : frame.event;

          if (type === "error" || payload.type === "error" || frame.event === "error") {
            const errorType = String(payload.error?.type ?? frame.event ?? "");
            const message = redactSecret(payload.error?.message || payload.message || "模型流错误", key) || "模型流错误";
            yield {
              type: "error",
              message,
              retryable: RETRYABLE_ANTHROPIC_ERRORS.has(errorType),
              ...(errorType ? { code: errorType } : {}),
            };
            return;
          }

          switch (type) {
            case "message_start": {
              const started = payload.message?.usage;
              // Usage is published once, right before `finish`, so consumers that sum
              // usage events never double count a mid-stream sample.
              if (isPlainObject(started)) usage = anthropicUsageToKernel(started, usage);
              break;
            }
            case "content_block_start": {
              const index = Number.isInteger(payload.index) ? payload.index : blocks.size;
              const source = isPlainObject(payload.content_block) ? payload.content_block : {};
              if (source.type === "text") {
                blocks.set(index, { type: "text", text: String(source.text ?? "") });
                if (source.text) yield { type: "text_delta", delta: String(source.text) };
              } else if (source.type === "thinking") {
                blocks.set(index, { type: "thinking", text: String(source.thinking ?? ""), signature: source.signature });
                if (source.thinking) yield { type: "thinking_delta", delta: String(source.thinking) };
              } else if (source.type === "tool_use") {
                const id = String(source.id ?? `tool_${index}`);
                const name = String(source.name ?? "");
                blocks.set(index, {
                  type: "tool_use",
                  id,
                  name,
                  inputJson: isPlainObject(source.input) && Object.keys(source.input).length ? JSON.stringify(source.input) : "",
                  ended: false,
                });
                yield { type: "tool_call_start", id, name };
              }
              break;
            }
            case "content_block_delta": {
              const index = Number.isInteger(payload.index) ? payload.index : 0;
              const delta = isPlainObject(payload.delta) ? payload.delta : {};
              const block = shadowBlock(index);
              if (delta.type === "text_delta") {
                const text = String(delta.text ?? "");
                if (text) {
                  if (block && block.type === "text") block.text += text;
                  else blocks.set(index, { type: "text", text });
                  yield { type: "text_delta", delta: text };
                }
              } else if (delta.type === "thinking_delta") {
                const text = String(delta.thinking ?? "");
                if (text) {
                  if (block && block.type === "thinking") block.text += text;
                  else blocks.set(index, { type: "thinking", text });
                  yield { type: "thinking_delta", delta: text };
                }
              } else if (delta.type === "signature_delta" && block?.type === "thinking") {
                block.signature = (block.signature || "") + String(delta.signature ?? "");
              } else if (delta.type === "input_json_delta") {
                const partial = String(delta.partial_json ?? "");
                if (block && block.type === "tool_use") {
                  block.inputJson += partial;
                  if (partial) yield { type: "tool_call_delta", id: block.id, delta: partial };
                }
              }
              break;
            }
            case "content_block_stop": {
              const index = Number.isInteger(payload.index) ? payload.index : 0;
              const block = shadowBlock(index);
              if (block && block.type === "tool_use" && !block.ended) {
                block.ended = true;
                const { args, argumentsError } = parseToolInput(block.inputJson);
                const event = { type: "tool_call_end", id: block.id, name: block.name, args };
                if (argumentsError) event.argumentsError = argumentsError;
                yield event;
              }
              break;
            }
            case "message_delta": {
              const delta = isPlainObject(payload.delta) ? payload.delta : {};
              if (typeof delta.stop_reason === "string" && delta.stop_reason) stopReason = delta.stop_reason;
              if (isPlainObject(payload.usage)) usage = anthropicUsageToKernel(payload.usage, usage);
              break;
            }
            case "message_stop": {
              // Close any tool call the provider never terminated.
              for (const [, block] of [...blocks.entries()].sort((a, b) => a[0] - b[0])) {
                if (block.type === "tool_use" && !block.ended) {
                  block.ended = true;
                  const { args, argumentsError } = parseToolInput(block.inputJson);
                  const event = { type: "tool_call_end", id: block.id, name: block.name, args };
                  if (argumentsError) event.argumentsError = argumentsError;
                  yield event;
                }
              }
              const mapped = stopReason ? stopReasonFromAnthropic(stopReason) : STOP_REASONS.UNKNOWN;
              const finalStopReason = mapped === STOP_REASONS.UNKNOWN
                ? ([...blocks.values()].some((b) => b.type === "tool_use") ? STOP_REASONS.TOOL_CALLS : STOP_REASONS.STOP)
                : mapped;
              const finalMessage = buildMessage(finalStopReason);
              yield { type: "usage", usage: finalMessage.usage };
              yield { type: "finish", reason: finalMessage.stopReason, message: finalMessage };
              return;
            }
            default:
              // ping / unknown frames carry nothing for the kernel.
              break;
          }
        }
      } catch (err) {
        if (signal?.aborted || err?.name === "AbortError") {
          yield abortedEvent();
          return;
        }
        yield { type: "error", message: redactSecret(err?.message || "模型流中断", key) || "模型流中断", retryable: true };
        return;
      }

      if (signal?.aborted) {
        yield abortedEvent();
        return;
      }

      yield { type: "error", message: "模型流在 message_stop 前中断", retryable: true };
    },
  };
}

// Expose the exact provider framer to the migration parity suite.
export { sseFrames as providerFrames };
