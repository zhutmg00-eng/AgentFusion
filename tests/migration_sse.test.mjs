import test from 'node:test';
import assert from 'node:assert/strict';
import {readFileSync} from 'node:fs';
import {providerFrames as chat} from '../src/kernel/model/adapters/openai_chat.js';
import {providerFrames as responses} from '../src/kernel/model/adapters/openai_responses.js';
import {providerFrames as messages} from '../src/kernel/model/adapters/anthropic.js';
const cases=JSON.parse(readFileSync(new URL('../native/internal/kernel/sse/testdata/frames.json',import.meta.url),'utf8'));
for(const [protocol,frames] of Object.entries({chat,responses,messages})) for(const c of cases) test(protocol+'/'+c.name,async()=>{
 const raw=Buffer.from(c.wire);
 for(const step of [1,2,3,4,7,19,Math.max(raw.length,1)]) {
   async function* source(){for(let i=0;i<raw.length;i+=step)yield raw.subarray(i,i+step);if(c.fault)throw Error('fixture-read-failed');}
   const got=[];const read=async()=>{for await(const event of frames(source()))got.push(event);};
   if(c.fault)await assert.rejects(read,/fixture-read-failed/);else await read();
   assert.deepEqual(got,c.want,'step '+step);
 }
});
