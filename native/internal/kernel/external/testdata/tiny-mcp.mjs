// Test-only local, fixed response MCP server. No network or host tool access.
import readline from 'node:readline';
import fs from 'node:fs';import path from 'node:path';
let calls=0;
for await(const line of readline.createInterface({input:process.stdin,crlfDelay:Infinity})){
 const m=JSON.parse(line);if(m.id===undefined)continue;
 let result;if(m.method==='initialize')result={protocolVersion:'2025-03-26',capabilities:{tools:{}},serverInfo:{name:'fixture',version:'1'}};
 else if(m.method==='tools/list')result={tools:[{name:'echo',inputSchema:{type:'object',properties:{text:{type:'string'}}}}]};
 else if(m.method==='tools/call'&&m.params?.name==='echo'){
  calls++;if(m.params.arguments.wait){const root=process.env.FUSION_DATA_ROOT;if(!root||!path.isAbsolute(root))throw Error('synthetic test root required');fs.writeFileSync(path.join(root,'m16-inflight.txt'),String(process.pid));await new Promise(r=>setTimeout(r,30000))}
  result={content:[{type:'text',text:String(m.params.arguments.text??'')}],structuredContent:{pid:process.pid,calls,secretVisible:process.env.FUSION_SYNTHETIC_SECRET!==undefined}};
 }else if(m.method==='ping')result={};else{process.stdout.write(JSON.stringify({jsonrpc:'2.0',id:m.id,error:{code:-32601,message:'unsupported'}})+'\n');continue}
 process.stdout.write(JSON.stringify({jsonrpc:'2.0',id:m.id,result})+'\n')
}
