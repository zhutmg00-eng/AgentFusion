/**
 * AgentFusion Kernel — OpenAI Responses protocol adapter (P6, contract §L1.2).
 *
 * Speaks `POST <baseUrl>/responses` with `stream: true` and the Responses event
 * vocabulary (`response.output_text.*`, `response.output_item.*`,
 * `response.function_call_arguments.*`, `response.completed` / `response.failed`).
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

const EMPTY_SCHEMA = Object.freeze({ type: "object", properties: Object.freeze({}) });
const SSE_FRAME_SEPARATOR = /\r\n\r\n|\n\n|\r\r/;
const RETRYABLE_RESPONSE_ERROR_CODES = new Set(["server_error", "rate_limit_exceeded", "rate_limit_error", "overloaded"]);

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

function toInputContent(content, textType) {
  if (typeof content === "string") return content ? [{ type: textType, text: content }] : [];
  if (!Array.isArray(content)) return [];
  const out = [];
  for (const block of content) {
    if (!block || typeof block !== "object") continue;
    if (block.type === "text") {
      const text = String(block.text ?? "");
      if (text) out.push({ type: textType, text });
    } else if (block.type === "image") {
      out.push({
        type: "input_image",
        detail: "auto",
        image_url: `data:${String(block.mimeType || "image/png")};base64,${String(block.data ?? "")}`,
      });
    }
  }
  return out;
}

/** kernel message list → Responses `input` items. @param {any} request */
function toResponsesInput(request, model) {
  const items = [];
  for (const message of inputMessages(request, model)) {
    if (message.role === "user") {
      const content = toInputContent(message.content, "input_text");
      if (content.length) items.push({ role: "user", content });
    } else if (message.role === "system") {
      const content = toInputContent(message.content, "input_text");
      if (content.length) items.push({ role: "system", content });
    } else if (message.role === "assistant") {
      const content = toInputContent(message.content, "output_text");
      if (content.length) items.push({ role: "assistant", content });
      for (const block of Array.isArray(message.content) ? message.content : []) {
        if (!block || block.type !== "tool_call") continue;
        items.push({
          type: "function_call",
          call_id: String(block.id ?? ""),
          name: String(block.name ?? ""),
          arguments: JSON.stringify(isPlainObject(block.args) ? block.args : {}),
        });
      }
    } else if (message.role === "tool") {
      items.push({
        type: "function_call_output",
        call_id: String(message.toolCallId ?? ""),
        output: hasImage(message.content) ? toInputContent(message.content, "input_text") : textOf(message.content),
      });
    }
  }
  return items;
}

function toResponsesTools(tools) {
  if (!Array.isArray(tools)) return [];
  const out = [];
  for (const tool of tools) {
    if (!tool || typeof tool !== "object" || !tool.name) continue;
    out.push({
      type: "function",
      name: String(tool.name),
      description: String(tool.description ?? ""),
      parameters: isPlainObject(tool.parameters) ? tool.parameters : { ...EMPTY_SCHEMA },
    });
  }
  return out;
}

/** Build the `/responses` request body for a kernel ModelRequest. */
function buildResponsesBody(model, request) {
  const body = {
    model: String(model?.id ?? ""),
    stream: true,
    input: toResponsesInput(request, model),
  };
  const instructions = typeof request.system === "string" ? request.system : "";
  if (instructions) body.instructions = instructions;
  if (typeof request.maxOutputTokens === "number" && Number.isFinite(request.maxOutputTokens) && request.maxOutputTokens > 0) {
    body.max_output_tokens = request.maxOutputTokens;
  }
  const tools = toResponsesTools(request.tools);
  if (tools.length) body.tools = tools;

  if (model?.reasoning) {
    const rawLevel = typeof request.thinkingLevel === "string" ? request.thinkingLevel : "";
    const level = rawLevel && rawLevel !== "off" ? rawLevel : "";
    const map = isPlainObject(model.thinkingLevelMap) ? model.thinkingLevelMap : {};
    if (level) body.reasoning = { effort: map[level] ?? level, summary: "auto" };
    else if (map.off !== null) body.reasoning = { effort: map.off ?? "none" };
  }
  return body;
}

/* ------------------------------------------------------------ usage mapping */

/** Responses usage → kernel `KernelUsage` (input excludes cached / cache-write tokens). */
function responsesUsageToKernel(raw) {
  const usage = emptyUsage();
  if (!isPlainObject(raw)) return usage;
  const details = isPlainObject(raw.input_tokens_details) ? raw.input_tokens_details : {};
  const cacheRead = toNumber(details.cached_tokens);
  const cacheWrite = toNumber(details.cache_write_tokens);
  const input = Math.max(0, toNumber(raw.input_tokens) - cacheRead - cacheWrite);
  usage.input = input;
  usage.cacheRead = cacheRead;
  usage.cacheWrite = cacheWrite;
  usage.cacheMiss = input;
  usage.totalPromptTokens = input + cacheRead + cacheWrite;
  usage.output = toNumber(raw.output_tokens);
  usage.total = toNumber(raw.total_tokens) || usage.totalPromptTokens + usage.output;
  usage.cost = 0;
  usage.cacheHitRatePct = usage.totalPromptTokens > 0 ? (cacheRead / usage.totalPromptTokens) * 100 : 0;
  usage.reasoning = toNumber(raw.output_tokens_details?.reasoning_tokens);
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

function parseFunctionArguments(raw) {
  if (isPlainObject(raw)) return { args: raw, argumentsError: undefined };
  const text = String(raw ?? "").trim();
  if (!text) return { args: {}, argumentsError: undefined };
  try {
    const parsed = JSON.parse(text);
    if (isPlainObject(parsed)) return { args: parsed, argumentsError: undefined };
    return { args: {}, argumentsError: "工具参数不是 JSON 对象" };
  } catch (err) {
    return { args: {}, argumentsError: `工具参数不是合法 JSON：${err?.message || "解析失败"}` };
  }
}

/* --------------------------------------------------------------- the adapter */

/**
 * Create the OpenAI Responses transport adapter.
 * @returns {{ api: string, stream: (input: { model: any, request: ModelRequest, apiKey?: string, fetchImpl?: Function, signal?: AbortSignal }) => AsyncGenerator<ModelStreamEvent, void, void> }}
 */
export function createOpenAiResponsesAdapter() {
  return {
    api: "openai-responses",

    /**
     * @param {{ model: any, request: ModelRequest, apiKey?: string, fetchImpl?: Function, signal?: AbortSignal }} input
     * @returns {AsyncGenerator<ModelStreamEvent, void, void>}
     */
    async *stream({ model, request, apiKey, fetchImpl, signal } = {}) {
      const safeModel = isPlainObject(model) ? model : {};
      const req = isPlainObject(request) ? request : { messages: [] };
      const key = typeof apiKey === "string" ? apiKey : "";
      const doFetch = typeof fetchImpl === "function" ? fetchImpl : (...args) => globalThis.fetch(...args);
      const url = `${trimSlash(safeModel.baseUrl)}/responses`;

      const headers = new Headers();
      headers.set("content-type", "application/json");
      headers.set("accept", "text/event-stream");
      if (key) headers.set("authorization", `Bearer ${key}`);

      /** @type {Response|any} */
      let response;
      try {
        response = await doFetch(url, {
          method: "POST",
          headers,
          body: JSON.stringify(buildResponsesBody(safeModel, req)),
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
        yield {
          type: "error",
          message: detail ? `模型请求失败（HTTP ${status}）：${detail}` : `模型请求失败（HTTP ${status}）`,
          retryable: status === 408 || status === 429 || status >= 500,
          code: status,
        };
        return;
      }

      yield { type: "start", model: String(safeModel.id ?? "") };

      let text = "";
      let thinking = "";
      /** @type {KernelUsage} */
      let usage = emptyUsage();
      /** @type {Array<{ itemId: string, callId: string, outputIndex: number|null, id: string, name: string, argsText: string, started: boolean, ended: boolean, order: number }>} */
      const toolCalls = [];
      /** @type {Map<string, boolean>} item id → saw a text delta */
      const sawTextDelta = new Map();

      const findTool = ({ itemId, callId, outputIndex } = {}) => {
        return toolCalls.find((state) =>
          (itemId && state.itemId === itemId) ||
          (callId && (state.callId === callId || state.id === callId)) ||
          (Number.isInteger(outputIndex) && state.outputIndex === outputIndex));
      };

      const ensureTool = ({ itemId, callId, outputIndex } = {}) => {
        let state = findTool({ itemId, callId, outputIndex });
        if (state) return state;
        state = {
          itemId: String(itemId ?? ""),
          callId: String(callId ?? ""),
          outputIndex: Number.isInteger(outputIndex) ? outputIndex : null,
          id: String(callId ?? ""),
          name: "",
          argsText: "",
          started: false,
          ended: false,
          order: toolCalls.length,
        };
        toolCalls.push(state);
        return state;
      };

      const toolIdOf = (state) => state.id || state.callId || `call_${state.order}`;

      const announceTool = function* (state) {
        if (state.started) return;
        state.started = true;
        yield { type: "tool_call_start", id: toolIdOf(state), name: state.name };
      };

      const closeTool = function* (state, rawArgs) {
        if (state.ended) return;
        state.ended = true;
        const { args, argumentsError } = parseFunctionArguments(rawArgs || state.argsText);
        const event = { type: "tool_call_end", id: toolIdOf(state), name: state.name, args };
        if (argumentsError) event.argumentsError = argumentsError;
        yield event;
      };

      /** Build the authoritative assistant message from a Responses `response` object. */
      const messageFromResponse = (payload, fallbackStopReason) => {
        const output = Array.isArray(payload?.output) ? payload.output : [];
        /** @type {Array<any>} */
        const content = [];
        let sawFunctionCall = false;
        for (const item of output) {
          if (!isPlainObject(item)) continue;
          if (item.type === "message") {
            for (const part of Array.isArray(item.content) ? item.content : []) {
              if (part?.type === "output_text" || part?.type === "text") {
                const value = String(part.text ?? "");
                if (value) content.push({ type: "text", text: value });
              } else if (part?.type === "refusal") {
                const value = String(part.refusal ?? "");
                if (value) content.push({ type: "text", text: value });
              }
            }
          } else if (item.type === "reasoning") {
            const parts = Array.isArray(item.summary) ? item.summary : Array.isArray(item.content) ? item.content : [];
            let value = "";
            for (const part of parts) {
              if (isPlainObject(part) && typeof part.text === "string") value += part.text;
            }
            if (value) content.push({ type: "thinking", text: value });
          } else if (item.type === "function_call") {
            sawFunctionCall = true;
            const { args, argumentsError } = parseFunctionArguments(item.arguments);
            const toolCall = {
              type: "tool_call",
              id: String(item.call_id || item.id || ""),
              name: String(item.name ?? ""),
              args,
            };
            if (argumentsError) toolCall.argumentsError = argumentsError;
            content.push(toolCall);
          }
        }
        // Fall back to what was streamed when the terminal response carried no output.
        if (!content.length) {
          if (thinking) content.push({ type: "thinking", text: thinking });
          if (text) content.push({ type: "text", text });
          for (const state of toolCalls) {
            sawFunctionCall = true;
            const { args, argumentsError } = parseFunctionArguments(state.argsText);
            const toolCall = { type: "tool_call", id: toolIdOf(state), name: state.name, args };
            if (argumentsError) toolCall.argumentsError = argumentsError;
            content.push(toolCall);
          }
        }
        if (payload?.usage) usage = responsesUsageToKernel(payload.usage);

        let stopReason = fallbackStopReason;
        if (!stopReason) {
          const status = String(payload?.status ?? "");
          const incomplete = isPlainObject(payload?.incomplete_details) ? payload.incomplete_details : {};
          if (status === "incomplete" && incomplete.reason === "max_output_tokens") stopReason = STOP_REASONS.LENGTH;
          else if (status === "incomplete" && incomplete.reason === "content_filter") stopReason = STOP_REASONS.UNKNOWN;
          else stopReason = sawFunctionCall || content.some((block) => block.type === "tool_call")
            ? STOP_REASONS.TOOL_CALLS
            : STOP_REASONS.STOP;
        }
        /** @type {KernelAssistantMessage} */
        const message = {
          role: "assistant",
          content,
          stopReason,
          usage,
          model: String(safeModel.id ?? ""),
          timestamp: Date.now(),
        };
        return message;
      };

      const failureEvent = (payload) => {
        const error = isPlainObject(payload?.response?.error) ? payload.response.error : (isPlainObject(payload?.error) ? payload.error : {});
        const code = String(error.code || error.type || "");
        const message = redactSecret(error.message || payload?.message || "response failed", key) || "response failed";
        return {
          type: "error",
          message,
          retryable: RETRYABLE_RESPONSE_ERROR_CODES.has(code),
          ...(code ? { code } : {}),
        };
      };

      // A gateway may answer `stream: true` with a plain JSON Response object.
      if (contentTypeOf(response).includes("json")) {
        let parsed = null;
        try {
          parsed = JSON.parse(await readBodyText(response));
        } catch {
          parsed = null;
        }
        if (parsed?.error && !parsed.output) {
          yield failureEvent(parsed);
          return;
        }
        if (parsed && (parsed.object === "response" || Array.isArray(parsed.output))) {
          const message = messageFromResponse(parsed);
          yield { type: "usage", usage: message.usage };
          yield { type: "finish", reason: message.stopReason, message };
          return;
        }
        yield { type: "error", message: "模型响应格式无法解析", retryable: true };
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
          if (data === "[DONE]") break;
          let payload;
          try {
            payload = JSON.parse(data);
          } catch {
            continue;
          }
          if (!isPlainObject(payload)) continue;
          const type = String(payload.type ?? frame.event ?? "");

          switch (type) {
            case "response.output_text.delta": {
              const delta = String(payload.delta ?? "");
              if (payload.item_id) sawTextDelta.set(String(payload.item_id), true);
              if (delta) {
                text += delta;
                yield { type: "text_delta", delta };
              }
              break;
            }
            case "response.output_text.done": {
              const itemId = String(payload.item_id ?? "");
              const value = String(payload.text ?? "");
              if (value && !sawTextDelta.get(itemId)) {
                text += value;
                yield { type: "text_delta", delta: value };
                sawTextDelta.set(itemId, true);
              }
              break;
            }
            case "response.reasoning_summary_text.delta":
            case "response.reasoning_text.delta": {
              const delta = String(payload.delta ?? "");
              if (delta) {
                thinking += delta;
                yield { type: "thinking_delta", delta };
              }
              break;
            }
            case "response.output_item.added": {
              const item = isPlainObject(payload.item) ? payload.item : null;
              if (item && item.type === "function_call") {
                const state = ensureTool({ itemId: item.id, callId: item.call_id, outputIndex: payload.output_index });
                state.id = String(item.call_id || item.id || state.id);
                state.name = String(item.name ?? state.name);
                if (typeof item.arguments === "string") state.argsText = item.arguments;
                yield* announceTool(state);
              }
              break;
            }
            case "response.function_call_arguments.delta": {
              const state = ensureTool({ itemId: payload.item_id, callId: payload.call_id, outputIndex: payload.output_index });
              const delta = String(payload.delta ?? "");
              if (delta) state.argsText += delta;
              yield* announceTool(state);
              if (delta) yield { type: "tool_call_delta", id: toolIdOf(state), delta };
              break;
            }
            case "response.output_item.done": {
              const item = isPlainObject(payload.item) ? payload.item : null;
              if (!item || item.type !== "function_call") break;
              const state = ensureTool({ itemId: item.id, callId: item.call_id, outputIndex: payload.output_index });
              state.id = String(item.call_id || item.id || state.id);
              state.name = String(item.name ?? state.name);
              const rawArgs = typeof item.arguments === "string" ? item.arguments : state.argsText;
              if (typeof item.arguments === "string" && item.arguments) state.argsText = item.arguments;
              yield* announceTool(state);
              yield* closeTool(state, rawArgs);
              break;
            }
            case "response.completed":
            case "response.incomplete": {
              const payloadResponse = isPlainObject(payload.response) ? payload.response : payload;
              // Close function calls the terminal response knows about but the stream did not.
              for (const state of toolCalls) {
                if (state.ended) continue;
                yield* announceTool(state);
                yield* closeTool(state, state.argsText);
              }
              const message = messageFromResponse(payloadResponse);
              yield { type: "usage", usage: message.usage };
              yield { type: "finish", reason: message.stopReason, message };
              return;
            }
            case "response.failed":
            case "error": {
              yield failureEvent(payload);
              return;
            }
            default:
              // response.created / response.in_progress / content_part.* / reasoning_summary_part.* carry nothing new.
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

      yield { type: "error", message: "模型流在 response.completed 前中断", retryable: true };
    },
  };
}

// Expose the exact provider framer to the migration parity suite.
export { sseFrames as providerFrames };
