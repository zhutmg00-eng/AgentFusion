/**
 * Consistency test: every api method called by web/js/app.js must exist in
 * web/js/api.js, and every API request path must stay under /api/.
 */
import { describe, it } from "node:test";
import assert from "node:assert/strict";
import fs from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";
import { api } from "../web/js/api.js";

const ROOT = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "..");
const appJs = fs.readFileSync(path.join(ROOT, "web", "js", "app.js"), "utf8");
const apiJs = fs.readFileSync(path.join(ROOT, "web", "js", "api.js"), "utf8");

describe("Front-end API surface consistency", () => {
  it("every api.<method>() invoked by app.js exists on the client", () => {
    const used = new Set([...appJs.matchAll(/\bapi\.([a-zA-Z0-9_]+)\s*\(/g)].map((m) => m[1]));
    assert.ok(used.size >= 25, `expected app.js to use many api methods, saw ${used.size}`);
    for (const name of used) {
      assert.equal(typeof api[name], "function", `app.js calls api.${name}() but api.js does not export it`);
    }
  });

  it("all request paths are same-origin /api/ routes", () => {
    const paths = [...apiJs.matchAll(/request\(`?"?(\/api\/[^`"']*)/g)].map((m) => m[1]);
    assert.ok(paths.length > 0);
    for (const route of paths) assert.ok(route.startsWith("/api/"), route);
    assert.ok(!/request\(`https?:/.test(apiJs), "no external API origins");
  });

  it("uses the single-harness session endpoints rather than legacy room endpoints", () => {
    assert.ok(apiJs.includes("/api/sessions"));
    assert.ok(apiJs.includes("/api/agents"));
    assert.ok(apiJs.includes("/api/presets"));
    for (const legacy of ["/api/rooms", "/api/dms", "/api/dm/", "/api/bots", "/api/workbench/tasks", "/api/task"]) {
      assert.ok(!apiJs.includes(legacy), `legacy endpoint still referenced: ${legacy}`);
      assert.ok(!appJs.includes(legacy), `legacy endpoint still referenced in app.js: ${legacy}`);
    }
  });
});
