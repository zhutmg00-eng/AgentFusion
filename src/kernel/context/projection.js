import { estimateMessageTokens, estimateTokens } from "./budget.js";
import { hasImage, inputMessages } from "../model/tool_images.js";

const EVIDENCE = /(?:error|failed|failure|exception|exit code|assertion|artifact|spooled|失败|错误|异常|退出码|完整输出|已保存)/i;

/** Keep the command/header, diagnostic lines and final status. Never edit the store. */
export function previewEvidence(text, chars) {
  if (text.length <= chars) return text;
  const marker = "\n…[已省略部分输出]…\n";
  if (chars <= marker.length) return text.slice(0, chars - 1) + "…";
  const room = chars - marker.length;
  const edge = Math.floor(room / 3);
  let evidence = "";
  for (const match of text.matchAll(/[^\r\n]+/g)) {
    if (match.index < edge || match.index >= text.length - edge || !EVIDENCE.test(match[0])) continue;
    evidence += match[0].slice(0, edge - evidence.length) + "\n";
    if (evidence.length >= edge) break;
  }
  const head = Math.floor((room - evidence.length) / 2);
  return text.slice(0, head) + marker + evidence + text.slice(text.length - (room - evidence.length - head));
}

function limitToolText(message, tokens) {
  const blocks = typeof message.content === "string"
    ? [{ type: "text", text: message.content }] : message.content;
  if (!Array.isArray(blocks)) return message;
  const text = blocks.filter((b) => b?.type === "text").map((b) => b.text).join("\n");
  if (text.length <= tokens || estimateTokens(text) <= tokens) return message;
  // One code unit costs at most one token. Keep more of ASCII-heavy logs.
  let preview = previewEvidence(text, tokens * 4);
  if (estimateTokens(preview) > tokens) preview = previewEvidence(text, tokens);
  const content = [{ type: "text", text: preview }, ...blocks.filter((b) => b?.type !== "text")];
  return { ...message, content };
}

/** Use the adapters' image policy before measuring. A stable per-result limit
 * prevents a single log from repeatedly displacing the cached prompt prefix. */
export function projectMessages(messages, model, historyBudget) {
  const cap = Math.max(32, Math.floor(historyBudget / 4));
  let view = messages;
  if (messages.some((m) => hasImage(m?.content))) view = [...inputMessages({ messages }, model)];
  for (let i = 0; i < view.length; i++) {
    if (view[i]?.role !== "tool") continue;
    const limited = limitToolText(view[i], cap);
    if (limited === view[i]) continue;
    if (view === messages) view = messages.slice();
    view[i] = limited;
  }
  return view;
}

/** Reclaim old results first. The latest batch retains its images, IDs and
 * error flags. Stop as soon as the request has sufficient headroom. */
export function pruneToolHistory(messages, targetSavings, emergency) {
  const lastAssistant = messages.findLastIndex((m) => m.role === "assistant");
  let view = messages;
  for (let i = 0; i < view.length && targetSavings > 0; i++) {
    const message = view[i];
    if (message.role !== "tool" || (!emergency && i > lastAssistant)) continue;
    const limited = limitToolText(message, emergency ? 64 : 256);
    if (limited === message) continue;
    if (view === messages) view = messages.slice();
    targetSavings -= estimateMessageTokens(message) - estimateMessageTokens(limited);
    view[i] = limited;
  }
  return view;
}
