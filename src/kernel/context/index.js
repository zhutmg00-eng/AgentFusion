/**
 * AgentFusion Kernel — P2 context engine (token budget, system prompt assembly
 * and history compaction).
 *
 * Contract: docs/KERNEL_P2_P3_CONTRACT.md §P2-A.
 */
export { estimateTokens, estimateMessageTokens, estimateRequestTokens, TokenBudget } from "./budget.js";
export { buildSystemPrompt, PromptBuilder } from "./prompt.js";
export { COMPACTION_SYSTEM_PROMPT, createGatewaySummarizer, createTurnCompactor, Compactor } from "./compactor.js";
