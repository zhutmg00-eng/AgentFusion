import crypto from "node:crypto";
import path from "node:path";

/**
 * AF01: User image attachments (paste screenshots / drag-drop PNG & JPEG).
 *
 * Pure-JS header inspection and payload/pixel validation (no third-party native
 * image decoder dependency). Enforces strict decoded pixel limits to prevent
 * decompression bombs and keeps request bodies bounded.
 */

export const MAX_USER_IMAGES = 4;
export const MAX_USER_IMAGE_BYTES = 4 * 1024 * 1024; // 4 MiB raw per image
export const MAX_USER_IMAGES_TOTAL_BYTES = 6 * 1024 * 1024; // 6 MiB raw total (~8 MiB base64)
export const MAX_IMAGE_WIDTH = 8192;
export const MAX_IMAGE_HEIGHT = 8192;
export const MAX_IMAGE_PIXELS = 25_000_000; // 25 megapixels max decoded pixels
export const ALLOWED_USER_IMAGE_MIMES = new Set(["image/png", "image/jpeg"]);

const PNG_MAGIC = Buffer.from([0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a]);

function imageError(message, status = 400, extra = {}) {
  return Object.assign(new Error(message), { status, ...extra });
}

/**
 * Inspect PNG or JPEG buffer magic bytes and header dimensions without full
 * pixel decoding.
 * @param {Buffer} buffer
 * @returns {{ mimeType: "image/png"|"image/jpeg", width: number, height: number, pixels: number }}
 */
export function inspectImageBuffer(buffer) {
  if (!Buffer.isBuffer(buffer) || buffer.length < 16) {
    throw imageError("图片数据无效或已损坏，仅支持 PNG 或 JPEG 格式", 400, { code: "INVALID_IMAGE" });
  }

  // PNG: 8-byte signature + length(4) + "IHDR"(4) + width(4) + height(4)
  if (buffer.length >= 24 && buffer.subarray(0, 8).equals(PNG_MAGIC)) {
    const chunkType = buffer.toString("ascii", 12, 16);
    if (chunkType !== "IHDR") {
      throw imageError("PNG 图片头损坏（缺少 IHDR）", 400, { code: "INVALID_IMAGE" });
    }
    const width = buffer.readUInt32BE(16);
    const height = buffer.readUInt32BE(20);
    return validateDimensions("image/png", width, height);
  }

  // JPEG: SOI (FF D8), then scan segments until SOF0..SOF15 (excluding DHT=C4, JPG=C8, DAC=CC)
  if (buffer[0] === 0xff && buffer[1] === 0xd8) {
    const dims = parseJpegDimensions(buffer);
    if (!dims) {
      throw imageError("JPEG 图片头无效或已截断", 400, { code: "INVALID_IMAGE" });
    }
    return validateDimensions("image/jpeg", dims.width, dims.height);
  }

  throw imageError("仅支持 PNG 或 JPEG 图片格式", 400, { code: "UNSUPPORTED_IMAGE_FORMAT" });
}

/**
 * Parse width & height from a JPEG byte buffer (returns null if not found).
 * Reusable by context token estimation as well.
 * @param {Buffer} buffer
 * @returns {{ width: number, height: number } | null}
 */
export function parseJpegDimensions(buffer) {
  if (!Buffer.isBuffer(buffer) || buffer.length < 4 || buffer[0] !== 0xff || buffer[1] !== 0xd8) {
    return null;
  }
  let offset = 2;
  while (offset < buffer.length) {
    // Skip fill bytes before marker
    while (offset < buffer.length && buffer[offset] !== 0xff) offset += 1;
    while (offset < buffer.length && buffer[offset] === 0xff) offset += 1;
    if (offset >= buffer.length) break;

    const marker = buffer[offset];
    offset += 1;

    // Standalone markers without payload (RST0..RST7, SOI, EOI, TEM)
    if (marker === 0xd8 || marker === 0xd9 || marker === 0x01 || (marker >= 0xd0 && marker <= 0xd7)) {
      if (marker === 0xd9) break; // EOI
      continue;
    }
    // Start of Scan (SOS): compressed entropy data follows; SOF should precede SOS
    if (marker === 0xda) break;

    if (offset + 2 > buffer.length) break;
    const segLen = buffer.readUInt16BE(offset);
    if (segLen < 2 || offset + segLen > buffer.length) break;

    const isSof = (
      (marker >= 0xc0 && marker <= 0xc3) ||
      (marker >= 0xc5 && marker <= 0xc7) ||
      (marker >= 0xc9 && marker <= 0xcb) ||
      (marker >= 0xcd && marker <= 0xcf)
    );
    if (isSof) {
      if (segLen < 7 || offset + 7 > buffer.length) return null;
      const height = buffer.readUInt16BE(offset + 3);
      const width = buffer.readUInt16BE(offset + 5);
      return { width, height };
    }

    offset += segLen;
  }
  return null;
}

function validateDimensions(mimeType, width, height) {
  if (!Number.isFinite(width) || !Number.isFinite(height) || width <= 0 || height <= 0) {
    throw imageError("图片尺寸无效", 400, { code: "INVALID_IMAGE_DIMENSIONS" });
  }
  const pixels = width * height;
  if (width > MAX_IMAGE_WIDTH || height > MAX_IMAGE_HEIGHT || pixels > MAX_IMAGE_PIXELS) {
    throw imageError(
      `图片像素尺寸过大（${width}×${height}，上限 ${MAX_IMAGE_WIDTH}×${MAX_IMAGE_HEIGHT} 且不超过 ${Math.round(MAX_IMAGE_PIXELS / 1_000_000)}M 像素）`,
      413,
      { code: "IMAGE_PIXELS_TOO_LARGE", width, height, max_pixels: MAX_IMAGE_PIXELS },
    );
  }
  return { mimeType, width, height, pixels };
}

function sanitizeImageFilename(rawName, mimeType, index) {
  const ext = mimeType === "image/jpeg" ? ".jpg" : ".png";
  const base = typeof rawName === "string"
    ? path.basename(rawName.trim()).replace(/[\\/\u0000-\u001f:*?"<>|]/g, "_")
    : "";
  const cleaned = base.replace(/^\.+/, "").slice(0, 120);
  if (!cleaned) return `screenshot-${index + 1}${ext}`;
  const lower = cleaned.toLowerCase();
  if (mimeType === "image/png" && lower.endsWith(".png")) return cleaned;
  if (mimeType === "image/jpeg" && (lower.endsWith(".jpg") || lower.endsWith(".jpeg"))) return cleaned;
  const stem = cleaned.replace(/\.[^.]+$/, "") || `screenshot-${index + 1}`;
  return `${stem.slice(0, 110)}${ext}`;
}

/**
 * Decode and validate an incoming `images` array from HTTP JSON body.
 * Accepts `{ name?, mime_type?, data_base64 }` (also accepts `data` alias or data-URL prefix).
 * @param {unknown} rawImages
 * @returns {Array<{name:string,mimeType:"image/png"|"image/jpeg",buffer:Buffer,base64:string,bytes:number,width:number,height:number,sha256:string}>}
 */
export function validateUserImages(rawImages) {
  if (rawImages === undefined || rawImages === null) return [];
  if (!Array.isArray(rawImages)) {
    throw imageError("images 必须是数组", 400, { code: "INVALID_IMAGES" });
  }
  if (rawImages.length > MAX_USER_IMAGES) {
    throw imageError(`单条消息最多附加 ${MAX_USER_IMAGES} 张图片`, 400, { code: "TOO_MANY_IMAGES" });
  }

  const out = [];
  let totalBytes = 0;

  for (let i = 0; i < rawImages.length; i++) {
    const item = rawImages[i];
    if (!item || typeof item !== "object") {
      throw imageError(`第 ${i + 1} 张图片格式无效`, 400, { code: "INVALID_IMAGE" });
    }
    let rawData = typeof item.data_base64 === "string"
      ? item.data_base64
      : (typeof item.data === "string" ? item.data : "");
    rawData = rawData.trim();
    const dataUrlMatch = rawData.match(/^data:([^;]+);base64,(.+)$/is);
    if (dataUrlMatch) rawData = dataUrlMatch[2].trim();
    const cleaned = rawData.replace(/\s+/g, "");
    if (!cleaned) {
      throw imageError(`第 ${i + 1} 张图片缺少数据`, 400, { code: "INVALID_IMAGE" });
    }
    if (cleaned.length % 4 === 1 || !/^[A-Za-z0-9+/]+={0,2}$/.test(cleaned)) {
      throw imageError(`第 ${i + 1} 张图片的 Base64 数据无效`, 400, { code: "INVALID_IMAGE" });
    }
    // Quick pre-decode upper bound check before allocating Buffer
    const estimatedBytes = Math.floor((cleaned.length * 3) / 4);
    if (estimatedBytes > MAX_USER_IMAGE_BYTES + 4) {
      throw imageError(
        `单张图片超过 ${Math.round(MAX_USER_IMAGE_BYTES / 1024 / 1024)} MB 限制`,
        413,
        { code: "IMAGE_TOO_LARGE" },
      );
    }

    const buffer = Buffer.from(cleaned, "base64");
    if (!buffer.length) {
      throw imageError(`第 ${i + 1} 张图片为空`, 400, { code: "INVALID_IMAGE" });
    }
    if (buffer.length > MAX_USER_IMAGE_BYTES) {
      throw imageError(
        `单张图片超过 ${Math.round(MAX_USER_IMAGE_BYTES / 1024 / 1024)} MB 限制`,
        413,
        { code: "IMAGE_TOO_LARGE" },
      );
    }
    totalBytes += buffer.length;
    if (totalBytes > MAX_USER_IMAGES_TOTAL_BYTES) {
      throw imageError(
        `图片总大小超过 ${Math.round(MAX_USER_IMAGES_TOTAL_BYTES / 1024 / 1024)} MB 限制`,
        413,
        { code: "IMAGES_TOTAL_TOO_LARGE" },
      );
    }

    const info = inspectImageBuffer(buffer);
    const declaredMime = String(item.mime_type || item.mimeType || "").trim().toLowerCase();
    if (declaredMime && declaredMime !== "image/jpg" && ALLOWED_USER_IMAGE_MIMES.has(declaredMime) && declaredMime !== info.mimeType) {
      throw imageError(`图片声明类型（${declaredMime}）与实际内容（${info.mimeType}）不符`, 400, { code: "IMAGE_MIME_MISMATCH" });
    }
    if (declaredMime && declaredMime !== "image/jpg" && !ALLOWED_USER_IMAGE_MIMES.has(declaredMime)) {
      throw imageError("仅支持 PNG 或 JPEG 图片格式", 400, { code: "UNSUPPORTED_IMAGE_FORMAT" });
    }

    const sha256 = crypto.createHash("sha256").update(buffer).digest("hex");
    out.push({
      name: sanitizeImageFilename(item.name, info.mimeType, i),
      mimeType: info.mimeType,
      buffer,
      base64: buffer.toString("base64"),
      bytes: buffer.length,
      width: info.width,
      height: info.height,
      sha256,
    });
  }

  return out;
}

/**
 * Determine whether a model object declares vision/image input capability.
 * Mirrors `src/kernel/model/tool_images.js` semantics.
 * @param {any} model
 * @returns {boolean | null} true if vision supported, false if text-only, null if unknown
 */
export function modelSupportsVision(model) {
  if (!model || typeof model !== "object") return null;
  const input = model.input ?? model.modalities?.input;
  if (!Array.isArray(input) || input.length === 0) return null;
  return input.some((t) => {
    const s = String(t || "").toLowerCase();
    return s === "image" || s === "vision" || s.startsWith("image/");
  });
}
