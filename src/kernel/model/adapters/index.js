/**
 * AgentFusion Kernel — provider protocol adapter registry (P6, contract §L2).
 *
 * Maps a normalised model's `api` to the adapter that speaks its wire protocol.
 * Adapters are stateless factories, so one shared instance per protocol is enough.
 *
 * @typedef {import("../../contracts.js").ModelRequest} ModelRequest
 * @typedef {import("../../contracts.js").ModelStreamEvent} ModelStreamEvent
 */
import { createOpenAiChatAdapter } from "./openai_chat.js";
import { createOpenAiResponsesAdapter } from "./openai_responses.js";
import { createAnthropicAdapter } from "./anthropic.js";

export { createOpenAiChatAdapter } from "./openai_chat.js";
export { createOpenAiResponsesAdapter } from "./openai_responses.js";
export { createAnthropicAdapter } from "./anthropic.js";

const CHAT_ADAPTER = createOpenAiChatAdapter();
const RESPONSES_ADAPTER = createOpenAiResponsesAdapter();
const ANTHROPIC_ADAPTER = createAnthropicAdapter();

/**
 * Pick the transport adapter for a normalised model.
 * Unknown / missing `api` values fall back to the OpenAI Chat Completions adapter.
 * @param {any} model
 * @returns {{ api: string, stream: (input: { model: any, request: ModelRequest, apiKey?: string, fetchImpl?: Function, signal?: AbortSignal }) => AsyncGenerator<ModelStreamEvent, void, void> }}
 */
export function adapterForModel(model) {
  const api = typeof model?.api === "string" ? model.api : "";
  if (api === "openai-responses") return RESPONSES_ADAPTER;
  if (api === "anthropic-messages") return ANTHROPIC_ADAPTER;
  return CHAT_ADAPTER;
}
