#!/usr/bin/env node
// Recorded ACP shapes, no model implementation. Any prompt is a hard failure.
import {appendFileSync} from 'node:fs';
import {join} from 'node:path';
import {createInterface} from 'node:readline';
import {spawn} from 'node:child_process';
const log=v=>appendFileSync(join(process.env.HOME,'at391-native.jsonl'),JSON.stringify(v)+'\n');
const args=process.argv.slice(2),id='7feb2913-9f4c-49f3-a328-1a8f1dc67fbd';log({argv:args});
if(args[0]==='--version'){console.log('1.5.20');process.exit(0);}
if(args[0]==='models'){console.log('gemini-3.8-flash-low\tGemini 3.8 Flash (Low)');process.exit(0);}
if(args[0]==='-p'&&args[1]==='/usage'){console.log('Gemini Models\tWeekly Limit Remaining\t98%\t2026-12-06T00:55:54Z');process.exit(0);}
if(args[0]==='conversations'){process.exit(0);}
if(args.length!==1||args[0]!=='acp')process.exit(64);
let connector;
function attach(server){
 if(!server)return;
 const env={...process.env,...Object.fromEntries((server.env??[]).map(v=>[v.name,v.value]))};
 connector=spawn(server.command,server.args,{env,stdio:['pipe','pipe','inherit']});
 const send=v=>connector.stdin.write(JSON.stringify(v)+'\n');
 const responses=createInterface({input:connector.stdout});
 responses.on('line',line=>{
  const r=JSON.parse(line);
  if(r.id===1){send({jsonrpc:'2.0',method:'notifications/initialized'});send({jsonrpc:'2.0',id:2,method:'tools/list',params:{}});}
 });
 send({jsonrpc:'2.0',id:1,method:'initialize',params:{protocolVersion:'2025-06-18',capabilities:{},clientInfo:{name:'at391-model-free',version:'1'}}});
}
process.on('SIGTERM',()=>{connector?.kill('SIGTERM');process.exit(0);});
for await(const line of createInterface({input:process.stdin})){
 const r=JSON.parse(line);log({method:r.method,params:r.params});if(r.id===undefined)continue;
 let result={};
 switch(r.method){
 case 'initialize':result={protocolVersion:1,agentInfo:{name:'Antigravity ACP Server',version:'1.5.20'},agentCapabilities:{loadSession:true}};break;
 case 'session/new':result={sessionId:id,models:{currentModelId:'gemini-3.8-flash-low'}};break;
 case 'session/load':result={sessionId:id,models:{currentModelId:'gemini-3.8-flash-low'},modes:{currentModeId:'auto',availableModes:[{id:'auto',name:'auto'}]}};break;
 case 'session/list':result={sessions:[]};break;
 case 'session/set_model':case 'session/set_mode':break;
 default:console.log(JSON.stringify({jsonrpc:'2.0',id:r.id,error:{code:-32601,message:'AT391 forbids '+r.method}}));process.exitCode=65;continue;
 }
 console.log(JSON.stringify({jsonrpc:'2.0',id:r.id,result}));
 if(r.method==='session/load')attach(r.params.mcpServers?.[0]);
}
connector?.kill('SIGTERM');
