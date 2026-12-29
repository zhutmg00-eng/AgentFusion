/**
 * AgentFusion Kernel v1 — pi transport adapter (contract §B).
 *
 * Translates a kernel `ModelRequest` into a pi `Context` and a pi
 * `ModelRuntime.streamSimple(model, context, options)` call, then translates the
 * pi `AssistantMessageEvent` stream back into kernel `ModelStreamEvent`s.
 *
 * The pi runtime and the model catalog are *injected* by the caller
 * (`runtime`, `resolveModel`, `defaultModel`) so this module never loads any pi
 * bundle and can be tested with a fake runtime.
 *
 * P6 note: the default transport is now the self-owned one
 * (`src/kernel/model/engine_transport.js`); this adapter stays only as the
 * pi-shaped compatibility bridge used by `engine.modelRuntime` tests.
 *
 * @typedef {import("../contracts.js").ModelRequest} ModelRequest
 * @typedef {import("../contracts.js").ModelStreamEvent} ModelStreamEvent
 * @typedef {import("../contracts.js").KernelUsage} KernelUsage
 * @typedef {import("../contracts.js").KernelAssistantMessage} KernelAssistantMessage
 */
import { STOP_REASONS } from "../contracts.js";

/** pi stop reason → kernel stop reason (unlisted values become "unknown"). */
const PI_TO_KERNEL_STOP_REASON = new Map([
  ["toolUse", STOP_REASONS.TOOL_CALLS],
  ["stop", STOP_REASONS.STOP],
  ["length", STOP_REASONS.LENGTH],
  ["aborted", STOP_REASONS.ABORTED],
  ["error", STOP_REASONS.ERROR],
]);

/** kernel stop reason → pi stop reason (history messages must carry a valid pi value). */
const KERNEL_TO_PI_STOP_REASON = new Map([
  [STOP_REASONS.TOOL_CALLS, "toolUse"],
  [STOP_REASONS.STOP, "stop"],
  [STOP_REASONS.LENGTH, "length"],
  [STOP_REASONS.ABORTED, "aborted"],
  [STOP_REASONS.ERROR, "error"],
  [STOP_REASONS.UNKNOWN, "stop"],
]);

const EMPTY_SCHEMA = Object.freeze({ type: "object", properties: Object.freeze({}) });

/* ------------------------------------------------------------------ helpers */

function toFinite(value) {
  const n = Number(value);
  return Number.isFinite(n) ? n : 0;
}

function isPlainObject(value) {
  return !!value && typeof value === "object" && !Array.isArray(value);
}

function timestampOf(message) {
  return typeof message?.timestamp === "number" ? message.timestamp : Date.now();
}

function errorText(value, fallback) {
  if (typeof value === "string" && value) return value;
  const message = value?.errorMessage || value?.message;
  if (typeof message === "string" && message) return message;
  return fallback;
}

/* -------------------------------------------------- kernel → pi (requests) */

/**
 * pi `Usage` → kernel `KernelUsage`.
 * `totalPromptTokens = input + cacheRead + cacheWrite`, `cacheMiss = input`,
 * `total = totalTokens || input+output+cacheRead+cacheWrite`.
 * @param {any} piUsage
 * @returns {KernelUsage}
 */
export function toKernelUsage(piUsage) {
  const usage = isPlainObject(piUsage) ? piUsage : {};
  const input = toFinite(usage.input);
  const output = toFinite(usage.output);
  const cacheRead = toFinite(usage.cacheRead);
  const cacheWrite = toFinite(usage.cacheWrite);
  const totalPromptTokens = input + cacheRead + cacheWrite;
  const reportedTotal = toFinite(usage.totalTokens);
  const cost = typeof usage.cost === "number" ? toFinite(usage.cost) : toFinite(usage.cost?.total);
  return {
    input,
    output,
    cacheRead,
    cacheMiss: input,
    cacheWrite,
    totalPromptTokens,
    total: reportedTotal || input + output + cacheRead + cacheWrite,
    cost,
    cacheHitRatePct: totalPromptTokens ? (cacheRead / totalPromptTokens) * 100 : 0,
    reasoning: toFinite(usage.reasoning),
  };
}

/**
 * kernel `KernelUsage` → pi `Usage` (for replayed assistant messages).
 * @param {Partial<KernelUsage>|undefined} kernelUsage
 */
export function toPiUsage(kernelUsage) {
  const input = toFinite(kernelUsage?.input);
  const output = toFinite(kernelUsage?.output);
  const cacheRead = toFinite(kernelUsage?.cacheRead);
  const cacheWrite = toFinite(kernelUsage?.cacheWrite);
  const usage = {
    input,
    output,
    cacheRead,
    cacheWrite,
    totalTokens: toFinite(kernelUsage?.total) || input + output + cacheRead + cacheWrite,
    cost: { input: 0, output: 0, cacheRead: 0, cacheWrite: 0, total: toFinite(kernelUsage?.cost) },
  };
  if (typeof kernelUsage?.reasoning === "number") usage.reasoning = kernelUsage.reasoning;
  return usage;
}

/** kernel text/image blocks (string allowed) → pi inline content blocks. */
function toPiInlineBlocks(content) {
  if (typeof content === "string") return content ? [{ type: "text", text: content }] : [];
  if (!Array.isArray(content)) return [];
  const out = [];
  for (const block of content) {
    if (!block || typeof block !== "object") continue;
    if (block.type === "text") out.push({ type: "text", text: String(block.text ?? "") });
    else if (block.type === "image") {
      out.push({ type: "image", data: String(block.data ?? ""), mimeType: String(block.mimeType ?? "") });
    }
  }
  return out;
}

function toPiUserMessage(message) {
  return {
    role: "user",
    content: typeof message.content === "string" ? message.content : toPiInlineBlocks(message.content),
    timestamp: timestampOf(message),
  };
}

/**
 * kernel `KernelAssistantMessage` → pi `AssistantMessage`. Placeholder fields
 * (`api` / `provider` / `model`) come from the resolved pi model so the replay
 * satisfies pi-ai's `AssistantMessage` type.
 */
function toPiAssistantMessage(message, model) {
  const content = [];
  for (const block of Array.isArray(message.content) ? message.content : []) {
    if (!block || typeof block !== "object") continue;
    if (block.type === "text") {
      content.push({ type: "text", text: String(block.text ?? "") });
    } else if (block.type === "thinking") {
      content.push({ type: "thinking", thinking: String(block.text ?? "") });
    } else if (block.type === "tool_call") {
      const toolCall = {
        type: "toolCall",
        id: String(block.id ?? ""),
        name: String(block.name ?? ""),
        arguments: isPlainObject(block.args) ? block.args : {},
      };
      if (block.argumentsError) toolCall.argumentsError = String(block.argumentsError);
      content.push(toolCall);
    }
  }
  return {
    role: "assistant",
    content,
    api: model?.api ?? "",
    provider: model?.provider ?? "",
    model: model?.id ?? "",
    usage: toPiUsage(message.usage),
    stopReason: KERNEL_TO_PI_STOP_REASON.get(message.stopReason) || "stop",
    timestamp: timestampOf(message),
  };
}

function toPiToolResultMessage(message) {
  const out = {
    role: "toolResult",
    toolCallId: String(message.toolCallId ?? ""),
    toolName: String(message.toolName ?? ""),
    content: toPiInlineBlocks(message.content),
    isError: message.isError === true,
    timestamp: timestampOf(message),
  };
  if (message.details !== undefined) out.details = message.details;
  return out;
}

/**
 * kernel message list → pi `Message[]`.
 * @param {any[]} messages
 * @param {any} model resolved pi model (used for assistant placeholder fields)
 */
export function toPiMessages(messages, model) {
  const out = [];
  for (const message of Array.isArray(messages) ? messages : []) {
    if (!message || typeof message !== "object") continue;
    if (message.role === "user") out.push(toPiUserMessage(message));
    else if (message.role === "assistant") out.push(toPiAssistantMessage(message, model));
    else if (message.role === "tool") out.push(toPiToolResultMessage(message));
    else if (message.role === "system") {
      out.push({
        role: "system",
        content: typeof message.content === "string" ? message.content : toPiInlineBlocks(message.content),
        timestamp: timestampOf(message),
      });
    } else throw new TypeError(`不支持的 message role：${String(message.role)}`);
  }
  return out;
}

/** kernel `KernelToolSpec[]` → pi `Tool[]`. */
export function toPiTools(tools) {
  if (!Array.isArray(tools)) return [];
  const out = [];
  for (const tool of tools) {
    if (!tool || typeof tool !== "object" || !tool.name) continue;
    out.push({
      name: String(tool.name),
      description: String(tool.description ?? ""),
      parameters: isPlainObject(tool.parameters) ? tool.parameters : { ...EMPTY_SCHEMA },
    });
  }
  return out;
}

/* -------------------------------------------------- pi → kernel (responses) */

/**
 * pi `AssistantMessage` → kernel `KernelAssistantMessage` (the authoritative
 * message emitted on `finish`).
 * @param {any} piMessage
 * @param {any} model
 * @returns {KernelAssistantMessage}
 */
export function toKernelAssistantMessage(piMessage, model) {
  const content = [];
  for (const block of Array.isArray(piMessage?.content) ? piMessage.content : []) {
    if (!block || typeof block !== "object") continue;
    if (block.type === "text") {
      content.push({ type: "text", text: String(block.text ?? "") });
    } else if (block.type === "thinking") {
      content.push({ type: "thinking", text: String(block.thinking ?? "") });
    } else if (block.type === "toolCall") {
      const out = {
        type: "tool_call",
        id: String(block.id ?? ""),
        name: String(block.name ?? ""),
        args: isPlainObject(block.arguments) ? block.arguments : {},
      };
      if (block.argumentsError) out.argumentsError = String(block.argumentsError);
      content.push(out);
    }
  }
  return {
    role: "assistant",
    content,
    stopReason: PI_TO_KERNEL_STOP_REASON.get(piMessage?.stopReason) || STOP_REASONS.UNKNOWN,
    usage: toKernelUsage(piMessage?.usage),
    model: model?.id ?? String(piMessage?.model ?? ""),
    timestamp: timestampOf(piMessage),
  };
}

/** pi tool-call arguments are already an object; tolerate a JSON string defensively. */
function parseToolCallArguments(toolCall) {
  const raw = toolCall?.arguments;
  let argumentsError = typeof toolCall?.argumentsError === "string" ? toolCall.argumentsError : undefined;
  if (isPlainObject(raw)) return { args: raw, argumentsError };
  if (typeof raw === "string" && raw.trim()) {
    try {
      const parsed = JSON.parse(raw);
      if (isPlainObject(parsed)) return { args: parsed, argumentsError };
      argumentsError = argumentsError || "工具参数不是 JSON 对象";
    } catch (err) {
      argumentsError = argumentsError || `工具参数不是合法 JSON：${err?.message || "解析失败"}`;
    }
  }
  return { args: {}, argumentsError };
}

/* --------------------------------------------------------------- the adapter */

/**
 * @param {Object} options
 * @param {{ streamSimple: (model: any, context: any, options?: any) => AsyncIterable<any> }} options.runtime
 *        Injected pi `ModelRuntime` (or any object exposing `streamSimple`).
 * @param {(modelId: string) => any} [options.resolveModel] Resolves an id to a pi model.
 * @param {string} [options.defaultModel] Model id used when a request carries none.
 */
export function createPiTransportAdapter({ runtime, resolveModel, defaultModel = "" } = {}) {
  if (!runtime || typeof runtime.streamSimple !== "function") {
    throw new TypeError("createPiTransportAdapter 需要注入带 streamSimple() 的 runtime");
  }
  const resolve = (modelId) => (typeof resolveModel === "function" && modelId ? resolveModel(modelId) : undefined);

  return {
    /**
     * @param {ModelRequest} request
     * @returns {AsyncGenerator<ModelStreamEvent, void, void>}
     */
    async *stream(request) {
      const wantedId = request?.modelId || defaultModel || "";
      const model = resolve(wantedId);
      if (!model) {
        yield { type: "error", message: `no model available: ${wantedId}`, retryable: false };
        return;
      }

      const context = {
        systemPrompt: request.system || "",
        messages: toPiMessages(request.messages, model),
        tools: toPiTools(request.tools),
      };

      /** @type {Record<string, any>} */
      const options = {};
      if (request.thinkingLevel && request.thinkingLevel !== "off") options.reasoning = request.thinkingLevel;
      if (request.signal !== undefined) options.signal = request.signal;
      if (request.maxOutputTokens !== undefined) options.maxTokens = request.maxOutputTokens;
      if (request.sessionKey !== undefined) options.sessionId = request.sessionKey;

      let piStream;
      try {
        // streamSimple throws synchronously when request setup/auth fails.
        piStream = runtime.streamSimple(model, context, options);
      } catch (err) {
        yield { type: "error", message: errorText(err, "模型请求失败"), retryable: false };
        return;
      }

      /**
       * Per-content-index tool-call state: the id we announced downstream and
       * the final id from `toolcall_end` may differ, so we remember both.
       * @type {Map<number, { id: string, name: string, finalId?: string }>}
       */
      const toolCalls = new Map();
      let placeholderSeq = 0;

      const indexOf = (piEvent) => (Number.isInteger(piEvent?.contentIndex) ? piEvent.contentIndex : toolCalls.size);
      const partialBlockOf = (piEvent) => {
        const content = piEvent?.partial?.content;
        if (!Array.isArray(content)) return undefined;
        return content[indexOf(piEvent)];
      };
      const stateFor = (piEvent) => {
        const index = indexOf(piEvent);
        let state = toolCalls.get(index);
        if (!state) {
          const block = partialBlockOf(piEvent);
          state = {
            // A stable placeholder id when the provider has not produced one yet.
            id: (typeof block?.id === "string" && block.id) || `tool_call_${index}_${placeholderSeq++}`,
            name: typeof block?.name === "string" ? block.name : "",
          };
          toolCalls.set(index, state);
        }
        return state;
      };

      try {
        for await (const piEvent of piStream) {
          if (!piEvent || typeof piEvent !== "object") continue;
          switch (piEvent.type) {
            case "start":
              yield { type: "start", model: model.id };
              break;
            case "text_delta":
              yield { type: "text_delta", delta: typeof piEvent.delta === "string" ? piEvent.delta : "" };
              break;
            case "thinking_delta":
              yield { type: "thinking_delta", delta: typeof piEvent.delta === "string" ? piEvent.delta : "" };
              break;
            case "toolcall_start": {
              const state = stateFor(piEvent);
              yield { type: "tool_call_start", id: state.id, name: state.name };
              break;
            }
            case "toolcall_delta": {
              const state = stateFor(piEvent);
              yield {
                type: "tool_call_delta",
                id: state.id,
                delta: typeof piEvent.delta === "string" ? piEvent.delta : "",
              };
              break;
            }
            case "toolcall_end": {
              const state = stateFor(piEvent);
              const toolCall = piEvent.toolCall || partialBlockOf(piEvent) || {};
              const finalId = typeof toolCall.id === "string" && toolCall.id ? toolCall.id : state.id;
              const name = typeof toolCall.name === "string" && toolCall.name ? toolCall.name : state.name;
              const { args, argumentsError } = parseToolCallArguments(toolCall);
              state.finalId = finalId;
              state.name = name;
              // Downstream correlated the streamed deltas with the id announced at
              // `toolcall_start`; close that id first, then publish the final id.
              if (state.id !== finalId) {
                yield withArgumentsError({ type: "tool_call_end", id: state.id, name, args }, argumentsError);
              }
              yield withArgumentsError({ type: "tool_call_end", id: finalId, name, args }, argumentsError);
              break;
            }
            case "done": {
              const message = toKernelAssistantMessage(piEvent.message, model);
              yield { type: "usage", usage: message.usage };
              yield { type: "finish", reason: message.stopReason, message };
              return;
            }
            case "error": {
              const reason = piEvent.reason;
              const message = errorText(piEvent.error, "") || (reason === "aborted" ? "aborted" : String(reason || "model error"));
              yield { type: "error", message, retryable: reason !== "aborted" };
              return;
            }
            default:
              // text_start / text_end / thinking_start / thinking_end and any
              // future pi event have no kernel counterpart.
              break;
          }
        }
      } catch (err) {
        yield { type: "error", message: errorText(err, "模型流中断"), retryable: true };
      }
    },
  };
}

function withArgumentsError(event, argumentsError) {
  if (argumentsError) event.argumentsError = argumentsError;
  return event;
}
