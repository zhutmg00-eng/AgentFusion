import "./_helpers/env.mjs";
import { strict as assert } from "node:assert";
import { readFileSync } from "node:fs";
import test from "node:test";
import { createAnthropicAdapter } from "../src/kernel/model/adapters/anthropic.js";

const {requests, streams} = JSON.parse(readFileSync(new URL("../native/internal/kernel/messages/testdata/messages.json", import.meta.url)));
const model = {id:"m", baseUrl:"http://127.0.0.1:1"};
for (const c of requests) test("M06 Node request / "+c.name, async () => {
  let count=0;
  const fetchImpl=async(url, init)=>{
    count++;
    assert.equal(url, c.model.baseUrl.replace(/\/+$/,"").replace(/\/v1$/,"")+"/v1/messages");
    assert.equal(init.method,"POST");
    assert.equal(init.redirect,"error");
    assert.equal(init.headers.get("x-api-key"),"synthetic-key");
    assert.equal(init.headers.get("anthropic-version"),"2023-06-01");
    assert.deepEqual(JSON.parse(init.body),c.want);
    return new Response('data: {"type":"message_stop"}\n\n');
  };
  const events = await Array.fromAsync(createAnthropicAdapter().stream({model:c.model,request:c.request,apiKey:"synthetic-key",fetchImpl}));
  assert.equal(events.at(-1).type,"finish",JSON.stringify(events));
  assert.equal(count,1);
});
for (const c of streams) test("M06 Node events / "+c.name, async () => {
  const raw=c.raw??(c.json?JSON.stringify(c.json):c.frames.map(f=>"data: "+JSON.stringify(f)+"\r\n\r\n").join(""));
  // Network-sized bytes and one-byte fragments must yield exactly the same events.
  for (const step of [1,37,1000000]){
    const data=new TextEncoder().encode(raw);
    const body=new ReadableStream({start(s){for(let i=0;i<data.length;i+=step)s.enqueue(data.subarray(i,i+step));s.close()}});
    let calls=0;
    const fetchImpl=async()=>{calls++;return new Response(body,{status:c.status??200,headers:{"content-type":c.json?"application/json":"text/event-stream"}})};
    const ev=await Array.fromAsync(createAnthropicAdapter().stream({model,request:{messages:[]},apiKey:"synthetic-key",fetchImpl}));
    for(const v of ev)if(v.message&&typeof v.message==="object"){assert.equal(typeof v.message.timestamp,"number"); delete v.message.timestamp}
    assert.deepEqual(ev,c.want); assert.equal(calls,1);
  }
});
