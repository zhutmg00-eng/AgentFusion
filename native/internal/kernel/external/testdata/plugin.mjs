// Isolated, fixed, harmless test plugin (no files, network or child commands).
export const tools=[{name:'echo',description:'echo',readOnly:true,parameters:{type:'object',properties:{text:{type:'string'}}},execute:async(id,a)=>({content:[{type:'text',text:a.text}],details:{id,worker:process.pid}})}];
