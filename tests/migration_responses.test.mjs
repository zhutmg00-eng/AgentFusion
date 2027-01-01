import "./_helpers/env.mjs";
import assert from "node:assert/strict";
import { readFileSync, readdirSync } from "node:fs";
import test from "node:test";
import { adapterForModel } from "../src/kernel/model/adapters/index.js";

const dir = new URL("../native/internal/kernel/responses/testdata/", import.meta.url);
const samples = readdirSync(dir).filter(f => f.endsWith(".json")).flatMap(f => JSON.parse(readFileSync(new URL(f,dir), "utf8")));
assert.equal(new Set(samples.map(v=>v.name)).size,samples.length);
assert.ok(samples.length >= 18);

// Remove only time; V8's syntax-error suffix is engine/patch dependent. Require
// the specific invalid-JSON category. The separate non-object error stays exact.
function canonical(v) {
 if (Array.isArray(v)) return v.map(canonical);
 if (!v || typeof v !== "object") return v;
 const out = {};
 for (const [k,x] of Object.entries(v)) {
  if (k === "timestamp") {assert.ok(Number.isInteger(x) && x > 0);continue;}
  out[k]= k==="argumentsError" && x.startsWith("工具参数不是合法 JSON：") ? "<invalid-json>":canonical(x);
 }
 return out;
}
for (const f of samples) test("migration Responses: "+f.name,async()=>{
 let requests=0;
 const model={...f.model,baseUrl:"http://fixture.invalid/v1///"};
 const adapter=adapterForModel(model);
 const fetchImpl=async(url,init)=>{
  requests++;
  assert.equal(url,"http://fixture.invalid/v1/responses");
  assert.equal(init.method,"POST");assert.equal(init.redirect,"error");assert.equal(init.headers.get("Authorization"),"Bearer api-key-offline");
  assert.equal(init.headers.get("accept"),"text/event-stream");assert.deepEqual(JSON.parse(init.body),f.wantBody);
  // One-byte chunks also exercise split UTF-8 and CRLF handling.
  const raw=Buffer.from(f.wire);const chunks=async function*(){for(const b of raw) yield Uint8Array.of(b);};
  return {ok:f.status<300,status:f.status,headers:new Headers({"content-type":f.contentType}),body:chunks(),text:async()=>f.wire};
 };
 const events= await Array.fromAsync(adapter.stream({model,request:f.request,apiKey:"api-key-offline",fetchImpl}));
 assert.equal(requests,1);assert.deepEqual(canonical(events),f.want);
 assert.equal(events.filter(e=>e.type==="finish"||e.type==="error").length,1);
});
