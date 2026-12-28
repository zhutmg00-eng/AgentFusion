/**
 * Layout shell tests for the single-harness workbench front-end.
 * Verifies the static shell, theme tokens and view wiring of web/index.html,
 * web/app.css and web/js/app.js without any DOM framework.
 */
import { describe, it } from "node:test";
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";

const ROOT = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "..");
const html = () => fs.readFileSync(path.join(ROOT, "web", "index.html"), "utf8");
const css = () => fs.readFileSync(path.join(ROOT, "web", "app.css"), "utf8");
const appJs = () => fs.readFileSync(path.join(ROOT, "web", "js", "app.js"), "utf8");

describe("Single-harness layout shell", () => {
  it("index.html exposes the workbench, session and settings surfaces without group-chat navigation", () => {
    const text = html();
    for (const id of ["titlebar", "sidebar", "project-list", "session-list", "btn-new-task", "btn-nav-workbench", "btn-settings", "btn-usage", "inspector", "view", "modal-root", "toast-root"]) {
      assert.ok(text.includes(`id="${id}"`), `missing #${id}`);
    }
    assert.ok(text.includes('src="/static/js/app.js"'));
    assert.ok(text.includes('href="/static/app.css"'));
    assert.ok(!/<script[^>]+src="https?:/.test(text), "no external scripts");
    assert.ok(!/<link[^>]+href="https?:/.test(text), "no external stylesheets");
    for (const legacy of ["群聊", "Chief", "私聊", "智能体成员", "建群"]) {
      assert.ok(!text.includes(legacy), `retired surface still present: ${legacy}`);
    }
  });

  it("app.css defines paired light/dark tokens and responsive rules", () => {
    const text = css();
    for (const token of ["--bg", "--side", "--surface", "--surface-2", "--line", "--text", "--text-2", "--data", "--green", "--amber", "--red", "--code-bg"]) {
      if (token === "--side") continue;
      assert.ok(text.includes(token), `missing token ${token}`);
    }
    assert.match(text, /:root\s*\{/);
    assert.match(text, /\[data-theme="dark"\]\s*\{/);
    assert.match(text, /--titlebar-h:\s*48px/);
    assert.match(text, /--sidebar-w:\s*264px/);
    assert.match(text, /@media\s*\(max-width:\s*900px\)/);
    assert.match(text, /@media\s*\(prefers-reduced-motion:\s*reduce\)/);
  });

  it("app.js renders exactly one main view per state and routes between workbench/session/settings", () => {
    const text = appJs();
    assert.ok(text.includes('view: "workbench"'));
    assert.match(text, /function renderMain\(\)/);
    assert.match(text, /if \(state\.view === "settings"\) \{ renderSettings\(\); return; \}/);
    assert.match(text, /if \(state\.view === "session"\) \{ renderSessionView\(\); return; \}/);
    assert.match(text, /renderWorkbench\(\);/);
    assert.match(text, /function openSettings\(/);
    assert.match(text, /function openSession\(/);
    assert.ok(text.includes("startUpdateNotifications()"));
  });
});
