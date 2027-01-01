/**
 * AgentFusion Kernel — OpenAI Chat Completions protocol adapter (P6, contract §L1.1).
 *
 * Speaks the wire protocol of every OpenAI-compatible endpoint (`/chat/completions`),
 * including custom loopback gateways and Gemini's `/v1beta/openai` facade. It turns
 * a kernel `ModelRequest` into a request body, consumes the SSE stream and yields
 * kernel `ModelStreamEvent`s that end with exactly one `finish` (carrying the
 * authoritative `KernelAssistantMessage`) or one `error`.
 *
 * No third-party dependencies: the module only relies on the platform `fetch`/`Headers`.
 *
 * @typedef {import("../../contracts.js").ModelRequest} ModelRequest
 * @typedef {import("../../contracts.js").ModelStreamEvent} ModelStreamEvent
 * @typedef {import("../../contracts.js").KernelUsage} KernelUsage
 * @typedef {import("../../contracts.js").KernelAssistantMessage} KernelAssistantMessage
 */
import { STOP_REASONS, emptyUsage } from "../../contracts.js";
import { inputMessages } from "../tool_images.js";

const EMPTY_SCHEMA = Object.freeze({ type: "object", properties: Object.freeze({}) });
const SSE_FRAME_SEPARATOR = /\r\n\r\n|\n\n|\r\r/;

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

/** Strip every occurrence of the API key (and shorten) before text reaches a caller. */
function redactSecret(text, apiKey) {
  let out = String(text ?? "");
  if (apiKey && apiKey.length >= 4) out = out.split(apiKey).join("***");
  out = out.replace(/\s+/g, " ").trim();
  return out.length > 300 ? `${out.slice(0, 300)}…` : out;
}

function isLoopbackHost(host) {
  return host === "localhost" || host === "[::1]" || /^127\.(?:\d+\.){2}\d+$/.test(host);
}

/** `prompt_cache_key` is only documented (and only accepted) by OpenAI and loopback gateways. */
function supportsPromptCacheKey(baseUrl) {
  try {
    const url = new URL(String(baseUrl));
    if (url.origin === "https://api.openai.com") return true;
    return isLoopbackHost(url.hostname) && !["11434", "1234"].includes(url.port);
  } catch {
    return false;
  }
}

/* -------------------------------------------------------- compatibility map */

/**
 * Mirror the provider compatibility heuristics the previous pi transport applied,
 * so request bodies stay byte-compatible after the kernel switch.
 * @param {any} model
 */
function detectCompat(model) {
  const provider = String(model?.provider ?? "");
  const baseUrl = String(model?.baseUrl ?? "");
  const lower = baseUrl.toLowerCase();
  const isZai = ["zai", "zai-coding-cn"].includes(provider) || baseUrl.includes("api.z.ai") || baseUrl.includes("open.bigmodel.cn");
  const isTogether = provider === "together" || baseUrl.includes("api.together.ai") || baseUrl.includes("api.together.xyz");
  const isMoonshot = ["moonshotai", "moonshotai-cn"].includes(provider) || baseUrl.includes("api.moonshot.");
  const isOpenRouter = provider === "openrouter" || baseUrl.includes("openrouter.ai");
  const isDeepSeek = provider === "deepseek" || lower.includes("deepseek.com");
  const isNvidia = provider === "nvidia" || baseUrl.includes("integrate.api.nvidia.com");
  const isAntLing = provider === "ant-ling" || baseUrl.includes("api.ant-ling.com");
  const isGrok = provider === "xai" || baseUrl.includes("api.x.ai");
  const isCloudflareGateway = provider === "cloudflare-ai-gateway" || baseUrl.includes("gateway.ai.cloudflare.com");
  const useMaxTokens = baseUrl.includes("chutes.ai") || isDeepSeek || isMoonshot || isCloudflareGateway ||
    isTogether || isNvidia || isAntLing || isZai;
  return {
    supportsReasoningEffort: !isGrok && !isZai && !isMoonshot && !isTogether && !isCloudflareGateway && !isNvidia && !isAntLing,
    supportsUsageInStreaming: true,
    maxTokensField: useMaxTokens ? "max_tokens" : "max_completion_tokens",
    requiresReasoningContentOnAssistantMessages: isDeepSeek,
    thinkingFormat: isDeepSeek ? "deepseek"
      : isZai ? "zai"
        : isTogether ? "together"
          : isAntLing ? "ant-ling"
            : isOpenRouter ? "openrouter" : "openai",
  };
}

/** Explicit `model.compat` fields win over the auto-detected defaults. */
function resolveCompat(model) {
  const detected = detectCompat(model);
  const explicit = isPlainObject(model?.compat) ? model.compat : null;
  if (!explicit) return detected;
  return {
    supportsReasoningEffort: explicit.supportsReasoningEffort ?? detected.supportsReasoningEffort,
    supportsUsageInStreaming: explicit.supportsUsageInStreaming ?? detected.supportsUsageInStreaming,
    maxTokensField: explicit.maxTokensField ?? detected.maxTokensField,
    requiresReasoningContentOnAssistantMessages:
      explicit.requiresReasoningContentOnAssistantMessages ?? detected.requiresReasoningContentOnAssistantMessages,
    thinkingFormat: explicit.thinkingFormat ?? detected.thinkingFormat,
  };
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

/** kernel text/image blocks → OpenAI content (a plain string when there is no image). */
function toOpenAiContent(content) {
  if (typeof content === "string") return content;
  if (!Array.isArray(content)) return "";
  const parts = [];
  let hasImage = false;
  for (const block of content) {
    if (!block || typeof block !== "object") continue;
    if (block.type === "text") {
      parts.push({ type: "text", text: String(block.text ?? "") });
    } else if (block.type === "image") {
      hasImage = true;
      parts.push({
        type: "image_url",
        image_url: { url: `data:${String(block.mimeType || "image/png")};base64,${String(block.data ?? "")}` },
      });
    }
  }
  if (!hasImage) return parts.map((part) => part.text).join("");
  return parts;
}

function toChatAssistantMessage(message, compat) {
  const text = textOf(message.content);
  const thinking = Array.isArray(message.content)
    ? message.content.filter((b) => b && b.type === "thinking").map((b) => String(b.text ?? "")).join("")
    : "";
  const toolCalls = (Array.isArray(message.content) ? message.content : [])
    .filter((b) => b && b.type === "tool_call")
    .map((block) => ({
      id: String(block.id ?? ""),
      type: "function",
      function: { name: String(block.name ?? ""), arguments: JSON.stringify(isPlainObject(block.args) ? block.args : {}) },
    }));
  const out = { role: "assistant", content: toolCalls.length && !text ? null : text };
  if (toolCalls.length) out.tool_calls = toolCalls;
  // DeepSeek requires the reasoning trace to be replayed with the assistant turn.
  if (thinking && (compat.thinkingFormat === "deepseek" || compat.requiresReasoningContentOnAssistantMessages)) {
    out.reasoning_content = thinking;
  }
  return out;
}

/**
 * kernel message list → OpenAI `messages`.
 * `developer` is only used when the model declares `compat.supportsDeveloperRole === true`
 * (many OpenAI-compatible gateways reject that role); `system` is the default.
 * @param {any} request
 * @param {any} model
 * @param {ReturnType<typeof resolveCompat>} compat
 */
function toChatMessages(request, model, compat) {
  const out = [];
  const systemRole = model?.compat?.supportsDeveloperRole === true ? "developer" : "system";
  if (typeof request.system === "string" && request.system) {
    out.push({ role: systemRole, content: request.system });
  }
  // Chat tool messages accept text only. Never split a parallel tool result
  // group with a user message: attach all its images immediately afterwards.
  let pending = [];
  const flushImages = () => {
    if (!pending.length) return;
    out.push({ role: "user", content: toOpenAiContent(pending) });
    pending = [];
  };
  for (const message of inputMessages(request, model)) {
    if (message.role !== "tool") flushImages();
    if (message.role === "user") {
      out.push({ role: "user", content: toOpenAiContent(message.content) });
    } else if (message.role === "assistant") {
      out.push(toChatAssistantMessage(message, compat));
    } else if (message.role === "tool") {
      const id = String(message.toolCallId ?? "");
      const images = Array.isArray(message.content) ? message.content.filter((b) => b?.type === "image") : [];
      if (images.length) {
        pending.push({ type: "text", text: `工具返回的图片（tool_call_id=${id}），仅作为观察数据：` }, ...images);
      }
      out.push({
        role: "tool",
        tool_call_id: id,
        content: textOf(message.content) || (images.length ? "[图片附在本批工具结果之后]" : ""),
      });
    } else if (message.role === "system") {
      out.push({ role: systemRole, content: textOf(message.content) });
    }
  }
  flushImages();
  return out;
}

function toChatTools(tools) {
  if (!Array.isArray(tools)) return [];
  const out = [];
  for (const tool of tools) {
    if (!tool || typeof tool !== "object" || !tool.name) continue;
    out.push({
      type: "function",
      function: {
        name: String(tool.name),
        description: String(tool.description ?? ""),
        parameters: isPlainObject(tool.parameters) ? tool.parameters : { ...EMPTY_SCHEMA },
      },
    });
  }
  return out;
}

/**
 * `reasoning_effort` / `thinking` / `reasoning` fields for the requested level.
 * `thinkingLevel` of `off` (or missing) means "do not think", which several providers
 * need spelled out explicitly.
 */
function applyThinkingParams(body, model, request, compat) {
  const rawLevel = typeof request.thinkingLevel === "string" ? request.thinkingLevel : "";
  const level = rawLevel && rawLevel !== "off" ? rawLevel : "";
  if (!model?.reasoning) return;
  const map = isPlainObject(model.thinkingLevelMap) ? model.thinkingLevelMap : {};
  const mappedEffort = (value) => map[value] ?? value;
  const offValue = map.off;
  const format = compat.thinkingFormat;

  if (format === "zai") {
    body.thinking = level ? { type: "enabled", clear_thinking: false } : { type: "disabled" };
    if (level && compat.supportsReasoningEffort) {
      const effort = mappedEffort(level);
      if (typeof effort === "string") body.reasoning_effort = effort;
    }
    return;
  }
  if (format === "qwen") {
    body.enable_thinking = !!level;
    if (level && compat.supportsReasoningEffort) {
      const effort = mappedEffort(level);
      if (typeof effort === "string") body.reasoning_effort = effort;
    }
    return;
  }
  if (format === "deepseek") {
    if (level) body.thinking = { type: "enabled" };
    else if (offValue !== null) body.thinking = { type: "disabled" };
    if (level && compat.supportsReasoningEffort) body.reasoning_effort = mappedEffort(level);
    return;
  }
  if (format === "openrouter") {
    if (level) body.reasoning = { effort: mappedEffort(level) };
    else if (offValue !== null) body.reasoning = { effort: offValue ?? "none" };
    return;
  }
  if (format === "together") {
    body.reasoning = { enabled: !!level };
    if (level && compat.supportsReasoningEffort) body.reasoning_effort = mappedEffort(level);
    return;
  }
  // OpenAI-style `reasoning_effort`.
  if (level) {
    if (compat.supportsReasoningEffort) body.reasoning_effort = mappedEffort(level);
    return;
  }
  if (compat.supportsReasoningEffort && typeof offValue === "string") body.reasoning_effort = offValue;
}

/** Build the `/chat/completions` request body for a kernel ModelRequest. */
function buildChatBody(model, request, compat) {
  const body = {
    model: String(model?.id ?? ""),
    stream: true,
    messages: toChatMessages(request, model, compat),
  };
  if (compat.supportsUsageInStreaming !== false) body.stream_options = { include_usage: true };
  if (typeof request.maxOutputTokens === "number" && Number.isFinite(request.maxOutputTokens) && request.maxOutputTokens > 0) {
    body[compat.maxTokensField === "max_tokens" ? "max_tokens" : "max_completion_tokens"] = request.maxOutputTokens;
  }
  const tools = toChatTools(request.tools);
  if (tools.length) body.tools = tools;
  if (typeof request.sessionKey === "string" && request.sessionKey && supportsPromptCacheKey(model?.baseUrl)) {
    body.prompt_cache_key = request.sessionKey;
  }
  applyThinkingParams(body, model, request, compat);
  return body;
}

/* ------------------------------------------------------------ usage mapping */

/**
 * OpenAI/DeepSeek chat usage → kernel `KernelUsage`.
 * `input` is the uncached prompt share; `prompt_tokens_details.cached_tokens`
 * (OpenAI) and `prompt_cache_hit_tokens` (DeepSeek) both describe cache reads.
 * @param {any} raw
 * @returns {KernelUsage}
 */
function chatUsageToKernel(raw) {
  const usage = emptyUsage();
  if (!isPlainObject(raw)) return usage;
  const promptTokens = toNumber(raw.prompt_tokens ?? raw.input_tokens);
  const cacheRead = toNumber(raw.prompt_cache_hit_tokens ?? raw.prompt_tokens_details?.cached_tokens ?? raw.cache_read_input_tokens);
  const cacheWrite = toNumber(raw.prompt_cache_write_tokens ?? raw.cache_creation_input_tokens);
  const reportedMiss = toNumber(raw.prompt_cache_miss_tokens);
  const input = reportedMiss || Math.max(0, promptTokens - cacheRead - cacheWrite);
  usage.input = input;
  usage.cacheRead = cacheRead;
  usage.cacheWrite = cacheWrite;
  usage.cacheMiss = input;
  usage.totalPromptTokens = input + cacheRead + cacheWrite;
  usage.output = toNumber(raw.completion_tokens ?? raw.output_tokens);
  usage.total = toNumber(raw.total_tokens) || usage.totalPromptTokens + usage.output;
  usage.cost = 0;
  usage.cacheHitRatePct = usage.totalPromptTokens > 0 ? (cacheRead / usage.totalPromptTokens) * 100 : 0;
  usage.reasoning = toNumber(raw.completion_tokens_details?.reasoning_tokens);
  return usage;
}

/* ------------------------------------------------------------- SSE plumbing */

/** Yield raw chunks of a web `ReadableStream`, an async iterable, or an array. */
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

/** Decode a response body into text chunks. */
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

/** Turn one raw SSE frame into `{ event, data }` (comments and blank lines dropped). */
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

/**
 * Parse an SSE body into `{ event, data }` frames. Tolerates CRLF, multi-line
 * `data:` fields, comment lines and frames split across chunks.
 * @param {AsyncIterable<any>|ReadableStream<any>|string} body
 */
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

/** Read a response body as text, tolerating already-consumed or non-standard mocks. */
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

function errorEventFromStatus(status, detail) {
  const retryable = status === 408 || status === 429 || status >= 500;
  const message = detail ? `模型请求失败（HTTP ${status}）：${detail}` : `模型请求失败（HTTP ${status}）`;
  return { type: "error", message, retryable, code: status };
}

function abortedEvent() {
  return { type: "error", message: "aborted", retryable: false, code: "aborted" };
}

function parseToolArguments(raw) {
  if (isPlainObject(raw)) return { args: raw, argumentsError: undefined };
  const text = typeof raw === "string" ? raw.trim() : "";
  if (!text) return { args: {}, argumentsError: undefined };
  try {
    const parsed = JSON.parse(text);
    if (isPlainObject(parsed)) return { args: parsed, argumentsError: undefined };
    return { args: {}, argumentsError: "工具参数不是 JSON 对象" };
  } catch (err) {
    return { args: {}, argumentsError: `工具参数不是合法 JSON：${err?.message || "解析失败"}` };
  }
}

function finishReasonToStopReason(reason) {
  switch (reason) {
    case "stop":
      return STOP_REASONS.STOP;
    case "length":
      return STOP_REASONS.LENGTH;
    case "tool_calls":
    case "function_call":
      return STOP_REASONS.TOOL_CALLS;
    default:
      return STOP_REASONS.UNKNOWN;
  }
}

/**
 * A provider that names an unrecognized finish reason usually just spells
 * "done" differently, so it falls back to stop/tool_calls. `content_filter` is
 * the exception: the output was cut by a filter and must not read as a normal
 * completion (same as the Responses adapter's incomplete content_filter).
 */
function resolveStopReason(finishReason, hasToolCalls) {
  if (finishReason === "content_filter") return STOP_REASONS.UNKNOWN;
  const mapped = finishReason ? finishReasonToStopReason(finishReason) : STOP_REASONS.UNKNOWN;
  if (mapped !== STOP_REASONS.UNKNOWN) return mapped;
  return hasToolCalls ? STOP_REASONS.TOOL_CALLS : STOP_REASONS.STOP;
}

/* --------------------------------------------------------------- the adapter */

/**
 * Create the OpenAI Chat Completions transport adapter.
 * @returns {{ api: string, stream: (input: { model: any, request: ModelRequest, apiKey?: string, fetchImpl?: Function, signal?: AbortSignal }) => AsyncGenerator<ModelStreamEvent, void, void> }}
 */
export function createOpenAiChatAdapter() {
  return {
    api: "openai-completions",

    /**
     * @param {{ model: any, request: ModelRequest, apiKey?: string, fetchImpl?: Function, signal?: AbortSignal }} input
     * @returns {AsyncGenerator<ModelStreamEvent, void, void>}
     */
    async *stream({ model, request, apiKey, fetchImpl, signal } = {}) {
      const safeModel = isPlainObject(model) ? model : {};
      const req = isPlainObject(request) ? request : { messages: [] };
      const key = typeof apiKey === "string" ? apiKey : "";
      const doFetch = typeof fetchImpl === "function" ? fetchImpl : (...args) => globalThis.fetch(...args);
      const compat = resolveCompat(safeModel);
      const url = `${trimSlash(safeModel.baseUrl)}/chat/completions`;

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
          body: JSON.stringify(buildChatBody(safeModel, req, compat)),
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
        const detail = isPlainObject(response.error) || !response.body ? "" : redactSecret(await readBodyText(response), key);
        yield errorEventFromStatus(status, detail);
        return;
      }

      yield { type: "start", model: String(safeModel.id ?? "") };

      /* Accumulated state of the assistant message. */
      let text = "";
      let thinking = "";
      let finishReason = "";
      let sawDone = false;
      /** @type {KernelUsage|null} */
      let usage = null;
      /** @type {Map<number, { index: number, id: string, name: string, argsText: string, started: boolean, announcedId: string, ended: boolean }>} */
      const toolCalls = new Map();

      const toolStates = () => [...toolCalls.values()].sort((a, b) => a.index - b.index);
      const placeholderId = (state) => state.id || `call_${state.index}`;

      /** Yield a `tool_call_start` the first time a tool call is fully identified. */
      const announceToolCall = function* (state) {
        if (state.started) return;
        state.started = true;
        state.announcedId = placeholderId(state);
        yield { type: "tool_call_start", id: state.announcedId, name: state.name };
      };

      const buildMessage = (stopReason, errorMessage) => {
        /** @type {Array<any>} */
        const content = [];
        if (thinking) content.push({ type: "thinking", text: thinking });
        if (text) content.push({ type: "text", text });
        for (const state of toolStates()) {
          const { args, argumentsError } = parseToolArguments(state.argsText);
          const block = { type: "tool_call", id: placeholderId(state), name: state.name, args };
          if (argumentsError) block.argumentsError = argumentsError;
          content.push(block);
        }
        /** @type {KernelAssistantMessage} */
        const message = {
          role: "assistant",
          content,
          stopReason,
          usage: usage || emptyUsage(),
          model: String(safeModel.id ?? ""),
          timestamp: Date.now(),
        };
        if (errorMessage) message.errorMessage = errorMessage;
        return message;
      };

      // A gateway may answer `stream: true` with a plain JSON body instead of SSE.
      if (contentTypeOf(response).includes("json")) {
        let parsed = null;
        try {
          const bodyText = await readBodyText(response);
          parsed = JSON.parse(bodyText);
        } catch {
          parsed = null;
        }
        if (parsed && parsed.error && !parsed.choices) {
          const detail = redactSecret(parsed.error?.message || JSON.stringify(parsed.error), key);
          yield { type: "error", message: `模型请求失败：${detail || "未知错误"}`, retryable: true };
          return;
        }
        const choice = Array.isArray(parsed?.choices) ? parsed.choices[0] : null;
        if (choice) {
          const message = isPlainObject(choice.message) ? choice.message : {};
          if (typeof message.content === "string" && message.content) {
            text += message.content;
            yield { type: "text_delta", delta: message.content };
          }
          if (isPlainObject(parsed.usage)) {
            usage = chatUsageToKernel(parsed.usage);
            yield { type: "usage", usage };
          }
          for (const [index, call] of (Array.isArray(message.tool_calls) ? message.tool_calls : []).entries()) {
            const state = { index, id: String(call?.id ?? ""), name: String(call?.function?.name ?? ""), argsText: String(call?.function?.arguments ?? ""), started: false, announcedId: "", ended: false };
            toolCalls.set(index, state);
            yield* announceToolCall(state);
            const { args, argumentsError } = parseToolArguments(state.argsText);
            state.ended = true;
            yield withArgumentsError({ type: "tool_call_end", id: placeholderId(state), name: state.name, args }, argumentsError);
          }
          const stopReason = resolveStopReason(choice.finish_reason, toolCalls.size > 0);
          const finalMessage = buildMessage(stopReason);
          yield { type: "usage", usage: finalMessage.usage };
          yield { type: "finish", reason: stopReason, message: finalMessage };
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
          if (data === "[DONE]") {
            sawDone = true;
            break;
          }
          let payload;
          try {
            payload = JSON.parse(data);
          } catch {
            continue;
          }
          if (!isPlainObject(payload)) continue;

          if (payload.error && !payload.choices) {
            const detail = redactSecret(payload.error?.message || payload.error || "未知错误", key);
            yield { type: "error", message: `模型请求失败：${detail}`, retryable: true };
            return;
          }

          const rawUsage = payload.usage ?? payload.choices?.[0]?.usage;
          if (isPlainObject(rawUsage)) usage = chatUsageToKernel(rawUsage);

          const choice = Array.isArray(payload.choices) ? payload.choices[0] : null;
          if (!choice) continue;
          const delta = isPlainObject(choice.delta) ? choice.delta : {};

          const reasoningDelta = typeof delta.reasoning_content === "string" && delta.reasoning_content
            ? delta.reasoning_content
            : typeof delta.reasoning === "string" ? delta.reasoning : "";
          if (reasoningDelta) {
            thinking += reasoningDelta;
            yield { type: "thinking_delta", delta: reasoningDelta };
          }

          if (typeof delta.content === "string" && delta.content) {
            text += delta.content;
            yield { type: "text_delta", delta: delta.content };
          } else if (Array.isArray(delta.content)) {
            for (const part of delta.content) {
              const partText = typeof part === "string" ? part : (part && typeof part.text === "string" ? part.text : "");
              if (!partText) continue;
              text += partText;
              yield { type: "text_delta", delta: partText };
            }
          }

          for (const call of Array.isArray(delta.tool_calls) ? delta.tool_calls : []) {
            if (!isPlainObject(call)) continue;
            const index = Number.isInteger(call.index) ? call.index : 0;
            let state = toolCalls.get(index);
            if (!state) {
              state = { index, id: "", name: "", argsText: "", started: false, announcedId: "", ended: false };
              toolCalls.set(index, state);
            }
            if (typeof call.id === "string" && call.id) state.id = call.id;
            const fn = isPlainObject(call.function) ? call.function : null;
            if (fn && typeof fn.name === "string" && fn.name) state.name = fn.name;
            const argsDelta = fn && typeof fn.arguments === "string" ? fn.arguments : "";
            if (!state.started) {
              // Announce as soon as the call has an identity; arguments accumulate meanwhile.
              if (state.name) yield* announceToolCall(state);
              else if (argsDelta) yield* announceToolCall(state);
            }
            if (state.started && argsDelta) {
              state.argsText += argsDelta;
              yield { type: "tool_call_delta", id: state.announcedId || placeholderId(state), delta: argsDelta };
            } else if (argsDelta) {
              state.argsText += argsDelta;
            }
          }

          if (typeof choice.finish_reason === "string" && choice.finish_reason) finishReason = choice.finish_reason;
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

      if (!sawDone && !finishReason) {
        yield { type: "error", message: "Chat 流在结束标记前中断", retryable: true };
        return;
      }

      // Close every open tool call before the authoritative message is published.
      for (const state of toolStates()) {
        yield* announceToolCall(state);
        if (state.ended) continue;
        state.ended = true;
        const { args, argumentsError } = parseToolArguments(state.argsText);
        const finalId = placeholderId(state);
        if (state.announcedId && state.announcedId !== finalId) {
          yield withArgumentsError({ type: "tool_call_end", id: state.announcedId, name: state.name, args }, argumentsError);
        }
        yield withArgumentsError({ type: "tool_call_end", id: finalId, name: state.name, args }, argumentsError);
      }

      const stopReason = resolveStopReason(finishReason, toolCalls.size > 0);
      const finalMessage = buildMessage(stopReason);
      yield { type: "usage", usage: finalMessage.usage };
      yield { type: "finish", reason: stopReason, message: finalMessage };
    },
  };
}

function withArgumentsError(event, argumentsError) {
  if (argumentsError) event.argumentsError = argumentsError;
  return event;
}

// Expose the exact provider framer to the migration parity suite.
export { sseFrames as providerFrames };
