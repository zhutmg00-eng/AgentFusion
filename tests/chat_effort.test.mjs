import "./_helpers/env.mjs";
import test from "node:test";
import assert from "node:assert/strict";
import path from "node:path";
import { TEST_DATA_ROOT } from "./_helpers/env.mjs";
import { HarnessRunner } from "../src/harness/runner.js";
import { HarnessManager } from "../src/harness/manager.js";
import { Store } from "../src/store.js";
import { EventBus } from "../src/events.js";
import { createEngine } from "../src/engine/runtime.js";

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

test("turn-local effort restores after SDK failure and does not leak to a queued turn", async () => {
  const runner = new HarnessRunner({});
  const session = fakeSession();
  runner.ensureSession = async () => session;
  session.prompt = async function(prompt) {
    this.reads.push([prompt,this.thinkingLevel]);
    if (prompt === "fail") throw new Error("controlled test failure");
  };
  const [first,next] = await Promise.all([runner.run({prompt:"fail", thinkingLevel:"high"}), runner.run({prompt:"default"})]);
  assert.match(first.error,/controlled test failure/);
  assert.equal(next.error,undefined);
  assert.deepEqual(session.reads,[["fail","high"],["default","medium"]]);
  assert.equal(session.thinkingLevel, "medium");
});


test("real pi session serializes each official DeepSeek effort on its own HTTP request and restores the default", async () => {
  const modelId = "deepseek-flash", base = "https://api.deepseek.com";
  const engine = await createEngine({
    provider:"deepseek", apiKey:"test-key-not-real", defaultModel:modelId,
    fetchImpl:async () => ({ok:true,status:200,json:async () => ({data:[{id:modelId}]})}),
  });
  const runner = new HarnessRunner({engine,model:modelId,thinkingLevel:"off",readOnly:true,allowSubagents:false});
  const fetch = globalThis.fetch;
  const requests = [];
  globalThis.fetch = async (target, options) => {
    // No traffic leaves the process. Intercept at the SDK's final HTTP boundary.
    assert.equal(new URL(String(target)).origin,base);
    assert.ok(new URL(String(target)).pathname.endsWith("/chat/completions"));
    requests.push(JSON.parse(options.body));
    const chunk = {id:"chatcmpl-test", object:"chat.completion.chunk", created:0, model:modelId};
    const data = (delta, finish_reason) => "data: "+JSON.stringify({...chunk,choices:[{index:0,delta,finish_reason}]})+"\n\n";
    return new Response(data({role:"assistant",content:"OK"},null)+data({},"stop")+"data: [DONE]\n\n",
      {headers:{"content-type":"text/event-stream"}});
  };
  try {
    for (const level of ["low","medium","max","off",undefined]) {
      const out = await runner.run({prompt:"Say OK only",thinkingLevel:level});
      assert.equal(out.error,undefined);
      assert.equal(out.text,"OK");
    }
    assert.deepEqual(requests.map(r=>[r.model,r.thinking?.type,r.reasoning_effort]), [
      [modelId,"enabled","low"],[modelId,"enabled","high"],[modelId,"enabled","max"],
      [modelId,"disabled",undefined],[modelId,"disabled",undefined],
    ]);
    assert.equal(runner.session.thinkingLevel,"off");
  } finally {
    globalThis.fetch=fetch;
    runner.dispose();
  }
});



test("HTTP carries independent per-turn effort for harness sessions and rejects invalid levels", async () => {
  const {startServer} = await import("../src/api/server.js");
  const server = await startServer({host:"127.0.0.1",port:0,skipGateway:true});
  try {
    const got = [];
    const create = server.app.harness.create.bind(server.app.harness);
    server.app.harness.create = (input) => {
      const session = create(input);
      session._enqueueTurn = () => Promise.resolve();
      const say = session.say.bind(session);
      session.say = async (options) => {
        got.push(options.thinkingLevel);
        return say(options);
      };
      return session;
    };
    const post = (route,body) => fetch(server.url+route,{method:"POST",headers:{"Content-Type":"application/json"},body:JSON.stringify(body)});
    assert.equal((await post("/api/sessions",{prompt:"one",thinking_level:{malformed:true}})).status,400);
    assert.equal((await post("/api/sessions",{prompt:"one",thinking_level:"turbo"})).status,400);
    const created = await post("/api/sessions",{preset:"collaborate",prompt:"one",thinking_level:"high"});
    assert.equal(created.status,201);
    const sessionId = (await created.json()).session_id;
    const follow = (body) => post("/api/sessions/"+sessionId+"/messages",body);
    assert.equal((await follow({content:"two",thinking_level:{malformed:true}})).status,400);
    assert.equal((await follow({content:"two",thinking_level:"turbo"})).status,400);
    assert.equal((await follow({content:"two",thinking_level:"max"})).status,202);
    assert.equal((await follow({content:"three",thinking_level:"low"})).status,202);
    assert.equal((await follow({content:"four"})).status,202);
    assert.deepEqual(got,["high","max","low",undefined]);
  } finally {await server.close();}
});

test("HarnessSession applies an explicit thinking_level strictly per turn and keeps omitted/off turns non-strict", async (t) => {
  const store = new Store(path.join(TEST_DATA_ROOT, "data", "effort-session.db"));
  const events = new EventBus(store);
  t.after(() => store.close());
  const calls = [];
  const manager = new HarnessManager({
    store, events, engine: null,
    runnerFactory: () => ({
      engine: null,
      run: async (options) => {
        calls.push({ thinkingLevel: options.thinkingLevel, strict: options.strictThinkingLevel, prompt: options.prompt });
        return { text: "ok", segments: ["ok"], toolsUsed: [], ms: 1, model: "m" };
      },
      dispose() {},
    }),
  });
  const session = manager.create({ session_id: "effort-sess", preset: "collaborate" });
  await session.say({ content: "explicit", thinkingLevel: "high" });
  await session.waitForIdle();
  await session.say({ content: "default" });
  await session.waitForIdle();
  await session.say({ content: "off", thinkingLevel: "off" });
  await session.waitForIdle();
  assert.deepEqual(calls, [
    { thinkingLevel: "high", strict: true, prompt: "explicit" },
    { thinkingLevel: undefined, strict: false, prompt: "default" },
    { thinkingLevel: "off", strict: false, prompt: "off" },
  ]);
  assert.equal(session.state, "ready");
  manager.dispose();
});
