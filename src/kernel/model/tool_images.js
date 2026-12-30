// Bound inline tool output before building data URLs. Keep native resolution
// for desktop coordinates. These limits are independent of user attachments.
const MAX_IMAGES = 4;
export const MAX_IMAGE_BYTES = 4 * 1024 * 1024;
const MAX_BATCH_BYTES = 8 * 1024 * 1024;
const IMAGE_TYPES = new Set(["image/png", "image/jpeg", "image/webp", "image/gif"]);

const notice = (reason) => ({ type: "text", text: `\n[图片未发送：${reason}，请勿推测画面内容。]\n` });

export function hasImage(content) {
  return Array.isArray(content) && content.some((block) => block?.type === "image");
}

export function historicalToolMessage(message) {
  if (message?.role !== "tool" || !hasImage(message.content)) return message;
  const content = message.content.map((block) => block?.type === "image"
    ? { type: "text", text: "\n[历史工具图片未保留，仅供当步观察。]" }
    : block);
  return { ...message, content };
}

/** Last resort for a screenshot batch that cannot fit even after compaction.
 * User attachments are never silently discarded to make a request fit. */
export function omitToolImages(messages) {
  return messages.map((message) => {
    if (message.role !== "tool" || !hasImage(message.content)) return message;
    const content = message.content.map((block) => block?.type === "image"
      ? notice("超过模型上下文预算") : block);
    return { ...message, content };
  });
}

/** Old sessions can still contain inline screenshots. Do not replay those
 * across later assistant turns or let them consume the current image budget. */
export function* inputMessages(request, model) {
  const messages = Array.isArray(request.messages) ? request.messages : [];
  const lastAssistant = messages.findLastIndex((m) => m?.role === "assistant");
  const filter = createImageFilter(model);
  for (let i = 0; i < messages.length; i++) {
    const message = messages[i];
    if (message && typeof message === "object") {
      yield i < lastAssistant && message.role === "tool" ? historicalToolMessage(message) : filter(message);
    }
  }
}

/** One budget per tool batch or outgoing request. Never mutate history. */
export function createImageFilter(model, { staging = false } = {}) {
  const input = model?.input ?? model?.modalities?.input;
  const vision = Array.isArray(input) && input.some((type) => type === "image" || String(type).startsWith("image/"));
  const seen = new Map();
  let bytes = 0;
  return (message) => {
    const tool = message?.role === "tool";
    if (!tool && message?.role !== "user") return message;
    if (!hasImage(message.content)) return message;
    const content = message.content.map((block) => {
      if (block?.type !== "image") return block;
      // Preserve legacy user uploads for models without modality metadata.
      if (!staging && !vision && (tool || Array.isArray(input))) return notice("当前模型未声明视觉输入能力");
      if (!tool) return block;
      const mimeType = String(block.mimeType || block.mediaType || "image/png").toLowerCase();
      const data = block.data;
      if (!IMAGE_TYPES.has(mimeType) || typeof data !== "string" || !data.length) return notice("缺少数据或格式不支持");
      const size = Buffer.byteLength(data, "base64");
      if (size > MAX_IMAGE_BYTES) return notice("单张图片超过 4 MiB");
      if (seen.has(data)) return { type: "text", text: `\n[重复图片，参见工具调用 ${seen.get(data)} 的画面。]\n` };
      if (seen.size >= MAX_IMAGES || bytes + size > MAX_BATCH_BYTES) return notice("超过本次图片预算");
      const remainder = data.length % 4;
      if (remainder === 1 || (remainder && data.endsWith("=")) || !/^[A-Za-z0-9+/]+={0,2}$/.test(data)) {
        return notice("无效的 Base64 数据");
      }
      bytes += size;
      seen.set(data, message.toolCallId);
      const dimensions = block.width > 0 && block.height > 0 ? { width: block.width, height: block.height } : {};
      return { type: "image", mimeType, data, ...dimensions };
    });
    return { ...message, content };
  };
}
