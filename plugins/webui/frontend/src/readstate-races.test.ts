import {it, expect} from "vitest";
import {answerBatch} from "./batch-fake";
import {RoomController} from "./state";

function deferred() { let resolve: (x:any)=>void = ()=>{}; const promise = new Promise(r=>resolve=r); return {promise,resolve}; }
const tick = async()=>{for(let i=0;i<20;i++) await Promise.resolve();};
const member=(id:string)=>({id,kind:'human',display_name:id,membership:'active',authority_epoch:1,presence:'online',runtime: null, activity:null,worker:null,last_online_at:null,control_mode:null,revision:1,created_at:'2026-01-01T00:00:00Z',updated_at:'2026-01-01T00:00:00Z'});
const msg=(seen:string[]=[])=>({id:'msg_x',accepted_sequence:1,sender_member_id:'mem_peer',channel_id:'chn_global',recipient_member_ids:['mem_human','mem_peer'],content:{format:'text/plain',text:'hi'},priority:'normal',created_at:'2026-01-01T00:00:00Z',read_state:['mem_human','mem_peer'].map(member_id=>({member_id,seen_at:seen.includes(member_id)?'2026-01-01T00:00:01Z':null,reply_state:null,replied_at:null}))});
function fixture() {
 const live={members:[],runtime:{state:'ready'}};
 const snapshot={project:{project_id:'prj_x'},through_sequence:1,members:[member('mem_human'),member('mem_peer')],channels:[{kind: "room", id:'chn_global',name:'global',global:true,status:'active',revision:1}],cohorts:[],room_instructions: {room_id:"room_test",text:"",revision:0,author_role:null,author_member_id:null,updated_at:null}, instructions:[],caller:{role:'operator',member_id:'mem_human'},live};
 const listeners=new Map<string,Function>(); const timers:Function[]=[],delays:number[]=[],ran=new Set<number>(); const reads:any[]=[];
 const source:any={onopen:null,onerror:null,onmessage:null,close(){},addEventListener(k:string,fn:Function){listeners.set(k,fn)}};
 const transport:any={fetchJSON:async(path:string,init:any)=>{
  if(path==='/api/v1/snapshot') return snapshot;
  if(path.startsWith('/api/v1/messages?')) return {messages:[msg()],has_more:false};
  const batch=await answerBatch(path,()=>reads.shift());
  if(batch) return batch;
  if(path.endsWith('/inbox:seen')) return {items:[{id:'msg_x',state:'seen',seen_at:'2026-01-01T00:00:01Z'}]};
  if(path.endsWith('/unread')) return {through_sequence:0,total:0,urgent:0,channels:[]};
  throw Error(path);
 },events:()=>source,later:(fn:Function,delay:number)=>{timers.push(fn);delays.push(delay);return timers.length-1;},cancelLater:()=>{}};
 const controller=new RoomController(transport);
 const event=(seq:number)=>listeners.get('durable.event')!({data:JSON.stringify({sequence:seq,event_type:'message.read_state.updated',resource_type:'message',resource_id:'msg_x'})});
 const start=async()=>{await controller.start();listeners.get('live.snapshot')!({data:JSON.stringify(live)});};
 // The collection window of read-state events (100 ms), not the unread summary's own wait.
 const fireRead=()=>{for(let index=timers.length-1;index>=0;index--)if(delays[index]===100&&!ran.has(index)){ran.add(index);timers[index]();return;}};
 return {controller,reads,timers,event,start,fireRead};
}

it('an older read-state GET cannot erase a newer reader',async()=>{
 const f=fixture(); await f.start(); const old=deferred(),fresh=deferred();f.reads.push(old.promise,fresh.promise);
 // OL-3: one read is out at a time; the second change waits for the first answer, and the newer answer is the one that stays.
 f.event(2);f.fireRead(); await tick(); f.event(3);f.fireRead(); await tick();
 old.resolve(msg(['mem_peer']));await tick();
 f.fireRead(); await tick();
 fresh.resolve(msg(['mem_human','mem_peer']));await tick();
 expect(f.controller.current().messages[0].read_state?.find((x:any)=>x.member_id==='mem_human')?.seen_at).toBe('2026-01-01T00:00:01Z');
 f.controller.stop();
});

it('a pre-Seen GET cannot undo the successful presentation Seen',async()=>{
 const f=fixture();await f.start(); const old=deferred();f.reads.push(old.promise);
 f.event(2);f.fireRead();await tick();
 await f.controller.markPresentedSeen(['msg_x']);
 expect(f.controller.current().messages[0].read_state?.[0].seen_at).toBe('2026-01-01T00:00:01Z');
 old.resolve(msg(['mem_peer']));await tick();
 expect(f.controller.current().messages[0].read_state?.[0].seen_at).toBe('2026-01-01T00:00:01Z');
 f.controller.stop();
});
