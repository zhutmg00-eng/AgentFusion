/**
 * AgentFusion aux services — the aux model adapter
 * (docs/product-update/03-aux-model.md §04 代理隔离).
 *
 * The aux services never call a model directly. They call an injected
 * `generate({ purpose, system, userContent, maxOutputTokens, signal })`
 * adapter; this module builds that adapter over a real `ModelGateway` and an
 * EXPLICITLY selected aux model id:
 *
 *  - 未配置辅助模型（`modelId` 为空）→ the factory returns **null** and the
 *    services fall back to local behaviour with ZERO model calls — they never
 *    silently switch to the main model or an unselected provider.
 *  - The chosen aux model id is written into every request verbatim; it never
 *    falls back to the gateway's `defaultModelId` (the main model).
 *  - Every request is a one-shot, tool-less call tagged with its aux purpose;
 *    the gateway additionally strips `tools` for aux purposes (defense in
 *    depth) and stamps the purpose onto the usage records.
 *
 * Integration (Wave 2): `createAuxGenerate({ gateway, modelId: settings.aux.modelId })`.
 */
import { AUX_PURPOSES } from "../kernel/model/gateway.js";

/** 内部标记：标识由 aux 服务托管预算预留与结算的请求，避免 gateway.onUsage 与服务重复计费。 */
export const AUX_MANAGED_REQUEST = Symbol("agentfusion.aux_managed_request");

/**
 * Build the aux `generate` adapter over a ModelGateway and an explicitly
 * chosen aux model id. Returns **null** when no aux model is configured —
 * callers must then run their local fallback and make no model calls.
 *
 * @param {Object} input
 * @param {import("../kernel/model/gateway.js").ModelGateway} input.gateway   The shared gateway (usage accounting flows through it).
 * @param {string} input.modelId                                             The user-selected aux model id (required, non-empty).
 * @returns {((input: {purpose: string, system?: string, userContent?: string, maxOutputTokens?: number, signal?: AbortSignal})
 *            => Promise<{ok: boolean, text?: string, stopReason?: string|null, usage?: any|null, error?: string, retryable?: boolean, code?: any}>)
 *           | null}
 */
export function createAuxGenerate({ gateway, modelId }) {
  if (!gateway || typeof gateway.generateOnce !== "function" || typeof gateway.streamFor !== "function") {
    throw new TypeError("createAuxGenerate 需要带 generateOnce()/streamFor() 的 ModelGateway");
  }
  const model = String(modelId ?? "").trim();
  if (!model) return null; // 未配置辅助模型 → 本地回退，零模型调用
  return async function auxGenerate({
    purpose,
    system = "",
    userContent = "",
    maxOutputTokens = 0,
    signal,
  } = {}) {
    const request = {
      // Explicit aux model — never the gateway default (不得静默用主模型).
      modelId: model,
      system: String(system ?? ""),
      messages: [{ role: "user", content: String(userContent ?? ""), timestamp: Date.now() }],
      // Aux requests carry no tool surface; the gateway enforces this again
      // for AUX_PURPOSES, so even a future caller mistake cannot leak tools.
      tools: [],
      thinkingLevel: "off",
      ...(Number(maxOutputTokens) > 0 ? { maxOutputTokens: Math.floor(Number(maxOutputTokens)) } : {}),
      ...(signal ? { signal } : {}),
      purpose: AUX_PURPOSES[purpose] ?? String(purpose ?? ""),
    };
    Object.defineProperty(request, AUX_MANAGED_REQUEST, { value: true, enumerable: false });
    return gateway.generateOnce(request);
  };
}
