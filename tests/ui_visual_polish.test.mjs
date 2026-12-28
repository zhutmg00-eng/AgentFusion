/**
 * Visual polish tests: every class emitted by web/js/app.js for the core
 * surfaces must be styled in web/app.css, and the design tokens must be paired
 * for light and dark themes.
 */
import { describe, it } from "node:test";
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";

const ROOT = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "..");
const css = () => fs.readFileSync(path.join(ROOT, "web", "app.css"), "utf8");
const appJs = () => fs.readFileSync(path.join(ROOT, "web", "js", "app.js"), "utf8");

describe("Workbench visual system", () => {
  it("styles every core surface used by the app", () => {
    const text = css();
    const required = [
      ".app-header", ".sidebar", ".session-list", ".project-list", ".workbench", ".composer-card",
      ".preset-row", ".preset-card", ".task-grid", ".task-card", ".session-view", ".session-head",
      ".transcript", ".msg-user", ".msg-assistant", ".tool-row", ".subrun-card", ".subrun-head",
      ".subrun-activity", ".approval-card", ".session-composer", ".inspector", ".file-item",
      ".settings-layout", ".settings-nav", ".set-card", ".set-row", ".seg", ".modal-backdrop",
      ".toast", ".think-panel", ".code-block", ".markdown-body", ".chip", ".state-dot",
    ];
    for (const cls of required) {
      assert.ok(text.includes(cls), `app.css must style ${cls}`);
    }
  });

  it("defines paired dark-theme tokens for every light surface token used", () => {
    const text = css();
    const darkBlock = text.slice(text.indexOf('[data-theme="dark"] {'));
    const dark = darkBlock.slice(0, darkBlock.indexOf("\n}"));
    for (const token of ["--bg", "--bg-side", "--surface", "--surface-2", "--text", "--text-2", "--data", "--line", "--green", "--amber", "--red", "--code-bg"]) {
      assert.ok(dark.includes(`${token}:`), `dark theme missing ${token}`);
    }
  });

  it("app shell uses tokens rather than raw colors for core surfaces", () => {
    const text = css();
    const shell = text.slice(text.indexOf(".app-header {"), text.indexOf("/* ------------------------------------------------------------------- main */"));
    assert.ok(shell.includes("var(--surface)"));
    assert.ok(shell.includes("var(--line)"));
    assert.ok(shell.includes("var(--text"));
    assert.ok(!/#[0-9a-fA-F]{6}/.test(shell), "shell CSS should rely on theme tokens");
  });

  it("keeps markdown and thinking helpers compatible with the new transcript", () => {
    const text = appJs();
    assert.ok(text.includes('from "./markdown.js"'));
    assert.ok(text.includes('from "./thinking.js"'));
    assert.ok(text.includes("bindThinkingPanels(inner)"));
    assert.ok(text.includes("bindFencedCodeCopy(inner)"));
  });
});
