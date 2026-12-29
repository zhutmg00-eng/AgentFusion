/**
 * Kernel P4 — Mission / Crew ledger public surface.
 *
 * Contract: docs/KERNEL_P4_P5_CONTRACT.md §4.4. P5 (the sprint harness) lives
 * in `./sprint/index.js` and is exported separately.
 */
export { MissionStore } from "./store.js";
export { registerTask, syncTaskStatus, syncTaskResult, refreshMissionStatus, getMissionTimeline } from "./crew.js";
export { summarizeText, summarizeMarkdown, normalizeHandoffPacket, handoffText, taskPromptWithHandoff } from "./handoff.js";
