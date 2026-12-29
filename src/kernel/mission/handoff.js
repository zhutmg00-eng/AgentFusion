/**
 * Kernel P4 — handoff packets: the structured delegation contract.
 *
 * Contract: docs/KERNEL_P4_P5_CONTRACT.md §4.1. A {@link HandoffPacket} is what
 * the parent hands to a child ("goal / context / constraints / deliverable /
 * acceptance criteria / artifacts / write-back mode") and what the crew ledger
 * persists on `agent_handoffs`. It is rendered into the child's prompt as a
 * `<handoff>…</handoff>` block, so a delegated job never depends on the parent
 * conversation it cannot see.
 *
 * Everything here is pure (no I/O, no clock): `normalizeHandoffPacket()` always
 * returns a complete packet — a job without an explicit handoff still gets the
 * default goal/deliverable/writeBack so the ledger row is never half-empty.
 *
 * @typedef {import("../contracts.js").HandoffPacket} HandoffPacket
 */
import { HANDOFF_WRITE_BACKS } from "../contracts.js";

/** Goal used when neither the packet nor the fallback provides one. */
export const DEFAULT_HANDOFF_GOAL = "Complete the delegated task.";

/** Deliverable used when the caller does not spell one out. */
export const DEFAULT_HANDOFF_DELIVERABLE = "Return a concise summary of the work completed and the important outcomes.";

/** Default write-back mode (one of HANDOFF_WRITE_BACKS). */
export const DEFAULT_HANDOFF_WRITE_BACK = "summary";

const MAX_ITERATIONS_MIN = 1;
const MAX_ITERATIONS_MAX = 20;

/** True for `{}`-like objects (arrays, null and class instances are rejected). */
function isPlainObject(value) {
  if (typeof value !== "object" || value === null || Array.isArray(value)) return false;
  const proto = Object.getPrototypeOf(value);
  return proto === Object.prototype || proto === null;
}

/** Trimmed text of a scalar, or `""` for anything else. */
function textOf(value) {
  if (typeof value === "string") return value.trim();
  if (typeof value === "number" || typeof value === "boolean") return String(value).trim();
  return "";
}

/**
 * Collapse whitespace and cut the text to `max` characters.
 * @param {string} text    Already-normalised text.
 * @param {number} max
 * @returns {string}
 */
function truncate(text, max) {
  const limit = Number.isFinite(max) && max > 0 ? Math.floor(max) : 220;
  if (text.length <= limit) return text;
  const head = text.slice(0, limit);
  // Prefer a natural break (newline, then space) as long as it keeps most of the budget.
  const breakpoint = Math.max(head.lastIndexOf("\n"), head.lastIndexOf(" "));
  if (breakpoint >= limit * 0.6) return `${head.slice(0, breakpoint).trimEnd()}…`;
  return `${text.slice(0, Math.max(0, limit - 1))}…`;
}

/**
 * One-line summary: collapse every whitespace run to a single space, trim, then
 * truncate on a word boundary where possible.
 *
 * @param {unknown} value
 * @param {number} [max]  Default 220.
 * @returns {string}
 */
export function summarizeText(value, max = 220) {
  const text = (typeof value === "string" ? value : textOf(value)).replace(/\s+/g, " ").trim();
  if (!text) return "";
  return truncate(text, max);
}

/**
 * Markdown-preserving summary: CRLF → LF, trailing whitespace stripped per
 * line, 3+ blank lines collapsed to one, then the same truncation rules as
 * {@link summarizeText} (line structure kept so the excerpt stays readable).
 *
 * @param {unknown} value
 * @param {number} [max]  Default 220.
 * @returns {string}
 */
export function summarizeMarkdown(value, max = 220) {
  const raw = typeof value === "string" ? value : textOf(value);
  if (!raw) return "";
  const text = raw
    .replace(/\r\n?/g, "\n")
    .split("\n")
    .map((line) => line.replace(/[ \t]+$/, ""))
    .join("\n")
    .replace(/\n{3,}/g, "\n\n")
    .trim();
  if (!text) return "";
  return truncate(text, max);
}

/**
 * `string[]` view of a list-ish input.
 *
 * Accepts an array, a JSON-encoded array string (`"[\"a\",\"b\"]"`, the shape a
 * model emits when it serialises a list) or a plain string (treated as a single
 * element). Items are trimmed and empty ones dropped.
 *
 * @param {unknown} value
 * @returns {string[]}
 */
function toStringList(value) {
  let source = value;
  if (typeof source === "string") {
    const text = source.trim();
    if (!text) return [];
    source = [text];
    if (text.startsWith("[") && text.endsWith("]")) {
      try {
        const parsed = JSON.parse(text);
        if (Array.isArray(parsed)) source = parsed;
      } catch {
        /* not JSON — keep the whole string as a single element */
      }
    }
  }
  if (!Array.isArray(source)) return [];
  return source
    .map((item) => (typeof item === "string" ? item : item === null || item === undefined ? "" : textOf(item)))
    .map((item) => item.trim())
    .filter(Boolean);
}

/**
 * Normalise the optional `harness` sub-object; returns `null` when nothing
 * usable is left. Only legal fields survive: `enabled` (boolean),
 * `maxIterationsPerSprint` (integer clamped to 1–20), `resume` (boolean).
 *
 * @param {unknown} value
 * @returns {{ enabled?: boolean, maxIterationsPerSprint?: number, resume?: boolean } | null}
 */
function normalizeHarness(value) {
  if (!isPlainObject(value)) return null;
  /** @type {{ enabled?: boolean, maxIterationsPerSprint?: number, resume?: boolean }} */
  const harness = {};
  if (typeof value.enabled === "boolean") harness.enabled = value.enabled;
  if (typeof value.resume === "boolean") harness.resume = value.resume;
  const iterations = Number(value.maxIterationsPerSprint);
  if (Number.isFinite(iterations) && value.maxIterationsPerSprint !== null && value.maxIterationsPerSprint !== "") {
    harness.maxIterationsPerSprint = Math.min(MAX_ITERATIONS_MAX, Math.max(MAX_ITERATIONS_MIN, Math.floor(iterations)));
  }
  return Object.keys(harness).length ? harness : null;
}

/**
 * Build a complete {@link HandoffPacket} from whatever the caller supplied.
 *
 * @param {unknown} input                     Raw packet (or `null` / garbage).
 * @param {unknown} [fallbackGoal]            Goal when `input.goal` is empty.
 * @param {unknown} [fallbackPrompt]          Prompt excerpt used for `context` when the packet has none.
 * @returns {HandoffPacket}
 */
export function normalizeHandoffPacket(input, fallbackGoal, fallbackPrompt) {
  const source = isPlainObject(input) ? input : {};

  const goal = textOf(source.goal) || textOf(fallbackGoal) || DEFAULT_HANDOFF_GOAL;

  let context = toStringList(source.context);
  if (!context.length) {
    const excerpt = summarizeText(fallbackPrompt, 320);
    context = excerpt ? [excerpt] : [];
  }

  const deliverable = textOf(source.deliverable) || DEFAULT_HANDOFF_DELIVERABLE;
  const writeBackRaw = textOf(source.writeBack);
  const writeBack = HANDOFF_WRITE_BACKS.includes(writeBackRaw) ? writeBackRaw : DEFAULT_HANDOFF_WRITE_BACK;
  const harness = normalizeHarness(source.harness);

  /** @type {HandoffPacket} */
  const packet = {
    goal,
    context,
    constraints: toStringList(source.constraints),
    deliverable,
    acceptanceCriteria: toStringList(source.acceptanceCriteria),
    artifactRefs: toStringList(source.artifactRefs),
    writeBack,
  };
  if (harness) packet.harness = harness;
  return packet;
}

/**
 * Render a packet as the `<handoff>…</handoff>` block a child reads. Empty
 * fields are omitted; a packet with nothing to say renders as `""`.
 *
 * The `harness` block is runner configuration, never prompt text.
 *
 * @param {unknown} packet
 * @returns {string}
 */
export function handoffText(packet) {
  const source = isPlainObject(packet) ? packet : {};
  const goal = textOf(source.goal);
  const context = toStringList(source.context);
  const constraints = toStringList(source.constraints);
  const deliverable = textOf(source.deliverable);
  const acceptanceCriteria = toStringList(source.acceptanceCriteria);
  const artifactRefs = toStringList(source.artifactRefs);
  const writeBackRaw = textOf(source.writeBack);
  const writeBack = HANDOFF_WRITE_BACKS.includes(writeBackRaw) ? writeBackRaw : "";

  const hasAny = Boolean(
    goal
      || context.length
      || constraints.length
      || deliverable
      || acceptanceCriteria.length
      || artifactRefs.length
      || writeBack,
  );
  if (!hasAny) return "";

  /** @type {string[]} */
  const lines = ["<handoff>"];
  if (goal) lines.push(`Goal: ${goal}`);
  if (context.length) {
    lines.push("Context:");
    for (const item of context) lines.push(`- ${item}`);
  }
  if (constraints.length) {
    lines.push("Constraints:");
    for (const item of constraints) lines.push(`- ${item}`);
  }
  if (deliverable) lines.push(`Deliverable: ${deliverable}`);
  if (acceptanceCriteria.length) {
    lines.push("Acceptance criteria:");
    for (const item of acceptanceCriteria) lines.push(`- ${item}`);
  }
  if (artifactRefs.length) {
    lines.push("Artifacts to inspect:");
    for (const item of artifactRefs) lines.push(`- ${item}`);
  }
  if (writeBack) lines.push(`Write back as: ${writeBack}`);
  lines.push("</handoff>");
  return lines.join("\n");
}

/**
 * The prompt a delegated task actually runs with: the caller's prompt followed
 * by the rendered handoff block (or just the block when the prompt is empty).
 *
 * Accepts a raw `handoff` input or an already-normalised packet — normalising
 * again is idempotent.
 *
 * @param {unknown} prompt
 * @param {unknown} handoffOrPacket  Raw handoff input or a HandoffPacket.
 * @returns {string}
 */
export function taskPromptWithHandoff(prompt, handoffOrPacket) {
  const base = typeof prompt === "string" ? prompt : prompt === null || prompt === undefined ? "" : String(prompt);
  const packet = normalizeHandoffPacket(handoffOrPacket, "", base);
  const text = handoffText(packet);
  if (!text) return base;
  return base.trim() ? `${base}\n\n${text}` : text;
}
