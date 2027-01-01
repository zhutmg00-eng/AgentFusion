import "./_helpers/env.mjs";
import test from "node:test";
import assert from "node:assert/strict";
import { readFile, mkdtemp, mkdir, rm } from "node:fs/promises";
import path from "node:path";
import os from "node:os";
import { ToolExecutor, ToolRegistry } from "../src/kernel/tools/index.js";
import { createBuiltinTools } from "../src/kernel/tools/builtins/index.js";
const sample=JSON.parse(await readFile(new URL("../native/internal/kernel/execution/testdata/workspace.json", import.meta.url),"utf8"));
test("M10 Node oracle: 16 ordered read/write/edit/list and rejection transitions",async t=>{
 const tmp=process.env.FUSION_TEST_ROOT||os.tmpdir();await mkdir(tmp,{recursive:true});const dir=await mkdtemp(path.join(tmp,"m10-node-"));t.after(()=>rm(dir,{force:true,recursive:true}));
 const registry=new ToolRegistry();registry.registerMany(createBuiltinTools(dir),{source:"builtin"});
 const executor=new ToolExecutor({registry,guard:()=>({allow:true})});
 for(const row of sample.steps){const {name,args,id,readOnly=false}=row;
  const out=await executor.execute({name,args,callId:id,context:{sessionId:"synthetic",cwd:dir,readOnly}});
  assert.equal(out.toolCallId,id);assert.equal(out.toolName,name);assert.equal(out.isError,Boolean(row.kind),id);
  assert.equal(out.recovery?.kind,row.kind,id);assert.equal(out.blocked===true,row.blocked===true,id);
  if(row.text!==undefined)assert.equal(out.content[0].text,row.text,id);assert.equal(await readFile(path.join(dir,sample.path),"utf8"),row.file,id);
 }
});
