import { describe, it } from "node:test";
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";

import { ICONS, escapeHtml, escapeAttr } from "../web/js/ui.js";

const __dirname = path.dirname(fileURLToPath(import.meta.url));
const ROOT = path.resolve(__dirname, "..");
const EMOJI_RX = /\p{Extended_Pictographic}/u;

function walk(dir) {
  const out = [];
  for (const entry of fs.readdirSync(dir, { withFileTypes: true })) {
    const full = path.join(dir, entry.name);
    if (entry.isDirectory()) out.push(...walk(full));
    else if (/\.(html|css|js|mjs|svg)$/i.test(entry.name)) out.push(full);
  }
  return out;
}

describe("Zero-Emoji Frontend & Geometric SVG Iconography", () => {
  it("contains zero emojis across all web/ assets and desktop/splash.html", () => {
    const files = [...walk(path.join(ROOT, "web")), path.join(ROOT, "desktop", "splash.html")];
    const violations = [];
    for (const file of files) {
      const text = fs.readFileSync(file, "utf8");
      const lines = text.split(/\r?\n/);
      lines.forEach((line, idx) => {
        const m = line.match(EMOJI_RX);
        if (m) {
          violations.push(`${path.relative(ROOT, file)}:${idx + 1} (${m[0]})`);
        }
      });
    }
    assert.deepEqual(violations, [], `Found unexpected emojis:\n${violations.join("\n")}`);
  });

  it("ships geometric SVG icons in ui.js and escapes user text without emojis", () => {
    const entries = Object.entries(ICONS);
    assert.ok(entries.length >= 30, "the shared icon set should cover the harness UI");
    for (const [name, svg] of entries) {
      assert.match(svg, /^<svg\b/i, `ICONS.${name} must be inline SVG`);
      assert.match(svg, /viewBox="0 0 20 20"/);
      assert.equal(EMOJI_RX.test(svg), false, `ICONS.${name} must not contain emojis`);
    }
    assert.equal(escapeHtml(`<img src=x onerror="alert(1)">`), "&lt;img src=x onerror=&quot;alert(1)&quot;&gt;");
    assert.equal(escapeAttr("a\nb"), "a b");

    const html = fs.readFileSync(path.join(ROOT, "web", "index.html"), "utf8");
    assert.match(html, /class="brand-mark"/);
    assert.match(html, /<svg\b/);
  });

  it("ships the single-harness workbench styles with dark theme, responsive layout and reduced-motion support", () => {
    const css = fs.readFileSync(path.join(ROOT, "web", "app.css"), "utf8");
    assert.match(css, /\[data-theme="dark"\]\s*\{/);
    assert.match(css, /prefers-reduced-motion:\s*reduce/);
    assert.match(css, /@media\s*\(max-width:\s*900px\)/);
    assert.match(css, /@media\s*\(max-width:\s*620px\)/);
    assert.match(css, /\.subrun-card\s*\{/);
    assert.match(css, /\.preset-card\s*\{/);
    assert.match(css, /\.tool-row\s*\{/);
    assert.match(css, /\.approval-card\s*\{/);
    assert.doesNotMatch(css, /\.room-skeleton-row/);

    const html = fs.readFileSync(path.join(ROOT, "web", "index.html"), "utf8");
    for (const id of ["btn-new-task", "btn-nav-workbench", "project-list", "session-list", "btn-settings", "inspector"]) {
      assert.ok(html.includes(`id="${id}"`), `index.html should keep the single-harness control #${id}`);
    }
    assert.doesNotMatch(html, /群聊|Chief|私聊|智能体成员/);
    assert.ok(html.includes('src="/static/js/app.js"'));
    assert.ok(!/https?:\/\//.test(html), "index.html should not load external CDN assets");
  });
});
