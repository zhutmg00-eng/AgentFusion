/* AgentFusion — single harness workbench front-end.
 *
 * One primary agent per task; delegation is the native `subagent` tool whose
 * isolated child runs are shown as expandable cards inside the transcript.
 * Views: workbench (new task + recent), session (transcript + composer),
 * settings (model, approvals, agents, skills, memory, extensions, automation, about).
 */
import { api, normalizeModels } from "./api.js";
import {
  ICONS, escapeHtml, escapeAttr, $, $$, toast, openModal, closeModal, confirmDialog,
  bindFencedCodeCopy, formatTime, relTime, formatTokens, scrollToBottom, isNearBottom, fileIconHTML,
} from "./ui.js";
import { renderMarkdown } from "./markdown.js";
import { openFilePreview } from "./preview.js";
import { bindThinkingPanels } from "./thinking.js";
import { formatModelShort, buildModelSelectOptionsHTML, promptCustomModel, CUSTOM_MODEL_VALUE } from "./models.js";
import { PROVIDER_PRESETS, PROVIDER_GROUPS, providerKind, editableProviderUrl } from "./provider_presets.js";
import { updateSettingsHTML, bindUpdateSettings, startUpdateNotifications } from "./updates.js";

/* ------------------------------------------------------------------ state */

const state = {
  view: "workbench", // workbench | session | settings
  settingsTab: "model",
  currentSessionId: null,
  session: null,
  sessions: [],
  projects: [],
  activeProjectId: null,
  presets: [],
  agents: [],
  models: [],
  modelMeta: { current_model: "", gateway_ok: true, gateway_error: "" },
  settings: null,
  health: null,
  approvals: { pending: [], mode: "smart", stats: {} },
  stream: null,
  contextData: null,
  inspectorOpen: !(typeof window !== "undefined" && window.matchMedia("(max-width: 1180px)").matches),
  inspectorTab: "files",
  connected: false,
  fold: {},
  openKeys: new Set(),
  draft: { prompt: "", preset: "collaborate", attachments: [], projectId: undefined, effort: "" },
  composerText: "",
  composerEffort: "",
  busy: { submit: false, send: false },
  tabData: {},
  settingsProviders: { provider: "custom", gateway_url: "", api_key: "", model: "" },
};

const EFFORT_LEVELS = [["", "思考：默认"], ["off", "思考：关闭"], ["low", "思考：低"], ["medium", "思考：中"], ["high", "思考：高"], ["max", "思考：最高"]];
const STATE_LABELS = {
  idle: "空闲", queued: "排队中", running: "执行中", ready: "可验收",
  accepted: "已验收", attention: "需关注", interrupted: "已中断",
};
const PRESET_FALLBACK = { collaborate: "协作执行", document: "文档交付", review: "资料审阅", research: "深度调研", operate: "桌面操作" };

const els = {};

/* ---------------------------------------------------------------- helpers */

function esc(value) { return escapeHtml(value ?? ""); }
function escAttr(value) { return escapeAttr(value ?? ""); }
function nowIso() { return new Date().toISOString(); }
function uid() { return Math.random().toString(36).slice(2, 10); }
function hexId() {
  const bytes = new Uint8Array(16);
  crypto.getRandomValues(bytes);
  return Array.from(bytes, (b) => b.toString(16).padStart(2, "0")).join("");
}
function presetLabel(key) {
  return state.presets.find((p) => p.key === key)?.label || PRESET_FALLBACK[key] || key || "任务";
}
function stateLabel(value) { return STATE_LABELS[value] || value || "空闲"; }
function stateChip(value, label) {
  const text = label || stateLabel(value);
  return `<span class="chip" data-state="${esc(value)}">${esc(text)}</span>`;
}
function plainPreview(text) {
  const clean = String(text || "")
    .replace(/```[\s\S]*?```/g, " ")
    .replace(/!\[[^\]]*\]\([^)]*\)/g, " ")
    .replace(/\[([^\]]+)\]\([^)]*\)/g, "$1")
    .replace(/(^|\s)#{1,6}\s+/g, "$1")
    .replace(/(^|\s)[-*+]\s+/g, "$1")
    .replace(/^\s*\d+\.\s+/gm, "")
    .replace(/[*_`~]+/g, "")
    .replace(/\s+/g, " ")
    .trim();
  return clean.slice(0, 140);
}

function projectName(id) { return state.projects.find((p) => p.id === id)?.name || ""; }
function currentModelId() {
  return state.health?.default_model || state.settings?.model || state.modelMeta.current_model || "";
}
function modelLabel(id) { return formatModelShort(id || currentModelId(), state.models) || "未配置模型"; }
function approvalBadgeCount() { return (state.approvals.pending || []).length; }
function pendingApprovalsFor(sessionId) {
  return (state.approvals.pending || []).filter((a) => String(a.room_id || "") === String(sessionId || ""));
}
function effortOptions(selected) {
  return EFFORT_LEVELS.map(([value, name]) => `<option value="${esc(value)}"${value === (selected || "") ? " selected" : ""}>${esc(name)}</option>`).join("");
}

function foldOpen(key, defaultOpen) {
  if (state.fold[key] !== undefined) return state.fold[key] ? " open" : "";
  return defaultOpen ? " open" : "";
}

/* ------------------------------------------------------------------- boot */

async function boot() {
  cacheEls();
  applyTheme(localStorage.getItem("agentfusion:theme") || "light");
  bindShell();
  startUpdateNotifications();
  render();
  await refreshAll();
  connectEvents();
}

function cacheEls() {
  els.view = $("#view");
  els.inspector = $("#inspector");
  els.title = $("#tb-title");
  els.sidebar = $("#sidebar");
  els.scrim = $("#mobile-scrim");
  els.projectList = $("#project-list");
  els.sessionList = $("#session-list");
  els.sessionEmpty = $("#session-empty");
  els.approvalBadge = $("#approval-badge");
  els.footModel = $("#foot-model");
  els.connPill = $("#conn-pill");
  els.connText = $("#conn-text");
  els.sideConn = $("#side-conn-badge");
  els.sideConnText = $("#side-conn-text");
}

async function refreshAll() {
  await Promise.allSettled([
    refreshHealth(), refreshPresets(), refreshAgents(), refreshSettings(), refreshModels(),
    refreshProjects(), refreshSessions(), refreshApprovals(),
  ]);
  render();
  if (state.view === "session" && state.currentSessionId) await openSession(state.currentSessionId, { silent: true });
}

/* ---------------------------------------------------------------- refreshers */

async function refreshHealth() {
  try {
    state.health = await api.health();
    setConnected(true);
  } catch {
    setConnected(false);
  }
  renderConn();
}

function setConnected(ok) {
  state.connected = ok;
  const text = ok ? "已连接" : "未连接";
  if (els.connPill) { els.connPill.classList.toggle("ok", ok); els.connPill.classList.toggle("bad", !ok); }
  if (els.connText) els.connText.textContent = text;
  if (els.sideConn) { els.sideConn.classList.toggle("ok", ok); els.sideConn.classList.toggle("bad", !ok); }
  if (els.sideConnText) els.sideConnText.textContent = text;
}

function renderConn() {
  if (els.footModel) els.footModel.textContent = modelLabel();
  renderTitle();
}

async function refreshPresets() {
  try {
    const data = await api.presets();
    state.presets = data.presets || [];
    if (!state.presets.some((p) => p.key === state.draft.preset) && state.presets.length) state.draft.preset = data.default_preset || state.presets[0].key;
  } catch { /* keep empty */ }
}

async function refreshAgents() {
  try {
    const data = await api.agents();
    state.agents = data.agents || [];
  } catch { /* ignore */ }
}

async function refreshSettings() {
  try {
    state.settings = await api.settings();
    state.settingsProviders = {
      provider: state.settings.provider || "custom",
      gateway_url: state.settings.gateway_url || "",
      api_key: "",
      model: state.settings.model || "",
    };
  } catch { /* ignore */ }
}

async function refreshModels(refresh = false) {
  try {
    const data = await api.models(refresh);
    state.models = normalizeModels(data);
    state.modelMeta = {
      current_model: data.current_model || "",
      gateway_ok: data.gateway_ok !== false,
      gateway_error: data.gateway_error || "",
    };
  } catch (err) {
    state.modelMeta = { ...state.modelMeta, gateway_ok: false, gateway_error: err.message || "无法读取模型列表" };
  }
  renderConn();
}

async function refreshProjects() {
  try {
    const data = await api.projects();
    state.projects = data.projects || [];
    state.activeProjectId = data.active_project_id || null;
  } catch { /* ignore */ }
}

async function refreshSessions() {
  try {
    const data = await api.listSessions();
    state.sessions = data.sessions || [];
  } catch { /* ignore */ }
  renderSidebar();
}

async function refreshApprovals() {
  try {
    const data = await api.approvals();
    state.approvals = {
      pending: data.approvals || [],
      mode: data.mode || "smart",
      stats: data.stats || {},
    };
  } catch { /* ignore */ }
  renderApprovalBadge();
  renderApprovalStack();
  if (state.view === "session" && state.session) refreshSessionHeader();
}

function renderApprovalBadge() {
  if (!els.approvalBadge) return;
  const n = approvalBadgeCount();
  els.approvalBadge.hidden = n === 0;
  els.approvalBadge.textContent = String(n);
}

/* ----------------------------------------------------------------- projects */

async function activateProject(id) {
  try {
    await api.activateProject(id);
    await refreshProjects();
    renderSidebar();
    if (state.view === "workbench") { state.draft.projectId = id; renderWorkbench(); }
  } catch (err) { toast(err.message, "error"); }
}

function openProjectModal() {
  const list = state.projects.map((p) => `
    <div class="list-row">
      <div class="lr-main">
        <div class="lr-title">${esc(p.name)} ${p.active ? '<span class="chip" data-state="ready">当前</span>' : ""}${p.exists === false ? '<span class="chip" data-state="attention">目录不存在</span>' : ""}</div>
        <div class="lr-sub">${esc(p.root_path)}${p.git_branch ? ` · ${esc(p.git_branch)}` : ""}</div>
      </div>
      <div class="lr-actions">
        ${p.active ? "" : `<button class="btn sm" data-activate="${escAttr(p.id)}" type="button">设为当前</button>`}
        ${state.projects.length > 1 ? `<button class="btn sm danger" data-delete-project="${escAttr(p.id)}" type="button">移除</button>` : ""}
      </div>
    </div>`).join("") || `<div class="empty-note">还没有项目</div>`;
  const hasPicker = Boolean(window.harnessWindow?.pickWorkspaceFolder);
  openModal(`
    <div class="modal" role="dialog" aria-modal="true">
      <div class="modal-head">
        <div><h2>项目管理</h2><p>任务会在所选项目目录里读写文件与执行命令。</p></div>
        <span class="spacer"></span>
        <button class="modal-close" data-close aria-label="关闭">${ICONS.close}</button>
      </div>
      <div class="modal-body">
        <div class="set-card">${list}</div>
        <div class="set-card set-form">
          <div class="field-row">
            <div class="field" style="flex:1"><label for="proj-path">本地目录</label>
              <input class="input is-mono" id="proj-path" placeholder="D:\\projects\\my-app" spellcheck="false" autocomplete="off"></div>
            ${hasPicker ? `<button class="btn sm" id="proj-pick" type="button" style="align-self:flex-end">选择文件夹</button>` : ""}
          </div>
          <div class="field-row">
            <div class="field" style="flex:1"><label for="proj-name">显示名称（可选）</label>
              <input class="input" id="proj-name" placeholder="默认使用文件夹名" autocomplete="off"></div>
            <label class="field-row" style="gap:6px;align-self:flex-end;font-size:12.5px;color:var(--text-2)">
              <input type="checkbox" class="check" id="proj-create"> 目录不存在时创建
            </label>
          </div>
        </div>
      </div>
      <div class="modal-foot">
        <button class="btn ghost" data-close type="button">关闭</button>
        <button class="btn primary" id="proj-add" type="button">添加项目</button>
      </div>
    </div>`, {
    onMount(root) {
      root.querySelectorAll("[data-close]").forEach((btn) => btn.addEventListener("click", () => closeModal()));
      root.querySelectorAll("[data-activate]").forEach((btn) => btn.addEventListener("click", async () => {
        closeModal();
        await activateProject(btn.dataset.activate);
      }));
      root.querySelectorAll("[data-delete-project]").forEach((btn) => btn.addEventListener("click", async () => {
        const id = btn.dataset.deleteProject;
        const proj = state.projects.find((p) => p.id === id);
        const ok = await confirmDialog({ title: "移除项目", body: `从列表移除「${proj?.name || id}」？不会删除磁盘上的文件。`, confirm: "移除", danger: true });
        if (!ok) return;
        try {
          await api.deleteProject(id);
          await refreshProjects();
          renderSidebar();
          closeModal();
          openProjectModal();
        } catch (err) { toast(err.message, "error"); }
      }));
      const pick = root.querySelector("#proj-pick");
      if (pick) pick.addEventListener("click", async () => {
        try {
          const picked = await window.harnessWindow.pickWorkspaceFolder();
          if (picked) root.querySelector("#proj-path").value = picked;
        } catch (err) { toast(err?.message || "选择失败", "error"); }
      });
      root.querySelector("#proj-add").addEventListener("click", async () => {
        const pathValue = root.querySelector("#proj-path").value.trim();
        if (!pathValue) { toast("请填写或选择本地目录", "error"); return; }
        const payload = {
          root_path: pathValue,
          name: root.querySelector("#proj-name").value.trim(),
          create_if_missing: root.querySelector("#proj-create").checked,
          activate: true,
        };
        try {
          await api.createProject(payload);
          await refreshProjects();
          renderSidebar();
          closeModal();
          toast("项目已添加", "success");
        } catch (err) { toast(err.message, "error"); }
      });
    },
  });
}

/* ---------------------------------------------------------------- sidebar */

function renderSidebar() {
  if (!els.projectList) return;
  els.projectList.innerHTML = state.projects.map((p) => {
    const count = state.sessions.filter((s) => s.project_id === p.id).length;
    return `<button class="project-item${p.id === state.activeProjectId ? " is-active" : ""}" type="button" data-project-id="${escAttr(p.id)}">
      <span class="p-dot"></span><span class="p-name">${esc(p.name)}</span><span class="p-count">${count}</span></button>`;
  }).join("") || `<div class="side-empty">还没有项目</div>`;

  els.sessionList.innerHTML = state.sessions.map((s) => `
    <button class="session-item${s.session_id === state.currentSessionId && state.view === "session" ? " is-active" : ""}" type="button" data-session-id="${escAttr(s.session_id)}">
      <span class="s-top"><span class="state-dot" data-state="${escAttr(s.state)}"></span><span class="s-title">${esc(s.title || "未命名任务")}</span></span>
      <span class="s-meta">${esc(presetLabel(s.preset))} · ${esc(relTime(s.last_message_at || s.updated_at || s.created_at))}${s.busy ? " · 执行中" : ""}</span>
    </button>`).join("");
  if (els.sessionEmpty) els.sessionEmpty.hidden = state.sessions.length > 0;
}

function renderTitle() {
  if (!els.title) return;
  if (state.view === "settings") els.title.textContent = "设置";
  else if (state.view === "session" && state.session) els.title.textContent = state.session.title || "任务";
  else els.title.textContent = "工作台";
  if (els.footModel) els.footModel.textContent = modelLabel();
}

function renderNav() {
  const nav = $("#btn-nav-workbench");
  if (!nav) return;
  const active = state.view === "workbench";
  nav.classList.toggle("is-active", active);
  if (active) nav.setAttribute("aria-current", "page"); else nav.removeAttribute("aria-current");
}

function render() {
  renderSidebar();
  renderTitle();
  renderNav();
  renderMain();
}

function renderMain() {
  if (!els.view) return;
  if (state.view === "settings") { renderSettings(); return; }
  if (state.view === "session") { renderSessionView(); return; }
  renderWorkbench();
  els.inspector.hidden = true;
}

/* -------------------------------------------------------------- workbench */

function renderWorkbench() {
  const selectedPreset = state.draft.preset || "collaborate";
  const preset = state.presets.find((p) => p.key === selectedPreset) || state.presets[0] || { key: "collaborate", label: "协作执行", tagline: "", description: "" };
  const projectId = state.draft.projectId !== undefined ? state.draft.projectId : (state.activeProjectId || "");
  const configured = Boolean(currentModelId());
  const recent = state.sessions.slice(0, 12);

  els.view.innerHTML = `
    <div class="workbench">
      <div class="wb-hero"><h1>发起任务</h1></div>
      ${configured ? "" : `<div class="wb-config-hint"><span>尚未配置模型服务。配置好模型后即可开始执行任务。</span><button class="btn sm" id="wb-open-settings" type="button">去设置</button></div>`}
      <div class="composer-card">
        <textarea id="wb-prompt" placeholder="描述要做的事…" spellcheck="false">${esc(state.draft.prompt)}</textarea>
        <div class="preset-row" role="radiogroup" aria-label="任务方式">
          ${state.presets.map((p) => `<button class="preset-card${p.key === preset.key ? " is-selected" : ""}" type="button" role="radio" aria-checked="${p.key === preset.key}" data-preset="${escAttr(p.key)}" title="${escAttr(p.description || p.tagline || "")}">
            <span class="pc-label">${esc(p.label)}</span></button>`).join("")}
        </div>
        ${state.draft.attachments.length ? `<div class="attach-row">${state.draft.attachments.map((f, i) => `<span class="attach-chip"><span>${esc(f.name)}</span><button type="button" data-remove-attachment="${i}" aria-label="移除 ${escAttr(f.name)}">×</button></span>`).join("")}</div>` : ""}
        <div class="composer-foot">
          <input type="file" id="wb-files" accept=".txt,.md,.csv,.json,.yaml,.yml,.log" multiple hidden>
          <button class="btn sm" id="wb-add-files" type="button" title="最多 3 份，每份不超过 100 KB">${ICONS.attachment} 添加资料</button>
          <select class="select" id="wb-project" title="任务工作目录">
            <option value="">不绑定项目（默认工作区）</option>
            ${state.projects.map((p) => `<option value="${escAttr(p.id)}"${p.id === projectId ? " selected" : ""}>${esc(p.name)}</option>`).join("")}
          </select>
          <select class="select" id="wb-effort" title="思考强度（仅本轮）">${effortOptions(state.draft.effort)}</select>
          <span class="spacer"></span>
          <button class="btn primary" id="wb-start" type="button" ${state.busy.submit ? "disabled" : ""}>${state.busy.submit ? "正在提交…" : "开始执行"}</button>
        </div>
      </div>

      <div class="wb-section-head"><h2>最近任务</h2><span>${state.sessions.length ? `共 ${state.sessions.length} 个` : ""}</span></div>
      ${recent.length ? `<div class="task-grid">${recent.map((s) => `
        <button class="task-card" type="button" data-open-session="${escAttr(s.session_id)}">
          <span class="tc-top"><span class="state-dot" data-state="${escAttr(s.state)}"></span><span class="tc-title">${esc(s.title || "未命名任务")}</span>${stateChip(s.state)}</span>
          <span class="tc-preview">${esc(plainPreview(s.last_preview) || "（暂无消息）")}</span>
          <span class="tc-foot"><span>${esc(presetLabel(s.preset))}</span><span>·</span><span>${esc(relTime(s.last_message_at || s.updated_at || s.created_at))}</span>${s.project_id ? `<span>·</span><span>${esc(projectName(s.project_id))}</span>` : ""}${s.file_count ? `<span>·</span><span>${s.file_count} 个文件</span>` : ""}</span>
        </button>`).join("")}</div>` : `<div class="empty-note">还没有任务。写下目标，开始第一个任务。</div>`}
    </div>`;

  const promptEl = $("#wb-prompt");
  promptEl.addEventListener("input", () => { state.draft.prompt = promptEl.value; });
  promptEl.addEventListener("keydown", (ev) => {
    if (ev.key === "Enter" && (ev.ctrlKey || ev.metaKey) && !ev.isComposing) { ev.preventDefault(); submitNewTask(); }
  });
  $$("[data-preset]", els.view).forEach((btn) => btn.addEventListener("click", () => {
    state.draft.preset = btn.dataset.preset;
    renderWorkbench();
    $("#wb-prompt")?.focus();
  }));
  $("#wb-open-settings")?.addEventListener("click", () => openSettings("model"));
  $("#wb-add-files").addEventListener("click", () => $("#wb-files").click());
  $("#wb-files").addEventListener("change", async (ev) => {
    const files = Array.from(ev.target.files || []);
    ev.target.value = "";
    for (const file of files) {
      if (state.draft.attachments.length >= 3) { toast("最多添加 3 份资料", "error"); break; }
      if (!/\.(txt|md|csv|json|ya?ml|log)$/i.test(file.name)) { toast(`仅支持 TXT、Markdown、CSV、JSON、YAML、LOG：${file.name}`, "error"); continue; }
      if (file.size > 100 * 1024) { toast(`资料超过 100 KB：${file.name}`, "error"); continue; }
      try {
        const content = await file.text();
        state.draft.attachments.push({ name: file.name, content });
      } catch { toast(`读取失败：${file.name}`, "error"); }
    }
    renderWorkbench();
  });
  $$("[data-remove-attachment]", els.view).forEach((btn) => btn.addEventListener("click", () => {
    state.draft.attachments.splice(Number(btn.dataset.removeAttachment), 1);
    renderWorkbench();
  }));
  $("#wb-project").addEventListener("change", (ev) => { state.draft.projectId = ev.target.value; });
  $("#wb-effort").addEventListener("change", (ev) => { state.draft.effort = ev.target.value; });
  $("#wb-start").addEventListener("click", submitNewTask);
  $$("[data-open-session]", els.view).forEach((btn) => btn.addEventListener("click", () => openSession(btn.dataset.openSession)));
}

async function submitNewTask() {
  if (state.busy.submit) return;
  const prompt = state.draft.prompt.trim();
  if (!prompt) { toast("请先描述任务目标", "error"); $("#wb-prompt")?.focus(); return; }
  state.busy.submit = true;
  renderWorkbench();
  try {
    const projectId = state.draft.projectId !== undefined ? state.draft.projectId : state.activeProjectId;
    const payload = {
      prompt,
      preset: state.draft.preset || "collaborate",
      request_id: hexId(),
      inputs: state.draft.attachments.map((f) => ({ name: f.name, content: f.content })),
      thinking_level: state.draft.effort || undefined,
    };
    if (projectId) payload.project_id = projectId;
    const session = await api.createSession(payload);
    state.busy.submit = false;
    state.draft = { prompt: "", preset: state.draft.preset, attachments: [], projectId: state.draft.projectId, effort: "" };
    await refreshSessions();
    await openSession(session.session_id);
  } catch (err) {
    state.busy.submit = false;
    toast(err.message || "提交失败", "error");
    if (state.view === "workbench") renderWorkbench();
  }
}

/* ----------------------------------------------------------------- session */

async function openSession(id, { silent = false } = {}) {
  if (!id) return;
  const switched = state.currentSessionId !== id;
  if (switched) {
    state.stream = null;
    state.contextData = null;
    state.fold = {};
  }
  state.view = "session";
  state.currentSessionId = id;
  try {
    const snapshot = await api.getSession(id);
    state.session = snapshot;
    if (!snapshot.busy) state.stream = null;
    else if (!state.stream || state.stream.sessionId !== id) state.stream = newLiveStream(id);
  } catch (err) {
    toast(err.message || "无法打开任务", "error");
    state.view = "workbench";
    state.currentSessionId = null;
    state.session = null;
    renderMain();
    return;
  }
  renderSidebar();
  renderTitle();
  renderNav();
  renderSessionView();
}

async function refreshCurrentSession() {
  if (state.view !== "session" || !state.currentSessionId) return;
  const id = state.currentSessionId;
  try {
    const snapshot = await api.getSession(id);
    if (state.currentSessionId !== id) return;
    state.session = snapshot;
    if (!snapshot.busy) state.stream = null;
    renderSessionHeader();
    renderSessionFooter();
    renderTranscript();
    renderApprovalStack();
    renderInspector();
  } catch { /* keep current view */ }
}

function newLiveStream(sessionId) {
  return {
    sessionId, turnId: null, busy: true,
    segments: [], liveText: "", liveThinking: "",
    tools: [], subruns: {}, note: "", usage: null,
  };
}

function renderSessionHeader() {
  const s = state.session;
  if (!s) return;
  const actions = $("#session-actions");
  if (!actions) return;
  actions.innerHTML = sessionActionsHTML(s);
  bindSessionActions();
  const chip = $("#session-state-chip");
  if (chip) chip.outerHTML = stateChip(s.state).replace("<span ", '<span id="session-state-chip" ');
}

function sessionActionsHTML(s) {
  return `${s.busy ? `<button class="btn danger sm" id="btn-stop-session" type="button">${ICONS.stop} 停止</button>` : ""}
    ${s.state === "ready" ? `<button class="btn primary sm" id="btn-accept-session" type="button">${ICONS.check} 标记已验收</button>` : ""}
    <button class="btn sm" id="btn-toggle-inspector" type="button">${state.inspectorOpen ? "收起面板" : "文件与上下文"}</button>
    <button class="btn ghost sm" id="btn-delete-session" type="button" title="删除任务">${ICONS.trash}</button>`;
}

function bindSessionActions() {
  $("#btn-stop-session")?.addEventListener("click", async () => {
    try {
      await api.abortSession(state.currentSessionId, { turn_id: state.session?.active || null });
      toast("已请求停止");
    } catch (err) { toast(err.message, "error"); }
  });
  $("#btn-accept-session")?.addEventListener("click", async () => {
    try {
      state.session = await api.acceptSession(state.currentSessionId);
      await refreshSessions();
      renderSessionHeader();
      renderSessionFooter();
      renderSidebar();
    } catch (err) { toast(err.message, "error"); }
  });
  $("#btn-toggle-inspector")?.addEventListener("click", () => {
    state.inspectorOpen = !state.inspectorOpen;
    renderSessionHeader();
    renderInspector();
  });
  $("#btn-delete-session")?.addEventListener("click", async () => {
    const ok = await confirmDialog({ title: "删除任务", body: "删除该任务的记录、消息与任务文件？此操作不可恢复。", confirm: "删除", danger: true });
    if (!ok) return;
    try {
      await api.deleteSession(state.currentSessionId);
      state.currentSessionId = null;
      state.session = null;
      state.stream = null;
      await refreshSessions();
      state.view = "workbench";
      renderMain();
    } catch (err) { toast(err.message, "error"); }
  });
}

function renderSessionView() {
  const s = state.session;
  if (!s) { els.view.innerHTML = ""; return; }
  const project = state.projects.find((p) => p.id === s.project_id);
  els.view.innerHTML = `
    <div class="session-view">
      <div class="session-head">
        <div class="sh-main">
          <div class="sh-title">${esc(s.title || "未命名任务")}</div>
          <div class="sh-meta">
            <span class="chip">${esc(s.preset_label || presetLabel(s.preset))}</span>
            <span id="session-state-chip" class="chip" data-state="${escAttr(s.state)}">${esc(stateLabel(s.state))}</span>
            ${project ? `<span>${esc(project.name)}</span>` : ""}
            <span>${esc(modelLabel(s.model))}</span>
          </div>
        </div>
        <div class="sh-actions" id="session-actions">${sessionActionsHTML(s)}</div>
      </div>
      <div class="transcript" id="transcript"><div class="transcript-inner" id="transcript-inner"></div></div>
      <div class="approval-stack" id="approval-stack"></div>
      <div class="session-composer">
        <div class="composer-inner">
          <div class="input-row${s.busy ? " is-busy" : ""}">
            <span class="composer-glow" aria-hidden="true"></span>
            <span class="composer-halo" aria-hidden="true"></span>
            <textarea id="composer-input" rows="1" title="Enter 发送 · Shift+Enter 换行" placeholder="${s.busy ? "主代理正在执行，可先写好下一条消息…" : "补充要求、继续追问或让它接着做…"}">${esc(state.composerText)}</textarea>
            <select class="select" id="composer-effort" title="思考强度（仅本轮）">${effortOptions(state.composerEffort)}</select>
            <button class="btn primary" id="btn-send" type="button" ${s.busy || state.busy.send ? "disabled" : ""}>${state.busy.send ? "发送中…" : "发送"}</button>
          </div>
          <div class="composer-hint" id="composer-hint"${s.busy || s.error ? "" : " hidden"}><span id="composer-status">${s.busy ? "主代理执行中…" : (s.error ? esc(s.error) : "")}</span></div>
        </div>
      </div>
    </div>`;

  bindSessionActions();
  bindSessionComposer();
  const transcript = $("#transcript");
  transcript.addEventListener("toggle", (ev) => {
    const target = ev.target;
    if (target && target.matches && target.matches("details[data-open-key]")) {
      state.fold[target.dataset.openKey] = target.open;
      if (target.open) state.openKeys.add(target.dataset.openKey); else state.openKeys.delete(target.dataset.openKey);
    }
  }, true);
  renderTranscript(true);
  renderApprovalStack();
  renderInspector();
}

function bindSessionComposer() {
  const input = $("#composer-input");
  if (!input) return;
  const autoGrow = () => {
    input.style.height = "auto";
    input.style.height = `${Math.min(input.scrollHeight, 180)}px`;
  };
  input.addEventListener("input", () => { state.composerText = input.value; autoGrow(); });
  input.addEventListener("keydown", (ev) => {
    if (ev.key === "Enter" && !ev.shiftKey && !ev.isComposing) { ev.preventDefault(); sendMessage(); }
  });
  autoGrow();
  $("#composer-effort").addEventListener("change", (ev) => { state.composerEffort = ev.target.value; });
  $("#btn-send").addEventListener("click", sendMessage);
}

function renderSessionFooter() {
  const s = state.session;
  if (!s) return;
  const send = $("#btn-send");
  if (send) {
    send.disabled = Boolean(s.busy || state.busy.send);
    send.textContent = state.busy.send ? "发送中…" : "发送";
  }
  const input = $("#composer-input");
  if (input) input.placeholder = s.busy ? "主代理正在执行，可先写好下一条消息…" : "补充要求、继续追问或让它接着做…";
  const status = $("#composer-status");
  if (status) {
    const text = s.busy ? "主代理执行中…" : (s.error || "");
    status.textContent = text;
    const hint = $("#composer-hint");
    if (hint) hint.hidden = !text;
  }
  const row = $(".session-composer .input-row");
  if (row) row.classList.toggle("is-busy", Boolean(s.busy));
}

async function sendMessage() {
  if (!state.session || state.busy.send) return;
  const s = state.session;
  if (s.busy) { toast("主代理正在执行，请等当前回合结束", "error"); return; }
  const content = state.composerText.trim();
  if (!content) return;
  state.busy.send = true;
  renderSessionFooter();
  try {
    const payload = { content };
    if (state.composerEffort) payload.thinking_level = state.composerEffort;
    await api.sendMessage(s.session_id, payload);
    state.composerText = "";
    state.composerEffort = "";
    const input = $("#composer-input");
    if (input) { input.value = ""; input.style.height = "auto"; }
    state.stream = newLiveStream(s.session_id);
    state.stream.busy = true;
    s.busy = true;
    s.state = "queued";
    state.busy.send = false;
    renderSessionHeader();
    renderSessionFooter();
    renderTranscript();
    renderSidebar();
  } catch (err) {
    state.busy.send = false;
    renderSessionFooter();
    toast(err.message || "发送失败", "error");
  }
}

/* --------------------------------------------------------- transcript render */

function userMessageHTML(message) {
  return `<div class="msg msg-user" data-seq="${message.seq}">
    <div class="bubble">${esc(message.content)}</div>
    <div class="msg-meta"><span>你</span><span class="dot-sep">·</span><span>${esc(formatTime(message.ts))}</span></div>
  </div>`;
}

function toolStatusIcon(item) {
  if (item.ok === null || item.ok === undefined) return `<span class="spin">${ICONS.spinner}</span>`;
  if (item.ok) return ICONS.check;
  return ICONS.close;
}

function toolRowHTML(item, index = 0) {
  const key = `tool:${item.tool_call_id || `${item.name}:${index}`}`;
  const cls = item.ok === null || item.ok === undefined ? "is-running" : item.ok ? "is-ok" : "is-error";
  const args = item.args_preview || "";
  const ms = item.ms ? `${item.ms} ms` : "";
  return `<div class="tool-row ${cls}">
    <details class="fold" data-open-key="${escAttr(key)}"${foldOpen(key, false)}>
      <summary class="tool-head">
        <span class="tool-status">${toolStatusIcon(item)}</span>
        <span class="tool-name">${esc(item.name || "tool")}</span>
        <span class="tool-args">${esc(args)}</span>
        <span class="tool-ms">${esc(ms)}</span>
      </summary>
      <div class="tool-detail">${esc(args || "（无参数）")}</div>
    </details>
  </div>`;
}

function activityLines(events = []) {
  const lines = [];
  const byId = new Map();
  for (const evt of events) {
    if (!evt || !evt.type) continue;
    if (evt.type === "tool_start") {
      const line = { kind: "tool", id: evt.toolCallId || null, name: evt.tool || "tool", args: JSON.stringify(evt.args ?? {}).slice(0, 160), ok: null, ms: null };
      lines.push(line);
      if (line.id) byId.set(line.id, line);
    } else if (evt.type === "tool_end") {
      const line = evt.toolCallId ? byId.get(evt.toolCallId) : null;
      if (line) { line.ok = !evt.error; line.ms = Number(evt.ms) || null; }
    } else if (evt.type === "text_segment" || evt.type === "assistant_text") {
      const text = String(evt.text || "").trim();
      if (text) lines.push({ kind: "text", text });
    }
  }
  return lines;
}

function activityBodyHTML(lines, limit = 0) {
  const shown = limit > 0 ? lines.slice(-limit) : lines;
  return shown.map((line) => {
    if (line.kind === "text") return `<div class="act-line"><span class="act-text">${esc(line.text)}</span></div>`;
    const status = line.ok === null ? "…" : line.ok ? "" : "（失败）";
    return `<div class="act-line"><span class="act-tool">${esc(line.name)} ${esc(line.args || "")}${status}${line.ms ? ` ${line.ms}ms` : ""}</span></div>`;
  }).join("");
}

function subrunStatusText(status) {
  return { running: "运行中…", done: "完成", error: "失败", aborted: "已中止", skipped: "未执行" }[status] || status || "";
}

function subrunCardHTML(run, fallbackId) {
  if (!run) {
    return `<div class="subrun-card"><div class="subrun-head"><span class="subrun-agent">subagent</span><span class="subrun-task">子代理记录加载中…</span></div></div>`;
  }
  const id = run.run_id || fallbackId;
  const key = `subrun:${id}`;
  const running = run.status === "running";
  const stateClass = run.status === "done" ? "ok" : (running ? "" : "err");
  const ms = run.ms ? `${(run.ms / 1000).toFixed(run.ms < 10000 ? 1 : 0)}s` : "";
  const usage = run.usage
    ? `<span class="subrun-usage">↑${formatTokens(run.usage.input)} ↓${formatTokens(run.usage.output)}${run.usage.cacheRead ? ` · 缓存 ${formatTokens(run.usage.cacheRead)}` : ""}</span>`
    : "";
  const lines = activityLines(run.activity || run.events || []);
  const body = [];
  if (run.task) body.push(`<div class="subrun-task-full">${esc(run.task)}</div>`);
  if (running && run.liveText) body.push(`<div class="markdown-body live-plain" data-live-text="run:${escAttr(id || "")}">${esc(run.liveText)}</div>`);
  if (!running && run.result) body.push(`<div class="markdown-body subrun-result">${renderMarkdown(run.result)}</div>`);
  if (run.error) body.push(`<div class="error-banner">${esc(run.error)}</div>`);
  if (lines.length) {
    const actKey = `act:${id}`;
    body.push(`<details class="fold" data-open-key="${escAttr(actKey)}"${foldOpen(actKey, running)}>
      <summary class="subrun-usage">活动记录（${lines.length}）</summary>
      <div class="subrun-activity">${activityBodyHTML(lines, running ? 0 : 80)}</div>
    </details>`);
  } else if (running) {
    body.push(`<div class="typing-row"><span class="typing-dots"><i></i><i></i><i></i></span><span>子代理 ${esc(run.agent || "")} 正在工作…</span></div>`);
  }
  const defaultOpen = running || run.status === "error";
  return `<div class="subrun-card" data-status="${escAttr(run.status || "running")}">
    <details class="fold" data-open-key="${escAttr(key)}"${foldOpen(key, defaultOpen)}>
      <summary class="subrun-head">
        <span class="subrun-agent">${esc(run.agent || "worker")}</span>
        <span class="subrun-task">${esc(String(run.task || "").replace(/\s+/g, " ").slice(0, 120))}</span>
        ${usage}
        <span class="subrun-state ${stateClass}">${esc(subrunStatusText(run.status))}${ms ? ` · ${ms}` : ""}</span>
      </summary>
      <div class="subrun-body">${body.join("")}</div>
    </details>
  </div>`;
}

function timelineHTML(items, subrunsById) {
  return items.map((item, index) => {
    if (item.type === "text") return `<div class="markdown-body">${renderMarkdown(item.text || "")}</div>`;
    if (item.type === "tool") return toolRowHTML(item, index);
    if (item.type === "subagent_call") {
      const runs = item.subrun_ids || [];
      if (!runs.length) return toolRowHTML({ tool_call_id: item.tool_call_id, name: "subagent", args_preview: "", ok: item.ok, ms: item.ms }, index);
      return `<div class="subrun-list">${runs.map((id) => subrunCardHTML(subrunsById[id], id)).join("")}</div>`;
    }
    return "";
  }).join("");
}

function messageFooterHTML(meta = {}, ts = null) {
  const bits = [];
  if (ts) bits.push(esc(formatTime(ts)));
  if (meta.model) bits.push(esc(formatModelShort(meta.model, state.models)));
  if (meta.usage && (meta.usage.input || meta.usage.output)) {
    bits.push(`↑${formatTokens(meta.usage.input)} ↓${formatTokens(meta.usage.output)}`);
    if (meta.usage.cacheRead) bits.push(`缓存 ${formatTokens(meta.usage.cacheRead)}`);
  }
  if (meta.ms) bits.push(`${(meta.ms / 1000).toFixed(meta.ms < 10000 ? 1 : 0)}s`);
  if (meta.task_effort?.requested) bits.push(`思考 ${esc(meta.task_effort.requested)}`);
  return bits.length ? `<div class="msg-meta">${bits.map((b) => `<span>${b}</span>`).join('<span class="dot-sep">·</span>')}</div>` : "";
}

function assistantMessageHTML(message, subrunsById) {
  const meta = message.meta || {};
  const items = Array.isArray(meta.timeline) && meta.timeline.length
    ? meta.timeline
    : (message.content ? [{ type: "text", text: message.content }] : []);
  const banners = [];
  if (meta.error) banners.push(`<div class="error-banner${meta.aborted ? " warn" : ""}">${esc(meta.error)}</div>`);
  if (meta.aborted && !meta.error) banners.push(`<div class="error-banner warn">本轮已停止。</div>`);
  return `<div class="msg msg-assistant" data-seq="${message.seq}">
    <div class="card">
      ${banners.join("")}
      ${items.length ? timelineHTML(items, subrunsById) : ""}
    </div>
    ${messageFooterHTML(meta, message.ts)}
  </div>`;
}

function liveAssistantHTML(stream) {
  const items = [];
  for (const text of stream.segments || []) items.push(`<div class="markdown-body">${renderMarkdown(text)}</div>`);
  for (const tool of stream.tools || []) items.push(toolRowHTML({ tool_call_id: tool.id, name: tool.name, args_preview: tool.args_preview, ok: tool.ok, ms: tool.ms }));
  const subruns = Object.values(stream.subruns || {});
  if (subruns.length) items.push(`<div class="subrun-list">${subruns.map((run) => subrunCardHTML(run)).join("")}</div>`);
  if (stream.liveText) items.push(`<div class="markdown-body live-plain" data-live-text="main">${esc(stream.liveText)}</div>`);
  if (stream.liveThinking) {
    items.push(`<details class="fold think-panel" data-open-key="live-think:${escAttr(stream.turnId || "t")}"${foldOpen(`live-think:${stream.turnId || "t"}`, false)}>
      <summary class="think-head"><span class="think-pulse"><i></i><i></i></span><span class="think-label">正在思考…</span></summary>
      <div class="think-inner"><div class="markdown-body live-plain" data-live-text="think">${esc(stream.liveThinking)}</div></div>
    </details>`);
  }
  if (stream.note) items.push(`<div class="typing-row">${esc(stream.note)}</div>`);
  if (stream.busy && !stream.liveText && !subruns.length && !(stream.tools || []).some((t) => t.ok === null)) {
    items.push(`<div class="typing-row"><span class="typing-dots"><i></i><i></i><i></i></span><span>主代理工作中…</span></div>`);
  }
  if (!items.length) return "";
  return `<div class="msg msg-assistant" data-live="1"><div class="card">${items.join("")}</div>
    <div class="msg-meta"><span>本轮执行中</span></div></div>`;
}

/* The transcript is two parts: committed messages (rebuilt only when the
 * message list actually changes) and a live turn that is patched in place.
 * Token batches only append a fading span to the live text node, so the DOM
 * churn of streaming stays O(new characters) instead of O(whole transcript). */
let transcriptMessagesSig = "";
let transcriptMessageCount = null;
let liveStructure = "";
let liveSlots = new Map();

function ensureTranscriptShell(inner) {
  const existing = $("#transcript-messages", inner);
  if (existing) return existing;
  inner.innerHTML = `<div id="transcript-messages"></div><div id="transcript-live"></div>`;
  transcriptMessagesSig = "";
  transcriptMessageCount = null;
  liveStructure = "";
  liveSlots = new Map();
  return $("#transcript-messages", inner);
}

function messagesSignature(s, liveVisible) {
  const msgKey = (s.messages || []).map((m) =>
    `${m.seq}:${(m.content || "").length}:${m.meta?.error || ""}:${m.meta?.aborted ? 1 : 0}:${m.meta?.ms || 0}:${(m.meta?.timeline || []).length}`).join(",");
  const subKey = (s.subruns || []).map((r) => `${r.run_id}:${r.status}:${(r.result || "").length}:${(r.activity || []).length}`).join(",");
  return `${s.session_id}|${liveVisible ? 1 : 0}|${msgKey}|${subKey}`;
}

function streamHasContent(stream) {
  if (!stream) return false;
  return Boolean(stream.busy || stream.liveText || stream.liveThinking || stream.note
    || (stream.segments || []).length || (stream.tools || []).length || Object.keys(stream.subruns || {}).length);
}

function liveStructureKey(stream) {
  const segs = (stream.segments || []).length;
  const tools = (stream.tools || []).map((t) => `${t.id}:${t.ok === null ? "r" : t.ok ? "1" : "0"}:${t.ms || ""}`).join(",");
  const subruns = Object.values(stream.subruns || {}).map((r) =>
    `${r.run_id}:${r.status}:${(r.activity || []).length}:${(r.result || "").length}:${r.ms || 0}:${r.liveText ? 1 : 0}:${r.usage ? 1 : 0}`).join(",");
  return [stream.turnId || "", segs, tools, subruns, stream.liveText ? 1 : 0, stream.liveThinking ? 1 : 0, stream.note || ""].join("|");
}

function liveSlotTexts(stream) {
  const slots = new Map();
  if (stream.liveText) slots.set("main", stream.liveText);
  if (stream.liveThinking) slots.set("think", stream.liveThinking);
  for (const run of Object.values(stream.subruns || {})) {
    if (run && run.liveText) slots.set(`run:${run.run_id || ""}`, run.liveText);
  }
  return slots;
}

function renderLiveTurn(stream) {
  const host = $("#transcript-live");
  if (!host) return;
  const active = Boolean(stream && state.session && stream.sessionId === state.session.session_id && streamHasContent(stream));
  if (!active) {
    if (liveStructure) { host.innerHTML = ""; liveStructure = ""; liveSlots = new Map(); }
    return;
  }
  const structure = liveStructureKey(stream);
  if (structure !== liveStructure) {
    host.innerHTML = liveAssistantHTML(stream);
    liveStructure = structure;
    liveSlots = new Map();
    for (const el of host.querySelectorAll("[data-live-text]")) {
      liveSlots.set(el.dataset.liveText, { el, len: (el.textContent || "").length });
    }
    return;
  }
  for (const [slot, text] of liveSlotTexts(stream)) {
    const entry = liveSlots.get(slot);
    if (!entry || !entry.el.isConnected || text.length <= entry.len) continue;
    const span = document.createElement("span");
    span.className = "tok";
    span.textContent = text.slice(entry.len);
    entry.el.appendChild(span);
    entry.len = text.length;
  }
}

function renderTranscript(initial = false) {
  const inner = $("#transcript-inner");
  const wrap = $("#transcript");
  if (!inner || !state.session) return;
  const stick = initial || isNearBottom(wrap, 140);
  const s = state.session;
  const stream = state.stream && state.stream.sessionId === s.session_id ? state.stream : null;
  const liveVisible = streamHasContent(stream);
  const shell = ensureTranscriptShell(inner);
  const sig = messagesSignature(s, liveVisible);
  if (sig !== transcriptMessagesSig) {
    const subrunsById = {};
    for (const run of s.subruns || []) subrunsById[run.run_id] = run;
    const parts = [];
    for (const message of s.messages || []) {
      if (message.speaker === "assistant" || message.kind === "assistant") parts.push(assistantMessageHTML(message, subrunsById));
      else if (message.speaker === "user" || message.kind === "user") parts.push(userMessageHTML(message));
    }
    if (!parts.length && !liveVisible) {
      parts.push(`<div class="empty-note">写下你的要求，主代理会在绑定的项目里开始工作。需要并行处理时它会自动委派子代理。</div>`);
    }
    const prevCount = transcriptMessageCount;
    shell.innerHTML = parts.join("");
    transcriptMessagesSig = sig;
    if (prevCount !== null && s.messages && s.messages.length > prevCount) {
      for (const el of Array.from(shell.children).slice(prevCount)) el.classList.add("is-fresh");
    }
    transcriptMessageCount = (s.messages || []).length;
    bindFencedCodeCopy(inner);
    bindThinkingPanels(inner);
  }
  renderLiveTurn(stream);
  if (stick) scrollToBottom(wrap);
}

let renderScheduled = false;
function scheduleStreamRender() {
  if (renderScheduled) return;
  renderScheduled = true;
  setTimeout(() => {
    renderScheduled = false;
    if (state.view === "session" && state.session) renderTranscript();
  }, 90);
}

/* --------------------------------------------------------------- approvals */

function approvalCardHTML(a) {
  const input = typeof a.input === "string" ? a.input : JSON.stringify(a.input ?? {}, null, 2);
  const preview = input.length > 600 ? `${input.slice(0, 600)}…` : input;
  return `<div class="approval-card" data-approval-id="${escAttr(a.id)}">
    <div class="ap-title">${ICONS.approval}<span>需要人工审批：${esc(a.tool || "工具调用")}</span></div>
    <div class="ap-detail">${esc(a.reason || a.pattern_key || "")}\n${esc(preview)}</div>
    <div class="ap-actions">
      <button class="btn sm primary" type="button" data-approval-act="allow" data-scope="once">允许一次</button>
      <button class="btn sm" type="button" data-approval-act="allow" data-scope="session">本会话允许</button>
      <button class="btn sm" type="button" data-approval-act="allow" data-scope="always">永久允许</button>
      <button class="btn sm danger" type="button" data-approval-act="deny" data-scope="once">拒绝</button>
    </div>
  </div>`;
}

function renderApprovalStack() {
  const el = $("#approval-stack");
  if (!el) return;
  const list = pendingApprovalsFor(state.currentSessionId);
  el.innerHTML = list.map(approvalCardHTML).join("");
  el.querySelectorAll("[data-approval-act]").forEach((btn) => btn.addEventListener("click", async () => {
    const card = btn.closest("[data-approval-id]");
    const id = card?.dataset.approvalId;
    if (!id) return;
    btn.disabled = true;
    try {
      const result = await api.resolveApproval(id, {
        decision: btn.dataset.approvalAct,
        scope: btn.dataset.scope || "once",
        by: "user",
      });
      if (result.ok === false) toast(result.error || "审批失败", "error");
      await refreshApprovals();
    } catch (err) {
      toast(err.message, "error");
      btn.disabled = false;
    }
  }));
}

/* --------------------------------------------------------------- inspector */

function renderInspector() {
  if (!els.inspector) return;
  if (state.view !== "session" || !state.session || !state.inspectorOpen) {
    els.inspector.hidden = true;
    els.inspector.innerHTML = "";
    return;
  }
  els.inspector.hidden = false;
  const s = state.session;
  const tab = state.inspectorTab;
  let body = "";
  if (tab === "files") {
    const files = s.files || [];
    body = `<div class="insp-section">
      <h4>任务文件（${files.length}）</h4>
      ${files.length ? files.map((f) => {
        const isInput = (f.tags || []).includes("input");
        return `<div class="file-item" data-file-id="${escAttr(f.file_id)}">
          ${fileIconHTML(f.name || f.path)}
          <div class="f-main">
            <span class="f-name">${esc(f.name || f.path)}</span>
            <span class="f-desc">${isInput ? "输入资料" : "交付物"}${f.description ? ` · ${esc(f.description)}` : ""}</span>
          </div>
          <div class="f-actions">
            <button class="btn sm" type="button" data-preview-file="${escAttr(f.file_id)}">预览</button>
            <a class="btn sm" href="${api.artifactUrl(s.session_id, f.file_id)}" title="下载">${ICONS.download}</a>
            <button class="btn sm ghost" type="button" data-delete-file="${escAttr(f.file_id)}" title="删除">${ICONS.trash}</button>
          </div>
        </div>`;
      }).join("") : `<div class="empty-note">还没有任务文件。可以让主代理用 task_file_save 保存交付物。</div>`}
    </div>`;
  } else {
    const ctx = state.contextData;
    if (!ctx) {
      body = `<div class="empty-note">正在读取上下文…</div>`;
      loadContext(s.session_id);
    } else {
      const usage = s.usage || {};
      const pct = Math.max(0, Math.min(100, Number(ctx.usage_percentage) || 0));
      body = `<div class="insp-section">
        <h4>上下文</h4>
        <div class="kv-list">
          <div class="kv-row"><span class="kv-k">模型</span><span class="kv-v">${esc(modelLabel(ctx.model || s.model))}</span></div>
          <div class="kv-row"><span class="kv-k">估算上下文</span><span class="kv-v">${formatTokens(ctx.active_tokens)} / ${formatTokens(ctx.max_context_tokens)}（${pct.toFixed(1)}%）</span></div>
        </div>
        <div class="bar"><i style="width:${pct}%"></i></div>
        <div class="kv-list">
          <div class="kv-row"><span class="kv-k">消息数</span><span class="kv-v">${ctx.messages || 0}</span></div>
          <div class="kv-row"><span class="kv-k">压缩</span><span class="kv-v">${ctx.compaction?.needed ? "接近阈值" : "正常"}</span></div>
        </div>
      </div>
      <div class="insp-section">
        <h4>用量</h4>
        <div class="kv-list">
          <div class="kv-row"><span class="kv-k">主代理回合</span><span class="kv-v">${usage.turns || 0}</span></div>
          <div class="kv-row"><span class="kv-k">输入 / 输出</span><span class="kv-v">${formatTokens(usage.input)} / ${formatTokens(usage.output)}</span></div>
          <div class="kv-row"><span class="kv-k">缓存读取</span><span class="kv-v">${formatTokens(usage.cache_read)}</span></div>
          <div class="kv-row"><span class="kv-k">子代理运行</span><span class="kv-v">${usage.subagents?.runs || 0} 次</span></div>
          <div class="kv-row"><span class="kv-k">子代理输入 / 输出</span><span class="kv-v">${formatTokens(usage.subagents?.input)} / ${formatTokens(usage.subagents?.output)}</span></div>
        </div>
      </div>
      <div class="insp-section">
        <h4>任务</h4>
        <div class="kv-list">
          <div class="kv-row"><span class="kv-k">任务方式</span><span class="kv-v">${esc(s.preset_label || presetLabel(s.preset))}</span></div>
          <div class="kv-row"><span class="kv-k">子代理</span><span class="kv-v">${s.subagents?.enabled === false ? "未启用" : (s.subagents?.allowed ? s.subagents.allowed.join("、") : "全部可用")}</span></div>
          <div class="kv-row"><span class="kv-k">创建时间</span><span class="kv-v">${esc(formatTime(s.created_at))}</span></div>
        </div>
      </div>`;
    }
  }
  els.inspector.innerHTML = `
    <div class="insp-head">
      <div class="insp-tabs" role="tablist" aria-label="面板">
        <button class="insp-tab${tab === "files" ? " is-active" : ""}" type="button" role="tab" aria-selected="${tab === "files"}" data-insp-tab="files">任务文件</button>
        <button class="insp-tab${tab === "context" ? " is-active" : ""}" type="button" role="tab" aria-selected="${tab === "context"}" data-insp-tab="context">上下文与用量</button>
      </div>
      <button class="mini-btn" id="insp-close" type="button" aria-label="关闭面板">${ICONS.close}</button>
    </div>
    ${body}`;
  $("#insp-close")?.addEventListener("click", () => { state.inspectorOpen = false; renderSessionHeader(); renderInspector(); });
  els.inspector.querySelectorAll("[data-insp-tab]").forEach((btn) => btn.addEventListener("click", () => {
    state.inspectorTab = btn.dataset.inspTab;
    if (state.inspectorTab === "context") state.contextData = null;
    renderInspector();
  }));
  els.inspector.querySelectorAll("[data-preview-file]").forEach((btn) => btn.addEventListener("click", () => previewSessionFile(btn.dataset.previewFile)));
  els.inspector.querySelectorAll("[data-delete-file]").forEach((btn) => btn.addEventListener("click", async () => {
    const ok = await confirmDialog({ title: "删除文件", body: "从任务文件空间删除该文件？", confirm: "删除", danger: true });
    if (!ok) return;
    try {
      await api.deleteSessionFile(s.session_id, btn.dataset.deleteFile);
      await refreshCurrentSession();
    } catch (err) { toast(err.message, "error"); }
  }));
}

async function loadContext(sessionId) {
  try {
    const data = await api.context(sessionId);
    if (state.currentSessionId !== sessionId) return;
    state.contextData = data;
    if (state.inspectorTab === "context") renderInspector();
  } catch { /* ignore */ }
}

async function previewSessionFile(fileId) {
  const s = state.session;
  if (!s) return;
  try {
    await openFilePreview({ sessionId: s.session_id, fileId });
  } catch (err) { toast(err.message, "error"); }
}

/* ------------------------------------------------------------------ events */

function connectEvents() {
  let es;
  try {
    es = new EventSource("/api/events");
  } catch {
    return;
  }
  es.onopen = () => setConnected(true);
  es.onerror = () => setConnected(false);
  es.onmessage = (ev) => {
    let evt;
    try { evt = JSON.parse(ev.data); } catch { return; }
    try { handleEvent(evt); } catch (err) { console.warn("event handling failed", err); }
  };
}

let scheduleRefreshSessionsTimer = null;
function scheduleRefreshSessions() {
  if (scheduleRefreshSessionsTimer) return;
  scheduleRefreshSessionsTimer = setTimeout(() => {
    scheduleRefreshSessionsTimer = null;
    refreshSessions();
  }, 250);
}

let scheduleSnapshotTimer = null;
function scheduleSnapshotRefresh() {
  if (snapshotTimerPending) return;
  refreshSnapshotSoon();
  async function refreshSnapshotSoon() {
    snapshotTimerPending = true;
    setTimeout(async () => {
      snapshotTimerPending = false;
      await refreshCurrentSession();
    }, 140);
  }
}
let snapshotTimerPending = false;

function upsertSummary(summary) {
  if (!summary || !summary.session_id) return;
  const index = state.sessions.findIndex((item) => item.session_id === summary.session_id);
  if (index >= 0) state.sessions[index] = { ...state.sessions[index], ...summary };
  else state.sessions.unshift(summary);
  state.sessions.sort((a, b) => String(b.last_message_at || b.updated_at || b.created_at || "").localeCompare(String(a.last_message_at || a.updated_at || a.created_at || "")));
  renderSidebar();
  if (state.view === "session" && state.session && state.session.session_id === summary.session_id) {
    state.session = { ...state.session, ...summary, messages: state.session.messages, subruns: state.session.subruns, files: state.session.files, settings: state.session.settings };
    renderSessionHeader();
  }
}

function handleEvent(evt) {
  const topic = String(evt.topic || "");
  const payload = evt.payload || {};
  const match = topic.match(/^session\.([^.]+)\.([a-zA-Z_]+)$/);
  if (!match) return;
  const [, sessionId, kind] = match;
  const isCurrent = state.view === "session" && state.currentSessionId === sessionId;

  if (kind === "turn_event") {
    if (isCurrent) handleTurnEvent(sessionId, payload);
    return;
  }
  if (kind === "turn_started") {
    if (isCurrent) {
      if (!state.stream || state.stream.sessionId !== sessionId) state.stream = newLiveStream(sessionId);
      state.stream.busy = true;
      state.stream.turnId = payload.turn_id || state.stream.turnId;
      renderSessionFooter();
    }
    return;
  }
  if (kind === "state_changed") {
    if (isCurrent) {
      if (payload.state === "running" || payload.state === "queued") {
        if (!state.stream || state.stream.sessionId !== sessionId) state.stream = newLiveStream(sessionId);
        state.stream.busy = true;
        state.stream.turnId = payload.turn_id || state.stream.turnId;
        if (state.session) state.session.busy = true;
        renderSessionHeader();
        renderSessionFooter();
        renderTranscript();
      } else {
        scheduleSnapshotRefresh();
      }
    }
    scheduleRefreshSessions();
    return;
  }
  if (kind === "updated") {
    if (payload && payload.session_id) upsertSummary(payload);
    return;
  }
  if (kind === "created" || kind === "deleted") {
    if (kind === "deleted" && payload?.session_id === state.currentSessionId) {
      state.currentSessionId = null;
      state.session = null;
      state.view = "workbench";
      renderMain();
    }
    scheduleRefreshSessions();
    return;
  }
  if (kind === "message") {
    if (isCurrent && payload.message) {
      const msg = payload.message;
      const exists = (state.session.messages || []).some((m) => m.seq === msg.seq);
      if (!exists) {
        state.session.messages = [...(state.session.messages || []), msg];
      }
      if (msg.speaker === "assistant") scheduleSnapshotRefresh();
      else renderTranscript();
    }
    scheduleRefreshSessions();
    return;
  }
  if (kind === "approval_requested" || kind === "approval_resolved") {
    refreshApprovals();
    return;
  }
  if (kind === "file_saved" || kind === "file_moved" || kind === "file_removed") {
    if (isCurrent) scheduleSnapshotRefresh();
    return;
  }
  if (kind === "project_unavailable") {
    // 项目目录不可用：明确提示重新选择，不弹阻塞对话框；
    // 会话仍可继续，代理只在隔离工作区执行（01-natural-dialog §02）。
    toast(payload.note || "项目目录不可用，请重新选择项目或解绑。", "error");
    if (isCurrent) scheduleSnapshotRefresh();
    return;
  }
  if (kind === "turn_completed") {
    if (isCurrent) scheduleSnapshotRefresh();
    scheduleRefreshSessions();
  }
}

function handleTurnEvent(sessionId, payload) {
  if (!state.stream || state.stream.sessionId !== sessionId) state.stream = newLiveStream(sessionId);
  const stream = state.stream;
  stream.busy = true;
  const type = payload.type;
  if (type === "start") {
    stream.turnId = payload.turn_id || stream.turnId;
    scheduleStreamRender();
  } else if (type === "stream") {
    const delta = String(payload.delta || "");
    if (!delta) return;
    if (payload.run_id) {
      const run = stream.subruns[payload.run_id];
      if (run) {
        if (payload.kind === "text") run.liveText = `${run.liveText || ""}${delta}`;
      }
    } else if (payload.kind === "thinking") {
      stream.liveThinking += delta;
    } else {
      stream.liveText += delta;
    }
    scheduleStreamRender();
  } else if (type === "text_segment") {
    const text = String(payload.text || "").trim();
    if (text) stream.segments.push(text);
    stream.liveText = "";
    scheduleStreamRender();
  } else if (type === "tool_start") {
    stream.tools.push({
      id: payload.toolCallId || uid(),
      name: payload.tool || "tool",
      args_preview: JSON.stringify(payload.args ?? {}).slice(0, 300),
      ok: null, ms: null,
    });
    scheduleStreamRender();
  } else if (type === "tool_end") {
    const tool = [...stream.tools].reverse().find((t) => t.id === payload.toolCallId);
    if (tool) { tool.ok = !payload.error; tool.ms = Number(payload.ms) || null; }
    scheduleStreamRender();
  } else if (type === "subagent_started") {
    stream.subruns[payload.run_id] = {
      run_id: payload.run_id, tool_call_id: payload.tool_call_id || null,
      agent: payload.agent || "worker", task: payload.task || "",
      status: "running", result: "", error: null, liveText: "", activity: [], ms: null, usage: null,
    };
    scheduleStreamRender();
  } else if (type === "subagent_activity") {
    const run = stream.subruns[payload.run_id];
    const inner = payload.event;
    if (run && inner && inner.type !== "text_delta" && inner.type !== "thinking_delta") {
      if (inner.type === "usage_sample") run.usage = inner.usage || run.usage;
      else run.activity.push(inner);
    } else if (run && inner?.type === "text_segment") {
      run.activity.push(inner);
    }
    scheduleStreamRender();
  } else if (type === "subagent_finished") {
    const run = stream.subruns[payload.run_id];
    if (run) {
      run.status = payload.status || "done";
      run.result = payload.result || "";
      run.error = payload.error || null;
      run.usage = payload.usage || run.usage;
      run.ms = Number(payload.ms) || null;
      if (Array.isArray(payload.activity)) run.activity = payload.activity;
      run.liveText = "";
    }
    scheduleStreamRender();
  } else if (type === "usage_sample") {
    stream.usage = payload.usage || null;
  } else if (type === "compacted") {
    stream.note = "上下文已压缩";
    scheduleStreamRender();
  } else if (type === "retry") {
    stream.note = `模型重试（${payload.attempt}/${payload.maxAttempts}）…`;
    scheduleStreamRender();
  } else if (type === "tool_update") {
    /* ignored */
  }
}

/* ---------------------------------------------------------------- settings */

const SETTINGS_TABS = [
  ["model", "模型连接"],
  ["approvals", "审批"],
  ["agents", "子代理"],
  ["skills", "技能"],
  ["memory", "记忆"],
  ["extensions", "扩展"],
  ["automation", "桌面自动化"],
  ["about", "关于"],
];

async function openSettings(tab = state.settingsTab || "model") {
  state.view = "settings";
  state.settingsTab = SETTINGS_TABS.some(([key]) => key === tab) ? tab : "model";
  renderSidebar();
  renderTitle();
  renderSettings();
  await loadSettingsTab(state.settingsTab);
}

function renderSettings() {
  els.inspector.hidden = true;
  els.inspector.innerHTML = "";
  els.view.innerHTML = `
    <div class="settings">
      <div class="settings-head"><h1>设置</h1></div>
      <div class="settings-layout">
        <nav class="settings-nav" aria-label="设置分类">
          ${SETTINGS_TABS.map(([key, label]) => `<button type="button" data-settings-tab="${key}" class="${key === state.settingsTab ? "is-active" : ""}">${label}</button>`).join("")}
        </nav>
        <div class="settings-pane" id="settings-pane"><div class="empty-note">加载中…</div></div>
      </div>
    </div>`;
  els.view.querySelectorAll("[data-settings-tab]").forEach((btn) => btn.addEventListener("click", () => {
    state.settingsTab = btn.dataset.settingsTab;
    renderSettings();
    loadSettingsTab(state.settingsTab);
  }));
}

async function loadSettingsTab(tab) {
  const pane = $("#settings-pane");
  if (!pane) return;
  try {
    if (tab === "model") {
      await Promise.all([refreshSettings(), state.models.length ? Promise.resolve() : refreshModels()]);
      renderModelPane();
    } else if (tab === "approvals") {
      const [list, audit] = await Promise.all([api.approvals({ status: "all", limit: 100 }), api.approvalAudit(40)]);
      state.tabData.approvals = { mode: list.mode || "smart", pending: (list.approvals || []).filter((a) => a.status === "pending"), audit: audit.audit || [], stats: list.stats || {} };
      renderApprovalsPane();
    } else if (tab === "agents") {
      await refreshAgents();
      renderAgentsPane();
    } else if (tab === "skills") {
      const [skills, proposals] = await Promise.all([api.skills().catch(() => ({ skills: [] })), api.skillProposals().catch(() => ({ proposals: [] }))]);
      state.tabData.skills = { skills: skills.skills || [], proposals: proposals.proposals || [] };
      renderSkillsPane();
    } else if (tab === "memory") {
      const data = await api.memoryList({ limit: 200 });
      state.tabData.memory = { entries: data.entries || [], stats: data.stats || {} };
      renderMemoryPane();
    } else if (tab === "extensions") {
      const [mcp, plugins] = await Promise.all([api.mcpStatus().catch((err) => ({ error: err.message })), api.pluginsStatus().catch((err) => ({ error: err.message }))]);
      state.tabData.extensions = { mcp, plugins };
      renderExtensionsPane();
    } else if (tab === "automation") {
      const data = await api.automationStatus(false);
      state.tabData.automation = data;
      renderAutomationPane();
    } else if (tab === "about") {
      const [audit, diag] = await Promise.all([api.cdriveAudit().catch(() => null), api.diagnostics().catch(() => null)]);
      state.tabData.about = { audit, diag, health: state.health };
      renderAboutPane();
    }
  } catch (err) {
    pane.innerHTML = `<div class="set-card"><div class="empty-note">加载失败：${esc(err.message || err)}</div></div>`;
  }
}

/* ---- model tab */

function renderModelPane() {
  const pane = $("#settings-pane");
  if (!pane) return;
  const settings = state.settings || {};
  const prov = state.settingsProviders;
  const providerOptions = Object.entries(PROVIDER_GROUPS).map(([kind, label]) => {
    const entries = Object.entries(PROVIDER_PRESETS).filter(([, def]) => def[2] === kind);
    if (!entries.length) return "";
    return `<optgroup label="${escAttr(label)}">${entries.map(([id, def]) => `<option value="${escAttr(id)}"${id === prov.provider ? " selected" : ""}>${esc(def[0])}</option>`).join("")}</optgroup>`;
  }).join("");
  const editableUrl = editableProviderUrl(prov.provider);
  const secretPlaceholder = settings.api_key_configured ? "已配置（留空保持不变）" : "填写 API 密钥";
  const modelOptions = buildModelSelectOptionsHTML(state.models, {
    selected: state.modelMeta.current_model || settings.model || "",
    defaultModel: state.modelMeta.current_model || settings.model || "",
    allowInherit: false,
    allowCustom: true,
  });
  pane.innerHTML = `
    <section class="settings-section">
      <h3>模型服务</h3>
      <div class="set-card set-form">
        <div class="set-grid">
          <div class="field"><label for="set-provider">服务商</label>
            <select class="select" id="set-provider">${providerOptions}</select></div>
          <div class="field"><label for="set-gateway">接口地址</label>
            <input class="input is-mono" id="set-gateway" value="${escAttr(prov.gateway_url || "")}" ${editableUrl ? "" : "disabled"} placeholder="https://api.example.com/v1" spellcheck="false"></div>
          <div class="field"><label for="set-apikey">API 密钥</label>
            <input class="input is-mono" id="set-apikey" type="password" value="" placeholder="${escAttr(secretPlaceholder)}" autocomplete="new-password"></div>
        </div>
        <div class="field-row">
          <button class="btn primary" id="set-save-connection" type="button">保存连接</button>
          <span class="field-hint">${prov.provider === "custom" || prov.provider === "ollama" || prov.provider === "lmstudio" ? "本机/自定义服务可不填密钥。" : "密钥只保存在本机。"}</span>
        </div>
      </div>
      <div class="set-card set-form">
        <div class="field"><label for="set-model">默认模型</label>
          <div class="field-row">
            <select class="select" id="set-model" style="flex:1;min-width:220px">${modelOptions}</select>
            <button class="btn sm" id="set-refresh-models" type="button">刷新模型列表</button>
            <button class="btn sm" id="set-verify-model" type="button">验证调用</button>
          </div>
          <div class="field-hint">${state.modelMeta.gateway_ok ? "" : `连接提示：${esc(state.modelMeta.gateway_error || "无法读取模型目录")}`}</div>
          ${state.models.length ? "" : `<div class="field-hint">当前没有可用模型。请保存正确的服务商与密钥，或手动输入模型 ID。</div>`}
        </div>
        <div class="field-hint">当前默认：${esc(modelLabel())}${settings.kernel ? ` · 内核 ${esc(settings.kernel)}` : ""}</div>
      </div>
    </section>`;

  const providerEl = $("#set-provider");
  providerEl.addEventListener("change", () => {
    const value = providerEl.value;
    const def = PROVIDER_PRESETS[value] || ["", "", "custom"];
    state.settingsProviders.provider = value;
    if (!editableUrl) state.settingsProviders.gateway_url = def[1] || "";
    renderModelPaneWithDraft();
  });
  $("#set-save-connection").addEventListener("click", async () => {
    const provider = providerEl.value;
    const body = { provider };
    const url = $("#set-gateway").value.trim();
    if (editableProviderUrl(provider) && url) body.gateway_url = url;
    const key = $("#set-apikey").value.trim();
    if (key) body.api_key = key;
    try {
      state.settings = await api.updateSettings(body);
      state.settingsProviders = { provider: state.settings.provider || "custom", gateway_url: state.settings.gateway_url || "", api_key: "", model: state.settings.model || "" };
      await refreshModels(false);
      await refreshHealth();
      renderModelPane();
      toast("模型连接已保存", "success");
    } catch (err) { toast(err.message, "error"); }
  });
  $("#set-model").addEventListener("change", async (ev) => {
    let model = ev.target.value;
    if (model === CUSTOM_MODEL_VALUE) {
      const custom = await promptCustomModel({ current: state.modelMeta.current_model || "" });
      if (!custom) { renderModelPane(); return; }
      model = custom;
    }
    try {
      state.settings = await api.updateSettings({ model });
      await refreshModels(false);
      await refreshHealth();
      renderModelPane();
      toast(`默认模型已切换为 ${modelLabel(model)}`, "success");
    } catch (err) { toast(err.message, "error"); renderModelPane(); }
  });
  $("#set-refresh-models").addEventListener("click", async () => {
    await refreshModels(true);
    renderModelPane();
    toast(state.modelMeta.gateway_ok ? "模型列表已刷新" : (state.modelMeta.gateway_error || "刷新失败"), state.modelMeta.gateway_ok ? "success" : "error");
  });
  $("#set-verify-model").addEventListener("click", async () => {
    const model = state.modelMeta.current_model || state.settings?.model;
    if (!model) { toast("请先选择模型", "error"); return; }
    const btn = $("#set-verify-model");
    btn.disabled = true; btn.textContent = "验证中…";
    try {
      const result = await api.verifyModel(model);
      toast(result.ok ? `模型调用正常（${result.model || model}）` : `验证失败：${result.error || "未知错误"}`, result.ok ? "success" : "error");
    } catch (err) { toast(err.message, "error"); }
    btn.disabled = false; btn.textContent = "验证调用";
  });

  function renderModelPaneWithDraft() {
    // Keep typed key/url across provider change by re-rendering with current provider selection.
    const keepKey = $("#set-apikey")?.value || "";
    const keepUrl = $("#set-gateway")?.value || "";
    state.settingsProviders.api_key = keepKey;
    if (editableProviderUrl(state.settingsProviders.provider)) state.settingsProviders.gateway_url = keepUrl;
    renderModelPane();
  }
}

/* ---- approvals tab */

function renderApprovalsPane() {
  const pane = $("#settings-pane");
  if (!pane) return;
  const data = state.tabData.approvals || { mode: "smart", pending: [], audit: [], stats: {} };
  const modeButton = (value, label) => `<button type="button" class="${data.mode === value ? "is-active" : ""}" data-approval-mode="${value}">${label}</button>`;
  const modeDesc = { smart: "smart：只读与构建/测试命令、工作区内写入、任务文件与子代理自动放行；其余操作请求人工审批。", ask: "ask：除只读观察外都请求人工审批。", yolo: "yolo：除硬地板（写 C 盘、格式化、关机等）外全部放行。" };
  pane.innerHTML = `
    <section class="settings-section">
      <h3>审批模式</h3>
      <div class="set-card set-form">
        <div class="field-row">
          <div class="seg">${modeButton("smart", "smart")}${modeButton("ask", "ask")}${modeButton("yolo", "yolo")}</div>
          <span class="field-hint">${esc(modeDesc[data.mode] || "")}</span>
        </div>
        <div class="field-hint">待处理 ${Number(data.stats?.pending) || 0} · 已批准 ${Number(data.stats?.approved) || 0} · 已拒绝 ${Number(data.stats?.denied) || 0}</div>
      </div>
    </section>
    <section class="settings-section">
      <h3>待裁决（${data.pending.length}）</h3>
      <div class="set-card">${data.pending.length ? data.pending.map((a) => approvalCardHTML(a)).join("") : `<div class="empty-note">当前没有待裁决的审批。</div>`}</div>
    </section>
    <section class="settings-section">
      <h3>最近审计</h3>
      <div class="set-card">${data.audit.length ? data.audit.slice(0, 30).map((row) => `
        <div class="list-row"><div class="lr-main">
          <div class="lr-title">${esc(row.tool || "?")} · ${esc(row.decision || "")}</div>
          <div class="lr-sub">${esc(row.reason || "")}${row.pattern_key ? ` · ${esc(row.pattern_key)}` : ""}</div>
        </div><div class="lr-actions"><span class="field-hint">${esc(formatTime(row.ts))}</span></div></div>`).join("") : `<div class="empty-note">还没有审批记录。</div>`}</div>
    </section>`;
  pane.querySelectorAll("[data-approval-mode]").forEach((btn) => btn.addEventListener("click", async () => {
    try {
      await api.setApprovalMode(btn.dataset.approvalMode);
      state.tabData.approvals.mode = btn.dataset.approvalMode;
      renderApprovalsPane();
      toast("审批模式已更新", "success");
    } catch (err) { toast(err.message, "error"); }
  }));
  pane.querySelectorAll("[data-approval-act]").forEach((btn) => btn.addEventListener("click", async () => {
    const id = btn.closest("[data-approval-id]")?.dataset.approvalId;
    if (!id) return;
    try {
      await api.resolveApproval(id, { decision: btn.dataset.approvalAct, scope: btn.dataset.scope || "once", by: "user" });
      await refreshApprovals();
      await loadSettingsTab("approvals");
    } catch (err) { toast(err.message, "error"); }
  }));
}

/* ---- agents tab */

function renderAgentsPane() {
  const pane = $("#settings-pane");
  if (!pane) return;
  const agents = state.agents || [];
  pane.innerHTML = `
    <section class="settings-section">
      <h3>原生子代理</h3>
      <div class="set-card">${agents.length ? agents.map((a) => `
        <div class="list-row">
          <div class="lr-main">
            <div class="lr-title"><span class="subrun-agent">${esc(a.name)}</span> ${a.read_only ? '<span class="chip">只读</span>' : ""} ${a.source === "builtin" ? '<span class="chip">内置</span>' : `<span class="chip">${esc(a.source)}</span>`}</div>
            <div class="lr-sub">${esc(a.description || "")}</div>
            <div class="lr-sub">工具：${a.tools === "all" ? "继承主代理核心工具" : esc(Array.isArray(a.tools) ? a.tools.join("、") : String(a.tools || ""))}${a.model ? ` · 模型 ${esc(a.model)}` : ""}</div>
          </div>
        </div>`).join("") : `<div class="empty-note">没有可用的子代理定义。</div>`}</div>
      <div class="field-hint">内置子代理：worker、explore、reviewer、researcher。自定义定义放在数据目录的 <code>.fusion/agents/*.md</code>（或项目目录 <code>.fusion/agents/*.md</code>），frontmatter 支持 name / description / tools / model / thinking_level / read_only。</div>
    </section>`;
}

/* ---- skills tab */

function renderSkillsPane() {
  const pane = $("#settings-pane");
  if (!pane) return;
  const data = state.tabData.skills || { skills: [], proposals: [] };
  pane.innerHTML = `
    <section class="settings-section">
      <h3>可用技能（${data.skills.length}）</h3>
      <div class="set-card">${data.skills.length ? data.skills.map((skill) => `
        <div class="list-row"><div class="lr-main">
          <div class="lr-title">${esc(skill.name || "")} ${skill.source === "builtin" ? '<span class="chip">内置</span>' : ""}</div>
          <div class="lr-sub">${esc(skill.description || "")}</div>
        </div></div>`).join("") : `<div class="empty-note">暂无技能。</div>`}</div>
    </section>
    <section class="settings-section">
      <h3>技能提案（${data.proposals.length}）</h3>
      <div class="set-card">${data.proposals.length ? data.proposals.map((p) => `
        <div class="list-row"><div class="lr-main">
          <div class="lr-title">${esc(p.title || p.name || "提案")} <span class="chip">${esc(p.status || p.state || "")}</span></div>
          <div class="lr-sub">${esc(String(p.body || p.summary || "").slice(0, 160))}</div>
        </div><div class="lr-actions">
          ${["proposed", "pending"].includes(p.status || p.state) ? `<button class="btn sm primary" type="button" data-adopt-proposal="${escAttr(p.id)}">采纳</button><button class="btn sm" type="button" data-reject-proposal="${escAttr(p.id)}">拒绝</button>` : ""}
        </div></div>`).join("") : `<div class="empty-note">暂无技能提案。</div>`}</div>
    </section>`;
  pane.querySelectorAll("[data-adopt-proposal]").forEach((btn) => btn.addEventListener("click", async () => {
    try { await api.adoptProposal(btn.dataset.adoptProposal); toast("已采纳", "success"); await loadSettingsTab("skills"); }
    catch (err) { toast(err.message, "error"); }
  }));
  pane.querySelectorAll("[data-reject-proposal]").forEach((btn) => btn.addEventListener("click", async () => {
    try { await api.reviewProposal(btn.dataset.rejectProposal, { decision: "reject", reason: "用户拒绝", by: "user" }); await loadSettingsTab("skills"); }
    catch (err) { toast(err.message, "error"); }
  }));
}

/* ---- memory tab */

function renderMemoryPane(entriesOverride = null) {
  const pane = $("#settings-pane");
  if (!pane) return;
  const data = state.tabData.memory || { entries: [], stats: {} };
  const entries = entriesOverride || data.entries;
  pane.innerHTML = `
    <section class="settings-section">
      <h3>持久记忆</h3>
      <div class="set-card set-form">
        <div class="field-row">
          <input class="input" id="mem-search" placeholder="搜索记忆…" style="flex:1;min-width:200px" value="${escAttr(state.tabData.memQuery || "")}">
          <button class="btn sm" id="mem-search-btn" type="button">搜索</button>
          <button class="btn sm ghost" id="mem-search-clear" type="button">清除</button>
        </div>
        <div class="field"><label for="mem-content">新增记忆</label><textarea class="input" id="mem-content" rows="2" placeholder="一条确定的跨任务事实或用户偏好"></textarea></div>
        <div class="field-row">
          <select class="select" id="mem-target"><option value="memory">事实（memory）</option><option value="user">用户偏好（user）</option></select>
          <label class="field-row" style="gap:6px;font-size:12.5px;color:var(--text-2)"><input type="checkbox" class="check" id="mem-pinned"> 置顶</label>
          <button class="btn primary sm" id="mem-save" type="button">保存记忆</button>
          <span class="field-hint">共 ${Number(data.stats?.total) || 0} 条（全局 ${Number(data.stats?.byScope?.global) || 0} · 会话 ${Number(data.stats?.byScope?.room) || 0}）</span>
        </div>
      </div>
      <div class="set-card">${entries.length ? entries.map((entry) => `
        <div class="list-row"><div class="lr-main">
          <div class="lr-title">${entry.pinned ? '<span class="chip">置顶</span> ' : ""}${esc(entry.content || "")}</div>
          <div class="lr-sub">${esc(entry.scope === "room" ? "会话" : entry.scope)} / ${esc(entry.target || "memory")}${entry.roomId ? ` · ${esc(entry.roomId)}` : ""}${entry.tags?.length ? ` · ${esc(entry.tags.join("、"))}` : ""}</div>
        </div><div class="lr-actions"><button class="btn sm ghost" type="button" data-delete-memory="${escAttr(entry.id)}">${ICONS.trash}</button></div></div>`).join("") : `<div class="empty-note">暂无记忆条目。</div>`}</div>
    </section>`;
  $("#mem-search-btn").addEventListener("click", async () => {
    const q = $("#mem-search").value.trim();
    state.tabData.memQuery = q;
    if (!q) { renderMemoryPane(); return; }
    try {
      const result = await api.memorySearch(q);
      renderMemoryPane((result.results || []).map((hit) => hit.entry));
    } catch (err) { toast(err.message, "error"); }
  });
  $("#mem-search").addEventListener("keydown", (ev) => { if (ev.key === "Enter") $("#mem-search-btn").click(); });
  $("#mem-search-clear").addEventListener("click", () => { state.tabData.memQuery = ""; renderMemoryPane(); });
  $("#mem-save").addEventListener("click", async () => {
    const content = $("#mem-content").value.trim();
    if (!content) { toast("请填写记忆内容", "error"); return; }
    try {
      await api.memorySave({ scope: "global", target: $("#mem-target").value, content, pinned: $("#mem-pinned").checked, source: "user" });
      await loadSettingsTab("memory");
      toast("已保存", "success");
    } catch (err) { toast(err.message, "error"); }
  });
  pane.querySelectorAll("[data-delete-memory]").forEach((btn) => btn.addEventListener("click", async () => {
    try { await api.memoryDelete(btn.dataset.deleteMemory); await loadSettingsTab("memory"); }
    catch (err) { toast(err.message, "error"); }
  }));
}

/* ---- extensions tab */

function renderExtensionsPane() {
  const pane = $("#settings-pane");
  if (!pane) return;
  const data = state.tabData.extensions || {};
  const mcp = data.mcp || {};
  const plugins = data.plugins || {};
  const servers = Array.isArray(mcp.servers) ? mcp.servers : [];
  const pluginList = Array.isArray(plugins.plugins) ? plugins.plugins : [];
  pane.innerHTML = `
    <section class="settings-section">
      <h3>MCP 服务（${Number(mcp.totalServers) || servers.length}）</h3>
      <div class="set-card">${mcp.error ? `<div class="empty-note">${esc(mcp.error)}</div>` : servers.length ? servers.map((s) => `
        <div class="list-row"><div class="lr-main">
          <div class="lr-title">${esc(s.name || s.id)} <span class="chip">${esc(s.state || "unknown")}</span>${s.enabled === false ? '<span class="chip">已停用</span>' : ""}</div>
          <div class="lr-sub">${esc(s.transport || "")}${s.toolCount ? ` · ${s.toolCount} 个工具` : ""}${s.lastError ? ` · ${esc(s.lastError)}` : ""}</div>
        </div><div class="lr-actions">
          ${s.state === "connected" ? `<button class="btn sm" type="button" data-mcp-disconnect="${escAttr(s.name || s.id)}">断开</button>` : `<button class="btn sm" type="button" data-mcp-connect="${escAttr(s.name || s.id)}">连接</button>`}
          <button class="btn sm" type="button" data-mcp-toggle="${escAttr(s.name || s.id)}" data-enabled="${s.enabled === false ? "1" : "0"}">${s.enabled === false ? "启用" : "停用"}</button>
        </div></div>`).join("") : `<div class="empty-note">还没有配置 MCP 服务。可在数据目录 mcp 配置中添加。</div>`}</div>
    </section>
    <section class="settings-section">
      <h3>扩展插件（${Number(plugins.totalPlugins) || pluginList.length}）</h3>
      <div class="set-card">${plugins.error ? `<div class="empty-note">${esc(plugins.error)}</div>` : pluginList.length ? pluginList.map((p) => `
        <div class="list-row"><div class="lr-main">
          <div class="lr-title">${esc(p.name || p.id)} <span class="chip">${esc(p.state || "")}</span>${p.version ? ` <span class="field-hint">${esc(p.version)}</span>` : ""}</div>
          <div class="lr-sub">${esc(p.description || "")}${p.toolCount ? ` · ${p.toolCount} 个工具` : ""}${p.hookCount ? ` · ${p.hookCount} 个钩子` : ""}</div>
        </div><div class="lr-actions">
          <button class="btn sm" type="button" data-plugin-toggle="${escAttr(p.id)}" data-enabled="${p.enabled === false || p.state !== "active" ? "1" : "0"}">${p.enabled === false || p.state !== "active" ? "启用" : "停用"}</button>
        </div></div>`).join("") : `<div class="empty-note">还没有安装插件。</div>`}</div>
    </section>
    <div class="field-row"><button class="btn sm" id="ext-refresh" type="button">刷新</button></div>`;
  $("#ext-refresh").addEventListener("click", () => loadSettingsTab("extensions"));
  pane.querySelectorAll("[data-mcp-toggle]").forEach((btn) => btn.addEventListener("click", async () => {
    try { await api.mcpToggle(btn.dataset.mcpToggle, btn.dataset.enabled === "1"); await loadSettingsTab("extensions"); }
    catch (err) { toast(err.message, "error"); }
  }));
  pane.querySelectorAll("[data-mcp-connect]").forEach((btn) => btn.addEventListener("click", async () => {
    try { await api.mcpConnect(btn.dataset.mcpConnect); await loadSettingsTab("extensions"); }
    catch (err) { toast(err.message, "error"); }
  }));
  pane.querySelectorAll("[data-mcp-disconnect]").forEach((btn) => btn.addEventListener("click", async () => {
    try { await api.mcpDisconnect(btn.dataset.mcpDisconnect); await loadSettingsTab("extensions"); }
    catch (err) { toast(err.message, "error"); }
  }));
  pane.querySelectorAll("[data-plugin-toggle]").forEach((btn) => btn.addEventListener("click", async () => {
    try { await api.pluginToggle(btn.dataset.pluginToggle, btn.dataset.enabled === "1"); await loadSettingsTab("extensions"); }
    catch (err) { toast(err.message, "error"); }
  }));
}

/* ---- automation tab */

function renderAutomationPane() {
  const pane = $("#settings-pane");
  if (!pane) return;
  const data = state.tabData.automation || {};
  const browser = data.browser || {};
  const computer = data.computer || {};
  const stopped = Boolean(data.emergency_stopped);
  pane.innerHTML = `
    <section class="settings-section">
      <h3>桌面自动化</h3>
      <div class="set-card">
        <div class="list-row"><div class="lr-main">
          <div class="lr-title">浏览器操控（Browser Use） <span class="chip">${browser.available ? "可用" : "不可用"}</span></div>
          <div class="lr-sub">${esc(browser.reason || browser.driver || "")}${browser.activeSessions ? ` · 活动会话 ${browser.activeSessions}` : ""}</div>
        </div></div>
        <div class="list-row"><div class="lr-main">
          <div class="lr-title">桌面操控（Computer Use） <span class="chip">${computer.available ? "可用" : "不可用"}</span></div>
          <div class="lr-sub">${esc(computer.reason || computer.driver || "")}</div>
        </div></div>
        <div class="set-row">
          <div class="set-copy"><div class="set-name">紧急停止：${stopped ? "已启用" : "未启用"}</div>
            <div class="set-desc">暂停浏览器与桌面的自动操作；每次桌面接管仍需人工审批。</div></div>
          <button class="btn sm ${stopped ? "primary" : "danger"}" id="auto-kill" type="button">${stopped ? "恢复自动化" : "紧急停止"}</button>
        </div>
      </div>
      <div class="field-hint">在「桌面操作」任务里默认挂载这两类工具；其他任务可在会话设置里启用。敏感操作会在审批面板中请求确认。</div>
      <div class="field-row"><button class="btn sm" id="auto-refresh" type="button">刷新状态</button></div>
    </section>`;
  $("#auto-kill").addEventListener("click", async () => {
    try {
      state.tabData.automation = await api.automationKill(!stopped);
      renderAutomationPane();
      toast(!stopped ? "已紧急停止" : "已恢复自动化", "success");
    } catch (err) { toast(err.message, "error"); }
  });
  $("#auto-refresh").addEventListener("click", () => loadSettingsTab("automation"));
}

/* ---- about tab */

function renderAboutPane() {
  const pane = $("#settings-pane");
  if (!pane) return;
  const { audit, diag, health } = state.tabData.about || {};
  const wiring = health?.wiring || {};
  const version = health?.version || state.settings?.version || "";
  pane.innerHTML = `
    <section class="settings-section">
      <h3>关于 AgentFusion</h3>
      <div class="set-card">
        <div class="list-row"><div class="lr-main"><div class="lr-title">版本 ${esc(version)}</div><div class="lr-sub">单一 harness + 原生子代理架构</div></div></div>
        <div class="list-row"><div class="lr-main"><div class="lr-title">内核</div><div class="lr-sub">${esc(health?.kernel || state.settings?.kernel || "AgentFusion Kernel")}</div></div></div>
        <div class="list-row"><div class="lr-main"><div class="lr-title">数据目录</div><div class="lr-sub">${esc(health?.data_root || state.settings?.data_root || "")}</div></div></div>
        <div class="list-row"><div class="lr-main"><div class="lr-title">默认工作区</div><div class="lr-sub">${esc(health?.workspace_root || state.settings?.workspace_root || "")}</div></div></div>
        <div class="list-row"><div class="lr-main"><div class="lr-title">C 盘隔离</div><div class="lr-sub">${health?.cdrive_isolation?.ok ? "通过" : "存在风险"}${audit?.score !== undefined ? `（评分 ${audit.score}）` : ""}</div></div></div>
      </div>
      <div class="set-card">
        <div class="list-row"><div class="lr-main"><div class="lr-title">模块</div><div class="lr-sub">${Object.entries(wiring).map(([k, v]) => `${esc(k)}: ${esc(String(v))}`).join(" · ")}</div></div></div>
        ${diag?.errors && Object.keys(diag.errors).length ? `<div class="list-row"><div class="lr-main"><div class="lr-title">诊断提示</div><div class="lr-sub">${esc(JSON.stringify(diag.errors))}</div></div></div>` : ""}
      </div>
    </section>
    ${updateSettingsHTML()}`;
  bindUpdateSettings(pane);
}

/* ------------------------------------------------------------------ usage */

async function openUsageModal() {
  try {
    const [stats, ctx] = await Promise.all([
      api.stats(),
      state.currentSessionId ? api.context(state.currentSessionId) : api.context(null),
    ]);
    const tokens = stats.tokens || {};
    const counts = stats.counts || {};
    openModal(`
      <div class="modal" role="dialog" aria-modal="true">
        <div class="modal-head"><div><h2>用量与上下文</h2><p>本地统计，包含主代理与子代理调用。</p></div>
          <span class="spacer"></span><button class="modal-close" data-close aria-label="关闭">${ICONS.close}</button></div>
        <div class="modal-body">
          <div class="set-card">
            <div class="list-row"><div class="lr-main"><div class="lr-title">输入 / 输出 Token</div><div class="lr-sub">${formatTokens(tokens.prompt)} / ${formatTokens(tokens.completion)}</div></div></div>
            <div class="list-row"><div class="lr-main"><div class="lr-title">缓存命中率</div><div class="lr-sub">缓存读取 ${formatTokens(tokens.cache_read)} · 缓存写入 ${formatTokens(tokens.cache_write)} · 命中率 ${(Number(ctx.cache_hit_rate || 0) * 100).toFixed(1)}%</div></div></div>
            <div class="list-row"><div class="lr-main"><div class="lr-title">任务</div><div class="lr-sub">共 ${Number(counts.sessions) || 0} 个 · 子代理运行 ${Number(counts.subruns) || 0} 次</div></div></div>
            <div class="list-row"><div class="lr-main"><div class="lr-title">当前上下文</div><div class="lr-sub">${formatTokens(ctx.active_tokens)} / ${formatTokens(ctx.max_context_tokens)}（${Number(ctx.usage_percentage || 0).toFixed(1)}%） · 模型 ${esc(modelLabel(ctx.model))}</div></div></div>
          </div>
        </div>
        <div class="modal-foot"><button class="btn" data-close type="button">关闭</button></div>
      </div>`, {
      onMount(root) { root.querySelectorAll("[data-close]").forEach((b) => b.addEventListener("click", () => closeModal())); },
    });
  } catch (err) { toast(err.message, "error"); }
}

/* ------------------------------------------------------------------- theme */

function applyTheme(theme) {
  const value = theme === "dark" ? "dark" : "light";
  document.documentElement.dataset.theme = value;
  try { localStorage.setItem("agentfusion:theme", value); } catch { /* ignore */ }
}

/* --------------------------------------------------------------- shell bind */

function bindShell() {
  $("#btn-mobile-menu")?.removeAttribute("hidden");
  // window controls in Electron
  if (window.harnessWindow?.isElectron) {
    $("#win-btns").hidden = false;
    $("#win-min").addEventListener("click", () => window.harnessWindow.minimize?.());
    $("#win-max").addEventListener("click", () => window.harnessWindow.maximizeToggle?.());
    $("#win-close").addEventListener("click", () => window.harnessWindow.close?.());
  }
  $("#btn-theme-toggle").addEventListener("click", () => {
    applyTheme(document.documentElement.dataset.theme === "dark" ? "light" : "dark");
  });
  const closeMobile = () => {
    els.sidebar.classList.remove("is-open");
    els.scrim.hidden = true;
    $("#btn-mobile-menu")?.setAttribute("aria-expanded", "false");
  };
  $("#btn-mobile-menu")?.addEventListener("click", () => {
    els.sidebar.classList.add("is-open");
    els.scrim.hidden = false;
    $("#btn-mobile-menu")?.setAttribute("aria-expanded", "true");
  });
  els.scrim.addEventListener("click", closeMobile);

  $("#btn-new-task").addEventListener("click", () => {
    closeMobile();
    state.view = "workbench";
    state.currentSessionId = null;
    state.session = null;
    state.stream = null;
    render();
    setTimeout(() => $("#wb-prompt")?.focus(), 0);
  });
  $("#btn-nav-workbench").addEventListener("click", () => {
    closeMobile();
    state.view = "workbench";
    state.currentSessionId = null;
    state.session = null;
    state.stream = null;
    render();
  });
  $("#btn-manage-projects").addEventListener("click", openProjectModal);
  $("#btn-refresh-sessions")?.addEventListener("click", async () => { await refreshSessions(); toast("任务列表已刷新"); });
  $("#btn-usage").addEventListener("click", openUsageModal);
  $("#btn-settings").addEventListener("click", () => { closeMobile(); openSettings(state.settingsTab || "model"); });

  els.projectList.addEventListener("click", (ev) => {
    const btn = ev.target.closest("[data-project-id]");
    if (btn) activateProject(btn.dataset.projectId);
  });
  els.sessionList.addEventListener("click", (ev) => {
    const btn = ev.target.closest("[data-session-id]");
    if (btn) { closeMobile(); openSession(btn.dataset.sessionId); }
  });

  document.addEventListener("keydown", (ev) => {
    if ((ev.ctrlKey || ev.metaKey) && ev.key.toLowerCase() === "n") {
      ev.preventDefault();
      $("#btn-new-task").click();
    } else if ((ev.ctrlKey || ev.metaKey) && ev.key === ",") {
      ev.preventDefault();
      openSettings();
    } else if (ev.key === "Escape") {
      closeMobile();
    }
  });
  window.addEventListener("beforeunload", () => { /* EventSource closes with page */ });
}

boot().catch((err) => {
  console.error("boot failed", err);
  const view = $("#view");
  if (view) view.innerHTML = `<div class="workbench"><div class="error-banner">页面启动失败：${esc(err?.message || err)}</div></div>`;
});
