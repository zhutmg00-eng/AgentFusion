/**
 * 产物收录规则（docs/product-update/02-artifacts.md §02「收录规则」）。
 *
 * 纯决策逻辑：不读文件、不查库、不调用模型。manager 先把会话文件、字节与归属
 * 准备好，再交给这里的三个判断：
 *   ① 有交付动作 —— 主代理保存时明确标注交付，或用户在会话里「加入项目产物」；
 *      仅在答复里自称完成、粘贴路径、创建文件都不触发。
 *   ② 有可用内容 —— 文件属于该会话、来源可追溯、非空可读，能解析的格式验证解析，
 *      纯文本排除空白与占位内容。
 *   ③ 有明确归属 —— 绑定稳定项目 ID；没有项目时留在对话内等待「归入项目」，
 *      不自动创建「未分类」项目。
 */

/** 交付动作：主代理在 task_file_save 上明确标注为最终交付。 */
export const DELIVER_ACTION_AGENT = "agent_marked";
/** 交付动作：用户在会话中手动「加入项目产物」。 */
export const DELIVER_ACTION_USER = "user_added";

/** 会话内文件的默认不收录类别（02/02 表格：输入、草稿、截图、构建日志）。 */
export const EXCLUDED_KINDS = Object.freeze(["input", "screenshot", "build_log", "draft"]);
const EXCLUDED = new Set(EXCLUDED_KINDS);

/* ------------------------------------------------------------------ 分类 */

const TEXT_EXTS = new Set([
  ".md", ".markdown", ".txt", ".log", ".csv",
]);
const CODE_EXTS = new Set([
  ".js", ".mjs", ".ts", ".tsx", ".jsx", ".json", ".yml", ".yaml", ".toml",
  ".ini", ".cfg", ".sh", ".ps1", ".bat", ".html", ".css", ".xml", ".svg", ".py",
]);
const IMAGE_EXTS = new Set([".png", ".jpg", ".jpeg", ".gif", ".webp", ".bmp", ".avif"]);
const TABLE_EXTS = new Set([".xlsx", ".xls", ".csv"]);
const DOC_EXTS = new Set([".docx", ".pptx", ".pdf"]);
const ARCHIVE_EXTS = new Set([".zip", ".tar", ".gz", ".7z", ".rar"]);
const EXECUTABLE_EXTS = new Set([".exe", ".dll", ".msi", ".apk", ".jar"]);

/**
 * 给产物页用的类型标签。只描述「怎么预览」，不猜测文件重要性
 * （收录与否由三道判断决定，不由扩展名决定）。
 */
export function typeLabelOf(ext) {
  if (IMAGE_EXTS.has(ext)) return "image";
  if (TABLE_EXTS.has(ext)) return "table";
  if (DOC_EXTS.has(ext)) return "document";
  if (CODE_EXTS.has(ext)) return "code";
  if (TEXT_EXTS.has(ext)) return "text";
  if (ARCHIVE_EXTS.has(ext)) return "archive";
  if (EXECUTABLE_EXTS.has(ext)) return "executable";
  return "file";
}

/** 文件格式决定校验方式：能解析的格式验证解析，其余只验证非空。 */
function formatOf(ext) {
  if (ext === ".json") return "json";
  if (TEXT_EXTS.has(ext) || CODE_EXTS.has(ext)) return "text";
  if (IMAGE_EXTS.has(ext)) return "image";
  if (ext === ".pdf") return "pdf";
  if (DOC_EXTS.has(ext) || ARCHIVE_EXTS.has(ext) || TABLE_EXTS.has(ext)) return "zipc";
  if (EXECUTABLE_EXTS.has(ext)) return "exe";
  return "binary";
}

/**
 * 会话文件类别。input/draft/screenshot/build_log 默认不收录：
 * 代理标注交付时直接拒绝，只有用户明确「加入项目产物」并过校验才展示。
 */
export function classifySessionFile({ path, tags = [] } = {}) {
  const rel = String(path || "");
  const name = rel.split("/").pop() || rel;
  const base = name.toLowerCase();
  const tagSet = new Set((Array.isArray(tags) ? tags : []).map((t) => String(t).toLowerCase()));
  let kind = "deliverable";
  if (rel.startsWith("inputs/") || tagSet.has("input")) kind = "input";
  else if (/(截图|截屏|screenshot|screen[_-]?shot|capture)/i.test(name)) kind = "screenshot";
  else if (/(草稿|draft)/i.test(name) || tagSet.has("draft")) kind = "draft";
  else if (/\.log$/i.test(base) && /(^|[-_.])(build|编译|构建)([-_.]|$)/i.test(base)) kind = "build_log";
  else if (/^(build|编译|构建)[-_.]?(log|日志)/i.test(base)) kind = "build_log";
  const dot = base.lastIndexOf(".");
  const ext = dot >= 0 ? base.slice(dot) : "";
  return { kind, ext, format: formatOf(ext), name };
}

/* -------------------------------------------------------------- 内容校验 */

/** 纯文本的占位内容：全文只剩这些词时不视为可用成果。 */
const PLACEHOLDER_PATTERNS = [
  /^(?:todo|tbd|wip|draft|占位|待补充|待填写|待定|内容待定|placeholder|lorem ipsum|sample text)[。.,，\s]*$/i,
  /^(?:无|空|none|n\/a|nothing|空文件|暂无内容)[。.,，\s]*$/i,
];

/** 常见二进制格式的前几个魔数（只做低成本核验，不做完整解析）。 */
function magicOk(format, bytes) {
  const head = bytes.subarray(0, 12);
  const startsWith = (...list) => list.every((byte, i) => head[i] === byte);
  switch (format) {
    case "image":
      return (
        startsWith(0x89, 0x50, 0x4e, 0x47) // png
        || startsWith(0xff, 0xd8, 0xff) // jpeg
        || startsWith(0x47, 0x49, 0x46) // gif
        || startsWith(0x42, 0x4d) // bmp
        || (startsWith(0x52, 0x49, 0x46, 0x46) && head[8] === 0x57 && head[9] === 0x45) // webp
      );
    case "pdf":
      return startsWith(0x25, 0x50, 0x44, 0x46); // %PDF
    case "zipc":
      return startsWith(0x50, 0x4b, 0x03, 0x04) || startsWith(0x50, 0x4b, 0x05, 0x06); // zip 容器
    case "exe":
      return startsWith(0x4d, 0x5a); // MZ
    default:
      return true;
  }
}

/**
 * ② 可用内容校验。bytes 缺失时由调用方先报「不可读取」，这里只处理读到的字节。
 * @returns {{ok:true}|{ok:false,reason:string}}
 */
export function validateContent({ format, bytes }) {
  if (!bytes || !bytes.length) return { ok: false, reason: "内容为空，无法收录为成果" };
  if (format === "text") {
    const text = bytes.toString("utf8").trim();
    if (!text) return { ok: false, reason: "纯文本内容为空白，不收录" };
    if (PLACEHOLDER_PATTERNS.some((pattern) => pattern.test(text))) {
      return { ok: false, reason: "纯文本内容是占位说明，不收录" };
    }
    return { ok: true };
  }
  if (format === "json") {
    const text = bytes.toString("utf8").trim();
    if (!text) return { ok: false, reason: "JSON 文件内容为空白，不收录" };
    try {
      const value = JSON.parse(text);
      if (value === null || typeof value !== "object") {
        return { ok: false, reason: "JSON 内容不是对象或数组，校验不通过" };
      }
      return { ok: true };
    } catch {
      return { ok: false, reason: "JSON 解析失败，校验不通过" };
    }
  }
  if (!magicOk(format, bytes)) {
    return { ok: false, reason: "文件头与扩展名不符，校验不通过" };
  }
  return { ok: true };
}

/* ------------------------------------------------------------ 三道判断 */

/**
 * 收录三道判断。输入由调用方准备（会话文件记录、字节、归属），输出只有通过与
 * 拒绝 + 拒绝阶段，不产生任何副作用。
 *
 * @param {{action?:string, actor?:string, kind?:string, format?:string,
 *          bytes?:Buffer|null, sessionFile?:object|null, projectId?:string|null,
 *          sourceTraceable?:boolean}} input
 * @returns {{ok:true, unassigned?:boolean}|{ok:false, stage:"action"|"content"|"ownership", reason:string}}
 */
export function evaluateAdmission(input = {}) {
  const { action, actor, kind, format } = input;
  const bytes = input.bytes === undefined ? null : input.bytes;
  const sessionFile = input.sessionFile === undefined ? null : input.sessionFile;
  const projectId = input.projectId === undefined ? null : input.projectId;
  const sourceTraceable = input.sourceTraceable !== false;

  /* ① 有交付动作 */
  if (action !== DELIVER_ACTION_AGENT && action !== DELIVER_ACTION_USER) {
    return {
      ok: false,
      stage: "action",
      reason: "没有明确的交付动作：自称完成、粘贴路径或创建文件都不触发收录",
    };
  }
  // 上传资料、草稿、截图、构建日志默认不收录；只有用户明确指定才可能进入。
  if (action === DELIVER_ACTION_AGENT && EXCLUDED.has(kind)) {
    return {
      ok: false,
      stage: "action",
      reason: "上传资料、草稿、截图与构建日志默认不收录；请在会话中由用户手动加入",
    };
  }

  /* ② 有可用内容 */
  if (!sessionFile) {
    return {
      ok: false,
      stage: "content",
      reason: "文件不属于该会话，来源不可追溯",
    };
  }
  if (!sourceTraceable) {
    return { ok: false, stage: "content", reason: "来源会话与文件无法对应，校验不通过" };
  }
  const check = validateContent({ format, bytes });
  if (!check.ok) return { ok: false, stage: "content", reason: check.reason };

  /* ③ 有明确归属：绑定项目进入全局视图；没有项目留在对话内等待归入。 */
  if (!projectId) return { ok: true, unassigned: true };
  return { ok: true };
}
