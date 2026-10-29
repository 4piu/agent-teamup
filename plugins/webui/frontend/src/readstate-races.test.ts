import {it, expect} from "vitest";
import {RoomController} from "./state";

function deferred() { let resolve: (x:any)=>void = ()=>{}; const promise = new Promise(r=>resolve=r); return {promise,resolve}; }
const tick = async()=>{for(let i=0;i<20;i++) await Promise.resolve();};
const member=(id:string)=>({id,kind:'human',display_name:id,membership:'active',authority_epoch:1,presence:'online',runtime: null, activity:null,mail_paused:false,worker:null,last_online_at:null,control_mode:null,revision:1,created_at:'2026-01-01T00:00:00Z',updated_at:'2026-01-01T00:00:00Z'});
const msg=(acked:string[]=[])=>({id:'msg_x',accepted_sequence:1,sender_member_id:'mem_peer',channel_id:'chn_global',recipient_member_ids:['mem_human','mem_peer'],content:{format:'text/plain',text:'hi'},priority:'normal',created_at:'2026-01-01T00:00:00Z',read_state:['mem_human','mem_peer'].map(member_id=>({member_id,state:acked.includes(member_id)?'acknowledged':'unread',...(acked.includes(member_id)?{acknowledged_at:'2026-01-01T00:00:01Z'}:{})}))});
function fixture() {
 const live={members:[],runtime:{state:'ready',idle_grace_active:false}};
 const snapshot={project:{project_id:'prj_x'},through_sequence:1,members:[member('mem_human'),member('mem_peer')],channels:[{id:'chn_global',name:'global',global:true,status:'active',revision:1}],cohorts:[],room_instructions: {room_id:"room_test",text:"",revision:0,author_role:null,author_member_id:null,updated_at:null}, instructions:[],caller:{role:'operator',member_id:'mem_human'},live};
 const listeners=new Map<string,Function>(); const timers:Function[]=[]; const reads:any[]=[];
 const source:any={onopen:null,onerror:null,onmessage:null,close(){},addEventListener(k:string,fn:Function){listeners.set(k,fn)}};
 const transport:any={fetchJSON:async(path:string,init:any)=>{
  if(path==='/api/v1/snapshot') return snapshot;
  if(path.startsWith('/api/v1/messages?')) return {messages:[msg()],has_more:false};
  if(path==='/api/v1/messages/msg_x') return await reads.shift();
  if(path.endsWith('/inbox:acknowledge')) return {items:[{id:'msg_x',state:'acknowledged',acknowledged_at:'2026-01-01T00:00:01Z'}]};
  if(path.includes('/inbox?')) return {messages:[],notices:[],has_more:false,next_after_sequence:0,unread_total:0,unread_priority:0,unread_notices:0};
  throw Error(path);
 },events:()=>source,later:(fn:Function)=>{timers.push(fn);return timers.length-1;},cancelLater:()=>{}};
 const controller=new RoomController(transport);
 const event=(seq:number)=>listeners.get('durable.event')!({data:JSON.stringify({sequence:seq,event_type:'message.read_state.updated',resource_type:'message',resource_id:'msg_x'})});
 const start=async()=>{await controller.start();listeners.get('live.snapshot')!({data:JSON.stringify(live)});};
 return {controller,reads,timers,event,start};
}

it('an older read-state GET cannot erase a newer reader',async()=>{
 const f=fixture(); await f.start(); const old=deferred(),fresh=deferred();f.reads.push(old.promise,fresh.promise);
 f.event(2);f.timers[0](); await tick(); f.event(3);f.timers[1](); await tick();
 fresh.resolve(msg(['mem_human','mem_peer']));await tick();
 old.resolve(msg(['mem_peer']));await tick();
 expect(f.controller.current().messages[0].read_state?.find((x:any)=>x.member_id==='mem_human')?.state).toBe('acknowledged');
 f.controller.stop();
});

it('a pre-ack GET cannot undo the successful presentation ack',async()=>{
 const f=fixture();await f.start(); const old=deferred();f.reads.push(old.promise);
 f.event(2);f.timers[0]();await tick();
 await f.controller.acknowledgePresented(['msg_x']);
 expect(f.controller.current().messages[0].read_state?.[0].state).toBe('acknowledged');
 old.resolve(msg(['mem_peer']));await tick();
 expect(f.controller.current().messages[0].read_state?.[0].state).toBe('acknowledged');
 f.controller.stop();
});
