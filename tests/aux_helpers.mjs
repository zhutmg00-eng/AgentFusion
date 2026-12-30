/**
 * Shared offline stubs for the aux tests (tests/aux_*.test.mjs).
 *
 * In-memory adapters that mirror the store contracts documented in
 * src/auxmodel/{title,recap,reflection}.js — the services under test only ever see
 * these interfaces, so every decision (trigger / budget / lock / display
 * gate / incremental range) is tested WITHOUT a model. The `generate` stub
 * records every call and can either replay scripted results or hand the test
 * a pending promise for race scenarios (rename during generation, messages
 * arriving mid-run).
 */

/** A promise the test resolves later. */
export function deferred() {
  let resolve;
  let reject;
  const promise = new Promise((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

/* ------------------------------------------------------------- title store */

/** In-memory TitleStore adapter (see src/auxmodel/title.js module doc). */
export function createTitleStore(sessions = {}) {
  const state = new Map();
  for (const [id, init] of Object.entries(sessions)) {
    state.set(id, {
      exists: true,
      title: init.title ?? "",
      titleSource: init.titleSource ?? "auto",
      titleRevision: init.titleRevision ?? 0,
      titleTask: init.titleTask ?? null,
    });
  }
  const log = [];
  return {
    state,
    log,
    getTitleState(sessionId) {
      const current = state.get(String(sessionId));
      return current ? { ...current } : null;
    },
    compareAndSaveTitle(sessionId, { expectRevision, title, titleSource, titleTask }) {
      const id = String(sessionId);
      const current = state.get(id);
      if (!current || !current.exists) return { ok: false, reason: "missing_session" };
      if (Number(current.titleRevision) !== Number(expectRevision)) return { ok: false, reason: "revision_mismatch" };
      const bumpsTitle = title !== undefined || titleSource !== undefined;
      if (title !== undefined) current.title = String(title);
      if (titleSource !== undefined) current.titleSource = String(titleSource);
      if (bumpsTitle) current.titleRevision = Number(current.titleRevision) + 1;
      if (titleTask !== undefined) current.titleTask = titleTask;
      log.push({ sessionId: id, expectRevision, title, titleSource, titleTask, titleRevision: current.titleRevision });
      return { ok: true, state: { ...current } };
    },
    deleteSession(sessionId) {
      state.delete(String(sessionId));
    },
  };
}

/* ------------------------------------------------------------- recap store */

/**
 * In-memory RecapStore adapter. `sessions[id]`:
 * { busy, waitingApproval, lastActivityAt, lastMessageSeq, recap,
 *   lastOpenedAt, lastAutoShownRecapId, recapEnabled, artifacts, messages }
 */
export function createRecapStore(sessions = {}) {
  const state = new Map();
  for (const [id, init] of Object.entries(sessions)) {
    state.set(id, {
      exists: true,
      busy: false,
      waitingApproval: false,
      lastActivityAt: 0,
      lastMessageSeq: 0,
      recap: null,
      lastOpenedAt: null,
      lastAutoShownRecapId: null,
      recapEnabled: true,
      artifacts: [],
      messages: [],
      ...init,
    });
  }
  const openedLog = [];
  const savedLog = [];
  return {
    state,
    openedLog,
    savedLog,
    getRecapView(sessionId) {
      const current = state.get(String(sessionId));
      return current ? { ...current } : null;
    },
    saveRecap(sessionId, recap) {
      const current = state.get(String(sessionId));
      if (!current || !current.exists) return null;
      current.recap = recap;
      savedLog.push({ sessionId: String(sessionId), recap });
      return recap;
    },
    noteSessionOpened(sessionId, at) {
      const current = state.get(String(sessionId));
      if (!current) return null;
      current.lastOpenedAt = Number(at);
      openedLog.push({ sessionId: String(sessionId), at: Number(at) });
      return { lastOpenedAt: current.lastOpenedAt };
    },
    markRecapAutoShown(sessionId, recapId) {
      const current = state.get(String(sessionId));
      if (!current) return null;
      current.lastAutoShownRecapId = recapId;
      return { lastAutoShownRecapId: recapId };
    },
    loadTranscript(sessionId) {
      const current = state.get(String(sessionId));
      if (!current) return null;
      return { messages: current.messages, lastSeq: current.lastMessageSeq };
    },
  };
}

/* --------------------------------------------------------- reflection store */

/** In-memory reflection store adapter (task records + candidates). */
export function createReflectionStore() {
  const tasks = new Map(); // `${sessionId}::${taskId}` → record
  const candidates = new Map();
  const key = (sessionId, taskId) => `${sessionId}::${taskId}`;
  return {
    tasks,
    candidates,
    getTaskReflection(sessionId, taskId) {
      return tasks.get(key(sessionId, taskId)) ?? null;
    },
    saveTaskReflection(sessionId, taskId, patch) {
      const id = key(sessionId, taskId);
      const current = tasks.get(id) ?? { sessionId, taskId, status: "queued" };
      const next = { ...current, ...patch };
      tasks.set(id, next);
      return next;
    },
    getReflectionCandidate(candidateId) {
      return candidates.get(candidateId) ?? null;
    },
    saveReflectionCandidate(candidate) {
      candidates.set(candidate.id, candidate);
      return candidate;
    },
  };
}

/* --------------------------------------------------------- generate stub */

/**
 * Scripted aux-model stub. `generate` records every call; scripted results
 * are replayed in order, and when the script is exhausted calls hang on a
 * pending promise the test resolves with `respond(result)`.
 * @param {Array<any>} [scripts]
 */
export function createStubGenerate(scripts = []) {
  const calls = [];
  const queue = [...scripts];
  const resolvers = [];
  const generate = async (request) => {
    calls.push(request);
    if (queue.length) return queue.shift();
    return await new Promise((resolve) => resolvers.push({ request, resolve }));
  };
  return {
    calls,
    generate,
    respond(result) {
      const entry = resolvers.shift();
      if (entry) entry.resolve(result);
      else queue.push(result);
    },
    get pendingCount() {
      return resolvers.length;
    },
  };
}

/** A usable provider-style usage record. */
export const usageOf = (input, output) => ({ input, output, totalPromptTokens: input, total: input + output, cost: 0 });
