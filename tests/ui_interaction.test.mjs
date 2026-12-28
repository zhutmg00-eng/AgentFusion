/**
 * Interaction tests for the single-harness front-end (approvals, settings tabs,
 * project management, theme and shortcuts). Static + API-client contract level.
 */
import { describe, it } from "node:test";
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";
import { api } from "../web/js/api.js";

const ROOT = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "..");
const appJs = () => fs.readFileSync(path.join(ROOT, "web", "js", "app.js"), "utf8");

describe("Single-harness interactions", () => {
  it("approval cards offer once / session / always / deny and resolve via the approvals API", () => {
    const text = appJs();
    for (const scope of ['data-scope="once"', 'data-scope="session"', 'data-scope="always"']) {
      assert.ok(text.includes(scope), `missing approval scope ${scope}`);
    }
    assert.ok(text.includes('data-approval-act="allow"'));
    assert.ok(text.includes('data-approval-act="deny"'));
    assert.ok(text.includes("api.resolveApproval(id, {"));
    assert.ok(text.includes("pendingApprovalsFor(state.currentSessionId)"));
    assert.equal(typeof api.resolveApproval, "function");
    assert.equal(typeof api.approvals, "function");
    assert.equal(typeof api.setApprovalMode, "function");
  });

  it("settings view covers model, approvals, agents, skills, memory, extensions, automation and about", () => {
    const text = appJs();
    for (const key of ["model", "approvals", "agents", "skills", "memory", "extensions", "automation", "about"]) {
      assert.ok(text.includes(`["${key}",`), `missing settings tab ${key}`);
    }
    for (const fn of ["renderModelPane", "renderApprovalsPane", "renderAgentsPane", "renderSkillsPane", "renderMemoryPane", "renderExtensionsPane", "renderAutomationPane", "renderAboutPane"]) {
      assert.match(text, new RegExp(`function ${fn}\\(`), `missing ${fn}`);
    }
    assert.ok(text.includes("bindUpdateSettings(pane)"));
  });

  it("project management modal can add, activate and remove projects", () => {
    const text = appJs();
    assert.ok(text.includes("function openProjectModal()"));
    assert.ok(text.includes("api.createProject(payload)"));
    assert.ok(text.includes("api.activateProject(id)"));
    assert.ok(text.includes("api.deleteProject(id)"));
    assert.ok(text.includes("window.harnessWindow.pickWorkspaceFolder"));
    assert.equal(typeof api.projects, "function");
    assert.equal(typeof api.createProject, "function");
    assert.equal(typeof api.activateProject, "function");
    assert.equal(typeof api.deleteProject, "function");
  });

  it("theme toggle, shortcuts and mobile sidebar are wired", () => {
    const text = appJs();
    assert.ok(text.includes('document.documentElement.dataset.theme'));
    assert.ok(text.includes('"agentfusion:theme"'));
    assert.ok(text.includes('ev.key.toLowerCase() === "n"'));
    assert.ok(text.includes('ev.key === ","'));
    assert.ok(text.includes("btn-mobile-menu"));
    assert.ok(text.includes("btn-theme-toggle"));
  });
});
