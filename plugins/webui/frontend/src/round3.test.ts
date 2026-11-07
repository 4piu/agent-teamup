// PAGEPATHS review round 3: every P-1 refresh moves both lists, applied write responses are fenced, a reconnect merges the loaded list.
import {it,expect} from 'vitest';
import {RoomController} from './state';
import {channelA,PathsRoom,range,settle} from './paths-fixture';
async function start(){const room=new PathsRoom({[channelA]:range(1,40)});const c=new RoomController(room);await c.start();room.emit('live.snapshot',{members:[],runtime:{state:'ready'}});await settle();room.runTimers();await settle();return {room,c};}
for(const mode of ['explicit','cursor-reset'] as const)it(`round 3: ${mode} P1 refresh invalidates both lists even without content arrivals`,async()=>{
 const {room,c}=await start();const a=c.current().attachmentRevision??0,q=c.current().questionListRevision??0;
 if(mode==='explicit')await c.refreshAfterActivation();else room.emit('live.snapshot',{members:[],runtime:{state:'ready'},cursor_reset:true,cursor:room.through()});
 await settle(80);expect.soft((c.current().attachmentRevision??0)-a).toBe(1);expect.soft((c.current().questionListRevision??0)-q).toBe(1);c.stop();
});
it('round 3: delayed instruction PUT must not regress a newer instruction read',async()=>{
 const {room,c}=await start();let release!:(x:any)=>void;
 const instruction=(revision:number)=>({channel_id:channelA,text:`revision ${revision}`,revision,author_role:'operator',author_member_id:'mem_me',updated_at:'2026-01-01T00:00:00Z'});
 room.extra.set(`/api/v1/channels/${channelA}/instructions`,(_p,init)=>init?.method==='PUT'?new Promise(r=>{release=r;}):instruction(3));
 const pending=c.updateInstruction(channelA,{expected_revision:1,text:'revision 2'});await settle();await c.channelInstruction(channelA);
 expect(c.current().snapshot!.instructions[0].revision).toBe(3);release(instruction(2));await pending;
 expect(c.current().snapshot!.instructions[0].revision).toBe(3);c.stop();
});
it('round 3: delayed cohort PUT must not regress a newer cohort snapshot',async()=>{
 const {room,c}=await start();let release!:(x:any)=>void;const old=room.snapshot();
 room.extra.set(`/api/v1/channels/${channelA}/cohort`,()=>new Promise(r=>{release=r;}));
 const pending=c.updateCohort(channelA,{expected_revision:1,member_ids:['mem_old']});await settle();
 const newer={...old,channels:old.channels.map(x=>({...x,revision:3})),cohorts:[{channel_id:channelA,member_ids:['mem_new']}]};
 room.extra.set('/api/v1/snapshot',()=>newer);room.durable(50,'channel.updated','channel',channelA);room.runTimers();await settle(80);
 expect(c.current().snapshot!.cohorts[0].member_ids).toEqual(['mem_new']);
 release({channel:{...old.channels[0],revision:2},member_ids:['mem_old']});await pending;
 expect.soft(c.current().snapshot!.channels[0].revision).toBe(3);expect(c.current().snapshot!.cohorts[0].member_ids).toEqual(['mem_new']);c.stop();
});
