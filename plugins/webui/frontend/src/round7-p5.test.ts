// PAGEPATHS review round 7: arrivals never refresh the Questions lists; question events still do.
import {it,expect} from 'vitest';
import {RoomController} from './state';
import {channelA,me,message,PathsRoom,range,settle} from './paths-fixture';
import type {Message} from './types';
async function start(){const room=new PathsRoom({[channelA]:range(1,100)});const c=new RoomController(room);await c.start();room.emit('live.snapshot',{members:[],runtime:{state:'ready'}});await settle();room.runTimers();await settle(80);return {room,c};}
for(const question of [false,true])it(`round 7: P5/P6 single ${question?'personal-question':'plain'} arrival never refreshes Questions lists`,async()=>{
 const {room,c}=await start();
 try{
 const before=c.current().questionListRevision??0,mark=room.requests.length;
 const q=question?{question_batch:{answerer_member_id:me,state:'open',questions:[]} as unknown as Message['question_batch']}:{};
 room.channels.get(channelA)!.push(message(101,channelA,q));room.durable(room.through()+10,'message.accepted','message','msg_chn_a_101');room.runTimers();await settle(100);
 expect(c.current().messages.at(-1)?.id).toBe('msg_chn_a_101');
 expect(c.current().questionListRevision??0).toBe(before);
 if(question)expect(room.since(mark).filter(p=>p.includes('/question-batches'))).toHaveLength(1);
 }finally{c.stop();}
});
it('round 7: P6 actual question update still refreshes the Questions lists once',async()=>{
 const {room,c}=await start();try{
 const before=c.current().questionListRevision??0;
 room.durable(room.through()+10,'message.question_batch.updated','message','msg_chn_a_101');room.runTimers();await settle(100);
 expect((c.current().questionListRevision??0)-before).toBe(1);
 }finally{c.stop();}
});
