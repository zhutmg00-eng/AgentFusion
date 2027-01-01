/**
 * AgentFusion Kernel v1 — shared contracts (P1).
 *
 * This module is the single source of truth for the shapes exchanged between
 * the kernel modules (session / model / tools / turn). It is plain ESM JS with
 * JSDoc typedefs: no runtime dependencies, no side effects.
 *
 * Module map (see docs/KERNEL.md for the execution flow):
 *   src/kernel/session/  SessionStore, KernelSession
 *   src/kernel/model/    ModelGateway + provider adapters
 *   src/kernel/tools/    ToolRegistry, ToolExecutor
 *   src/kernel/turn/     TurnRunner
 *
 * Keep this file additive: every module imports from here, so a rename here is
 * a cross-module break.
 */
import { randomUUID } from "node:crypto";

export const KERNEL_VERSION = "0.1.0-p1";

export const KERNEL_DEFAULTS = Object.freeze({
  /** Max model steps in one turn before the loop stops with finish reason "max_steps". */
  maxSteps: 100,
  /** Max automatic continues for length-truncated / announced-next-step replies. */
  maxAutoContinue: 10,
  /** Max consecutive "announced next step but made no tool call" nudges. */
  maxAnnouncedContinues: 4,
  /** Consecutive malformed tool batches that may be regenerated. */
  maxToolRepairs: 2,
  /** Max retries of a transient model-stream error for one step. */
  maxRetries: 2,
  /** Base backoff between retries (ms). Tests inject 0. */
  retryDelayMs: 250,
  /** Tool results longer than this are handed to the optional clamp hook. */
  maxResultChars: 8192,
  /** Preview length stored on TurnToolCallRecord.result_summary. */
  previewChars: 240,
  /** Guard against pathological parallel tool batches. */
  maxToolCallsPerStep: 32,
});

/** Entry kinds written to the append-only session tree. */
export const ENTRY_KINDS = Object.freeze({
  MESSAGE: "message",
  COMPACTION: "compaction",
  MODEL_CHANGE: "model_change",
  TURN_START: "turn_start",
  TURN_END: "turn_end",
  STEERING: "steering",
  LABEL: "label",
});

/** Prefix of the synthetic user message that replaces compacted history. */
export const COMPACTION_SUMMARY_PREFIX = "[Context summary]";

export const STOP_REASONS = Object.freeze({
  STOP: "stop",
  LENGTH: "length",
  TOOL_CALLS: "tool_calls",
  ERROR: "error",
  ABORTED: "aborted",
  UNKNOWN: "unknown",
});

export const THINKING_LEVELS = Object.freeze(["off", "low", "medium", "high", "xhigh", "max", "ultra", "persistent"]);

export const TOOL_CONCURRENCY = Object.freeze({ SAFE: "safe", EXCLUSIVE: "exclusive" });

/* ------------------------------------------------------------------ helpers */

/** A fresh zeroed usage record. @returns {KernelUsage} */
export function emptyUsage() {
  return {
    input: 0,
    output: 0,
    cacheRead: 0,
    cacheMiss: 0,
    cacheWrite: 0,
    totalPromptTokens: 0,
    total: 0,
    cost: 0,
    cacheHitRatePct: 0,
    reasoning: 0,
  };
}

/**
 * Add two usage records (nullish values are treated as zero).
 * @param {Partial<KernelUsage>|null|undefined} a
 * @param {Partial<KernelUsage>|null|undefined} b
 * @returns {KernelUsage}
 */
export function sumUsage(a, b) {
  const out = emptyUsage();
  for (const key of Object.keys(out)) {
    out[key] = Number(a?.[key] || 0) + Number(b?.[key] || 0);
  }
  out.cacheHitRatePct = out.totalPromptTokens > 0 ? (out.cacheRead / out.totalPromptTokens) * 100 : 0;
  return out;
}

/** Unique id with a readable prefix. */
export function newId(prefix = "k") {
  return `${prefix}_${randomUUID()}`;
}

/** ISO timestamp helper (overridable in tests by passing timestamps directly). */
export function nowIso() {
  return new Date().toISOString();
}

/** Truncate a string for previews. */
export function previewText(value, max = KERNEL_DEFAULTS.previewChars) {
  const text = typeof value === "string" ? value : JSON.stringify(value ?? "");
  return text.length > max ? `${text.slice(0, max)}…` : text;
}

/* ------------------------------------------------------------------- types */

/**
 * @typedef {Object} KernelUsage
 * @property {number} input          Fresh prompt input tokens (provider-reported, without cache reads).
 * @property {number} output         Output tokens (includes reasoning tokens when reported).
 * @property {number} [cacheRead]
 * @property {number} [cacheWrite]
 * @property {number} [cacheMiss]
 * @property {number} totalPromptTokens
 * @property {number} total
 * @property {number} cost
 * @property {number} cacheHitRatePct
 * @property {number} [reasoning]
 */

/**
 * @typedef {Object} TextBlock
 * @property {'text'} type
 * @property {string} text
 */

/**
 * @typedef {Object} ThinkingBlock
 * @property {'thinking'} type
 * @property {string} text
 * @property {string} [signature] Opaque Anthropic signature for same-model replay.
 */

/**
 * @typedef {Object} ImageBlock
 * @property {'image'} type
 * @property {string} data      Base64 data.
 * @property {string} mimeType
 */

/**
 * @typedef {Object} ToolCallBlock
 * @property {'tool_call'} type
 * @property {string} id
 * @property {string} name
 * @property {Record<string, any>} args   Parsed arguments, `{}` when parsing failed.
 * @property {string} [argumentsError]    Present when the model's arguments were not valid JSON.
 */

/**
 * @typedef {Object} ToolResultBlock
 * @property {'tool_result'} type
 * @property {string} toolCallId
 * @property {string} toolName
 * @property {Array<TextBlock|ImageBlock>} content
 * @property {boolean} isError
 * @property {any} [details]
 */

/**
 * @typedef {Object} KernelUserMessage
 * @property {'user'} role
 * @property {string | Array<TextBlock|ImageBlock>} content
 * @property {number} [timestamp]
 * @property {boolean} [synthetic]   True for injected context (e.g. compaction summary, reminders).
 */

/**
 * @typedef {Object} KernelAssistantMessage
 * @property {'assistant'} role
 * @property {Array<TextBlock|ThinkingBlock|ToolCallBlock>} content
 * @property {string} [stopReason]   One of STOP_REASONS values.
 * @property {KernelUsage} [usage]
 * @property {number} [promptEstimate]  Estimate of the request that produced this reply.
 * @property {string} [model]
 * @property {number} [timestamp]
 */

/**
 * @typedef {Object} KernelToolMessage
 * @property {'tool'} role
 * @property {string} toolCallId
 * @property {string} toolName
 * @property {Array<TextBlock|ImageBlock>} content
 * @property {boolean} isError
 * @property {any} [details]
 * @property {number} [timestamp]
 */

/** @typedef {KernelUserMessage | KernelAssistantMessage | KernelToolMessage} KernelMessage */

/**
 * Tool declaration sent to the model (JSON Schema parameters).
 * @typedef {Object} KernelToolSpec
 * @property {string} name
 * @property {string} description
 * @property {Record<string, any>} parameters
 */

/**
 * Context handed to a tool's execute(args, ctx).
 * @typedef {Object} KernelToolContext
 * @property {string} sessionId
 * @property {string} [turnId]
 * @property {string} toolCallId
 * @property {string} [cwd]
 * @property {AbortSignal} signal
 * @property {Record<string, any>} [meta]
 */

/**
 * What a tool implementation may return from execute(args, ctx).
 * @typedef {Object} KernelToolReturn
 * @property {string | Array<TextBlock|ImageBlock>} content
 * @property {boolean} [isError]
 * @property {any} [details]
 */

/**
 * Kernel-owned tool definition. `execute(args, ctx)` is the ONLY calling
 * convention inside the kernel (existing pi-style tools are adapted at the
 * edge, not passed straight through).
 * @typedef {Object} KernelToolDef
 * @property {string} name
 * @property {string} [label]
 * @property {string} description
 * @property {Record<string, any>} parameters   JSON Schema object.
 * @property {boolean} [readOnly]               True for side-effect-free tools.
 * @property {'safe'|'exclusive'} [concurrency] 'safe' tools may run in parallel with other safe tools.
 * @property {string} [source]                  builtin | mcp | plugin | skill | dynamic | task
 * @property {(args: Record<string, any>, ctx: KernelToolContext) => Promise<KernelToolReturn>|KernelToolReturn} execute
 */

/**
 * Result of a tool execution, in the shape the session stores as a tool message.
 * @typedef {Object} KernelToolResult
 * @property {string} toolCallId
 * @property {string} toolName
 * @property {Array<TextBlock|ImageBlock>} content
 * @property {boolean} isError
 * @property {any} [details]
 * @property {number} durationMs
 * @property {boolean} [blocked]   True when a guard / policy rejected the call before execution.
 * @property {{ kind: string, executed: boolean, hint: string }} [recovery]  Rendered into model-visible text by TurnRunner.
 */

/**
 * Request passed to ModelGateway.stream().
 * @typedef {Object} ModelRequest
 * @property {string} [modelId]
 * @property {string} [system]
 * @property {KernelMessage[]} messages
 * @property {KernelToolSpec[]} [tools]
 * @property {string} [thinkingLevel]   One of THINKING_LEVELS.
 * @property {number} [maxOutputTokens]
 * @property {AbortSignal} [signal]
 * @property {string} [sessionKey]
 */

/**
 * Events yielded by ModelGateway.stream().
 *
 * Union members (discriminated by `type`):
 *   { type: 'start', model?: string }
 *   { type: 'text_delta', delta: string }
 *   { type: 'thinking_delta', delta: string }
 *   { type: 'tool_call_start', id: string, name: string }
 *   { type: 'tool_call_delta', id: string, delta: string }
 *   { type: 'tool_call_end', id: string, name: string, args: Record<string, any>, argumentsError?: string }
 *   { type: 'usage', usage: KernelUsage }
 *   { type: 'finish', reason: string, message: KernelAssistantMessage }
 *   { type: 'error', message: string, retryable?: boolean, code?: string|number }
 *
 * A stream MUST terminate with exactly one `finish` (whose `message` is the
 * authoritative final assistant message with content blocks, stopReason and
 * usage) or one `error` event. After `error` nothing else may be yielded.
 * @typedef {Object} ModelStreamEvent
 */

/**
 * One persisted node of the session tree.
 * @typedef {Object} SessionEntry
 * @property {number} seq
 * @property {string} sessionId
 * @property {string} entryId
 * @property {string|null} parentId
 * @property {string} kind
 * @property {any} payload
 * @property {string} createdAt
 */

/**
 * Payload of a `compaction` entry. The LAST compaction entry on the branch
 * wins; messages from `keepFromEntryId` (inclusive, must be a message entry on
 * the same branch before the compaction) onward are kept verbatim, everything
 * earlier is replaced by the summary.
 * @typedef {Object} CompactionPayload
 * @property {string} summary
 * @property {string|null} [keepFromEntryId]
 * @property {string} [reason]
 * @property {KernelUsage} [usage]
 */

/**
 * @typedef {Object} TurnToolCallRecord
 * @property {string|null} tool_call_id
 * @property {string} name
 * @property {Record<string, any>} args
 * @property {string} args_preview
 * @property {number} started_at
 * @property {boolean|null} ok
 * @property {number|null} ms
 * @property {string} [result_summary]
 */

/**
 * Return value of TurnRunner.run(); a superset of what HarnessRunner.run()
 * returns today, so the compat facade can pass it through.
 * @typedef {Object} TurnResult
 * @property {string} text
 * @property {string[]} segments
 * @property {string} [partialText] Uncommitted text from an interrupted model step.
 * @property {KernelUsage} usage
 * @property {any} [usageRaw]
 * @property {number} ms
 * @property {object} [telemetry]
 * @property {string[]} toolsUsed
 * @property {TurnToolCallRecord[]} toolCalls
 * @property {boolean} aborted
 * @property {string|null} error
 * @property {string|null} [model]
 * @property {number} steps
 */

/**
 * Pull-style event emitted through TurnRunner's onEvent callback.
 * Mirrors the existing HarnessRunner turn event vocabulary:
 *   start | text_delta | thinking_delta | text_segment | tool_start |
 *   tool_update | tool_end | usage_sample | retry | steered | compaction_failed
 * usage_sample.usage is the running turn total, stepUsage covers this request.
 * @typedef {Object} TurnEvent
 */

/* ------------------------------------------------- P2: context & compaction */

/** Defaults of the context / compaction engine (docs/KERNEL.md). */
export const COMPACTION_DEFAULTS = Object.freeze({
  /** Compact when effectiveTokens / availableInputTokens reaches this ratio. */
  threshold: 0.8,
  /** How many trailing message entries stay verbatim after compaction. */
  keepRecentMessages: 4,
  /** Minimum new message entries after a compaction before another auto compaction. */
  minStepsBetweenCompactions: 2,
  /** Soft cap for the summary text; longer summaries are truncated with an ellipsis. */
  maxSummaryChars: 6000,
  /** Soft cap for the transcript passed to the summarizer. */
  maxTranscriptChars: 60000,
  /** Token estimate for one image block. */
  imageTokenEstimate: 800,
});

/**
 * Token budget measurement returned by TokenBudget.measure().
 * @typedef {Object} BudgetMeasurement
 * @property {number} estimatedTokens      Heuristic estimate of the whole request.
 * @property {number} measuredTokens       Last provider-reported prompt tokens (0 when unknown).
 * @property {number} effectiveTokens      Estimate or higher provider usage adjusted for prompt changes.
 * @property {number} contextWindow
 * @property {number} availableInputTokens contextWindow minus output/reserve tokens.
 * @property {number} ratio                effectiveTokens / contextWindow (0 when window unknown).
 * @property {number} inputRatio           Fraction of the usable input budget.
 * @property {boolean} overBudget          Cannot send without reducing the request.
 * @property {boolean} shouldCompact       Input threshold reached or over budget.
 */

/**
 * Result of Compactor.maybeCompact().
 * @typedef {Object} CompactionOutcome
 * @property {boolean} compacted
 * @property {string} [reason]             Why it did or did not compact: auto | force | below_threshold |
 *                                         too_short | throttled | pruned | no_room | summary_failed | empty_summary | stale | aborted.
 * @property {KernelMessage[]} [messages]   Reduced request view, without editing the stored messages.
 * @property {SessionEntry} [entry]        The appended compaction entry.
 * @property {string} [summary]
 * @property {KernelUsage} [usage]         Usage of the summarizer model call, when reported.
 * @property {string} [keepFromEntryId]
 * @property {BudgetMeasurement} [measured]
 * @property {string} [error]
 */

/* ------------------------------------------------------- P3: task runtime */

export const TASK_STATUS = Object.freeze({
  CREATED: "created",
  RUNNING: "running",
  COMPLETED: "completed",
  FAILED: "failed",
  CANCELLED: "cancelled",
});

export const KERNEL_TASK_DEFAULTS = Object.freeze({
  /** Max tasks executing at the same time. */
  maxConcurrency: 4,
  /** Max active tasks (queued + running) per TaskManager. */
  maxTasks: 8,
  /** Foreground wait: after this many ms the task is promoted to background. */
  promoteAfterMs: 60000,
  /** Default TaskOutput blocking timeout. */
  outputTimeoutMs: 30000,
});

/** Synthetic user message appended when a task exhausts its step budget. */
export const FINAL_REPORT_NUDGE =
  "已达到本任务的步数上限。不要再调用任何工具，现在写出最终答复：你做了什么、发现了什么、还有什么未完成。";

/**
 * A resolved task profile (the kernel's lane definition).
 * @typedef {Object} TaskProfile
 * @property {string} name
 * @property {string} [description]
 * @property {string} [systemPrompt]       Role brief placed before the task instructions.
 * @property {'all'|string[]} tools        'all' or an explicit allow-list of tool names.
 * @property {boolean} [readOnly]          When true, only readOnly tools are exposed.
 */

/**
 * Durable task record stored in `kernel_tasks`.
 * @typedef {Object} TaskRecord
 * @property {string} id
 * @property {string|null} parentTaskId
 * @property {string} threadId
 * @property {string} sessionId            Kernel session id holding this task's transcript.
 * @property {string} description
 * @property {string} prompt
 * @property {string} lane                 Profile name (worker / explore / reviewer / researcher / custom).
 * @property {string|null} agentId
 * @property {string|null} modelId
 * @property {string|null} thinkingLevel
 * @property {number|null} maxSteps
 * @property {string} status               One of TASK_STATUS values.
 * @property {string|null} result
 * @property {string|null} error
 * @property {KernelUsage|null} usage      Accumulated across runs (resume adds).
 * @property {Record<string, any>} meta     Free-form: cwd, threadId, parentMessageId, missionId, runId, handoffId, ...
 * @property {string} createdAt
 * @property {string} updatedAt
 */

/**
 * Return value of TaskManager run/create operations.
 * @typedef {Object} TaskRunResult
 * @property {TaskRecord} task
 * @property {'running'|'completed'|'failed'|'cancelled'} status
 * @property {string} [result]
 * @property {string} [error]
 * @property {boolean} [promoted]          True when a foreground wait timed out and the task continues in background.
 */

/* ------------------------------------------- P4: mission / crew / handoff */

export const MISSION_STATUS = Object.freeze({
  RUNNING: "running",
  BLOCKED: "blocked",
  COMPLETED: "completed",
  FAILED: "failed",
});

export const RUN_STATUS = Object.freeze({
  QUEUED: "queued",
  RUNNING: "running",
  COMPLETED: "completed",
  FAILED: "failed",
  CANCELLED: "cancelled",
});

export const HANDOFF_STATUS = Object.freeze({
  CREATED: "created",
  ACCEPTED: "accepted",
  COMPLETED: "completed",
  FAILED: "failed",
  CANCELLED: "cancelled",
});

export const HANDOFF_WRITE_BACKS = Object.freeze(["summary", "artifact", "decision", "patch"]);

/**
 * Structured delegation packet (Alma's AgentHandoffPacket, kept compatible).
 * @typedef {Object} HandoffPacket
 * @property {string} goal
 * @property {string[]} context
 * @property {string[]} constraints
 * @property {string} deliverable
 * @property {string[]} acceptanceCriteria
 * @property {string[]} artifactRefs
 * @property {'summary'|'artifact'|'decision'|'patch'} writeBack
 * @property {{ enabled?: boolean, maxIterationsPerSprint?: number, resume?: boolean }} [harness]
 */

/**
 * @typedef {Object} MissionRecord
 * @property {string} id
 * @property {string} threadId
 * @property {string} rootMessageId
 * @property {string} title
 * @property {string} objective
 * @property {string} status
 * @property {string|null} sharedSummary
 * @property {string|null} harnessMode
 * @property {string|null} specArtifactPath
 * @property {number|null} maxIterations
 * @property {string|null} currentPhase
 * @property {string|null} currentSprintId
 * @property {string} createdAt
 * @property {string} updatedAt
 */

/**
 * @typedef {Object} RunRecord
 * @property {string} id
 * @property {string} missionId
 * @property {string} taskId
 * @property {string} agentId
 * @property {string} agentName
 * @property {string|null} parentRunId
 * @property {string|null} spawnedByHandoffId
 * @property {string} executionMode
 * @property {string|null} model
 * @property {string} status
 * @property {string} inputSummary
 * @property {string|null} outputSummary
 * @property {'planner'|'generator'|'evaluator'|null} harnessRole
 * @property {string|null} sprintId
 * @property {number|null} attemptNumber
 * @property {string} createdAt
 * @property {string} updatedAt
 */

/**
 * @typedef {Object} HandoffRecord
 * @property {string} id
 * @property {string} missionId
 * @property {string|null} fromRunId
 * @property {string} toAgentId
 * @property {string} toAgentName
 * @property {string|null} toRunId
 * @property {string} status
 * @property {HandoffPacket} packet
 * @property {string|null} resultSummary
 * @property {string} createdAt
 * @property {string} updatedAt
 */

/* ------------------------------------------- P5: sprint harness */

export const SPRINT_STATUS = Object.freeze({
  PENDING: "pending",
  ACTIVE: "active",
  PASSED: "passed",
  FAILED: "failed",
  SKIPPED: "skipped",
});

export const CONTRACT_STATUS = Object.freeze({ DRAFT: "draft", AGREED: "agreed", SUPERSEDED: "superseded" });

/* ------------------------------------------- AF04: main-session goal criteria */

export const GOAL_CRITERION_STATUS = Object.freeze({
  PENDING: "pending",
  PASSED: "passed",
  FAILED: "failed",
  BLOCKED: "blocked",
});

export const GOAL_EVIDENCE_KINDS = Object.freeze({
  TEST_RESULT: "test_result",
  ARTIFACT_VERSION: "artifact_version",
  SOURCE: "source",
});

export const HARNESS_PHASES = Object.freeze({
  PLANNING: "planning",
  CONTRACTING: "contracting",
  GENERATING: "generating",
  EVALUATING: "evaluating",
  COMPLETED: "completed",
  FAILED: "failed",
});

export const HARNESS_DEFAULTS = Object.freeze({
  maxIterationsPerSprint: 5,
  minIterationsPerSprint: 1,
  maxIterationsPerSprintMax: 20,
});

/**
 * @typedef {Object} SprintCriterion
 * @property {string} id
 * @property {string} description
 * @property {number} threshold      Minimum score (0-100) to pass.
 * @property {number} weight
 * @property {'user'|'planner'} [source]
 */

/**
 * @typedef {Object} SprintGrade
 * @property {string} criterionId
 * @property {boolean} passed
 * @property {number} score
 * @property {string} feedback
 */

/**
 * @typedef {Object} SprintRecord
 * @property {string} id
 * @property {string} missionId
 * @property {number} sprintNumber
 * @property {string} title
 * @property {string} description
 * @property {string|null} agentId
 * @property {string} status
 * @property {string} createdAt
 * @property {string} updatedAt
 */

/**
 * @typedef {Object} ContractRecord
 * @property {string} id
 * @property {string} sprintId
 * @property {number} version
 * @property {SprintCriterion[]} criteria
 * @property {any} negotiationLog
 * @property {string} status
 * @property {string} createdAt
 * @property {string} updatedAt
 */

/**
 * @typedef {Object} EvaluationRecord
 * @property {string} id
 * @property {string} sprintId
 * @property {string} contractId
 * @property {number} attemptNumber
 * @property {string|null} generatorRunId
 * @property {string|null} evaluatorRunId
 * @property {SprintGrade[]} grades
 * @property {boolean} overallPassed
 * @property {string|null} feedbackSummary
 * @property {string} createdAt
 * @property {string} updatedAt
 */

/**
 * Progress event emitted by SprintHarness.onProgress.
 * @typedef {Object} HarnessProgressEvent
 * @property {string} phase
 * @property {string} detail
 * @property {number} [sprintNumber]
 * @property {number} [attemptNumber]
 */
