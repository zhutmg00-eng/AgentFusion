/* preview.js — in-app preview modal for task files.
 *
 * Markdown and plain text render directly; the document parsers are vendored
 * under /static/vendor (no network, strict CSP) and lazy-loaded on first use:
 *   - md / markdown        → renderMarkdown (same renderer as the transcript)
 *   - pdf                  → pdf.js (canvas pages, rendered lazily per page)
 *   - docx                 → mammoth.js → sanitized HTML
 *   - pptx                 → pptx-preview (HTML slide list)
 *   - xlsx / xls / ods     → SheetJS → tables
 *   - images / audio/video → native elements from the inline raw endpoint
 */
import { api } from "./api.js";
import { ICONS, openModal, closeModal, escapeHtml, escapeAttr, fileExt, fileIconHTML, bindFencedCodeCopy } from "./ui.js";
import { renderMarkdown } from "./markdown.js";

const MARKDOWN_EXTS = new Set(["md", "markdown", "mdx", "mdown"]);
const PDF_EXTS = new Set(["pdf"]);
const DOCX_EXTS = new Set(["docx", "docm"]);
const PPTX_EXTS = new Set(["pptx", "pptm"]);
const SHEET_EXTS = new Set(["xlsx", "xlsm", "xls", "ods"]);
const IMAGE_EXTS = new Set(["png", "jpg", "jpeg", "gif", "webp", "bmp", "ico", "avif", "svg"]);
const AUDIO_EXTS = new Set(["mp3", "wav", "ogg", "m4a", "flac", "aac"]);
const VIDEO_EXTS = new Set(["mp4", "m4v", "webm", "mov", "ogv"]);
const LEGACY_OFFICE = {
  doc: ["旧版 Word（.doc）", "旧版 .doc 是二进制格式，暂不能内嵌预览。请下载后用 Word 打开；让助手另存为 .docx 后即可在这里预览。"],
  ppt: ["旧版 PowerPoint（.ppt）", "旧版 .ppt 是二进制格式，暂不能内嵌预览。请下载后用 PowerPoint 打开；让助手另存为 .pptx 后即可在这里预览。"],
};
/* Text-ish extensions the server's TEXT_FILE_EXTS does not know about. */
const TEXT_LIKE_EXTS = new Set([
  "txt", "text", "log", "rst", "tex", "json", "jsonl", "ndjson", "csv", "tsv", "yaml", "yml",
  "toml", "ini", "cfg", "conf", "env", "xml", "html", "htm", "css", "scss", "less",
  "py", "pyw", "js", "mjs", "cjs", "jsx", "ts", "tsx", "go", "rs", "java", "kt", "c", "h", "cpp", "hpp", "cs",
  "rb", "php", "sh", "bash", "zsh", "ps1", "bat", "cmd", "sql", "vue", "svelte", "swift", "lua", "r",
]);

const VENDOR = "/static/vendor";

function kindFor(ext, binary) {
  if (MARKDOWN_EXTS.has(ext)) return "markdown";
  if (PDF_EXTS.has(ext)) return "pdf";
  if (DOCX_EXTS.has(ext)) return "docx";
  if (PPTX_EXTS.has(ext)) return "pptx";
  if (SHEET_EXTS.has(ext)) return "sheet";
  if (IMAGE_EXTS.has(ext)) return "image";
  if (AUDIO_EXTS.has(ext)) return "audio";
  if (VIDEO_EXTS.has(ext)) return "video";
  if (LEGACY_OFFICE[ext]) return "legacy";
  if (!binary || TEXT_LIKE_EXTS.has(ext)) return "text";
  return "unsupported";
}

function sizeLabel(bytes) {
  const n = Number(bytes) || 0;
  if (n < 1024) return `${n} B`;
  if (n < 1024 * 1024) return `${(n / 1024).toFixed(n < 10 * 1024 ? 1 : 0)} KB`;
  return `${(n / 1024 / 1024).toFixed(1)} MB`;
}

/* ------------------------------------------------------------ lazy loaders */

const scriptPromises = new Map();
function loadScript(src) {
  if (window.mammoth && src.includes("mammoth")) return Promise.resolve();
  if (window.pptxPreview && src.includes("pptx-preview")) return Promise.resolve();
  if (window.XLSX && src.includes("xlsx")) return Promise.resolve();
  if (!scriptPromises.has(src)) {
    const promise = new Promise((resolve, reject) => {
      const el = document.createElement("script");
      el.src = src;
      el.async = true;
      el.onload = () => resolve();
      el.onerror = () => {
        scriptPromises.delete(src);
        el.remove();
        reject(new Error("加载预览组件失败，请稍后重试"));
      };
      document.head.appendChild(el);
    });
    scriptPromises.set(src, promise);
  }
  return scriptPromises.get(src);
}

let pdfjsPromise = null;
function loadPdfjs() {
  if (!pdfjsPromise) {
    pdfjsPromise = import(`${VENDOR}/pdfjs/pdf.min.mjs`).then((mod) => {
      mod.GlobalWorkerOptions.workerSrc = `${VENDOR}/pdfjs/pdf.worker.min.mjs`;
      return mod;
    }).catch((err) => {
      pdfjsPromise = null;
      throw err;
    });
  }
  return pdfjsPromise;
}

/* ---------------------------------------------------------------- helpers */

function loadingHTML(text) {
  return `<div class="pv-loading">${ICONS.spinner}<span>${escapeHtml(text)}</span></div>`;
}

function fallbackHTML(title, hint) {
  return `<div class="pv-fallback">
    <div class="pv-fallback-title">${escapeHtml(title)}</div>
    ${hint ? `<div class="pv-fallback-hint">${escapeHtml(hint)}</div>` : ""}
  </div>`;
}

async function fetchBytes(url) {
  const res = await fetch(url, { cache: "no-store" });
  if (!res.ok) throw new Error(`读取文件失败（HTTP ${res.status}）`);
  return res.arrayBuffer();
}

async function fetchText(url) {
  const res = await fetch(url, { cache: "no-store" });
  if (!res.ok) throw new Error(`读取文件失败（HTTP ${res.status}）`);
  return res.text();
}

/* ------------------------------------------------------------ text / md */

async function fileText(ctx) {
  if (!ctx.meta.binary && typeof ctx.meta.content === "string") return ctx.meta.content;
  return fetchText(ctx.rawUrl);
}

function paintMarkdown(host, source, mode) {
  if (mode === "raw") {
    host.innerHTML = `<pre class="file-preview pv-text">${escapeHtml(source)}</pre>`;
    return;
  }
  host.innerHTML = `<article class="pv-paper markdown-body pv-markdown">${renderMarkdown(source)}</article>`;
  bindFencedCodeCopy(host);
}

async function renderMarkdownPreview(body, ctx, root) {
  const source = await fileText(ctx);
  if (ctx.closed) return;
  let mode = "rendered";
  body.innerHTML = `
    ${ctx.meta.truncated ? `<div class="pv-note">文件较长，这里只展示开头部分；完整内容请下载查看。</div>` : ""}
    <div class="pv-md-host"></div>`;
  const host = body.querySelector(".pv-md-host");
  paintMarkdown(host, source, mode);
  root.querySelectorAll("[data-md-mode]").forEach((btn) => {
    btn.addEventListener("click", () => {
      if (btn.dataset.mdMode === mode) return;
      mode = btn.dataset.mdMode;
      root.querySelectorAll("[data-md-mode]").forEach((b) => b.classList.toggle("is-active", b === btn));
      paintMarkdown(host, source, mode);
      body.scrollTop = 0;
    });
  });
}

async function renderText(body, ctx) {
  const source = await fileText(ctx);
  if (ctx.closed) return;
  body.innerHTML = `
    ${ctx.meta.truncated ? `<div class="pv-note">文件较大，这里只展示前 200 KB；完整内容请下载查看。</div>` : ""}
    <pre class="file-preview pv-text">${escapeHtml(source || "")}</pre>`;
}

/* -------------------------------------------------------------------- pdf */

async function renderPdf(body, ctx) {
  const pdfjs = await loadPdfjs();
  if (ctx.closed) return;
  const data = new Uint8Array(await fetchBytes(ctx.rawUrl));
  if (ctx.closed) return;
  const loadingTask = pdfjs.getDocument({
    data,
    isEvalSupported: false,
    cMapUrl: `${VENDOR}/pdfjs/cmaps/`,
    cMapPacked: true,
    standardFontDataUrl: `${VENDOR}/pdfjs/standard_fonts/`,
    wasmUrl: `${VENDOR}/pdfjs/wasm/`,
    iccUrl: `${VENDOR}/pdfjs/iccs/`,
  });
  ctx.cleanups.push(() => { try { loadingTask.destroy(); } catch { /* ignore */ } });
  let doc;
  try {
    doc = await loadingTask.promise;
  } catch (err) {
    if (err && (err.name === "PasswordException" || err.code === 1 || err.code === 2)) {
      throw new Error("此 PDF 受密码保护，暂不能内嵌预览，请下载后打开。");
    }
    throw err;
  }
  if (ctx.closed) return;

  const total = doc.numPages;
  body.innerHTML = `
    <div class="pv-pdf-bar">
      <span class="pv-pdf-count">共 ${total} 页</span>
      <span class="pv-pdf-zoom">
        <button class="pv-icon-btn" type="button" data-pdf-zoom="-1" aria-label="缩小" title="缩小">−</button>
        <span class="pv-pdf-pct" data-pdf-pct>100%</span>
        <button class="pv-icon-btn" type="button" data-pdf-zoom="1" aria-label="放大" title="放大">+</button>
        <button class="pv-btn-text" type="button" data-pdf-fit title="恢复适应宽度">适应宽度</button>
      </span>
    </div>
    <div class="pv-pdf-scroll" tabindex="0"><div class="pv-pdf-pages"></div></div>`;
  const scroll = body.querySelector(".pv-pdf-scroll");
  const pagesEl = body.querySelector(".pv-pdf-pages");
  const pctEl = body.querySelector("[data-pdf-pct]");

  const firstPage = await doc.getPage(1);
  if (ctx.closed) return;
  const firstBase = firstPage.getViewport({ scale: 1 });
  const wrappers = [];
  for (let i = 0; i < total; i++) {
    const wrap = document.createElement("div");
    wrap.className = "pv-page";
    wrap.dataset.page = String(i + 1);
    wrap.innerHTML = `<span class="pv-page-num">${i + 1}</span>`;
    pagesEl.appendChild(wrap);
    wrappers.push(wrap);
  }

  const baseSizes = new Array(total).fill(null);
  baseSizes[0] = { width: firstBase.width, height: firstBase.height };
  const active = new Map();
  const done = new Set();
  const queued = new Set();
  let generation = 0;
  let zoom = 1;
  let observer = null;

  const availWidth = () => Math.max(160, Math.floor(scroll.clientWidth - 32));
  const layoutPlaceholders = () => {
    const width = Math.round(availWidth() * zoom);
    for (let i = 0; i < total; i++) {
      const base = baseSizes[i] || firstBase;
      wrappers[i].style.width = `${width}px`;
      wrappers[i].style.height = `${Math.max(1, Math.round(width * (base.height / base.width)))}px`;
    }
  };

  const renderOne = async (index) => {
    if (done.has(index) || queued.has(index)) return;
    const gen = generation;
    queued.add(index);
    try {
      const page = await doc.getPage(index + 1);
      const base = page.getViewport({ scale: 1 });
      baseSizes[index] = { width: base.width, height: base.height };
      if (ctx.closed || gen !== generation) return;
      const viewport = page.getViewport({ scale: (availWidth() * zoom) / base.width });
      const dpr = Math.min(window.devicePixelRatio || 1, 2.5);
      const canvas = document.createElement("canvas");
      canvas.width = Math.max(1, Math.round(viewport.width * dpr));
      canvas.height = Math.max(1, Math.round(viewport.height * dpr));
      canvas.style.width = `${Math.round(viewport.width)}px`;
      canvas.style.height = `${Math.round(viewport.height)}px`;
      const context = canvas.getContext("2d", { alpha: false });
      const task = page.render({
        canvasContext: context,
        viewport,
        transform: dpr !== 1 ? [dpr, 0, 0, dpr, 0, 0] : null,
      });
      active.set(index, task);
      await task.promise;
      active.delete(index);
      if (ctx.closed || gen !== generation) return;
      const wrap = wrappers[index];
      wrap.style.width = canvas.style.width;
      wrap.style.height = canvas.style.height;
      wrap.classList.add("is-rendered");
      wrap.replaceChildren(canvas);
      done.add(index);
    } catch (err) {
      active.delete(index);
      if (err?.name === "RenderingCancelledException" || ctx.closed || gen !== generation) return;
      const wrap = wrappers[index];
      wrap.classList.add("is-error");
      wrap.innerHTML = `<span class="pv-page-err">第 ${index + 1} 页渲染失败</span>`;
    } finally {
      if (gen === generation) queued.delete(index);
    }
  };

  const connectObserver = () => {
    observer?.disconnect();
    if (!("IntersectionObserver" in window)) {
      for (let i = 0; i < total; i++) renderOne(i);
      return;
    }
    observer = new IntersectionObserver((entries) => {
      for (const entry of entries) {
        if (!entry.isIntersecting) continue;
        const index = Number(entry.target.dataset.page) - 1;
        if (Number.isInteger(index) && index >= 0) renderOne(index);
      }
    }, { root: scroll, rootMargin: "600px 0px" });
    for (const wrap of wrappers) observer.observe(wrap);
  };

  const resetPages = () => {
    generation += 1;
    for (const task of active.values()) { try { task.cancel(); } catch { /* ignore */ } }
    active.clear();
    done.clear();
    queued.clear();
    for (const wrap of wrappers) {
      wrap.classList.remove("is-rendered", "is-error");
      wrap.replaceChildren(Object.assign(document.createElement("span"), { className: "pv-page-num", textContent: wrap.dataset.page }));
    }
    layoutPlaceholders();
    connectObserver();
  };

  const setZoom = (next) => {
    const clamped = Math.min(3, Math.max(0.5, Math.round(next * 100) / 100));
    if (clamped === zoom) return;
    zoom = clamped;
    if (pctEl) pctEl.textContent = `${Math.round(zoom * 100)}%`;
    resetPages();
  };

  body.querySelectorAll("[data-pdf-zoom]").forEach((btn) => btn.addEventListener("click", () => {
    setZoom(zoom + Number(btn.dataset.pdfZoom) * 0.15);
  }));
  body.querySelector("[data-pdf-fit]")?.addEventListener("click", () => {
    zoom = 0; // force a change even when already at 1 after clamping
    setZoom(1);
  });

  layoutPlaceholders();
  connectObserver();

  if (typeof ResizeObserver === "function") {
    let lastWidth = scroll.clientWidth;
    let resizeTimer = null;
    const resizeObserver = new ResizeObserver(() => {
      if (ctx.closed) return;
      const width = scroll.clientWidth;
      if (Math.abs(width - lastWidth) < 2) return;
      lastWidth = width;
      clearTimeout(resizeTimer);
      resizeTimer = setTimeout(() => { if (!ctx.closed) resetPages(); }, 120);
    });
    resizeObserver.observe(scroll);
    ctx.cleanups.push(() => {
      clearTimeout(resizeTimer);
      resizeObserver.disconnect();
      observer?.disconnect();
      for (const task of active.values()) { try { task.cancel(); } catch { /* ignore */ } }
    });
  } else {
    ctx.cleanups.push(() => observer?.disconnect());
  }
}

/* ------------------------------------------------------------------- docx */

const DOC_ALLOWED_TAGS = new Set([
  "p", "h1", "h2", "h3", "h4", "h5", "h6", "ul", "ol", "li", "strong", "b", "em", "i", "u", "s",
  "strike", "del", "sub", "sup", "a", "img", "br", "blockquote", "pre", "code", "hr",
  "table", "thead", "tbody", "tfoot", "tr", "td", "th", "div", "span", "figure", "figcaption",
  "dl", "dt", "dd", "center",
]);

/* Mammoth builds HTML from the document, but links and images come from the
 * file itself — walk the tree and keep only known tags and safe attributes. */
function sanitizeDocHtml(html) {
  const parsed = new DOMParser().parseFromString(String(html || ""), "text/html");
  const out = document.createElement("div");
  const copy = (source, target) => {
    for (const node of Array.from(source.childNodes)) {
      if (node.nodeType === Node.TEXT_NODE) {
        target.appendChild(document.createTextNode(node.nodeValue || ""));
        continue;
      }
      if (node.nodeType !== Node.ELEMENT_NODE) continue;
      const tag = node.tagName.toLowerCase();
      if (["script", "style", "iframe", "object", "embed", "link", "meta", "svg", "math", "form", "input", "button", "textarea", "select"].includes(tag)) continue;
      if (!DOC_ALLOWED_TAGS.has(tag)) { copy(node, target); continue; }
      if (tag === "img") {
        const src = node.getAttribute("src") || "";
        if (!/^data:image\/(?:png|jpe?g|gif|webp|bmp);base64,/i.test(src)) continue;
        const img = document.createElement("img");
        img.setAttribute("src", src);
        img.setAttribute("alt", node.getAttribute("alt") || "");
        target.appendChild(img);
        continue;
      }
      const el = document.createElement(tag);
      if (tag === "a") {
        const href = node.getAttribute("href") || "";
        if (/^(?:https?:|mailto:)/i.test(href)) {
          el.setAttribute("href", href);
          el.setAttribute("target", "_blank");
          el.setAttribute("rel", "noopener noreferrer");
        }
      } else if (tag === "td" || tag === "th") {
        for (const attr of ["colspan", "rowspan"]) {
          const value = node.getAttribute(attr);
          if (value && /^\d{1,3}$/.test(value)) el.setAttribute(attr, value);
        }
      }
      copy(node, el);
      target.appendChild(el);
    }
  };
  copy(parsed.body, out);
  return out.innerHTML;
}

async function renderDocx(body, ctx) {
  await loadScript(`${VENDOR}/mammoth.browser.min.js`);
  if (ctx.closed) return;
  const mammoth = window.mammoth;
  if (!mammoth?.convertToHtml) throw new Error("Word 解析组件不可用");
  const arrayBuffer = await fetchBytes(ctx.rawUrl);
  if (ctx.closed) return;
  const result = await mammoth.convertToHtml({ arrayBuffer });
  if (ctx.closed) return;
  const safe = sanitizeDocHtml(result?.value || "");
  if (!safe.trim()) {
    body.innerHTML = `<div class="pv-empty">文档里没有可显示的正文。</div>`;
    return;
  }
  body.innerHTML = `<article class="pv-paper markdown-body pv-docx">${safe}</article>`;
}

/* ------------------------------------------------------------------- pptx */

async function renderPptx(body, ctx) {
  await loadScript(`${VENDOR}/pptx-preview.umd.js`);
  if (ctx.closed) return;
  const lib = window.pptxPreview;
  if (!lib?.init) throw new Error("PPT 解析组件不可用");
  const buffer = await fetchBytes(ctx.rawUrl);
  if (ctx.closed) return;
  body.innerHTML = `<div class="pv-pptx" id="pv-pptx"></div>`;
  const host = body.querySelector("#pv-pptx");
  const width = Math.max(320, Math.floor(host.clientWidth || 720));
  const viewer = lib.init(host, { width, height: Math.round((width * 9) / 16) });
  ctx.cleanups.push(() => { try { viewer.destroy?.(); } catch { /* ignore */ } });
  await viewer.preview(buffer);
  if (ctx.closed) return;
  if (!host.querySelector(".pptx-preview-slide-wrapper")) {
    throw new Error("没有解析出幻灯片内容");
  }
}

/* ------------------------------------------------------------------ sheet */

async function renderSheet(body, ctx) {
  await loadScript(`${VENDOR}/xlsx.full.min.js`);
  if (ctx.closed) return;
  const XLSX = window.XLSX;
  if (!XLSX?.read) throw new Error("表格解析组件不可用");
  const buffer = await fetchBytes(ctx.rawUrl);
  if (ctx.closed) return;
  const workbook = XLSX.read(new Uint8Array(buffer), { type: "array" });
  const names = Array.isArray(workbook.SheetNames) ? workbook.SheetNames : [];
  if (!names.length) throw new Error("表格里没有工作表");
  const MAX_ROWS = 200;
  const MAX_COLS = 30;
  let activeIndex = 0;

  body.innerHTML = `
    ${names.length > 1 ? `<div class="pv-sheet-tabs" role="tablist" aria-label="工作表"></div>` : ""}
    <div class="pv-sheet-scroll" tabindex="0"><div class="pv-sheet-host"></div></div>
    <div class="pv-sheet-foot" hidden></div>`;
  const tabs = body.querySelector(".pv-sheet-tabs");
  const host = body.querySelector(".pv-sheet-host");
  const foot = body.querySelector(".pv-sheet-foot");

  const paint = () => {
    const sheet = workbook.Sheets[names[activeIndex]];
    const rows = sheet ? XLSX.utils.sheet_to_json(sheet, { header: 1, raw: false, defval: "", blankrows: false }) : [];
    const clippedRows = rows.slice(0, MAX_ROWS);
    const rawCols = clippedRows.reduce((max, row) => Math.max(max, Array.isArray(row) ? row.length : 0), 0);
    const clippedCols = rawCols > MAX_COLS;
    const colCount = Math.min(MAX_COLS, rawCols);
    const htmlRows = clippedRows.map((row, rowIndex) => {
      const cells = (Array.isArray(row) ? row : []).slice(0, MAX_COLS);
      const cellTag = rowIndex === 0 ? "th" : "td";
      const tds = cells.map((cell) => `<${cellTag}>${escapeHtml(cell == null ? "" : String(cell))}</${cellTag}>`).join("");
      const pad = `<${cellTag} class="pv-sheet-pad"></${cellTag}>`.repeat(Math.max(0, colCount - cells.length));
      return `<tr><th class="pv-sheet-rn">${rowIndex + 1}</th>${tds}${pad}</tr>`;
    }).join("");
    if (!htmlRows) {
      host.innerHTML = `<div class="pv-empty">工作表「${escapeHtml(names[activeIndex])}」是空的。</div>`;
      foot.hidden = true;
      return;
    }
    host.innerHTML = `<table class="pv-sheet-table"><tbody>${htmlRows}</tbody></table>`;
    const clipped = rows.length > MAX_ROWS || clippedCols;
    foot.hidden = !clipped;
    foot.textContent = clipped ? `仅展示前 ${MAX_ROWS} 行、${MAX_COLS} 列；完整数据请下载查看。` : "";
  };

  if (tabs) {
    tabs.innerHTML = names.map((name, index) => `<button type="button" role="tab" class="pv-sheet-tab${index === 0 ? " is-active" : ""}" data-sheet-index="${index}">${escapeHtml(name)}</button>`).join("");
    tabs.querySelectorAll("[data-sheet-index]").forEach((btn) => btn.addEventListener("click", () => {
      activeIndex = Number(btn.dataset.sheetIndex) || 0;
      tabs.querySelectorAll("[data-sheet-index]").forEach((b) => b.classList.toggle("is-active", b === btn));
      body.querySelector(".pv-sheet-scroll").scrollTop = 0;
      paint();
    }));
  }
  paint();
}

/* ------------------------------------------------------------------ media */

function renderImage(body, ctx) {
  body.innerHTML = `<div class="pv-media-wrap"><img class="pv-image" alt="${escapeAttr(ctx.name)}" src="${escapeAttr(ctx.rawUrl)}"></div>`;
  const img = body.querySelector("img");
  img.addEventListener("error", () => {
    if (ctx.closed) return;
    body.innerHTML = fallbackHTML("图片无法显示", "文件可能已损坏，或格式不受当前浏览器支持；可以下载后查看。");
  });
}

function renderAudio(body, ctx) {
  body.innerHTML = `<div class="pv-media-wrap"><audio class="pv-audio" controls preload="metadata" src="${escapeAttr(ctx.rawUrl)}"></audio></div>`;
}

function renderVideo(body, ctx) {
  body.innerHTML = `<div class="pv-media-wrap"><video class="pv-video" controls playsinline preload="metadata" src="${escapeAttr(ctx.rawUrl)}"></video></div>`;
}

/* ------------------------------------------------------------------- main */

export async function openFilePreview({ sessionId, fileId } = {}) {
  if (!sessionId || !fileId) throw new Error("缺少文件信息");
  const meta = await api.sessionFile(sessionId, fileId);
  const name = meta?.name || meta?.path || "未命名文件";
  const ext = fileExt(name);
  const kind = kindFor(ext, Boolean(meta.binary));
  const ctx = {
    meta,
    name,
    ext,
    kind,
    rawUrl: api.artifactRawUrl(sessionId, fileId),
    downloadUrl: api.artifactUrl(sessionId, fileId),
    closed: false,
    cleanups: [],
  };

  const fixedHeight = !["text", "markdown", "audio", "unsupported", "legacy"].includes(kind);
  const previewLabel = {
    markdown: "正在渲染 Markdown…",
    pdf: "正在加载 PDF…",
    docx: "正在解析 Word 文档…",
    pptx: "正在解析演示文稿…",
    sheet: "正在解析表格…",
    image: "正在加载图片…",
    audio: "正在加载音频…",
    video: "正在加载视频…",
    text: "正在读取文本…",
  }[kind] || "正在准备预览…";

  const html = `
    <div class="modal modal-preview${fixedHeight ? " is-fixed" : ""}" role="dialog" aria-modal="true" aria-label="预览 ${escapeAttr(name)}">
      <div class="modal-head pv-head">
        <div class="pv-title">
          ${fileIconHTML(name)}
          <div class="pv-heading">
            <h2>${escapeHtml(name)}</h2>
            <p>${sizeLabel(meta.size)} · file_id=${escapeHtml(meta.file_id || fileId)}</p>
          </div>
        </div>
        <span class="spacer"></span>
        <div class="pv-tools">
          ${kind === "markdown" ? `<div class="seg pv-seg" role="group" aria-label="预览方式"><button type="button" class="is-active" data-md-mode="rendered">渲染</button><button type="button" data-md-mode="raw">原文</button></div>` : ""}
          <a class="btn sm pv-download" href="${escapeAttr(ctx.downloadUrl)}" title="下载原文件">${ICONS.download}<span>下载</span></a>
          <button class="modal-close" data-close type="button" aria-label="关闭">${ICONS.close}</button>
        </div>
      </div>
      <div class="pv-body" data-kind="${kind}">${loadingHTML(previewLabel)}</div>
    </div>`;

  openModal(html, {
    onMount(root) {
      root.querySelectorAll("[data-close]").forEach((btn) => btn.addEventListener("click", () => closeModal()));
      const body = root.querySelector(".pv-body");
      const fail = (err) => {
        if (ctx.closed) return;
        const message = err?.message || String(err || "未知错误");
        body.innerHTML = fallbackHTML("无法预览这个文件", `${message} 可点击右上角“下载”后用本地应用打开。`);
      };
      const start = async () => {
        switch (kind) {
          case "markdown": return renderMarkdownPreview(body, ctx, root);
          case "text": return renderText(body, ctx);
          case "pdf": return renderPdf(body, ctx);
          case "docx": return renderDocx(body, ctx);
          case "pptx": return renderPptx(body, ctx);
          case "sheet": return renderSheet(body, ctx);
          case "image": return renderImage(body, ctx);
          case "audio": return renderAudio(body, ctx);
          case "video": return renderVideo(body, ctx);
          case "legacy": {
            const [title, hint] = LEGACY_OFFICE[ext] || ["暂不支持内嵌预览", "请下载后用本地应用打开。"];
            body.innerHTML = fallbackHTML(title, hint);
            return undefined;
          }
          default:
            body.innerHTML = fallbackHTML("暂不支持内嵌预览此格式", "请下载后用本地应用打开。");
            return undefined;
        }
      };
      Promise.resolve().then(start).catch(fail);
    },
    onClose() {
      ctx.closed = true;
      for (const cleanup of ctx.cleanups.splice(0)) {
        try { cleanup(); } catch { /* ignore */ }
      }
    },
  });
}
