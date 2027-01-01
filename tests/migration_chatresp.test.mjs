// M03: exercise the real Node provider adapter, not a reimplementation of it.
import test from "node:test";
import assert from "node:assert/strict";
import fs from "node:fs";
import {createOpenAiChatAdapter} from "../src/kernel/model/adapters/openai_chat.js";
const cases = JSON.parse(fs.readFileSync(new URL("../native/internal/kernel/chatresp/testdata/cases.json",import.meta.url),"utf8"));
function normalized(x){
  if (x && typeof x==="object"){
    for (const key of Object.keys(x)){
      if (key==="timestamp") {assert.equal(typeof x[key],"number");x[key]="<clock>";}
      else if (key==="argumentsError" && x[key].startsWith("工具参数不是合法 JSON：")) x[key]="invalid_json";
      else normalized(x[key]);
    }
  }
  return x;
}
for(const c of cases) test("M03: "+c.name, async()=>{
  for(const step of [1,3,7,8192]) {
    const ctrl=new AbortController(), seen=[];
    const bytes=Buffer.from(c.body);
    const body={async *[Symbol.asyncIterator](){for(let i=0;i<bytes.length;i+=step)yield bytes.subarray(i,i+step); if(c.broken)throw new Error("fixture interrupted synthetic-credential")}};
    const fetchImpl=async()=>({ok:true,status:200,headers:new Headers({"content-type":c.format==="json"?"application/json":"text/event-stream"}),body});
    for await(const event of createOpenAiChatAdapter().stream({model:{id:"fixture",baseUrl:"http://127.0.0.1:1/v1"},request:{messages:[]},apiKey:"synthetic-credential",signal:ctrl.signal,fetchImpl})){
      seen.push(normalized(event)); if(c.abortAfter===seen.length)ctrl.abort();
    }
    assert.deepEqual(seen,c.expected,c.name+" chunk="+step);
  }
});
