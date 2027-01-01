/**
 * Kernel P3 — task runtime public surface.
 * Contract: docs/KERNEL.md.
 */
export { TaskStore } from "./store.js";
export {
  BUILTIN_TASK_PROFILES,
  getTaskProfile,
  taskProfileSystemPrompt,
  resolveTaskProfile,
} from "./profiles.js";
export { TaskRunner } from "./runner.js";
export { TaskManager } from "./manager.js";
