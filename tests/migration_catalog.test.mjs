import './_helpers/env.mjs';
import test from 'node:test';
import assert from 'node:assert/strict';
import {readFileSync}from'node:fs';
import {fetchGatewayModels}from'../src/engine/runtime.js';
const cs=JSON.parse(readFileSync(new URL('../native/internal/kernel/catalog/testdata/discovery.json',import.meta.url),'utf8'));
for(const c of cs)test('catalog/'+c.name,async()=>{let i=0;const out=await fetchGatewayModels({provider:c.provider,gatewayUrl:c.base,apiKey:c.key,fetchImpl:async(url,o)=>{assert.equal(o.redirect,'error');assert.ok(!c.key||!String(url).includes(c.key));const n=i++;if(n&&c.provider==='gemini'){assert.equal(o.headers['x-goog-api-key'],c.key)}else if(c.key){assert.equal(o.headers.authorization,'Bearer '+c.key)}return Response.json(c.pages[n])}});assert.equal(i,c.pages.length);assert.deepEqual(out.models.map(m=>[m.id,m.api,m.reasoning,m.tool_call,m.contextWindow]),c.want);if(c.err)assert.match(out.error,new RegExp(c.err,'i'));});
