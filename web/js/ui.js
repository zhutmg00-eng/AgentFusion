/* Shared UI primitives: icon kit, toast, modal, formatting. Zero emojis. */

import { UI_ICONS, UI_SOLID_ICONS, FILE_ICONS } from "./icons.js";
export { FILE_ICONS };

export const ICONS = {
  ...UI_ICONS,
  // Compatibility aliases for call sites written before the icon kit landed.
  plus: UI_ICONS.newTask,
  chart: UI_ICONS.usage,
  folder: UI_ICONS.project,
  chevron: UI_ICONS.chevronDown,
  paperclip: UI_ICONS.attachment,
  plug: UI_ICONS.extension,
  puzzle: UI_ICONS.skill,
  shieldCheck: UI_ICONS.approval,
  shieldAlert: UI_ICONS.approval,
  // App-drawn glyphs that have no twin in the kit.
  spinner: `<svg viewBox="0 0 20 20" class="spin" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round"><path d="M10 3.2a6.8 6.8 0 1 0 6.8 6.8"/></svg>`,
  checkCircle: `<svg viewBox="0 0 20 20" fill="none" stroke="currentColor" stroke-width="1.7" stroke-linecap="round" stroke-linejoin="round"><circle cx="10" cy="10" r="6.6"/><path d="m6.8 10.2 2.1 2.1 4.4-4.5"/></svg>`,
};

/* Filled (solid) variants from the same kit — use for active/emphasis states. */
export const SOLID_ICONS = {
  ...UI_SOLID_ICONS,
  plus: UI_SOLID_ICONS.newTask,
  chart: UI_SOLID_ICONS.usage,
  folder: UI_SOLID_ICONS.project,
  chevron: UI_SOLID_ICONS.chevronDown,
  paperclip: UI_SOLID_ICONS.attachment,
  plug: UI_SOLID_ICONS.extension,
  puzzle: UI_SOLID_ICONS.skill,
  shieldCheck: UI_SOLID_ICONS.approval,
  shieldAlert: UI_SOLID_ICONS.approval,
};

export function escapeHtml(value) {
  return String(value ?? "")
    .replaceAll("&", "&amp;")
    .replaceAll("<", "&lt;")
    .replaceAll(">", "&gt;")
    .replaceAll('"', "&quot;")
    .replaceAll("'", "&#39;");
}
export function escapeAttr(value) { return escapeHtml(value).replaceAll("\n", " "); }

export const $ = (sel, root = document) => root.querySelector(sel);
export const $$ = (sel, root = document) => Array.from(root.querySelectorAll(sel));

export function toast(message, kind = "info") {
  const root = $("#toast-root");
  if (!root) return;
  const el = document.createElement("div");
  el.className = `toast is-${kind}`;
  const icon = kind === "error" ? ICONS.info : kind === "success" ? ICONS.checkCircle : ICONS.info;
  el.innerHTML = `${icon}<span>${escapeHtml(message)}</span>`;
  root.appendChild(el);
  setTimeout(() => {
    el.classList.add("out");
    setTimeout(() => el.remove(), 200);
  }, kind === "error" ? 4200 : 2600);
}

let activeModal = null;

export function trapDialogTab(event, surface) {
  if (event.key !== "Tab" || !surface) return;
  const controls = $$("a[href], button, input, select, textarea, summary, [tabindex]", surface)
    .filter((element) => element.tabIndex >= 0 && !element.matches(":disabled") &&
      element.getClientRects().length && !element.closest("[inert]"));
  const focused = document.activeElement;
  const edge = event.shiftKey ? controls[0] : controls.at(-1);
  if (focused !== edge && surface.contains(focused)) return;
  event.preventDefault();
  (event.shiftKey ? controls.at(-1) : controls[0])?.focus();
}

export function openModal(html, options = {}) {
  closeModal({ immediate: true });
  const parentDialog = $("dialog[open]");
  const root = parentDialog || $("#modal-root");
  for (const stale of $$(".modal-backdrop[inert]", root)) stale.remove();
  if (root !== $("#modal-root")) {
    for (const stale of $$(".modal-backdrop[inert]", $("#modal-root") || document)) stale.remove();
  }
  const opener = document.activeElement;
  const isolated = (parentDialog ? Array.from(parentDialog.children) : [$("#app"), ...$$(".settings-backdrop")])
    .filter((element) => element && !element.inert);
  const backdrop = document.createElement("div");
  backdrop.className = "modal-backdrop";
  backdrop.innerHTML = html;
  root.appendChild(backdrop);
  for (const element of isolated) element.inert = true;
  activeModal = { backdrop, isolated, opener, onClose: options.onClose };
  backdrop.addEventListener("mousedown", (ev) => {
    if (ev.target === backdrop && options.dismissable !== false) closeModal();
  });
  const surface = $("[role=dialog]", backdrop) || backdrop.firstElementChild;
  if (surface && !surface.getAttribute("aria-label") && !surface.getAttribute("aria-labelledby")) {
    const heading = $("h1, h2, h3", surface)?.textContent.trim();
    if (heading) surface.setAttribute("aria-label", heading);
  }
  const onKey = (ev) => {
    if (ev.key === "Escape") {
      ev.preventDefault();
      closeModal();
    } else trapDialogTab(ev, surface);
  };
  document.addEventListener("keydown", onKey);
  activeModal.onKey = onKey;
  if (options.onMount) options.onMount(backdrop);
  const focused = document.activeElement;
  if (surface && activeModal?.backdrop === backdrop && (!focused || !surface.contains(focused))) {
    const target = $("[autofocus]", surface) || $("[data-close], .modal-close", surface) || surface;
    if (target === surface) surface.tabIndex = -1;
    target.focus?.({ preventScroll: true });
  }
  return { backdrop, close: closeModal };
}

export function closeModal({ immediate = false } = {}) {
  if (!activeModal) return;
  const { backdrop, onKey, onClose, isolated, opener } = activeModal;
  activeModal = null;
  if (onKey) document.removeEventListener("keydown", onKey);
  backdrop.inert = true;
  backdrop.style.pointerEvents = "none";
  const reduced = Boolean(immediate || window.matchMedia?.("(prefers-reduced-motion: reduce)")?.matches);
  if (reduced) {
    backdrop.remove();
  } else {
    backdrop.style.animation = "fade-in .12s reverse";
    setTimeout(() => backdrop.remove(), 120);
  }
  for (const element of isolated) element.inert = false;
  if (opener?.isConnected) opener.focus({ preventScroll: true });
  if (onClose) onClose();
}

export function confirmDialog({ title, body, confirm = "确认", danger = false }) {
  return new Promise((resolve) => {
    openModal(`
      <div class="modal modal-sm" role="dialog" aria-modal="true">
        <div class="modal-head">
          <div><h2>${escapeHtml(title)}</h2><p>${escapeHtml(body)}</p></div>
        </div>
        <div class="modal-foot">
          <button class="btn ghost" data-act="cancel">取消</button>
          <button class="btn ${danger ? "danger" : "primary"}" data-act="ok">${escapeHtml(confirm)}</button>
        </div>
      </div>`, {
      onMount(root) {
        root.querySelector('[data-act="cancel"]').onclick = () => { closeModal(); resolve(false); };
        root.querySelector('[data-act="ok"]').onclick = () => { resolve(true); closeModal(); };
      },
      onClose() { resolve(false); },
    });
  });
}

export function bindFencedCodeCopy(root) {
  $$(".code-copy", root).forEach((btn) => {
    btn.onclick = async (ev) => {
      ev.stopPropagation();
      const codeText = btn.closest(".code-block")?.querySelector("pre code")?.innerText
        || btn.closest(".code-block")?.querySelector("pre")?.innerText
        || "";
      try {
        await navigator.clipboard.writeText(codeText);
        btn.classList.add("is-copied");
        const label = btn.querySelector(".code-copy-text");
        if (label) label.textContent = "已复制";
        toast("代码已复制", "success");
        setTimeout(() => {
          btn.classList.remove("is-copied");
          if (label) label.textContent = "复制";
        }, 1500);
      } catch {
        toast("复制代码失败", "error");
      }
    };
  });
}

export function formatTime(ts) {
  if (!ts) return "";
  const d = new Date(ts);
  if (Number.isNaN(d.getTime())) return "";
  const now = new Date();
  const sameDay = d.toDateString() === now.toDateString();
  const hh = String(d.getHours()).padStart(2, "0");
  const mm = String(d.getMinutes()).padStart(2, "0");
  if (sameDay) return `${hh}:${mm}`;
  if (d.getFullYear() === now.getFullYear()) return `${d.getMonth() + 1}月${d.getDate()}日 ${hh}:${mm}`;
  return `${d.getFullYear()}/${d.getMonth() + 1}/${d.getDate()}`;
}

export function relTime(ts) {
  if (!ts) return "";
  const d = new Date(ts);
  if (Number.isNaN(d.getTime())) return "";
  const diff = Date.now() - d.getTime();
  if (diff < 60_000) return "刚刚";
  if (diff < 3_600_000) return `${Math.floor(diff / 60_000)} 分钟前`;
  if (diff < 86_400_000) return `${Math.floor(diff / 3_600_000)} 小时前`;
  if (diff < 7 * 86_400_000) return `${Math.floor(diff / 86_400_000)} 天前`;
  return formatTime(ts);
}

export function formatTokens(n) {
  const v = Number(n) || 0;
  if (v >= 1_000_000) return `${(v / 1_000_000).toFixed(1)}M`;
  if (v >= 1_000) return `${(v / 1_000).toFixed(1)}k`;
  return String(Math.round(v));
}

export function fileName(path = "") {
  const clean = String(path).replace(/\\/g, "/");
  return clean.split("/").filter(Boolean).pop() || clean;
}

export function fileExt(path = "") {
  const name = fileName(path);
  const dot = name.lastIndexOf(".");
  return dot > 0 ? name.slice(dot + 1).toLowerCase() : "";
}

export function fileBadge(path = "") {
  const ext = fileExt(path);
  return ext ? ext.toUpperCase().slice(0, 4) : "FILE";
}

/* File-type tile for task files: extension → [glyph in FILE_ICONS, tint kind]. */
export const FILE_KINDS = {
  md: ["markdown", "note"], markdown: ["markdown", "note"], mdx: ["markdown", "note"], mdown: ["markdown", "note"],
  py: ["python", "code"], pyw: ["python", "code"], ipynb: ["python", "code"],
  pdf: ["pdf", "doc"],
  doc: ["word", "doc"], docx: ["word", "doc"], docm: ["word", "doc"], rtf: ["word", "doc"], odt: ["word", "doc"],
  ppt: ["powerpoint", "doc"], pptx: ["powerpoint", "doc"], pptm: ["powerpoint", "doc"], odp: ["powerpoint", "doc"], key: ["powerpoint", "doc"],
  xlsx: ["excel", "data"], xlsm: ["excel", "data"], xls: ["excel", "data"], ods: ["excel", "data"],
  csv: ["csv", "data"], tsv: ["csv", "data"],
  json: ["jsonYaml", "data"], jsonl: ["jsonYaml", "data"], ndjson: ["jsonYaml", "data"],
  yaml: ["jsonYaml", "data"], yml: ["jsonYaml", "data"], toml: ["jsonYaml", "data"],
  sql: ["sql", "data"], xml: ["code", "data"],
  html: ["htmlCss", "web"], htm: ["htmlCss", "web"], css: ["htmlCss", "web"], scss: ["htmlCss", "web"],
  less: ["htmlCss", "web"], vue: ["htmlCss", "web"], svelte: ["htmlCss", "web"],
  js: ["code", "code"], mjs: ["code", "code"], cjs: ["code", "code"], jsx: ["code", "code"], ts: ["code", "code"], tsx: ["code", "code"],
  go: ["code", "code"], rs: ["code", "code"], java: ["code", "code"], kt: ["code", "code"], c: ["code", "code"], h: ["code", "code"],
  cpp: ["code", "code"], hpp: ["code", "code"], cs: ["code", "code"], rb: ["code", "code"], php: ["code", "code"],
  swift: ["code", "code"], lua: ["code", "code"], r: ["code", "code"],
  sh: ["code", "code"], bash: ["code", "code"], zsh: ["code", "code"], ps1: ["code", "code"], bat: ["code", "code"], cmd: ["code", "code"],
  txt: ["plainText", "text"], text: ["plainText", "text"], log: ["plainText", "text"], rst: ["plainText", "text"], tex: ["plainText", "text"],
  png: ["image", "img"], jpg: ["image", "img"], jpeg: ["image", "img"], gif: ["image", "img"], webp: ["image", "img"],
  svg: ["image", "img"], bmp: ["image", "img"], ico: ["image", "img"], avif: ["image", "img"], heic: ["image", "img"],
  mp3: ["audio", "media"], wav: ["audio", "media"], ogg: ["audio", "media"], m4a: ["audio", "media"], flac: ["audio", "media"], aac: ["audio", "media"],
  mp4: ["video", "media"], mov: ["video", "media"], webm: ["video", "media"], m4v: ["video", "media"], ogv: ["video", "media"], mkv: ["video", "media"],
  zip: ["archive", "pkg"], rar: ["archive", "pkg"], "7z": ["archive", "pkg"], tar: ["archive", "pkg"], gz: ["archive", "pkg"], bz2: ["archive", "pkg"], xz: ["archive", "pkg"],
};

export function fileIconHTML(name) {
  const base = fileName(name || "").toLowerCase();
  const ext = fileExt(name || "");
  let glyph;
  let kind;
  if (/^readme(\.(md|txt|rst))?$/.test(base)) {
    glyph = "readme";
    kind = "note";
  } else if (/^dockerfile(\.|$)/.test(base) || base === ".dockerignore") {
    glyph = "docker";
    kind = "code";
  } else if (/openapi|swagger/.test(base) && ["yaml", "yml", "json"].includes(ext)) {
    glyph = "openapi";
    kind = "data";
  } else {
    [glyph, kind] = FILE_KINDS[ext] || ["file", "generic"];
  }
  if (!FILE_ICONS[glyph]) glyph = "file";
  return `<span class="file-ico" data-kind="${kind}" data-glyph="${glyph}" aria-hidden="true">${FILE_ICONS[glyph]}</span>`;
}

export function debounce(fn, wait = 200) {
  let timer = null;
  return (...args) => {
    clearTimeout(timer);
    timer = setTimeout(() => fn(...args), wait);
  };
}

export function scrollToBottom(el, smooth = false) {
  if (!el) return;
  el.scrollTo({ top: el.scrollHeight, behavior: smooth ? "smooth" : "auto" });
}

export function isNearBottom(el, threshold = 80) {
  if (!el) return true;
  return el.scrollHeight - el.scrollTop - el.clientHeight < threshold;
}
