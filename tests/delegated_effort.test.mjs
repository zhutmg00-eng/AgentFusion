import "./_helpers/env.mjs";
import test from "node:test";
import assert from "node:assert/strict";
import { HarnessRunner } from "../src/harness/runner.js";
import { scopeTaskEffort } from "../src/engine/task_effort.js";

function fakeSession(initial = "medium") {
  return {
    thinkingLevel: initial, writes: [], reads: [], model: {reasoning:true},
    setThinkingLevel(level, options) { this.writes.push([level, options]); this.thinkingLevel = level; },
    subscribe() {return () => {};},
    async prompt(prompt) { this.reads.push([prompt,this.thinkingLevel]); },
    getLastAssistantText() {return "done "+this.reads.length;},
    getAvailableThinkingLevels() {return ["off","low","medium","high"];},
  };
}

test("a provider without supported control uses the session default and does not claim the override", async () => {
  const r = new HarnessRunner({ sessionId: "unsupported", thinkingLevel: "medium" });
  const s = fakeSession();
  s.model = {reasoning:true,api:"openai-completions",compat:{supportsReasoningEffort:false}};
  r.ensureSession = async () => s;
  const out = await r.run({prompt:"plain",thinkingLevel:"max"});
  assert.equal(out.error,undefined);
  assert.deepEqual(s.writes,[]);
  assert.deepEqual(out.task_effort,{requested:"max",status:"unavailable"});
  assert.deepEqual(s.reads,[["plain","medium"]]);
});

test("cancellation during a delegated turn restores the previous level before the next turn", async () => {
  const r = new HarnessRunner({ sessionId: "cancel", thinkingLevel: "medium" });
  const s = fakeSession();
  const controller = new AbortController();
  s.isIdle = true;
  s.abort = () => {};
  s.prompt = async function(prompt) {this.reads.push([prompt,this.thinkingLevel]);controller.abort(new Error("cancelled"));};
  r.ensureSession = async () => s;
  const out = await r.run({prompt:"cancel",thinkingLevel:"low",signal:controller.signal});
  assert.equal(out.aborted,true);
  assert.equal(s.thinkingLevel,"medium");
  assert.deepEqual(s.reads,[["cancel","low"]]);
});

test("subagent delegation clamps effort to what the child model supports without failing the parent turn", async () => {
  // A child runner inherits the parent's thinking level, but never strict-rejects: an
  // unsupported level falls back to what the session supports and reports task_effort.status.
  const child = new HarnessRunner({ sessionId: "clamp", role: "subagent", thinkingLevel: "high" });
  const s = fakeSession("medium");
  s.model = { reasoning: true, api: "openai-completions", compat: { supportsReasoningEffort: false } };
  child.ensureSession = async () => s;
  const out = await child.run({ prompt: "subtask", thinkingLevel: "high", strictThinkingLevel: false });
  assert.equal(out.error, undefined);
  assert.deepEqual(out.task_effort, { requested: "high", status: "unavailable" });
  assert.deepEqual(s.reads, [["subtask", "medium"]]);
});

test("all requested levels and sparse SDK capability sets preserve the session default", () => {
  const levels = ["off","minimal","low","medium","high","xhigh","max"];
  // Enumerate each nonempty subset: include models whose thinking cannot be switched off.
  for (let mask=1; mask<(1<<levels.length); mask++) {
    const available = levels.filter((_,index)=>mask & (1<<index));
    for (const level of levels) {
      const original = available.at(-1);
      const session = fakeSession(original);
      session.getAvailableThinkingLevels = () => available;
      const applied = scopeTaskEffort(session,level);
      const allowedAtOrBelow = levels.slice(0,levels.indexOf(level)+1).filter(v=>available.includes(v));
      assert.equal(session.thinkingLevel,allowedAtOrBelow.at(-1) ?? original);
      if (!allowedAtOrBelow.length) assert.equal(applied.details.status,"unavailable");
      applied.restore();
      assert.equal(session.thinkingLevel,original);
      assert.ok(session.writes.every(([v,o])=>available.includes(v) && o.persist===false));
    }
  }
});
