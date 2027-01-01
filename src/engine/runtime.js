/**
 * Direct provider discovery and a credential-bound, in-memory model runtime.
 *
 * P6: the pi model runtime is gone. `createEngine()` now publishes a kernel
 * `ModelGateway` over the built-in protocol adapters (`src/kernel/model/adapters/`)
 * plus a small compatibility object (`engine.modelRuntime`) that still answers the
 * pi-shaped `getModel` / `completeSimple` / `streamSimple` calls used by older
 * call sites. Both are re-created on every publish, so a settings change retires
 * the previous generation immediately.
 */
import fs from "node:fs";
import path from "node:path";
import { DIRS, GATEWAY_URL, GATEWAY_ORIGIN, DEFAULT_MODEL, assertNotC, ensureDirs } from "../config.js";
import { createLogger } from "../log.js";
import { isLoopbackUrl, isOpenCodeProvider, providerCatalogUrl, normalizeProviderSettings } from "./provider_config.js";
import { ModelGateway } from "../kernel/model/gateway.js";
import { createEngineTransportAdapter } from "../kernel/model/engine_transport.js";
import { emptyUsage } from "../kernel/contracts.js";
export { normalizeProviderSettings, PROVIDER_ENDPOINTS } from "./provider_config.js";

const log = createLogger("engine.runtime");

export const PROVIDER_ID = "magpie";
export const PROVIDER_NAME = "AgentFusion Model API";
export const DEFAULT_GATEWAY_MODEL = DEFAULT_MODEL;
export const MODELS_FILE = path.join(DIRS.sharedAgent, "models.json");
export const AUTH_FILE = path.join(DIRS.sharedAgent, "auth.json");

const MODEL_FAMILIES = [
  {
    family: "claude",
    label: "Anthropic Claude",
    test: /(?:^|\/|-)(?:claude|zcode)/i,
    defaultCtx: 200000,
    defaultMaxOut: 16384,
    vision: /claude-(?:3|4)|sonnet|opus|haiku|zcode/i,
    reasoning: /claude-(?:3[.-]7|4)|opus-4|sonnet-4|thinking/i,
  },
  {
    family: "openai",
    label: "OpenAI",
    test: /(?:^|\/|-)(?:gpt|chatgpt|o1|o3|o4)(?:$|[-_./\d])/i,
    defaultCtx: 128000,
    defaultMaxOut: 16384,
    vision: /gpt-4o|gpt-4\.1|gpt-4\.5|gpt-5|o1|o3|o4/i,
    reasoning: /(?:^|\/|-)(?:o1|o3|o4|gpt-5)(?:$|[-_./\d])/i,
  },
  {
    family: "gemini",
    label: "Google Gemini",
    test: /(?:^|\/|-)gemini/i,
    defaultCtx: 1000000,
    defaultMaxOut: 65536,
    vision: /gemini/i,
    reasoning: /gemini-(?:2\.5|3|2\.0-flash-thinking)|thinking|pro/i,
  },
  {
    family: "deepseek",
    label: "DeepSeek",
    test: /(?:^|\/|-)deepseek/i,
    defaultCtx: 128000,
    defaultMaxOut: 32768,
    vision: /vl|vision/i,
    reasoning: /r1|reasoner|v3\.2|v4|thinking/i,
  },
  {
    family: "qwen",
    label: "Qwen 通义",
    test: /(?:^|\/|-)(?:qwen|qwq)/i,
    defaultCtx: 131072,
    defaultMaxOut: 16384,
    vision: /vl|omni|vision/i,
    reasoning: /qwq|qwen3|thinking/i,
  },
  {
    family: "kimi",
    label: "Kimi / Moonshot",
    test: /(?:^|\/|-)(?:kimi|moonshot)/i,
    defaultCtx: 256000,
    defaultMaxOut: 16384,
    vision: /vision|vl|k2/i,
    reasoning: /thinking|k1\.5|k2/i,
  },
  {
    family: "glm",
    label: "Zhipu GLM",
    test: /(?:^|\/|-)(?:glm|chatglm)/i,
    defaultCtx: 128000,
    defaultMaxOut: 16384,
    vision: /4v|vision|vl/i,
    reasoning: /z1|thinking|glm-4\.5|glm-5/i,
  },
  {
    family: "hunyuan",
    label: "Hunyuan 混元",
    test: /(?:^|\/|-)(?:hunyuan|hy3)/i,
    defaultCtx: 192000,
    defaultMaxOut: 32768,
    vision: /vision|vl/i,
    reasoning: /t1|hy3|thinking/i,
  },
  {
    family: "minimax",
    label: "MiniMax",
    test: /(?:^|\/|-)(?:minimax|abab)/i,
    defaultCtx: 200000,
    defaultMaxOut: 16384,
    vision: /vl|vision/i,
    reasoning: /m1|m2|thinking/i,
  },
  {
    family: "doubao",
    label: "Doubao 豆包",
    test: /(?:^|\/|-)(?:doubao|seed)/i,
    defaultCtx: 128000,
    defaultMaxOut: 16384,
    vision: /vision|vl|1\.5-pro|1\.6/i,
    reasoning: /thinking|1\.6|seed/i,
  },
  {
    family: "llama",
    label: "Meta Llama",
    test: /(?:^|\/|-)llama/i,
    defaultCtx: 128000,
    defaultMaxOut: 16384,
    vision: /vision|llama-4/i,
    reasoning: /reasoning/i,
  },
  {
    family: "mistral",
    label: "Mistral",
    test: /(?:^|\/|-)(?:mistral|mixtral|codestral|pixtral|devstral)/i,
    defaultCtx: 128000,
    defaultMaxOut: 16384,
    vision: /pixtral/i,
    reasoning: /magistral/i,
  },
  {
    family: "grok",
    label: "xAI Grok",
    test: /(?:^|\/|-)grok/i,
    defaultCtx: 131072,
    defaultMaxOut: 16384,
    vision: /vision|grok-2|grok-3|grok-4/i,
    reasoning: /grok-3|grok-4|mini|thinking/i,
  },
];

function prettifyModelName(id) {
  const raw = String(id || "").trim();
  if (!raw) return "";
  const bare = raw.includes("/") ? raw.slice(raw.indexOf("/") + 1) : raw;
  const known = bare
    .replace(/^deepseek[-_]?/i, "DeepSeek ")
    .replace(/^claude[-_]?/i, "Claude ")
    .replace(/^gpt[-_]?/i, "GPT-")
    .replace(/^gemini[-_]?/i, "Gemini ")
    .replace(/^qwen[-_]?/i, "Qwen ")
    .replace(/^qwq[-_]?/i, "QwQ ")
    .replace(/^kimi[-_]?/i, "Kimi ")
    .replace(/^moonshot[-_]?/i, "Moonshot ")
    .replace(/^glm[-_]?/i, "GLM-")
    .replace(/^hunyuan[-_]?/i, "Hunyuan ")
    .replace(/^hy3$/i, "Hunyuan 3")
    .replace(/^minimax[-_]?/i, "MiniMax ")
    .replace(/^doubao[-_]?/i, "Doubao ")
    .replace(/^llama[-_]?/i, "Llama ")
    .replace(/^grok[-_]?/i, "Grok ")
    .replace(/^mistral[-_]?/i, "Mistral ")
    .replace(/^codestral[-_]?/i, "Codestral ");
  return known
    .replace(/[-_]+/g, " ")
    .replace(/\b(flash|pro|max|mini|nano|turbo|plus|lite|air|sonnet|opus|haiku|coder|reasoner|chat|preview|thinking|instruct)\b/gi, (m) => m[0].toUpperCase() + m.slice(1).toLowerCase())
    .replace(/\s+/g, " ")
    .trim() || raw;
}

/**
 * Recognise a gateway model's vendor family, display name, capabilities, and
 * sensible defaults when the gateway `/v1/models` response omits metadata.
 */
export function inferModelMeta(id, raw = {}) {
  const cleanId = String(id || "").trim();
  const ownedBy = String(raw?.owned_by || raw?.owner || "").trim();
  const hay = `${cleanId} ${raw?.display_name || raw?.name || ""} ${ownedBy}`;
  const matched = MODEL_FAMILIES.find((spec) => spec.test.test(hay));
  const prefix = cleanId.includes("/") ? cleanId.split("/")[0] : "";

  const family = matched?.family || (prefix && !["auto", "default", "magpie", "local"].includes(prefix.toLowerCase()) ? prefix.toLowerCase() : "other");
  const family_label = matched?.label || (ownedBy && ownedBy.toLowerCase() !== PROVIDER_ID && ownedBy.toLowerCase() !== "auto" ? ownedBy : "网关模型");

  const rawDisplay = String(raw?.display_name || raw?.displayName || raw?.name || "").trim();
  const display_name = rawDisplay && rawDisplay !== cleanId ? rawDisplay : prettifyModelName(cleanId);

  const explicitReasoning = raw?.reasoning ?? raw?.capabilities?.reasoning;
  const reasoning = explicitReasoning !== undefined
    ? Boolean(explicitReasoning)
    : Boolean(matched?.reasoning?.test(cleanId) || /reason|r1|thinking|o1|o3|o4/i.test(cleanId));

  const rawModalities = raw?.modalities?.input || raw?.input;
  const hasVision = Boolean(matched?.vision?.test(cleanId) || /vision|vl\b|multimodal/i.test(cleanId));
  const input = Array.isArray(rawModalities) && rawModalities.length
    ? rawModalities.map(String)
    : (hasVision ? ["text", "image"] : ["text"]);

  const contextWindow = Number(
    raw?.context_window
    || raw?.context_length
    || raw?.contextWindow
    || raw?.max_context_length
    || matched?.defaultCtx
    || 128000,
  );
  const maxTokens = Number(
    raw?.max_output_tokens
    || raw?.max_tokens
    || raw?.maxTokens
    || matched?.defaultMaxOut
    || 16384,
  );

  return {
    family,
    family_label,
    display_name,
    owned_by: ownedBy || prefix || family || PROVIDER_ID,
    reasoning,
    input,
    contextWindow,
    maxTokens,
  };
}

/** Gateway model ids that speak the Anthropic messages protocol. */
function isAnthropicModel(id) {
  return String(id || "").startsWith("zcode/");
}

function originFromGatewayUrl(url) {
  try {
    return new URL(String(url || GATEWAY_URL)).origin;
  } catch {
    return String(GATEWAY_ORIGIN || "http://127.0.0.1:3425").replace(/\/+$/, "");
  }
}

function normalizeGatewayBaseUrl(url) {
  const s = String(url || GATEWAY_URL || "http://127.0.0.1:3425/v1").trim().replace(/\/+$/, "");
  return s || "http://127.0.0.1:3425/v1";
}

/** api + baseUrl a gateway model must use inside the local model catalog. */
export function providerTransportFor(id, gatewayUrl = GATEWAY_URL, localCompat = isLoopbackUrl(gatewayUrl)) {
  const base = normalizeGatewayBaseUrl(gatewayUrl);
  const origin = originFromGatewayUrl(base);
  if (localCompat && isAnthropicModel(id)) return { api: "anthropic-messages", baseUrl: origin };
  return { api: "openai-completions", baseUrl: base };
}

/**
 * Normalise one gateway `/v1/models` entry into the object the rest of the app
 * uses. Accepts both rich objects and bare string model IDs.
 * @param {object|string} raw
 * @param {number} index
 * @param {string} [gatewayUrl]
 */
export function normalizeModel(raw, index = 0, gatewayUrl = GATEWAY_URL, localCompat = isLoopbackUrl(gatewayUrl)) {
  const obj = typeof raw === "string" ? { id: raw } : (raw && typeof raw === "object" ? raw : null);
  const id = String(obj?.id || obj?.model || obj?.name || "").trim();
  if (!id) return null;
  const transport = providerTransportFor(id, gatewayUrl, localCompat);
  const meta = inferModelMeta(id, obj);
  return {
    ...obj,
    id,
    name: meta.display_name,
    display_name: meta.display_name,
    family: meta.family,
    family_label: meta.family_label,
    owned_by: meta.owned_by,
    provider: PROVIDER_ID,
    api: transport.api,
    baseUrl: transport.baseUrl,
    reasoning: meta.reasoning,
    input: meta.input,
    contextWindow: meta.contextWindow,
    context_length: meta.contextWindow,
    maxTokens: meta.maxTokens,
    max_output_tokens: meta.maxTokens,
    tool_call: obj?.tool_call === undefined ? true : Boolean(obj.tool_call),
    index,
  };
}

/** Build the `models.json` document for a normalised model list. */
export function buildModelsJson(models, gatewayUrl = GATEWAY_URL) {
  const base = normalizeGatewayBaseUrl(gatewayUrl);
  const entries = (models || [])
    .filter((m) => m && m.id)
    .map((m) => {
      const transport = m.api ? { api: m.api, baseUrl: m.baseUrl } : providerTransportFor(m.id, base);
      const entry = {
        id: m.id,
        name: m.display_name || m.name || m.id,
        input: Array.isArray(m.input) && m.input.length ? m.input : ["text"],
        reasoning: Boolean(m.reasoning),
        contextWindow: Number(m.contextWindow || m.context_length || 128000),
        maxTokens: Number(m.maxTokens || m.max_output_tokens || 16384),
        cost: { input: 0, output: 0, cacheRead: 0, cacheWrite: 0 },
      };
      if (m.compat) entry.compat = m.compat;
      if (m.thinkingLevelMap) entry.thinkingLevelMap = m.thinkingLevelMap;
      if (transport.api !== "openai-completions") {
        entry.api = transport.api;
        entry.baseUrl = transport.baseUrl;
      }
      return entry;
    });
  return {
    $schema: "https://pi.dev/schemas/models.schema.json",
    providers: {
      [PROVIDER_ID]: {
        name: PROVIDER_NAME,
        baseUrl: base,
        api: "openai-completions",
        ...(isLoopbackUrl(base) ? { compat: {
          sendSessionAffinityHeaders: true,
          supportsCacheControlOnTools: true,
          supportsLongCacheRetention: true,
          supportsUsageInStreaming: true,
        } } : {}),
        models: [...entries].sort((a, b) => (a.id < b.id ? -1 : a.id > b.id ? 1 : 0)),
      },
    },
  };
}

/** Write `.pi-agent/models.json`. Returns the absolute path. */
export function writeModelsJson(models, gatewayUrl = GATEWAY_URL) {
  const file = assertNotC(MODELS_FILE, "models.json");
  ensureDirs();
  fs.mkdirSync(path.dirname(file), { recursive: true });
  const doc = buildModelsJson(models, gatewayUrl);
  const tmp = `${file}.tmp`;
  fs.writeFileSync(tmp, JSON.stringify(doc, null, 2), "utf8");
  fs.renameSync(tmp, file);
  log.info(`wrote ${doc.providers[PROVIDER_ID].models.length} models to ${file}`);
  return file;
}

/** Read the existing models.json back as normalised models (fallback path). */
export function readModelsFile(gatewayUrl = GATEWAY_URL) {
  let doc;
  try {
    doc = JSON.parse(fs.readFileSync(MODELS_FILE, "utf8"));
  } catch {
    return { models: [], error: "models.json not readable" };
  }
  const provider = doc?.providers?.[PROVIDER_ID] || Object.values(doc?.providers || {})[0];
  const fileBase = provider?.baseUrl || gatewayUrl;
  if (normalizeGatewayBaseUrl(fileBase) !== normalizeGatewayBaseUrl(gatewayUrl)) return { models: [], error: "models.json belongs to a different endpoint" };
  const rawList = Array.isArray(provider?.models) ? provider.models : [];
  const models = rawList
    .map((m, i) =>
      normalizeModel(
        {
          id: m.id,
          display_name: m.name,
          owned_by: m.owned_by || "",
          reasoning: m.reasoning,
          context_length: m.contextWindow,
          max_output_tokens: m.maxTokens,
          modalities: { input: m.input },
          tool_call: true,
        },
        i,
        fileBase,
      ),
    )
    .filter(Boolean);
  return { models, error: null };
}

/** Extract raw model entries from OpenAI, Ollama, LiteLLM, or custom JSON payloads. */
function extractModelList(body) {
  if (Array.isArray(body)) return body;
  if (Array.isArray(body?.data)) return body.data;
  if (Array.isArray(body?.models)) return body.models;
  if (Array.isArray(body?.items)) return body.items;
  return [];
}

function openCodeProtocol(record, selectedBase) {
  const api = record.api;
  // A missing map or a different URL is not evidence this model supports our transport.
  if (!api || typeof api !== "object") return null;
  if (api["chat-completions"]?.base_url === selectedBase) return "openai-completions";
  if (api.responses?.base_url === selectedBase) return "openai-responses";
  return null;
}

function withProviderCompatibility(model, config) {
  const { provider, gatewayUrl, loopback, apiKey } = config;
  if (model.api !== "openai-completions" || provider === "openai" ||
      (provider === "custom" && loopback && !apiKey) || new URL(gatewayUrl).origin === "https://api.openai.com") return model;
  // Only apply this vendor contract to models the official catalog documents, never to a custom gateway by name.
  // https://api-docs.deepseek.com/guides/thinking_mode/ ; https://api-docs.deepseek.com/quick_start/pricing/
  const deepSeekEffort = provider === "deepseek" && ["deepseek-flash", "deepseek-v4-flash",
    "deepseek-v4-flash-vision-exp", "deepseek-v4-pro"].includes(model.id);
  return {
    ...model,
    ...(deepSeekEffort ? { reasoning: true,
      thinkingLevelMap: { minimal: "low", low: "low", medium: "high", high: "high", xhigh: "high", max: "max" },
    } : {}),
    compat: {
      supportsStore: false, supportsDeveloperRole: false,
      maxTokensField: provider === "groq" ? "max_completion_tokens" : "max_tokens",
      supportsReasoningEffort: deepSeekEffort || ["openrouter", "groq"].includes(provider),
      ...(deepSeekEffort ? { thinkingFormat: "deepseek" } : {}),
    },
  };
}

export async function fetchGatewayModels(opts = {}) {
  const started = Date.now();
  let endpoint = "";
  const result = (models, error, extra = {}) => ({ ok: models.length > 0, url: endpoint, models, error, ms: Date.now() - started, ...extra });
  let config;
  try { config = normalizeProviderSettings(opts); } catch (err) { return result([], err.message); }
  const { provider, gatewayUrl, apiKey, loopback } = config;
  endpoint = providerCatalogUrl(config);
  if (!apiKey && !loopback) return result([], "API key is required");
  const timeoutMs = opts.timeoutMs || 8000;
  const doFetch = opts.fetchImpl || globalThis.fetch;
  if (typeof doFetch !== "function") return result([], "fetch is unavailable");
  const signal = AbortSignal.timeout(timeoutMs);
  const fetchJson = async (target, authHeaders) => {
    const response = await doFetch(target, { headers: { accept: "application/json", ...authHeaders }, redirect: "error", signal });
    return { status: response.status, ok: response.ok, body: response.ok ? await response.json() : null };
  };
  try {
    let { status, ok, body } = await fetchJson(endpoint, apiKey ? { authorization: `Bearer ${apiKey}` } : {});
    let raw = extractModelList(body);
    let native = false;
    if (provider === "gemini" && apiKey && ((!ok && [400, 401, 403, 404, 405, 501].includes(status)) || (ok && !raw.length))) {
      native = true;
      const target = new URL("https://generativelanguage.googleapis.com/v1beta/models");
      const seenTokens = new Set();
      raw = [];
      for (let page = 0; page < 20; page++) {
        ({ status, ok, body } = await fetchJson(String(target), { "x-goog-api-key": apiKey }));
        if (!ok) break;
        raw.push(...extractModelList(body));
        const token = body?.nextPageToken;
        if (!token) break;
        if (typeof token !== "string" || token.includes(apiKey) || seenTokens.has(token)) return result([], "Invalid API pagination");
        if (page === 19) return result([], "Model catalog exceeds the page limit");
        seenTokens.add(token);
        target.searchParams.set("pageToken", token);
      }
    }
    if (!ok) return result([], `HTTP ${status}`, { status });
    const models = [], ids = new Set();
    for (const row of raw) {
      const m = typeof row === "string" ? { id: row } : row;
      if (!m || typeof m !== "object") continue;
      if (m.capabilities?.completion_chat === false || /^(?:embedding|embeddings|moderation|transcription|image|video|rerank|speech)$/i.test(m.type || "")) continue;
      const opencodeProtocol = isOpenCodeProvider(provider) ? openCodeProtocol(m, gatewayUrl) : null;
      if (isOpenCodeProvider(provider) && !opencodeProtocol) continue;
      if (native && !(Array.isArray(m.supportedGenerationMethods) && m.supportedGenerationMethods.includes("generateContent"))) continue;
      let id = String(m.id || m.model || m.name || "").trim();
      if (provider === "gemini") id = id.replace(/^models\//, "");
      if (!id || id.length > 256 || /[\x00-\x20\x7f]/.test(id) || ids.has(id) || (apiKey && id.includes(apiKey))) continue;
      if (!loopback && /(?:^|[/_-])(?:embedding|embed|rerank|moderation|tts|whisper|image|imagen|veo|dall-e|realtime|video|audio)(?:$|[-_.\d])/i.test(id)) continue;
      ids.add(id);
      const safe = (v) => typeof v === "string" && (!apiKey || !v.includes(apiKey)) ? v : undefined;
      const input = m.modalities?.input ?? m.input ?? m.input_modalities;
      const model = normalizeModel({
        id, display_name: safe(m.display_name || m.displayName || m.name), owned_by: safe(m.owned_by),
        reasoning: typeof m.reasoning === "boolean" ? m.reasoning : typeof m.capabilities?.reasoning?.supported === "boolean" ? m.capabilities.reasoning.supported : undefined,
        context_length: Number(m.context_length || m.contextWindow || m.inputTokenLimit || m.limit?.context) || undefined,
        max_output_tokens: Number(m.max_output_tokens || m.maxTokens || m.outputTokenLimit || m.limit?.output || m.top_provider?.max_completion_tokens) || undefined,
        modalities: { input: Array.isArray(input) ? [...new Set(input.map((i) => typeof i === "string" && i.startsWith("image/") ? "image" : i).filter((i) => ["text", "image"].includes(i)))] : undefined },
        tool_call: typeof m.tool_call === "boolean" ? m.tool_call : typeof m.capabilities?.tools?.supported === "boolean" ? m.capabilities.tools.supported : undefined,
      }, models.length, gatewayUrl, provider === "custom" && loopback && !apiKey);
      if (opencodeProtocol) model.api = opencodeProtocol;
      models.push(withProviderCompatibility({ ...model, source: "catalog" }, config));
    }
    return result(models, models.length ? undefined : "empty catalog", { status });
  } catch {
    return result([], signal.aborted ? `timeout after ${timeoutMs}ms` : "Model catalog request failed");
  }
}

/** Ensure at least one usable model exists (gateway down + no file). */
function seedMinimalModels(gatewayUrl = GATEWAY_URL) {
  return [
    normalizeModel(
      {
        id: DEFAULT_MODEL,
        display_name: "DeepSeek V4.1 Flash",
        owned_by: DEFAULT_MODEL.split("/")[0],
        reasoning: true,
        context_length: 1000000,
        max_output_tokens: 32768,
        modalities: { input: ["text"] },
        tool_call: true,
      },
      0,
      gatewayUrl,
    ),
  ];
}

/** Strip a leading `magpie/` if the caller passed a provider-qualified id. */
function stripProvider(id) {
  const s = String(id || "").trim();
  return s.startsWith(`${PROVIDER_ID}/`) ? s.slice(PROVIDER_ID.length + 1) : s;
}

/* ------------------------------------------------ pi-shaped compatibility */

function isPlainObject(value) {
  return !!value && typeof value === "object" && !Array.isArray(value);
}

function toFinite(value) {
  const n = Number(value);
  return Number.isFinite(n) ? n : 0;
}

function timestampOf(message) {
  return typeof message?.timestamp === "number" ? message.timestamp : Date.now();
}

/** kernel `KernelUsage` → pi `Usage`. */
function toPiUsage(kernelUsage) {
  const input = toFinite(kernelUsage?.input);
  const output = toFinite(kernelUsage?.output);
  const cacheRead = toFinite(kernelUsage?.cacheRead);
  const cacheWrite = toFinite(kernelUsage?.cacheWrite);
  return {
    input,
    output,
    cacheRead,
    cacheWrite,
    totalTokens: toFinite(kernelUsage?.total) || input + output + cacheRead + cacheWrite,
    cost: { input: 0, output: 0, cacheRead: 0, cacheWrite: 0, total: toFinite(kernelUsage?.cost) },
  };
}

const KERNEL_TO_PI_STOP_REASON = new Map([
  ["tool_calls", "toolUse"],
  ["stop", "stop"],
  ["length", "length"],
  ["aborted", "aborted"],
  ["error", "error"],
  ["unknown", "stop"],
]);

/** kernel assistant message → pi `AssistantMessage`. */
function toPiAssistantMessage(message, model) {
  const content = [];
  for (const block of Array.isArray(message?.content) ? message.content : []) {
    if (!block || typeof block !== "object") continue;
    if (block.type === "text") content.push({ type: "text", text: String(block.text ?? "") });
    else if (block.type === "thinking") content.push({ type: "thinking", thinking: String(block.text ?? "") });
    else if (block.type === "tool_call") {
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
  const out = {
    role: "assistant",
    content,
    api: String(model?.api ?? ""),
    provider: PROVIDER_ID,
    model: String(model?.id ?? ""),
    usage: toPiUsage(message?.usage),
    stopReason: KERNEL_TO_PI_STOP_REASON.get(message?.stopReason) || "stop",
    timestamp: timestampOf(message),
  };
  if (message?.errorMessage) out.errorMessage = String(message.errorMessage);
  return out;
}

/** pi inline blocks → kernel text/image blocks. */
function toKernelBlocks(content) {
  if (typeof content === "string") return content;
  if (!Array.isArray(content)) return [];
  const out = [];
  for (const block of content) {
    if (!block || typeof block !== "object") continue;
    if (block.type === "text") out.push({ type: "text", text: String(block.text ?? "") });
    else if (block.type === "image") {
      out.push({ type: "image", data: String(block.data ?? ""), mimeType: String(block.mimeType ?? block.mediaType ?? "") });
    }
  }
  return out;
}

function blockText(content) {
  if (typeof content === "string") return content;
  if (!Array.isArray(content)) return "";
  let out = "";
  for (const block of content) {
    if (block && typeof block === "object" && block.type === "text") out += String(block.text ?? "");
  }
  return out;
}

function parseArgumentObject(raw) {
  if (isPlainObject(raw)) return raw;
  if (typeof raw === "string" && raw.trim()) {
    try {
      const parsed = JSON.parse(raw);
      if (isPlainObject(parsed)) return parsed;
    } catch {
      /* fall through to an empty object, matching the adapter contract */
    }
  }
  return {};
}

/** pi `Context.messages` → kernel message list. */
function toKernelMessages(messages) {
  const out = [];
  for (const message of Array.isArray(messages) ? messages : []) {
    if (!message || typeof message !== "object") continue;
    const role = String(message.role ?? "");
    if (role === "user") {
      out.push({ role: "user", content: toKernelBlocks(message.content), timestamp: timestampOf(message) });
    } else if (role === "assistant") {
      const content = [];
      for (const block of Array.isArray(message.content) ? message.content : []) {
        if (!block || typeof block !== "object") continue;
        if (block.type === "text") content.push({ type: "text", text: String(block.text ?? "") });
        else if (block.type === "thinking") content.push({ type: "thinking", text: String(block.thinking ?? block.text ?? "") });
        else if (block.type === "toolCall") {
          const toolCall = {
            type: "tool_call",
            id: String(block.id ?? ""),
            name: String(block.name ?? ""),
            args: parseArgumentObject(block.arguments),
          };
          if (block.argumentsError) toolCall.argumentsError = String(block.argumentsError);
          content.push(toolCall);
        }
      }
      out.push({ role: "assistant", content, timestamp: timestampOf(message) });
    } else if (role === "toolResult") {
      const toolMessage = {
        role: "tool",
        toolCallId: String(message.toolCallId ?? ""),
        toolName: String(message.toolName ?? ""),
        content: toKernelBlocks(message.content),
        isError: message.isError === true,
        timestamp: timestampOf(message),
      };
      if (message.details !== undefined) toolMessage.details = message.details;
      out.push(toolMessage);
    } else if (role === "system") {
      out.push({ role: "system", content: blockText(message.content), timestamp: timestampOf(message) });
    }
  }
  return out;
}

/** pi `Tool[]` → kernel `KernelToolSpec[]`. */
function toKernelTools(tools) {
  if (!Array.isArray(tools)) return [];
  const out = [];
  for (const tool of tools) {
    if (!tool || typeof tool !== "object" || !tool.name) continue;
    out.push({
      name: String(tool.name),
      description: String(tool.description ?? ""),
      parameters: isPlainObject(tool.parameters) ? tool.parameters : { type: "object", properties: {} },
    });
  }
  return out;
}

/** pi `(context, options)` → kernel `ModelRequest`. */
function toKernelRequest(model, context, options = {}) {
  /** @type {Record<string, any>} */
  const request = {
    modelId: String(model?.id ?? ""),
    messages: toKernelMessages(context?.messages),
  };
  if (typeof context?.systemPrompt === "string" && context.systemPrompt) request.system = context.systemPrompt;
  const tools = toKernelTools(context?.tools);
  if (tools.length) request.tools = tools;
  const level = typeof options.reasoning === "string" && options.reasoning
    ? options.reasoning
    : (typeof options.thinkingLevel === "string" ? options.thinkingLevel : "");
  if (level && level !== "off") request.thinkingLevel = level;
  if (typeof options.maxTokens === "number" && Number.isFinite(options.maxTokens) && options.maxTokens > 0) {
    request.maxOutputTokens = options.maxTokens;
  }
  if (typeof options.sessionId === "string" && options.sessionId) request.sessionKey = options.sessionId;
  if (options.signal) request.signal = options.signal;
  return request;
}

/**
 * Build the pi-shaped compatibility runtime handed out as `engine.modelRuntime`.
 *
 * It is *not* pi: it validates that the model belongs to the active connection
 * and to this runtime generation (otherwise throws `/not registered/`) and then
 * drives the kernel `ModelGateway`.
 *
 * @param {Object} deps
 * @param {number} deps.generation
 * @param {() => number} deps.currentGeneration
 * @param {(id: string) => any} deps.modelById
 * @param {() => ModelGateway} deps.getGateway
 */
function createCompatModelRuntime({ generation, currentGeneration, modelById, getGateway }) {
  const notRegistered = () => new Error("Model is not registered for the active API connection");

  /** Resolve `model` to the active catalog entry, or null when it is not registered here. */
  const resolveActive = (model) => {
    if (generation !== currentGeneration()) return null;
    if (!model || typeof model !== "object") return null;
    if (String(model.provider ?? "") !== PROVIDER_ID) return null;
    const id = typeof model.id === "string" ? stripProvider(model.id) : "";
    const current = id ? modelById(id) : null;
    if (!current) return null;
    if (typeof model.baseUrl !== "string" || model.baseUrl !== current.baseUrl) return null;
    return current;
  };

  const failureMessage = (model, errorEvent) => {
    const message = typeof errorEvent?.message === "string" && errorEvent.message ? errorEvent.message : "模型请求失败";
    return {
      role: "assistant",
      content: [],
      api: String(model?.api ?? ""),
      provider: PROVIDER_ID,
      model: String(model?.id ?? ""),
      usage: toPiUsage(emptyUsage()),
      stopReason: errorEvent?.code === "aborted" ? "aborted" : "error",
      errorMessage: message,
      timestamp: Date.now(),
    };
  };

  /**
   * Drive the gateway to completion and project the result onto pi's
   * `AssistantMessage` shape.
   * @param {any} active
   * @param {any} context
   * @param {any} options
   */
  async function runCompletion(active, context, options) {
    const request = toKernelRequest(active, context, options || {});
    /** @type {any} */
    let finishEvent = null;
    /** @type {any} */
    let errorEvent = null;
    try {
      for await (const event of getGateway().stream(request)) {
        if (!event || typeof event !== "object") continue;
        if (event.type === "finish") finishEvent = event;
        else if (event.type === "error") {
          errorEvent = event;
          break;
        }
      }
    } catch (err) {
      errorEvent = { type: "error", message: err?.message || "模型请求失败", retryable: false };
    }
    if (errorEvent || !finishEvent) return failureMessage(active, errorEvent);
    return toPiAssistantMessage(finishEvent.message, active);
  }

  return {
    /** Generation marker of this runtime instance. */
    generation,

    /**
     * pi `ModelRuntime.getModel(providerId, id)`.
     * @param {string} providerId
     * @param {string} id
     */
    getModel(providerId, id) {
      if (providerId !== PROVIDER_ID) return undefined;
      if (generation !== currentGeneration()) return undefined;
      return modelById(stripProvider(id)) || undefined;
    },

    /**
     * pi `ModelRuntime.completeSimple(model, context, options)`.
     * Registration failures throw synchronously (callers assert on them); runtime
     * failures come back as `stopReason: "error"` (matching pi's behaviour).
     * @param {any} model
     * @param {any} context
     * @param {any} [options]
     */
    completeSimple(model, context, options = {}) {
      const active = resolveActive(model);
      if (!active) throw notRegistered();
      return runCompletion(active, context, options);
    },

    /**
     * pi `ModelRuntime.streamSimple(model, context, options)` — a minimal
     * compatibility generator that projects kernel stream events onto the pi
     * event vocabulary (`start` / `text_*` / `thinking_*` / `toolcall_*` / `done` / `error`).
     * @param {any} model
     * @param {any} context
     * @param {any} [options]
     */
    streamSimple(model, context, options = {}) {
      const active = resolveActive(model);
      if (!active) throw notRegistered();
      const request = toKernelRequest(active, context, options || {});
      const gateway = getGateway();

      /** @type {Array<any>} */
      const content = [];
      /** @type {Map<string, number>} announced tool-call id → content index */
      const toolIndexById = new Map();
      let usage = emptyUsage();

      const partial = (stopReason = "stop") => ({
        role: "assistant",
        content: content.map((block) => {
          const { closed, ended, ...rest } = block;
          return block.type === "toolCall" ? { ...rest, arguments: { ...block.arguments } } : { ...rest };
        }),
        api: String(active.api ?? ""),
        provider: PROVIDER_ID,
        model: String(active.id ?? ""),
        usage: toPiUsage(usage),
        stopReason,
        timestamp: Date.now(),
      });

      const ensureToolBlock = (id, name) => {
        const known = toolIndexById.get(id);
        if (known !== undefined) return known;
        content.push({ type: "toolCall", id, name, arguments: {} });
        const index = content.length - 1;
        toolIndexById.set(id, index);
        return index;
      };

      /** Close the trailing text/thinking block (pi emits `text_end` / `thinking_end`). */
      const closeOpenTextBlock = function* () {
        const index = content.length - 1;
        const block = index >= 0 ? content[index] : null;
        if (!block || block.closed === true) return;
        if (block.type === "text") {
          block.closed = true;
          yield { type: "text_end", contentIndex: index, content: block.text, partial: partial() };
        } else if (block.type === "thinking") {
          block.closed = true;
          yield { type: "thinking_end", contentIndex: index, content: block.thinking, partial: partial() };
        }
      };

      return (async function* () {
        yield { type: "start", partial: partial() };
        try {
          for await (const event of gateway.stream(request)) {
            if (!event || typeof event !== "object") continue;
            switch (event.type) {
              case "text_delta": {
                const delta = String(event.delta ?? "");
                if (!delta) break;
                let index = content.length - 1;
                if (index < 0 || content[index].type !== "text" || content[index].closed === true) {
                  yield* closeOpenTextBlock();
                  content.push({ type: "text", text: "" });
                  index = content.length - 1;
                  yield { type: "text_start", contentIndex: index, partial: partial() };
                }
                content[index].text += delta;
                yield { type: "text_delta", contentIndex: index, delta, partial: partial() };
                break;
              }
              case "thinking_delta": {
                const delta = String(event.delta ?? "");
                if (!delta) break;
                let index = content.length - 1;
                if (index < 0 || content[index].type !== "thinking" || content[index].closed === true) {
                  yield* closeOpenTextBlock();
                  content.push({ type: "thinking", thinking: "" });
                  index = content.length - 1;
                  yield { type: "thinking_start", contentIndex: index, partial: partial() };
                }
                content[index].thinking += delta;
                yield { type: "thinking_delta", contentIndex: index, delta, partial: partial() };
                break;
              }
              case "tool_call_start": {
                const id = String(event.id ?? "");
                yield* closeOpenTextBlock();
                const index = ensureToolBlock(id, String(event.name ?? ""));
                yield { type: "toolcall_start", contentIndex: index, partial: partial() };
                break;
              }
              case "tool_call_start": {
                const id = String(event.id ?? "");
                const index = ensureToolBlock(id, String(event.name ?? ""));
                yield { type: "toolcall_start", contentIndex: index, partial: partial() };
                break;
              }
              case "tool_call_delta": {
                const id = String(event.id ?? "");
                const index = toolIndexById.get(id);
                if (index === undefined) break;
                yield { type: "toolcall_delta", contentIndex: index, delta: String(event.delta ?? ""), partial: partial() };
                break;
              }
              case "tool_call_end": {
                const id = String(event.id ?? "");
                const index = ensureToolBlock(id, String(event.name ?? ""));
                const block = content[index];
                const nextId = id || block.id;
                const name = String(event.name ?? block.name ?? "");
                const args = isPlainObject(event.args) ? event.args : {};
                const unchanged = block.ended === true && block.id === nextId && block.name === name &&
                  JSON.stringify(block.arguments) === JSON.stringify(args);
                if (unchanged) break;
                toolIndexById.set(nextId, index);
                block.id = nextId;
                block.name = name;
                block.arguments = args;
                block.ended = true;
                if (event.argumentsError) block.argumentsError = String(event.argumentsError);
                else delete block.argumentsError;
                yield { type: "toolcall_end", contentIndex: index, toolCall: { ...block, arguments: { ...args } }, partial: partial() };
                break;
              }
              case "usage": {
                if (event.usage && typeof event.usage === "object") usage = event.usage;
                break;
              }
              case "finish": {
                const message = toPiAssistantMessage(event.message, active);
                yield* closeOpenTextBlock();
                yield { type: "done", reason: message.stopReason, message };
                return;
              }
              case "error": {
                const aborted = event.code === "aborted";
                const error = {
                  role: "assistant",
                  content: [],
                  api: String(active.api ?? ""),
                  provider: PROVIDER_ID,
                  model: String(active.id ?? ""),
                  usage: toPiUsage(usage),
                  stopReason: aborted ? "aborted" : "error",
                  errorMessage: String(event.message || (aborted ? "aborted" : "模型请求失败")),
                  timestamp: Date.now(),
                };
                yield { type: "error", reason: aborted ? "aborted" : "error", error };
                return;
              }
              default:
                break;
            }
          }
        } catch (err) {
          yield {
            type: "error",
            reason: "error",
            error: {
              role: "assistant",
              content: [],
              api: String(active.api ?? ""),
              provider: PROVIDER_ID,
              model: String(active.id ?? ""),
              usage: toPiUsage(usage),
              stopReason: "error",
              errorMessage: err?.message || "模型流中断",
              timestamp: Date.now(),
            },
          };
          return;
        }
        // The gateway always terminates, but never leave the caller without a terminal event.
        yield {
          type: "error",
          reason: "error",
          error: {
            role: "assistant",
            content: [],
            api: String(active.api ?? ""),
            provider: PROVIDER_ID,
            model: String(active.id ?? ""),
            usage: toPiUsage(usage),
            stopReason: "error",
            errorMessage: "模型流在 finish 之前结束",
            timestamp: Date.now(),
          },
        };
      })();
    },
  };
}

/* ------------------------------------------------------------------ engine */

export async function createEngine(opts = {}) {
  ensureDirs();
  let config = normalizeProviderSettings(opts);
  let selected = stripProvider(opts.defaultModel);
  let models = [];
  let revision = 0;
  let generation = 0;
  /** @type {any} */
  let modelRuntime;
  /** @type {ModelGateway|undefined} */
  let modelGateway;

  const legacyLocal = (c) => c.provider === "custom" && c.loopback && !c.apiKey;
  const manualModel = (id, list, c) => {
    const wanted = stripProvider(id);
    if (!wanted || !/^[a-zA-Z0-9][a-zA-Z0-9_.:/-]{0,199}$/.test(wanted) ||
        (c.apiKey && wanted.includes(c.apiKey))) return null;
    const found = list.find((m) => m.id === wanted);
    return found || withProviderCompatibility({ ...normalizeModel({ id: wanted }, list.length, c.gatewayUrl, legacyLocal(c)), source: "manual" }, c);
  };
  const modelRef = (id) => (id ? models.find((m) => m.id === id) : undefined);
  const defaultModelRef = () => modelRef(selected) ||
    (legacyLocal(config) && modelRef(DEFAULT_MODEL)) ||
    (models[0] && modelRef(models[0].id));
  function getModel(id) {
    const wanted = stripProvider(id);
    if (!wanted) return defaultModelRef();
    const direct = modelRef(wanted);
    if (direct || !legacyLocal(config)) return direct;
    const alias = models.find((m) => m.id.split("/").pop() === wanted);
    return alias ? modelRef(alias.id) : defaultModelRef();
  }

  function persistCatalog() {
    try { writeModelsJson(models, config.gatewayUrl); }
    catch { log.warn("Could not write the local model catalog"); }
  }

  /** Publish a model list: new gateway + new compatibility runtime (retires the old generation). */
  function publish(list) {
    models = list;
    generation += 1;
    modelRuntime = createCompatModelRuntime({
      generation,
      currentGeneration: () => generation,
      modelById: (id) => modelRef(stripProvider(id)),
      getGateway: () => modelGateway,
    });
    modelGateway = new ModelGateway({
      adapter: createEngineTransportAdapter({
        modelBridge: opts.modelBridge,
        resolveModel: (id) => modelRef(stripProvider(id)),
        defaultModel: () => defaultModelRef(),
        getApiKey: () => config.apiKey,
        getFetchImpl: () => globalThis.fetch,
        defaultModelId: () => defaultModelRef()?.id || "",
      }),
      defaultModelId: String(defaultModelRef()?.id || ""),
    });
    engine.modelRuntime = modelRuntime;
    engine.modelGateway = modelGateway;
    engine.models = list;
    engine.defaultModel = defaultModelRef();
    engine.defaultModelId = engine.defaultModel?.id || "";
  }

  async function refresh(settings, initial = false) {
    const rev = ++revision;
    const previous = config;
    const nextUrl = settings.gatewayUrl || settings.url;
    const nextProvider = settings.provider || (nextUrl && nextUrl !== previous.gatewayUrl ? undefined : previous.provider);
    const proposed = normalizeProviderSettings({ provider: nextProvider, gatewayUrl: nextUrl || (!settings.provider || nextProvider === previous.provider ? previous.gatewayUrl : undefined) });
    const same = proposed.provider === previous.provider && proposed.gatewayUrl === previous.gatewayUrl;
    const next = normalizeProviderSettings({ ...proposed, apiKey: Object.hasOwn(settings, "apiKey") ? settings.apiKey : (same ? previous.apiKey : "") });
    const changed = !same || next.apiKey !== previous.apiKey;
    config = next;
    engine.gatewayUrl = next.gatewayUrl;
    engine.provider = next.provider;
    if (changed) {
      selected = "";
      // Retire the previous generation immediately: its runtime must stop working now.
      publish([]);
    }
    if (rev !== revision) return engine.gatewayStatus;
    if (Object.hasOwn(settings, "model")) selected = stripProvider(settings.model);
    const probe = initial && opts.skipGateway
      ? { ok: false, models: [], url: `${next.gatewayUrl}/models`, error: "gateway probe skipped" }
      : await fetchGatewayModels({ ...next, fetchImpl: settings.fetchImpl || opts.fetchImpl });
    if (rev !== revision) return engine.gatewayStatus;
    let list = probe.ok ? [...probe.models] : !changed ? [...models] : [];
    if (legacyLocal(next)) {
      if (!list.length) list = readModelsFile(next.gatewayUrl).models;
      if (!list.length) list = seedMinimalModels(next.gatewayUrl);
      for (const id of [selected, ...(opts.store?.listBots?.() || []).map((bot) => bot?.model)]) {
        const entry = manualModel(id, list, next);
        if (entry && !list.includes(entry)) list.push(entry);
      }
    } else if ((next.apiKey || next.loopback) && Object.hasOwn(settings, "model") && selected) {
      const entry = manualModel(selected, list, next);
      if (entry && !list.includes(entry)) list.push(entry);
    } else if ((next.apiKey || next.loopback) && selected) {
      // Preserve only explicitly registered models; do not resurrect persisted legacy bot IDs.
      const prior = models.find((m) => m.id === selected && m.source === "manual");
      if (prior && !list.some((m) => m.id === selected)) list.push(prior);
    }
    // Until the first publish there is no gateway/runtime, so an empty catalog still publishes once.
    const sameList = Boolean(modelGateway) && !changed && JSON.stringify(list) === JSON.stringify(models);
    if (!sameList) {
      publish(list);
      persistCatalog();
    } else {
      // Same catalog: keep the runtime generation, but refresh the resolved default model.
      engine.models = list;
      engine.defaultModel = defaultModelRef();
      engine.defaultModelId = engine.defaultModel?.id || "";
    }
    engine.gatewayStatus = { ok: probe.ok, url: probe.url, models: probe.models.length, ms: probe.ms,
      ...(probe.error ? { error: probe.error } : {}), ...(probe.status ? { status: probe.status } : {}),
    };
    return engine.gatewayStatus;
  }

  const engine = {
    modelTransport: opts.modelBridge ? "go" : "node",
    models, getModel, modelsFile: MODELS_FILE, provider: config.provider,
    gatewayUrl: config.gatewayUrl, gatewayStatus: {},
    modelGateway,
    modelRuntime,
    reloadModels: refresh,
    async ensureModel(id) {
      const wanted = stripProvider(id);
      if (!wanted) return defaultModelRef();
      const existing = modelRef(wanted);
      if (existing || !legacyLocal(config)) return existing;
      const entry = manualModel(wanted, models, config);
      if (!entry) return undefined;
      const rev = revision, list = [...models, entry];
      if (rev !== revision) return undefined;
      publish(list);
      persistCatalog();
      return modelRef(wanted);
    },
    async setDefaultModel(id) {
      const wanted = stripProvider(id);
      if (!wanted) return engine.defaultModel;
      const resolved = await engine.ensureModel(wanted);
      if (!resolved) return undefined;
      selected = wanted;
      engine.defaultModel = resolved;
      engine.defaultModelId = wanted;
      return resolved;
    },
  };
  await refresh(opts, true);
  log.info(`engine ready: ${models.length} registered models; catalog ${engine.gatewayStatus.ok ? "available" : "unavailable"}`);
  return engine;
}
export default createEngine;
