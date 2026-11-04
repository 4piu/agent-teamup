// PAGEPATHS review round 3: every P-1 refresh moves both lists, applied write responses are fenced, a reconnect merges the loaded list.
import {it,expect} from 'vitest';
import {RoomController} from './state';
import {channelA,PathsRoom,range,settle} from './paths-fixture';
import {mergeFirstAttachmentPage} from './attachments';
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
it('round 3: scrolled attachments update both totals while retaining the readers rows',()=>{
 const page=(id:string,count:number,bytes:number)=>({attachments:[{id} as any],next_cursor:'cursor',total_count:count,total_bytes:bytes});
 const old=page('att_deep',1000,10000),fresh=page('att_new',1001,20000);
 const merged=mergeFirstAttachmentPage(old as never,fresh as never,new Map(),true);
 expect(merged.attachments).toEqual(old.attachments);expect(merged.total_count).toBe(1001);expect(merged.total_bytes).toBe(20000);
});
it('round 3: capped attachments preserve a contiguous prefix and a usable retained page cursor',()=>{
 const items=(ids:number[])=>ids.map(n=>({id:`att_${n}`} as any));const nums=Array.from({length:300},(_,i)=>i+1);
 const old={attachments:items(nums),next_cursor:'c300',total_count:500,total_bytes:500};const fresh={...old,attachments:items([301,...nums.slice(0,49)]),next_cursor:'c49'};
 const resume=new Map([50,100,150,200,250,300].map(n=>[`att_${n}`,`c${n}`]));
 const merged=mergeFirstAttachmentPage(old as never,fresh as never,resume);
 expect(merged.attachments.length).toBeLessThanOrEqual(300);expect(merged.attachments.length).toBeGreaterThan(250);expect(merged.attachments.map(x=>x.id)).toEqual(['att_301',...nums.slice(0,merged.attachments.length-1).map(n=>`att_${n}`)]);expect(merged.next_cursor).toBe('c250');
});
