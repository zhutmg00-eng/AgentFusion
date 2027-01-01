/**
 * AgentFusion Kernel — engine transport adapter (P6, contract §L3).
 *
 * Bridges the kernel's `ModelGateway` to the engine's model catalog and
 * credentials: it resolves a `modelId` to a normalised model, picks the protocol
 * adapter for that model and forwards the stream unchanged. The network
 * `fetch` is resolved per request so a replaced `globalThis.fetch` (tests) or a
 * rotated credential is always picked up.
 *
 * @typedef {import("../contracts.js").ModelRequest} ModelRequest
 * @typedef {import("../contracts.js").ModelStreamEvent} ModelStreamEvent
 */
import { ModelGateway } from "./gateway.js";
import { adapterForModel } from "./adapters/index.js";

/** Default fetch: resolved per request so a replaced `globalThis.fetch` is honoured. */
function dynamicGlobalFetch(...args) {
  return globalThis.fetch(...args);
}

function callable(value) {
  return typeof value === "function" ? value : undefined;
}

/**
 * @param {Object} options
 * @param {(modelId: string) => any} [options.resolveModel] Model id → normalised model.
 * @param {any|(() => any)} [options.defaultModel] Model (or getter) used when a request carries no usable id.
 * @param {() => string} [options.getApiKey] Current API key (empty string for loopback).
 * @param {() => Function} [options.getFetchImpl] Current fetch implementation.
 * @param {string|(() => string)} [options.defaultModelId] Model id announced when a request carries none.
 * @returns {{ stream: (request: ModelRequest) => AsyncGenerator<ModelStreamEvent, void, void> }}
 */
export function createEngineTransportAdapter({ resolveModel, defaultModel, getApiKey, getFetchImpl, defaultModelId, modelBridge } = {}) {
  const resolve = callable(resolveModel) || (() => undefined);
  const readDefaultModel = () => {
    const getter = callable(defaultModel);
    try {
      return getter ? getter() : defaultModel;
    } catch {
      return undefined;
    }
  };
  const readDefaultModelId = () => {
    const getter = callable(defaultModelId);
    try {
      const value = getter ? getter() : defaultModelId;
      return typeof value === "string" ? value : "";
    } catch {
      return "";
    }
  };

  return {
    /**
     * @param {ModelRequest} request
     * @returns {AsyncGenerator<ModelStreamEvent, void, void>}
     */
    async *stream(request) {
      const wantedId = typeof request?.modelId === "string" && request.modelId ? request.modelId : readDefaultModelId();
      let model = wantedId ? resolve(wantedId) : undefined;
      if (!model) model = readDefaultModel();
      if (!model && wantedId) model = resolve(wantedId);
      if (!model) {
        yield { type: "error", message: `no model available: ${wantedId}`, retryable: false };
        return;
      }

      const key = callable(getApiKey) ? getApiKey() : "";
      const fetchImpl = (callable(getFetchImpl) ? getFetchImpl() : undefined) || dynamicGlobalFetch;
      // The desktop chooses once at startup. A failed Go request must never
      // fall through to the JavaScript provider and issue a second POST.
      const adapter = modelBridge || adapterForModel(model);

      const forwarded = { ...(request || {}), modelId: String(model.id ?? "") };
      for await (const event of adapter.stream({
        model,
        request: forwarded,
        apiKey: typeof key === "string" ? key : "",
        fetchImpl,
        signal: request?.signal,
      })) {
        yield event;
      }
    },
  };
}

/**
 * Build a `ModelGateway` over an engine-like object (`getModel`, `defaultModel`,
 * `defaultModelId`, …). Credentials come from `options.getApiKey` when given,
 * otherwise from `engine.apiKey` / `engine.providerConfig.apiKey`.
 * @param {any} engineLike
 * @param {{ getApiKey?: () => string, getFetchImpl?: () => Function }} [options]
 * @returns {ModelGateway}
 */
export function createEngineModelGateway(engineLike, options = {}) {
  const engine = engineLike && typeof engineLike === "object" ? engineLike : {};
  const readModel = (id) => (typeof engine.getModel === "function" && id ? engine.getModel(id) : undefined);
  const getApiKey = callable(options.getApiKey) || (() => {
    const direct = engine.apiKey;
    if (typeof direct === "string") return direct;
    const fromConfig = engine.providerConfig?.apiKey;
    return typeof fromConfig === "string" ? fromConfig : "";
  });
  const adapter = createEngineTransportAdapter({
    resolveModel: readModel,
    defaultModel: () => engine.defaultModel,
    getApiKey,
    getFetchImpl: callable(options.getFetchImpl) || (() => dynamicGlobalFetch),
    defaultModelId: () => engine.defaultModelId || engine.defaultModel?.id || "",
  });
  return new ModelGateway({ adapter, defaultModelId: String(engine.defaultModelId || engine.defaultModel?.id || "") });
}
