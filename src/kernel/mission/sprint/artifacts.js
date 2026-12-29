/**
 * Sprint harness artifacts — the on-disk paper trail of a mission.
 *
 * Layout (all under `<dataRoot>/missions/<missionId>/`):
 *
 *   spec.md                                   planner's product specification
 *   summary.md                                mission summary
 *   sprints.json                              planner's sprint plan (single source of truth)
 *   sprints/sprint-<n>/contract-v<v>.json     agreed acceptance contract
 *   sprints/sprint-<n>/evaluation-<m>.json    evaluator's raw report (written by the agent)
 *   sprints/sprint-<n>/attempt-<m>/generator-output.md
 *   sprints/sprint-<n>/attempt-<m>/evaluation.json
 *
 * All writes are synchronous and create their parent directories. `readJsonArtifact`
 * is deliberately forgiving (markdown fences, trailing commas, curly quotes, `//`
 * comments) because the files are produced by an LLM. Contract: §5.2.
 */
import fs from "node:fs";
import path from "node:path";

/**
 * Strip a leading/trailing markdown code fence (``` or ```json) from `text`.
 * @param {string} text
 * @returns {string}
 */
function stripFences(text) {
  let out = text.trim();
  out = out.replace(/^```[A-Za-z0-9_+-]*[ \t]*\r?\n?/, "");
  out = out.replace(/\r?\n?```$/, "");
  return out.trim();
}

/**
 * Try `JSON.parse` without throwing.
 * @param {string} text
 * @returns {{ ok: boolean, value?: any }}
 */
function tryParse(text) {
  try {
    return { ok: true, value: JSON.parse(text) };
  } catch {
    return { ok: false };
  }
}

/**
 * Best-effort repair of almost-JSON produced by a model.
 *
 * Only ever applied after a direct `JSON.parse` failed, so a document that is
 * already valid JSON is never rewritten. Repairs:
 *  - curly/typographic quotes → straight quotes,
 *  - `//` line comments (outside strings) removed,
 *  - trailing commas before `}` / `]` (outside strings) removed.
 *
 * The scan is string-aware: content inside a JSON string literal is untouched
 * except for the quote normalisation above.
 *
 * @param {string} text
 * @returns {string}
 */
function repairJsonText(text) {
  const normalised = text
    .replace(/^\uFEFF/, "")
    .trim()
    .replace(/[\u201C\u201D\u201E\u201F]/g, '"')
    .replace(/[\u2018\u2019\u201A\u201B]/g, "'");

  let out = "";
  let inString = false;
  let quote = "";
  let i = 0;
  while (i < normalised.length) {
    const ch = normalised[i];

    if (inString) {
      out += ch;
      if (ch === "\\") {
        out += normalised[i + 1] ?? "";
        i += 2;
        continue;
      }
      if (ch === quote) {
        inString = false;
        quote = "";
      }
      i += 1;
      continue;
    }

    if (ch === '"' || ch === "'") {
      inString = true;
      quote = ch;
      out += ch;
      i += 1;
      continue;
    }

    // `//` line comment outside a string → drop up to the end of the line.
    if (ch === "/" && normalised[i + 1] === "/") {
      while (i < normalised.length && normalised[i] !== "\n") i += 1;
      continue;
    }

    // Trailing comma outside a string → drop it when only whitespace separates it
    // from `}` or `]`.
    if (ch === ",") {
      let j = i + 1;
      while (j < normalised.length && /\s/.test(normalised[j])) j += 1;
      if (normalised[j] === "}" || normalised[j] === "]") {
        i += 1;
        continue;
      }
    }

    out += ch;
    i += 1;
  }

  return out;
}

/**
 * Create the artifact store for one data root.
 *
 * @param {{ dataRoot: string }} options
 * @returns {{
 *   dataRoot: string,
 *   missionDir: (missionId: string) => string,
 *   sprintDir: (missionId: string, sprintNumber: number) => string,
 *   attemptDir: (missionId: string, sprintNumber: number, attempt: number) => string,
 *   writeSpecArtifact: (missionId: string, content: string) => string,
 *   readSpecArtifact: (missionId: string) => string|null,
 *   writeContractArtifact: (missionId: string, sprintNumber: number, version: number, criteria: any[]) => string,
 *   writeGeneratorArtifact: (missionId: string, sprintNumber: number, attempt: number, content: string) => string,
 *   writeEvaluationArtifact: (missionId: string, sprintNumber: number, attempt: number, grades: any[], overallPassed: boolean, feedbackSummary?: string|null) => string,
 *   writeSummaryArtifact: (missionId: string, content: string) => string,
 *   readJsonArtifact: (filePath: string) => any,
 * }}
 */
export function createArtifactStore({ dataRoot } = {}) {
  if (!dataRoot) throw new Error("createArtifactStore requires dataRoot");
  const root = path.resolve(String(dataRoot));

  const missionDir = (missionId) => path.join(root, "missions", String(missionId));
  const sprintDir = (missionId, sprintNumber) =>
    path.join(missionDir(missionId), "sprints", `sprint-${sprintNumber}`);
  const attemptDir = (missionId, sprintNumber, attempt) =>
    path.join(sprintDir(missionId, sprintNumber), `attempt-${attempt}`);

  /** Write text, creating parents; returns the file path. */
  const writeText = (filePath, content) => {
    fs.mkdirSync(path.dirname(filePath), { recursive: true });
    fs.writeFileSync(filePath, content === undefined || content === null ? "" : String(content), "utf8");
    return filePath;
  };

  /** Write pretty JSON, creating parents; returns the file path. */
  const writeJson = (filePath, value) => writeText(filePath, `${JSON.stringify(value, null, 2)}\n`);

  /**
   * Read + parse a JSON artifact written by an agent.
   * Returns `null` (never throws) when the file is missing or cannot be salvaged.
   * @param {string} filePath
   * @returns {any}
   */
  const readJsonArtifact = (filePath) => {
    if (!filePath) return null;
    let raw;
    try {
      raw = fs.readFileSync(filePath, "utf8");
    } catch {
      return null;
    }
    if (typeof raw !== "string") return null;

    const cleaned = stripFences(raw.trim());
    const direct = tryParse(cleaned);
    if (direct.ok) return direct.value;

    const repaired = tryParse(repairJsonText(cleaned));
    return repaired.ok ? repaired.value : null;
  };

  return {
    dataRoot: root,
    missionDir,
    sprintDir,
    attemptDir,

    writeSpecArtifact(missionId, content) {
      return writeText(path.join(missionDir(missionId), "spec.md"), content);
    },

    readSpecArtifact(missionId) {
      try {
        return fs.readFileSync(path.join(missionDir(missionId), "spec.md"), "utf8");
      } catch {
        return null;
      }
    },

    writeContractArtifact(missionId, sprintNumber, version, criteria) {
      const filePath = path.join(sprintDir(missionId, sprintNumber), `contract-v${version}.json`);
      return writeJson(filePath, { version, criteria: Array.isArray(criteria) ? criteria : [] });
    },

    writeGeneratorArtifact(missionId, sprintNumber, attempt, content) {
      return writeText(path.join(attemptDir(missionId, sprintNumber, attempt), "generator-output.md"), content);
    },

    writeEvaluationArtifact(missionId, sprintNumber, attempt, grades, overallPassed, feedbackSummary = null) {
      const filePath = path.join(attemptDir(missionId, sprintNumber, attempt), "evaluation.json");
      return writeJson(filePath, {
        grades: Array.isArray(grades) ? grades : [],
        overallPassed: Boolean(overallPassed),
        feedbackSummary: feedbackSummary ?? null,
      });
    },

    writeSummaryArtifact(missionId, content) {
      return writeText(path.join(missionDir(missionId), "summary.md"), content);
    },

    readJsonArtifact,
  };
}
