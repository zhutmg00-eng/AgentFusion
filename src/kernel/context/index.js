/**
 * AgentFusion Kernel — P2 context engine (token budget, system prompt assembly
 * and history compaction).
 *
 * Contract: docs/KERNEL.md.
 */
export { estimateTokens, estimateMessageTokens, estimateRequestTokens, TokenBudget } from "./budget.js";
export { buildSystemPrompt, PromptBuilder } from "./prompt.js";
export { COMPACTION_SYSTEM_PROMPT, createGatewaySummarizer, createTurnCompactor, Compactor } from "./compactor.js";
