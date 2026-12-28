/* Thin API client for the local AgentFusion server — single harness + native subagents.
 * Plain fetch/EventSource; no build step, no framework, no external CDN. */

const BASE = "";

async function request(path, { method = "GET", body, timeout = 30000 } = {}) {
  const controller = new AbortController();
  const timer = setTimeout(() => controller.abort(), timeout);
  try {
    const res = await fetch(BASE + path, {
      method,
      headers: body !== undefined ? { "Content-Type": "application/json" } : undefined,
      body: body !== undefined ? JSON.stringify(body) : undefined,
      signal: controller.signal,
    });
    const text = await res.text();
    let data = null;
    if (text) {
      try { data = JSON.parse(text); } catch { data = text; }
    }
    if (!res.ok) {
      const message = (data && (data.error || data.detail)) || `HTTP ${res.status}`;
      const err = new Error(message);
      err.status = res.status;
      err.body = data;
      throw err;
    }
    return data;
  } catch (err) {
    if (err.name === "AbortError") throw new Error("请求超时，请检查本地服务是否仍在运行");
    throw err;
  } finally {
    clearTimeout(timer);
  }
}

const enc = encodeURIComponent;

export function normalizeModels(payload) {
  const list = Array.isArray(payload) ? payload
    : Array.isArray(payload?.data) ? payload.data
      : Array.isArray(payload?.models) ? payload.models : [];
  return list.map((m) => {
    if (typeof m === "string") return { id: m, display_name: m, owned_by: "" };
    if (!m || typeof m !== "object") return null;
    const id = String(m.id || m.name || m.model || "");
    if (!id) return null;
    return {
      ...m,
      id,
      display_name: m.display_name || m.displayName || m.label || id,
      owned_by: m.owned_by || m.ownedBy || "",
      context_length: m.context_length || m.contextLength || m.contextWindow || null,
      reasoning: m.reasoning,
    };
  }).filter(Boolean);
}

export const api = {
  /* harness */
  health: () => request("/api/health"),
  presets: () => request("/api/presets"),
  agents: () => request("/api/agents"),
  listSessions: (projectId) => request(`/api/sessions${projectId ? `?project_id=${enc(projectId)}` : ""}`),
  createSession: (payload) => request("/api/sessions", { method: "POST", body: payload, timeout: 20000 }),
  getSession: (id) => request(`/api/sessions/${enc(id)}`),
  updateSession: (id, payload) => request(`/api/sessions/${enc(id)}`, { method: "PATCH", body: payload }),
  deleteSession: (id) => request(`/api/sessions/${enc(id)}`, { method: "DELETE" }),
  sendMessage: (id, payload) => request(`/api/sessions/${enc(id)}/messages`, { method: "POST", body: payload }),
  abortSession: (id, payload = {}) => request(`/api/sessions/${enc(id)}/abort`, { method: "POST", body: payload }),
  acceptSession: (id) => request(`/api/sessions/${enc(id)}/accept`, { method: "POST", body: {} }),
  sessionFiles: (id) => request(`/api/sessions/${enc(id)}/files`),
  sessionFile: (id, fileId) => request(`/api/sessions/${enc(id)}/files/${enc(fileId)}`),
  deleteSessionFile: (id, fileId) => request(`/api/sessions/${enc(id)}/files/${enc(fileId)}`, { method: "DELETE" }),
  artifactUrl: (sessionId, fileId) => `/api/sessions/${enc(sessionId)}/artifacts/${enc(fileId)}/download`,
  artifactRawUrl: (sessionId, fileId) => `/api/sessions/${enc(sessionId)}/artifacts/${enc(fileId)}/raw`,

  /* settings & models */
  settings: () => request("/api/settings"),
  updateSettings: (payload) => request("/api/settings", { method: "PUT", body: payload, timeout: 30000 }),
  models: (refresh = false) => request(`/api/models${refresh ? "?refresh=1" : ""}`, { method: refresh ? "POST" : "GET", timeout: 30000 }),
  verifyModel: (model) => request("/api/models/verify", { method: "POST", body: { model }, timeout: 40000 }),

  /* projects */
  projects: () => request("/api/projects"),
  createProject: (payload) => request("/api/projects", { method: "POST", body: payload }),
  activateProject: (id) => request(`/api/projects/${enc(id)}/activate`, { method: "POST", body: {} }),
  deleteProject: (id) => request(`/api/projects/${enc(id)}`, { method: "DELETE" }),
  projectTree: (id, subpath = "") => request(`/api/projects/${enc(id)}/tree${subpath ? `?subpath=${enc(subpath)}` : ""}`),
  projectFile: (id, path) => request(`/api/projects/${enc(id)}/file?path=${enc(path)}`),
  browse: (path = "") => request(`/api/fs/browse${path ? `?path=${enc(path)}` : ""}`),

  /* approvals */
  approvals: (params = {}) => {
    const q = new URLSearchParams();
    for (const [k, v] of Object.entries(params)) if (v !== undefined && v !== null && v !== "") q.set(k, String(v));
    const qs = q.toString();
    return request(`/api/approvals${qs ? `?${qs}` : ""}`);
  },
  approvalAudit: (limit = 40) => request(`/api/approvals/audit?limit=${limit}`),
  approvalMode: () => request("/api/approval/mode"),
  setApprovalMode: (mode) => request("/api/approval/mode", { method: "PUT", body: { mode, by: "user" } }),
  resolveApproval: (id, payload) => request(`/api/approvals/${enc(id)}`, { method: "POST", body: payload }),
  clearApprovals: (sessionId) => request("/api/approvals/clear", { method: "POST", body: { session_id: sessionId } }),

  /* skills / memory / extensions */
  skills: () => request("/api/skills"),
  skillUsage: (days = 30) => request(`/api/skills/usage?days=${days}`),
  skillProposals: () => request("/api/skills/proposals"),
  reviewProposal: (id, payload) => request(`/api/skills/proposals/${enc(id)}/review`, { method: "POST", body: payload }),
  adoptProposal: (id) => request(`/api/skills/proposals/${enc(id)}/adopt`, { method: "POST", body: {} }),
  memoryList: (params = {}) => {
    const q = new URLSearchParams();
    for (const [k, v] of Object.entries(params)) if (v !== undefined && v !== null && v !== "") q.set(k, String(v));
    const qs = q.toString();
    return request(`/api/memory${qs ? `?${qs}` : ""}`);
  },
  memorySearch: (q) => request(`/api/memory/search?q=${enc(q)}&limit=20`),
  memorySave: (payload) => request("/api/memory", { method: "POST", body: payload }),
  memoryDelete: (id) => request(`/api/memory/${enc(id)}`, { method: "DELETE" }),
  memoryAudit: (limit = 30) => request(`/api/memory/audit?limit=${limit}`),
  mcpStatus: () => request("/api/mcp/status"),
  mcpToggle: (name, enabled) => request(`/api/mcp/servers/${enc(name)}/toggle`, { method: "POST", body: { enabled } }),
  mcpConnect: (name) => request(`/api/mcp/servers/${enc(name)}/connect`, { method: "POST", body: {} }),
  mcpDisconnect: (name) => request(`/api/mcp/servers/${enc(name)}/disconnect`, { method: "POST", body: {} }),
  pluginsStatus: () => request("/api/plugins/status"),
  pluginToggle: (id, enabled) => request(`/api/plugins/${enc(id)}/toggle`, { method: "POST", body: { enabled } }),
  automationStatus: (refresh = false) => request(`/api/automation/status${refresh ? "?refresh=1" : ""}`),
  automationKill: (stopped) => request("/api/automation/kill", { method: "POST", body: { stopped } }),

  /* misc */
  context: (sessionId) => request(`/api/context${sessionId ? `?session_id=${enc(sessionId)}` : ""}`),
  stats: () => request("/api/stats"),
  hooks: () => request("/api/hooks"),
  cdriveAudit: () => request("/api/system/cdrive-audit"),
  diagnostics: () => request("/api/diagnostics"),
  perf: () => request("/api/perf"),
};

export default api;
